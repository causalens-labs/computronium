package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// pgURL is the bundled PostgreSQL's URL for role with password and database db.
func pgURL(role, password, db string) string {
	return fmt.Sprintf("postgresql://%s:%s@127.0.0.1:%d/%s?sslmode=disable", role, password, portPostgres, db)
}

// initPostgres creates the cluster once: C locale, password auth, loopback only and no unix socket, whose path macOS caps at 104 bytes.
func initPostgres(ctx context.Context, bundle, data, password, log string) error {
	if _, err := os.Stat(filepath.Join(data, "PG_VERSION")); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("check postgres data: %w", err)
	}
	begin("postgres", "initializing %s", data)
	if err := initdb(ctx, bundle, data, password, log); err != nil {
		return finish("", err, log)
	}
	say("done")
	return nil
}

// initdb runs the bundled initdb into data, its output appended to log.
func initdb(ctx context.Context, bundle, data, password, log string) error {
	// A half-made cluster from an interrupted init is redone.
	if err := os.RemoveAll(data); err != nil {
		return fmt.Errorf("remove partial postgres data: %w", err)
	}
	pwfile := data + ".pw"
	if err := os.WriteFile(pwfile, []byte(password+"\n"), 0o600); err != nil {
		return fmt.Errorf("write postgres password file: %w", err)
	}
	defer os.Remove(pwfile) //nolint:errcheck // best effort; it sits in the private state dir.

	out, err := os.OpenFile(log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // #nosec G304 -- the state dir's log.
	if err != nil {
		return fmt.Errorf("open %s: %w", log, err)
	}
	defer out.Close() //nolint:errcheck // append-only log.

	cmd := exec.CommandContext(ctx, filepath.Join(bundle, "postgres", "bin", "initdb"), // #nosec G204 -- the bundled initdb.
		"-D", data, "-U", "postgres", "--auth=scram-sha-256", "--pwfile="+pwfile, "--locale=C", "--encoding=UTF8",
		"-c", "listen_addresses=127.0.0.1", "-c", "port="+strconv.Itoa(portPostgres), "-c", "unix_socket_directories=")
	cmd.Stdout, cmd.Stderr = out, out
	if err = cmd.Run(); err != nil {
		return fmt.Errorf("initdb: %w", err)
	}
	return nil
}

// pgReady reports whether the superuser can connect.
func pgReady(password string) func(context.Context) bool {
	return func(ctx context.Context) bool {
		conn, err := pgx.Connect(ctx, pgURL("postgres", password, "postgres"))
		if err != nil {
			return false
		}
		return conn.Close(ctx) == nil
	}
}

// ensureDatabases creates each service's login role and database of the same name when missing.
func ensureDatabases(ctx context.Context, superPassword string, rolePasswords map[string]string) (err error) {
	conn, err := pgx.Connect(ctx, pgURL("postgres", superPassword, "postgres"))
	if err != nil {
		return fmt.Errorf("connect to postgres: %w", err)
	}
	defer func() { err = errors.Join(err, conn.Close(ctx)) }()
	for role, password := range rolePasswords {
		ident := pgx.Identifier{role}.Sanitize()
		// Bootstrap DDL on the bundled cluster: no schema for sqlc to check, and CREATE takes no parameters.
		// Passwords are hex, so quoting them as a literal is safe.
		//nolint:forbidigo // see above.
		if _, err = conn.Exec(ctx, "CREATE ROLE "+ident+" LOGIN PASSWORD '"+password+"'"); err != nil && !pgCode(err, "42710") {
			return fmt.Errorf("create role %s: %w", role, err)
		}
		//nolint:forbidigo // see above.
		if _, err = conn.Exec(ctx, "CREATE DATABASE "+ident+" OWNER "+ident); err != nil && !pgCode(err, "42P04") {
			return fmt.Errorf("create database %s: %w", role, err)
		}
	}
	return nil
}

// pgCode reports whether err is a PostgreSQL error with code, such as 42710 duplicate_object.
func pgCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}
