// Package migrationlog logs the goose migrations a service applied as one line each, which the computronium launcher
// reads back from the service's log to show them.
package migrationlog

import (
	"context"
	"errors"
	"log/slog"
	"path"

	"github.com/pressly/goose/v3"
)

// Message is the msg of an applied migration's log line, Key its attribute holding the migration's file name.
const (
	Message = "migration applied"
	Key     = "migration"
)

// Log logs each migration that Up applied, given its results and error: a failed Up returns no results, but its
// PartialError holds the migrations committed before the failure. A nil logger logs nothing.
func Log(ctx context.Context, logger *slog.Logger, results []*goose.MigrationResult, upErr error) {
	if logger == nil {
		return
	}
	if partial := (*goose.PartialError)(nil); errors.As(upErr, &partial) {
		results = append(results, partial.Applied...)
	}
	for _, r := range results {
		if r == nil || r.Source == nil {
			continue
		}
		logger.InfoContext(ctx, Message, Key, path.Base(r.Source.Path), "version", r.Source.Version, "duration", r.Duration.String())
	}
}
