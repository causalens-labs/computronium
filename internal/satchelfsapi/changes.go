package satchelfsapi

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/causalens-labs/computronium/internal/satchelfsdb/gen"
)

// Change is one entry of a bucket's change feed.
type Change struct {
	Op      string `json:"op" enum:"put,mkdir,delete,rename" doc:"put: a file got a new latest version; delete: a file or a directory with everything below it is gone; rename: path moved to to, replacing a file there"`
	Path    string `json:"path" doc:"Empty for a delete of the whole bucket's content"`
	To      string `json:"to,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	Size    int64  `json:"size,omitempty"`
	Version int32  `json:"version,omitempty"`
	// The write transaction's time, which it also stamps as the entry's updated_at.
	ModifiedAt time.Time `json:"modified_at"`
}

// logChange appends c to the bucket's feed inside the write.
func (w *wtx) logChange(ctx context.Context, c Change) error {
	return w.q.InsertChange(ctx, gen.InsertChangeParams{BucketID: w.b.ID, Op: c.Op, Path: c.Path, ToPath: c.To, Sha256: c.SHA256, Size: c.Size, Version: c.Version})
}

type listChangesIn struct {
	BucketIn
	Cursor string `query:"cursor" doc:"cursor of the previous response; empty returns no changes and the current cursor"`
	Limit  int32  `query:"limit" default:"1000" minimum:"1" maximum:"10000" doc:"Page size"`
}

type changesOut struct {
	Body struct {
		Changes []Change `json:"changes"`
		Cursor  string   `json:"cursor" doc:"Pass it to the next call"`
		More    bool     `json:"more" doc:"More changes follow; call again at once"`
	}
}

// changesCursor is opaque to clients: the bucket id and the last seq seen, so a recreated bucket's cursor expires too.
func changesCursor(bucket uuid.UUID, seq int64) string {
	return bucket.String() + "." + strconv.FormatInt(seq, 10)
}

func (s *server) listChanges(ctx context.Context, in *listChangesIn) (*changesOut, error) {
	w, err := s.view(ctx, in.Group, in.Bucket)
	if err != nil {
		return nil, err
	}
	out := new(changesOut)
	out.Body.Changes = []Change{}
	if in.Cursor == "" {
		head, herr := w.q.ChangesHead(ctx, w.b.ID)
		out.Body.Cursor = changesCursor(w.b.ID, head.Head)
		return out, herr
	}
	id, raw, _ := strings.Cut(in.Cursor, ".")
	after, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, invalid("malformed cursor")
	}
	if id != w.b.ID.String() {
		return nil, huma.Error410Gone("cursor expired; list the bucket again")
	}
	rows, err := w.q.ListChanges(ctx, gen.ListChangesParams{BucketID: w.b.ID, After: after, PageLimit: in.Limit + 1})
	if err != nil {
		return nil, fmt.Errorf("list changes: %w", err)
	}
	// Read after the rows, so a prune that ran in between is caught.
	head, err := w.q.ChangesHead(ctx, w.b.ID)
	if err != nil {
		return nil, err
	}
	if after < head.ChangesFloor || after > head.Head {
		return nil, huma.Error410Gone("cursor expired; list the bucket again")
	}
	if out.Body.More = len(rows) > int(in.Limit); out.Body.More {
		rows = rows[:in.Limit]
	}
	for _, r := range rows {
		out.Body.Changes = append(out.Body.Changes, Change{Op: r.Op, Path: r.Path, To: r.ToPath, SHA256: r.Sha256, Size: r.Size, Version: r.Version, ModifiedAt: r.CreatedAt})
		after = r.Seq
	}
	out.Body.Cursor = changesCursor(w.b.ID, after)
	return out, nil
}

// PruneChanges drops feed entries older than retention every interval until ctx ends; mounts behind them relist.
func PruneChanges(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger, retention, interval time.Duration) {
	q := gen.New(pool)
	for {
		if err := q.PruneChanges(ctx, time.Now().Add(-retention)); err != nil {
			logger.ErrorContext(ctx, "prune change feed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}
