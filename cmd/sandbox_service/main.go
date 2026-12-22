// Command sandbox_service runs one-shot commands in fresh smolvm VMs built from images; see `sandbox_service --help`.
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/spf13/cobra"

	"github.com/causalens-labs/computronium/internal/buildinfo"
	"github.com/causalens-labs/computronium/internal/envconfig"
	"github.com/causalens-labs/computronium/internal/sandboxapi"
	"github.com/causalens-labs/computronium/internal/sandboxdb"
	"github.com/causalens-labs/computronium/internal/sandboxjail"
	"github.com/causalens-labs/computronium/internal/webserver"
)

//go:embed CHANGELOG.md
var changelog []byte

type config struct {
	DataDir           string        `env:"SANDBOX_DATA_DIR,required,notEmpty"          help:"Directory of the service's SQLite db, command logs and packs; private to the service"`
	AdminToken        string        `env:"SANDBOX_ADMIN_TOKEN,unset"                  help:"Bootstrap admin token, created or re-keyed at start: sba_ plus random characters, 32 or more in all; more admins can be created through the API. Optional once an admin exists, so an API-deleted bootstrap admin stays deleted"`
	ListenAddr        string        `env:"SANDBOX_LISTEN_ADDR"                         envDefault:":8040" help:"HTTP listen address (no TLS)"`
	CapacityCPU       int64         `env:"SANDBOX_CAPACITY_CPU,required"               help:"vCPUs running builds and commands and idle kept VMs may use together; bounds each image's cpu x replicas. Queued work stops idle kept VMs, least recently used first, to fit"`
	CapacityMemoryMiB int64         `env:"SANDBOX_CAPACITY_MEMORY_MIB,required"        help:"Memory in MiB running builds and commands and idle kept VMs may use together"`
	CapacityDiskGiB   int64         `env:"SANDBOX_CAPACITY_DISK_GIB,required"          help:"VM storage disk in GiB running builds and commands and idle or stopped kept VMs may use together; packs are not counted"`
	Launcher          string        `env:"SANDBOX_LAUNCHER"                            envDefault:"smolvm" help:"smolvm; mock: runs builds and commands pivoted into the image's root dir in user, mount and pid namespaces, as root, rootless (rootless_jails capability) or with sudo -n, for e2e tests where VMs cannot nest; or process: runs them on the host with no isolation, for tests and local dev only"`
	SmolvmBin         string        `env:"SANDBOX_SMOLVM_BIN"                          envDefault:"smolvm" help:"smolvm CLI"`
	NetBackend        string        `env:"SANDBOX_SMOLVM_NET_BACKEND"                  help:"smolvm --net-backend of every VM, e.g. virtio-net, on which VMs reach the host's loopback at the gateway 100.96.0.1; empty is smolvm's choice (tsi for unrestricted egress)"`
	AgentBin          string        `env:"SANDBOX_AGENT_BIN"                           help:"sandbox_agent binary built for the guest (statically linked), installed into every image (smolvm and mock launchers)"`
	ImageCache        string        `env:"SANDBOX_IMAGE_CACHE"                         help:"Mock launcher: dir keeping base image layers by digest and each image's manifest for 7 days, so builds within a week do not contact the registry; afterwards a build fetches a fresh manifest (the old one if the registry is unreachable) and files unused for 7 days are deleted. Empty downloads every build"`
	MachinePrefix     string        `env:"SANDBOX_MACHINE_PREFIX"                      envDefault:"sbx-" help:"Prefix of the smolvm machines the service owns; it deletes all of them at startup"`
	LogLimitBytes     int64         `env:"SANDBOX_LOG_LIMIT_BYTES"                     envDefault:"16777216" help:"Cap of each command phase's stdout and stderr: past it, the first and last halves are kept"`
	Retention         time.Duration `env:"SANDBOX_RETENTION"                           envDefault:"168h" help:"How long an ended command's record and logs are kept"`
	BootMargin        time.Duration `env:"SANDBOX_BOOT_MARGIN"                         envDefault:"5m" help:"Added to a command's phase timeouts for its deadline, past which its VM is deleted"`
	ShutdownGrace     time.Duration `env:"SANDBOX_SHUTDOWN_GRACE"                      envDefault:"3m" help:"On SIGTERM or SIGINT, how long running commands get to end after their cancel, teardown included, before the stop deletes their VMs; nothing new starts meanwhile. A service manager's stop timeout must exceed it"`
}

