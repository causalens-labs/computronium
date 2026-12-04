package satchelfsapi

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/causalens-labs/computronium/internal/satchelfsdb/gen"
)

type pruneIn struct {
	BucketIn
	Body struct {
		Path       string     `json:"path,omitempty" doc:"A file, or a directory to prune every file below it; empty is the whole bucket"`
		KeepLatest *int32     `json:"keep_latest,omitempty" minimum:"1" doc:"Keep this many versions per file, thinned to log-spaced ages; a file's latest is always kept"`
		OlderThan  *time.Time `json:"older_than,omitempty" doc:"Only drop versions created before this, never a file's latest; alone, drops all of them but the latest. A file deleted before it is removed entirely"`
	}
}

// Pruned reports what a prune freed.
type Pruned struct {
	VersionsDropped int64 `json:"versions_dropped"`
	BytesFreed      int64 `json:"bytes_freed"`
}

// prune drops versions per file, never its latest. keep_latest keeps what thin chooses of that many versions;
// older_than alone drops every older version, and with both a version must be chosen and older.
// older_than also removes a file deleted before it, so churn does not grow the tree; keep_latest alone never removes files.
func (s *server) prune(ctx context.Context, in *pruneIn) (*struct{ Body Pruned }, error) {
	b := in.Body
	if b.KeepLatest == nil && b.OlderThan == nil {
		return nil, invalid("give keep_latest, older_than or both")
	}
	segs, err := splitPath(b.Path)
	if err != nil {
		return nil, err
	}
	var out Pruned
	werr := s.write(ctx, in.Group, in.Bucket, func(w *wtx) error {
		e, err := w.find(ctx, segs)
		if err != nil {
			return err
		}
		// A single-row live file has nothing to drop; deleted files are always loaded.
		minRows := int32(1)
		if b.KeepLatest != nil {
			minRows = *b.KeepLatest
		}
		rows, err := w.q.SubtreeFileVersions(ctx, gen.SubtreeFileVersionsParams{Root: e.ID, MinRows: minRows})
		if err != nil {
			return err
		}
		now := time.Now()
		for _, f := range rows {
			if err = w.pruneFile(ctx, f, b.KeepLatest, b.OlderThan, now, &out); err != nil {
				return err
			}
		}
		return nil
	})
	if werr != nil {
		return nil, werr
	}
	return &struct{ Body Pruned }{out}, nil
}

// pruneFile drops the chosen versions of one file, never its latest; a file deleted before older_than goes entirely.
func (w *wtx) pruneFile(ctx context.Context, f gen.SubtreeFileVersionsRow, keep *int32, olderThan *time.Time, now time.Time, out *Pruned) error {
	last := len(f.Ids) - 1
	whole := f.Deleted && olderThan != nil && f.DeletedAt.Before(*olderThan)
	picks := make([]int, 0, len(f.Ids))
	switch {
	case whole:
		for i := range f.Ids {
			picks = append(picks, i)
		}
	case keep != nil:
		picks = thin(f.Ats, int(*keep), now)
	default:
		for i := range last {
			picks = append(picks, i)
		}
	}
	var ids []uuid.UUID
	var freed int64
	for _, i := range picks {
		if whole || olderThan == nil || f.Ats[i].Before(*olderThan) {
			ids = append(ids, f.Ids[i])
			freed += f.Sizes[i]
		}
	}
	if len(ids) == 0 {
		return nil
	}
	out.VersionsDropped += int64(len(ids))
	out.BytesFreed += freed
	w.d.versions -= freed
	w.drop = append(w.drop, ids...)
	if err := w.q.DeleteVersions(ctx, ids); err != nil {
		return err
	}
	if whole {
		return w.q.DeleteEntry(ctx, f.EntryID)
	}
	return nil
}

// purgeContent deletes everything below directory e and queues its bytes and counters.
func (w *wtx) purgeContent(ctx context.Context, e gen.Entry) error {
	gone, err := w.q.SubtreeUsage(ctx, e.ID)
	if err != nil {
		return err
	}
	w.d = usage{latest: -gone.LatestBytes, versions: -gone.VersionBytes, files: -gone.Files}
	if w.drop, err = w.q.ChildrenVersionIDs(ctx, &e.ID); err != nil {
		return err
	}
	return w.q.DeleteChildren(ctx, &e.ID)
}

type purgeIn struct {
	BucketIn
	Body struct {
		Path string `json:"path,omitempty" doc:"A file or directory with everything below it, versions included; empty is the whole bucket's content"`
	}
}

// purge removes entries and all their versions.
func (s *server) purge(ctx context.Context, in *purgeIn) (*struct{}, error) {
	segs, err := splitPath(in.Body.Path)
	if err != nil {
		return nil, err
	}
	var gid, bid uuid.UUID
	werr := s.write(ctx, in.Group, in.Bucket, func(w *wtx) error {
		gid, bid = w.g.ID, w.b.ID
		e, err := w.find(ctx, segs)
		if err == nil {
			err = w.logChange(ctx, Change{Op: "delete", Path: strings.Join(segs, "/"), To: "", SHA256: "", Size: 0, Version: 0, ModifiedAt: time.Time{}})
		}
		if err != nil {
			return err
		}
		if len(segs) > 0 {
			return w.remove(ctx, e)
		}
		return w.purgeContent(ctx, e)
	})
	if werr == nil && len(segs) == 0 {
		s.removeEmpty(ctx, gid, bid)
	}
	return nil, werr
}

// BucketUsage is a bucket's current consumption, in the units of the group's limits.
type BucketUsage struct {
	LatestBytes  int64 `json:"latest_bytes"`
	VersionBytes int64 `json:"version_bytes"`
	Files        int64 `json:"files" doc:"Files and directories, deleted files not counted"`
}

func (s *server) bucketUsage(ctx context.Context, in *BucketIn) (*struct{ Body BucketUsage }, error) {
	w, err := s.view(ctx, in.Group, in.Bucket)
	if err != nil {
		return nil, err
	}
	return &struct{ Body BucketUsage }{BucketUsage{LatestBytes: w.b.LatestBytes, VersionBytes: w.b.VersionBytes, Files: w.b.Files}}, nil
}

// GroupUsage is a group's current consumption.
type GroupUsage struct {
	Bytes   int64 `json:"bytes" doc:"All bytes of the group, versions included; up to one reconcile interval stale"`
	Buckets int64 `json:"buckets"`
}

func (s *server) groupUsage(ctx context.Context, in *GroupIn) (*struct{ Body GroupUsage }, error) {
	g, err := s.group(ctx, in.Group)
	if err != nil {
		return nil, err
	}
	buckets, err := s.q.CountBuckets(ctx, g.ID)
	if err != nil {
		return nil, err
	}
	return &struct{ Body GroupUsage }{GroupUsage{Bytes: g.Bytes, Buckets: buckets}}, nil
}
