// Package sandboxdb owns the sandbox service's SQLite state: admins, images, commands and kept sandboxes.
// The service is local to the host whose VMs it runs, so SQLite fits (ADR 0002, Does not apply when).
package sandboxdb

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/pressly/goose/v3"
	// Registers the "sqlite" database/sql driver.
	_ "modernc.org/sqlite"

	"github.com/causalens-labs/computronium/internal/migrationlog"
)

// Files holds the migrations.
//
//go:embed migrations/*.sql
var Files embed.FS

// Image states.
const (
	ImageUnbuilt  = "unbuilt"
	ImageQueued   = "queued"
	ImageBuilding = "building"
	ImageReady    = "ready"
	ImageFailed   = "failed"
	ImageDeleting = "deleting"
)

// Command states; queued and running are open, the rest terminal.
const (
	CommandQueued    = "queued"
	CommandRunning   = "running"
	CommandFinished  = "finished"
	CommandCancelled = "cancelled"
	CommandFailed    = "failed"
	CommandLost      = "lost"
)

// Kept sandbox states: busy runs a command, standby and stopped idle (running or not), stopping and removing are on their way.
const (
	SandboxBusy     = "busy"
	SandboxStandby  = "standby"
	SandboxStopping = "stopping"
	SandboxStopped  = "stopped"
	SandboxRemoving = "removing"
)

// One connection: the service is the only user, so writes serialize without busy retries.
const pragmas = "_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)"

// Open opens and migrates the database at path, logging each applied migration to logger unless it is nil.
func Open(ctx context.Context, path string, logger *slog.Logger) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path+"?"+pragmas)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if err := migrate(ctx, db, logger); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

func migrate(ctx context.Context, db *sql.DB, logger *slog.Logger) error {
	migrations, err := fs.Sub(Files, "migrations")
	if err != nil {
		return fmt.Errorf("migrations fs: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, migrations)
	if err != nil {
		return fmt.Errorf("goose provider: %w", err)
	}
	results, err := provider.Up(ctx)
	migrationlog.Log(ctx, logger, results, err)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}

// Timestamp formats t as stored: UTC RFC 3339 with nanoseconds, so text order is time order.
func Timestamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

// ParseTimestamp parses a stored timestamp.
func ParseTimestamp(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse timestamp %q: %w", s, err)
	}
	return t, nil
}