func main() {
	// The mock launcher re-executes this binary as its privileged helper.
	if code, ok := sandboxjail.Main(os.Args[1:]); ok {
		os.Exit(code)
	}
	logger := webserver.NewLogger(os.Stderr)
	var openapi bool
	root := &cobra.Command{
		Use: "sandbox_service", Short: "Run the sandbox service.", Args: cobra.NoArgs,
		Long: "Run the sandbox HTTP service: images built into smolvm packs, and one-shot commands each run by sandbox_agent in a\n" +
			"fresh VM, or one an earlier command of its keep key left idle, as setup (root), command (worker) and teardown (root);\n" +
			"SANDBOX_LAUNCHER picks smolvm, mock or process.\n" +
			"An admin can open a terminal in a running command's command phase over a websocket (connect-command in --openapi).\n" +
			"Admin tokens are the only credential.\n" +
			"A stop (SIGTERM, SIGINT) cancels running commands and waits for their teardown up to SANDBOX_SHUTDOWN_GRACE.\n" +
			"A restart marks unfinished commands lost and builds failed, and deletes its VMs.\n\n" + envconfig.Help[config]() + `

OpenTelemetry:
  OTEL_*  SDK settings for traces and metrics (default: off)`,
		Version: buildinfo.String("sandbox_service", changelog),
		RunE: func(cmd *cobra.Command, _ []string) (err error) {
			if openapi {
				return printOpenAPI(cmd.OutOrStdout())
			}
			shutdown, err := webserver.StartTelemetry(context.Background(), logger, "sandbox_service", buildinfo.Version(changelog))
			if err != nil {
				return err
			}
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), webserver.ShutdownTimeout)
				defer cancel()
				err = errors.Join(err, shutdown(ctx))
			}()
			logger.Info("sandbox_service starting", "version", buildinfo.Version(changelog), "commit", buildinfo.Commit())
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
		logger.Error("sandbox_service stopped", "error", err)
		os.Exit(1)
	}
}

func printOpenAPI(w io.Writer) error {
	spec, err := sandboxapi.OpenAPI()
	if err != nil {
		return err
	}
	if _, err = w.Write(spec); err != nil {
		return fmt.Errorf("write openapi: %w", err)
	}
	return nil
}

func newLauncher(ctx context.Context, cfg config, logger *slog.Logger) (sandboxapi.Launcher, error) {
	switch cfg.Launcher {
	case "smolvm":
		return sandboxapi.NewSmolvmLauncher(sandboxapi.SmolvmConfig{
			Bin: cfg.SmolvmBin, AgentBin: cfg.AgentBin, PacksDir: filepath.Join(cfg.DataDir, "packs"),
			Prefix: cfg.MachinePrefix, NetBackend: cfg.NetBackend, Logger: logger,
		})
	case "mock":
		logger.Warn("SANDBOX_LAUNCHER=mock: builds and commands run in jails as root on this host, no security boundary; tests only")
		self, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("find this binary for the mock launcher: %w", err)
		}
		helper, err := sandboxjail.NewHelper(ctx, self)
		if err != nil {
			return nil, err
		}
		helper.ImageCache = cfg.ImageCache
		logger.Info("mock launcher jails", "rootless", helper.Rootless, "image_cache", cfg.ImageCache)
		return sandboxapi.NewMockLauncher(sandboxapi.MockConfig{Helper: helper, AgentBin: cfg.AgentBin, Dir: cfg.DataDir, Logger: logger})
	case "process":
		logger.Warn("SANDBOX_LAUNCHER=process: builds and commands run on this host with no isolation; tests and local dev only")
		return sandboxapi.ProcessLauncher{}, nil
	}
	return nil, fmt.Errorf("SANDBOX_LAUNCHER must be smolvm, mock or process, not %q", cfg.Launcher)
}

func run(ctx context.Context, logger *slog.Logger) (err error) {
	cfg, err := env.ParseAs[config]()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if cfg.CapacityCPU <= 0 || cfg.CapacityMemoryMiB <= 0 || cfg.CapacityDiskGiB <= 0 {
		return errors.New("SANDBOX_CAPACITY_* must be positive")
	}
	if err = os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf("create data dir: %w", err)
	}
	launcher, err := newLauncher(ctx, cfg, logger)
	if err != nil {
		return err
	}
	db, err := sandboxdb.Open(ctx, filepath.Join(cfg.DataDir, "sandbox.db"), logger)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if err = sandboxapi.Bootstrap(ctx, db, cfg.AdminToken); err != nil {
		return err
	}
	// A stop drains commands first, with the API still up, then ends svcCtx: requests drain and the queue stops; builds
	// and commands end before the db closes.
	svcCtx, stopSvc := context.WithCancel(context.WithoutCancel(ctx))
	defer stopSvc()
	svc, err := sandboxapi.Start(svcCtx, sandboxapi.Config{
		DB: db, Launcher: launcher, Logger: logger, DataDir: cfg.DataDir,
		Capacity:      sandboxapi.Capacity{CPU: cfg.CapacityCPU, MemoryBytes: cfg.CapacityMemoryMiB << 20, DiskBytes: cfg.CapacityDiskGiB << 30},
		LogLimitBytes: cfg.LogLimitBytes, BootMargin: cfg.BootMargin, Retention: cfg.Retention,
	})
	if err != nil {
		return err
	}
	go func() {
		select {
		case <-ctx.Done():
		case <-svcCtx.Done():
			return
		}
		dctx, cancel := context.WithTimeout(svcCtx, cfg.ShutdownGrace)
		defer cancel()
		svc.Drain(dctx)
		stopSvc()
	}()
	err = webserver.Run(svcCtx, cfg.ListenAddr, svc.Handler(), logger, webserver.Check{Name: "database", Probe: db.PingContext})
	stopSvc()
	svc.Wait()
	return err
}
