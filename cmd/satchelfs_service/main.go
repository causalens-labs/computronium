// Command satchelfs_service serves the satchelfs HTTP API over PostgreSQL and a bytes directory; see `satchelfs_service --help`.
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"

	"github.com/causalens-labs/computronium/internal/buildinfo"
	"github.com/causalens-labs/computronium/internal/envconfig"
	"github.com/causalens-labs/computronium/internal/migrationlog"
	"github.com/causalens-labs/computronium/internal/satchelfsapi"
	"github.com/causalens-labs/computronium/internal/satchelfsdb"
	"github.com/causalens-labs/computronium/internal/webserver"
)

//go:embed CHANGELOG.md
var changelog []byte

type config struct {
	DatabaseURL       string        `env:"DATABASE_URL,required,notEmpty"                 help:"PostgreSQL connection URL"`
	DataDir           string        `env:"SATCHELFS_DATA_DIR,required,notEmpty"           help:"Directory holding the file bytes (local backend)"`
	AdminToken        string        `env:"SATCHELFS_ADMIN_TOKEN,unset"                   help:"Bootstrap admin credential, created or re-keyed at start: sfa_ plus random characters, 32 or more in all; more admins can be created through the API. Optional once an admin exists, so an API-deleted bootstrap admin stays deleted"`
	ListenAddr        string        `env:"SATCHELFS_LISTEN_ADDR"                          envDefault:":8030" help:"HTTP listen address (no TLS)"`
	TokenDefaultTTL   time.Duration `env:"SATCHELFS_TOKEN_DEFAULT_TTL"                    envDefault:"24h"   help:"Lifetime of a bucket token minted without a ttl"`
	ReconcileInterval time.Duration `env:"SATCHELFS_RECONCILE_INTERVAL"             envDefault:"15s"   help:"How often usage counters of recently written buckets are recomputed; also how stale the group bytes limit can be"`
	ChangesRetention  time.Duration `env:"SATCHELFS_CHANGES_RETENTION"              envDefault:"2160h" help:"How long the change feed keeps entries (pruned hourly); a mount whose cursor is older lists its bucket again"`
}

func main() {
	logger := webserver.NewLogger(os.Stderr)
	var openapi bool
	root := &cobra.Command{
		Use: "satchelfs_service", Short: "Run the satchelfs storage node.", Args: cobra.NoArgs,
		Long: "Run the satchelfs HTTP service: versioned buckets with enforced limits.\n\n" + envconfig.Help[config]() + `

OpenTelemetry:
  OTEL_*  SDK settings for traces and metrics (default: off)`,
		Version: buildinfo.String("satchelfs_service", changelog),
		RunE: func(cmd *cobra.Command, _ []string) (err error) {
			if openapi {
				return printOpenAPI(cmd.OutOrStdout())
			}
			shutdown, err := webserver.StartTelemetry(context.Background(), logger, "satchelfs_service", buildinfo.Version(changelog))
			if err != nil {
				return err
			}
			// Runs after run returns, so the pool is closed and final spans and metrics flush.
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), webserver.ShutdownTimeout)
				defer cancel()
				err = errors.Join(err, shutdown(ctx))
			}()
			logger.Info("satchelfs_service starting", "version", buildinfo.Version(changelog), "commit", buildinfo.Commit())
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return run(ctx, logger)
		},
	}
	root.Flags().BoolVar(&openapi, "openapi", false, "Print the OpenAPI 3.0 YAML contract and exit; needs no configuration")
	root.SilenceErrors, root.SilenceUsage = true, true
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetVersionTemplate("{{.Version}}\n")
	if err := root.Execute(); err != nil {
		logger.Error("satchelfs_service stopped", "error", err)
		os.Exit(1)
	}
}

func printOpenAPI(w io.Writer) error {
	spec, err := satchelfsapi.OpenAPI()
	if err != nil {
		return err
	}
	if _, err = w.Write(spec); err != nil {
		return fmt.Errorf("write openapi: %w", err)
	}
	return nil
}

func run(ctx context.Context, logger *slog.Logger) (err error) {
	cfg, err := env.ParseAs[config]()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	backend, err := satchelfsapi.NewLocalBackend(cfg.DataDir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, backend.Close()) }()
	poolConfig, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	poolConfig.ConnConfig.Tracer = otelpgx.NewTracer()
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer pool.Close()
	if err = otelpgx.RecordStats(pool); err != nil {
		return fmt.Errorf("record pool stats: %w", err)
	}
	if err = pool.Ping(ctx); err != nil {
		return fmt.Errorf("ping database: %w", err)
	}
	// Goose uses database/sql while the API and sqlc share the pgx pool.
	migrationDB := stdlib.OpenDBFromPool(pool)
	defer func() {
		if closeErr := migrationDB.Close(); closeErr != nil {
			logger.Error("close migration database", "error", closeErr)
		}
	}()
	migrations, err := fs.Sub(satchelfsdb.Files, "migrations")
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, migrationDB, migrations)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	results, err := provider.Up(ctx)
	migrationlog.Log(ctx, logger, results, err)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if err = satchelfsapi.Bootstrap(ctx, pool, cfg.AdminToken); err != nil {
		return err
	}
	handler, err := satchelfsapi.New(satchelfsapi.Config{Pool: pool, Backend: backend, Logger: logger, DefaultTokenTTL: cfg.TokenDefaultTTL})
	if err != nil {
		return err
	}
	if cfg.ReconcileInterval <= 0 || cfg.ChangesRetention <= 0 {
		return errors.New("SATCHELFS_RECONCILE_INTERVAL and SATCHELFS_CHANGES_RETENTION must be positive")
	}
	rctx, stopBackground := context.WithCancel(ctx)
	var background errgroup.Group
	background.Go(func() error { satchelfsapi.Reconcile(rctx, pool, backend, logger, cfg.ReconcileInterval); return nil })
	background.Go(func() error {
		satchelfsapi.PruneChanges(rctx, pool, logger, cfg.ChangesRetention, time.Hour)
		return nil
	})
	// Run drains in-flight requests; the background loops stop before the deferred pool close runs.
	err = webserver.Run(ctx, cfg.ListenAddr, handler, logger, webserver.Check{Name: "database", Probe: pool.Ping})
	stopBackground()
	_ = background.Wait() //nolint:errcheck // the loops log their own failures
	return err
}
