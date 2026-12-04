// Package satchelfsmountdb owns a satchelfs mount's local SQLite state: rows for the bucket as last seen and its work dir's latest/ files.
package satchelfsmountdb

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"

	"github.com/pressly/goose/v3"
	// Registers the "sqlite" database/sql driver.
	_ "modernc.org/sqlite"
)

// Files holds the migrations.
//
//go:embed migrations/*.sql
var Files embed.FS

// Entry states.
const (
	StateClean = "clean"
	StateDirty = "dirty"
)

// One connection: the mount is the only user, and it serializes writes without busy retries.
const pragmas = "_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"

// Open opens and migrates the database at path.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path+"?"+pragmas)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if err := migrate(ctx, db); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

func migrate(ctx context.Context, db *sql.DB) error {
	migrations, err := fs.Sub(Files, "migrations")
	if err != nil {
		return fmt.Errorf("migrations fs: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, migrations)
	if err != nil {
		return fmt.Errorf("goose provider: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}
