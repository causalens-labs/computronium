package satchelfsapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/causalens-labs/computronium/internal/satchelfsdb/gen"
)

// Group eviction policies: prune frees garbage versions; purge and lru free garbage first,
// then purge empties least recently used buckets and lru deletes least recently used files.
const (
	evictRefuse = "refuse"
	evictPrune  = "prune"
	evictPurge  = "purge"
	evictLRU    = "lru"
)

// lruGrace keeps files used this recently from lru eviction; it exceeds touchEvery so a file read within the last touchEvery is never cut.
// A mount's local cache hits never reach the node, so lru can still evict a file a mount keeps reading.
const lruGrace = 2 * touchEvery

// Group eviction starts above evictHigh percent of max_bytes and stops at evictLow percent.
const (
	evictHigh = 90
	evictLow  = 75
)

// evictBatch is how many garbage rows one delete statement takes.
const (
	evictBatch = 1000
	smallBatch = 64
)

// evictGarbage deletes the locked bucket's oldest garbage versions until need bytes are freed (math.MaxInt64: all of them),
// queues their bytes for deletion after commit, and removes deleted files left without versions.
// It walks the garbage index in superseded_at order, so its cost follows the rows freed, never the bucket's size.
func (w *wtx) evictGarbage(ctx context.Context, need int64) error {
	touched := map[uuid.UUID]bool{}
	var freed int64
	var err error
	limit := int32(smallBatch) // a small overshoot should not window a full batch
	for freed < need {
		var rows []gen.EvictOldestGarbageRow
		if rows, err = w.q.EvictOldestGarbage(ctx, gen.EvictOldestGarbageParams{BucketID: w.b.ID, RowLimit: limit, Need: need - freed}); err != nil {
			return fmt.Errorf("evict garbage: %w", err)
		}
		limit = evictBatch
		for _, r := range rows {
			freed += r.Size
			touched[r.EntryID] = true
			w.drop = append(w.drop, r.ID)
		}
		if len(rows) == 0 {
			break
		}
	}
	w.d.versions -= freed
	w.b.VersionBytes -= freed
	ids := make([]uuid.UUID, 0, len(touched))
	for id := range touched {
		ids = append(ids, id)
	}
	if err = w.q.DeleteEmptyDeletedEntries(ctx, ids); err != nil {
		return fmt.Errorf("remove emptied files: %w", err)
	}
	return nil
}

// evictFiles deletes the group's least recently used files, outside lruGrace, until g is down to evictLow.
// Each file goes whole, with its versions and the directories it leaves empty; buckets are locked one at a time.
func (s *server) evictFiles(ctx context.Context, g *gen.BucketGroup) error {
	now, err := s.q.DBNow(ctx)
	if err != nil {
		return err
	}
	before := now.Add(-lruGrace)
	for overLimit(*g, evictLow) {
		need := g.Bytes - g.MaxBytes*evictLow/100
		files, err := s.q.LeastRecentlyUsedFiles(ctx, gen.LeastRecentlyUsedFilesParams{GroupID: g.ID, Before: before, RowLimit: evictBatch, Need: need})
		if err != nil {
			return fmt.Errorf("list lru files: %w", err)
		}
		if len(files) == 0 {
			return nil
		}
		byBucket := map[uuid.UUID][]uuid.UUID{}
		var order []uuid.UUID
		for _, f := range files {
			if byBucket[f.BucketID] == nil {
				order = append(order, f.BucketID)
			}
			byBucket[f.BucketID] = append(byBucket[f.BucketID], f.ID)
		}
		var freed, removed int64
		for _, b := range order {
			n, k, err := s.evictBucketFiles(ctx, *g, b, byBucket[b], before)
			if err != nil {
				return err
			}
			freed += n
			removed += k
		}
		if removed == 0 {
			return nil // every pick was used or removed meanwhile; the next run retries
		}
		g.Bytes -= freed
	}
	return nil
}

// evictBucketFiles removes the given files of a bucket under its lock, skipping any used since before,
// and returns the bytes freed and the files removed.
func (s *server) evictBucketFiles(ctx context.Context, g gen.BucketGroup, id uuid.UUID, files []uuid.UUID, before time.Time) (int64, int64, error) {
	w := new(wtx)
	w.g = g
	var removed int64
	err := inTx(ctx, s.pool, func(tx pgx.Tx) (err error) {
		w.q = s.q.WithTx(tx)
		orig, err := w.q.LockBucket(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // deleted since it was listed
		} else if err != nil {
			return err
		}
		w.b = orig
		for _, f := range files {
			e, err := w.q.GetEvictableFile(ctx, gen.GetEvictableFileParams{ID: f, BucketID: id, Before: before})
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			} else if err != nil {
				return err
			}
			if err = w.evictFile(ctx, e); err != nil {
				return err
			}
			removed++
		}
		return w.q.SetBucketUsage(ctx, gen.SetBucketUsageParams{
			ID: id, LatestBytes: orig.LatestBytes + w.d.latest, VersionBytes: orig.VersionBytes + w.d.versions, Files: orig.Files + w.d.files,
		})
	})
	if err != nil {
		return 0, 0, err
	}
	for _, v := range w.drop {
		if err := s.backend.Delete(context.WithoutCancel(ctx), w.key(v)); err != nil {
			s.logger.WarnContext(ctx, "delete evicted bytes", "version", v, "error", err)
		}
	}
	return -(w.d.latest + w.d.versions), removed, nil
}

// evictFile removes file e with all its versions and the ancestor directories it leaves empty, logging one delete for the topmost.
func (w *wtx) evictFile(ctx context.Context, e gen.Entry) error {
	up, err := w.q.EntryAncestors(ctx, e.ID)
	if err != nil {
		return err
	}
	if err = w.remove(ctx, e); err != nil {
		return err
	}
	dirs := up[:len(up)-1] // the root always stays
	removed := 0
	for _, d := range dirs {
		n, err := w.q.CountChildren(ctx, &d.ID)
		if err != nil {
			return err
		}
		if n > 0 {
			break
		}
		if err = w.q.DeleteEntry(ctx, d.ID); err != nil {
			return err
		}
		w.d.files--
		removed++
	}
	segs := []string{e.Name} // nearest first
	for _, d := range dirs {
		segs = append(segs, d.Name)
	}
	segs = segs[removed:]
	slices.Reverse(segs)
	path := strings.Join(segs, "/")
	return w.logChange(ctx, Change{Op: "delete", Path: path, To: "", SHA256: "", Size: 0, Version: 0, ModifiedAt: time.Time{}})
}
