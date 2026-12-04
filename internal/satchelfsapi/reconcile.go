package satchelfsapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/causalens-labs/computronium/internal/satchelfsdb/gen"
)

// Reconcile recomputes the counters of recently written buckets every interval until ctx ends; the first run covers every bucket.
func Reconcile(ctx context.Context, pool *pgxpool.Pool, backend Backend, logger *slog.Logger, interval time.Duration) {
	var since time.Time
	for {
		start, err := reconcileOnce(ctx, pool, backend, logger, since)
		if err != nil {
			logger.ErrorContext(ctx, "reconcile", "error", err)
		} else {
			// The slack covers a write that stamped its bucket just before this run began and commits after it.
			since = start.Add(-time.Second)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

// reconcileOnce fixes each bucket written after since, one bucket lock at a time, then the stored bytes of their groups, then evicts from groups over their limit.
func reconcileOnce(ctx context.Context, pool *pgxpool.Pool, backend Backend, logger *slog.Logger, since time.Time) (time.Time, error) {
	q := gen.New(pool)
	start, err := q.DBNow(ctx)
	if err != nil {
		return start, err
	}
	active, err := q.ActiveBuckets(ctx, since)
	if err != nil {
		return start, err
	}
	groups := map[uuid.UUID]bool{}
	var firstErr error
	for _, b := range active {
		if err = reconcileBucket(ctx, pool, logger, b.ID); err != nil {
			return start, fmt.Errorf("bucket %s: %w", b.ID, err)
		}
		groups[b.GroupID] = true
	}
	s := &server{pool: pool, q: q, backend: backend, logger: logger, defaultTTL: 0}
	for id := range groups {
		g, err := q.SetGroupBytes(ctx, id)
		if err == nil {
			err = s.evictGroup(ctx, g)
		}
		if err != nil {
			// One failing group must not starve the later ones.
			logger.ErrorContext(ctx, "reconcile group", "group", id, "error", err)
			if firstErr == nil {
				firstErr = fmt.Errorf("group %s: %w", id, err)
			}
		}
	}
	if firstErr != nil {
		return start, firstErr
	}
	return start, nil
}

// reconcileBucket overwrites a bucket's counters with a linear recompute while holding its lock.
func reconcileBucket(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger, id uuid.UUID) error {
	return inTx(ctx, pool, func(tx pgx.Tx) error {
		q := gen.New(tx)
		b, err := q.LockBucket(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // deleted since it was listed
		}
		if err != nil {
			return err
		}
		u, err := q.ScanBucketUsage(ctx, id)
		if err != nil {
			return err
		}
		if u.LatestBytes != b.LatestBytes || u.VersionBytes != b.VersionBytes || u.Files != b.Files {
			logger.WarnContext(ctx, "bucket counters drifted", "bucket", id,
				"latest_bytes", b.LatestBytes, "version_bytes", b.VersionBytes, "files", b.Files,
				"want_latest_bytes", u.LatestBytes, "want_version_bytes", u.VersionBytes, "want_files", u.Files)
		}
		if n, err := q.CountGarbageMismatches(ctx, id); err != nil {
			return err
		} else if n > 0 {
			logger.WarnContext(ctx, "bucket superseded_at drifted", "bucket", id, "mismatches", n)
		}
		return q.SetBucketUsage(ctx, gen.SetBucketUsageParams{ID: id, LatestBytes: u.LatestBytes, VersionBytes: u.VersionBytes, Files: u.Files})
	})
}

// overLimit reports whether the group's bytes exceed pct percent of max_bytes.
func overLimit(g gen.BucketGroup, pct int64) bool { return g.Bytes*100 > g.MaxBytes*pct }

// evictGroup brings an evicting group above evictHigh back to evictLow, taking the least recently used buckets, then files, first.
// Only one process evicts a group at a time; its bytes are re-summed once, then reduced by what each bucket frees.
func (s *server) evictGroup(ctx context.Context, g gen.BucketGroup) error {
	if g.Eviction == evictRefuse || !overLimit(g, evictHigh) {
		return nil
	}
	err := inTx(ctx, s.pool, func(tx pgx.Tx) error {
		if ok, err := gen.New(tx).TryLockGroupEviction(ctx, g.ID); err != nil || !ok {
			return err
		}
		buckets, err := s.q.BucketsLeastRecentlyUsed(ctx, g.ID)
		if err != nil {
			return err
		}
		// Another process may have evicted since g was read.
		if g, err = s.q.SetGroupBytes(ctx, g.ID); err != nil || !overLimit(g, evictHigh) {
			return err
		}
		for _, purge := range []bool{false, true} {
			if purge && g.Eviction != evictPurge {
				break
			}
			for _, b := range buckets {
				if (purge && b.LatestBytes+b.VersionBytes == 0) || (!purge && b.VersionBytes == 0) {
					continue
				}
				freed, err := s.evictBucket(ctx, g, b.ID, purge)
				if err != nil {
					return err
				}
				g.Bytes -= freed
				if !overLimit(g, evictLow) {
					return nil
				}
			}
		}
		if g.Eviction == evictLRU {
			return s.evictFiles(ctx, &g)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Store what the walk freed.
	_, err = s.q.SetGroupBytes(ctx, g.ID)
	return err
}

// evictBucket frees a bucket under its lock without marking it used: all its garbage versions, or with purge all its content.
// Backend bytes are removed after commit, as on the write path. It returns the bytes freed.
func (s *server) evictBucket(ctx context.Context, g gen.BucketGroup, id uuid.UUID, purge bool) (int64, error) {
	w := new(wtx)
	w.g = g
	var orig gen.Bucket
	err := inTx(ctx, s.pool, func(tx pgx.Tx) (err error) {
		w.q = s.q.WithTx(tx)
		if orig, err = w.q.LockBucket(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return nil // deleted since it was listed
		} else if err != nil {
			return err
		}
		w.b = orig
		if purge {
			if w.root, err = w.q.GetRoot(ctx, id); err != nil {
				return err
			}
			err = w.purgeContent(ctx, w.root)
		} else {
			err = w.evictGarbage(ctx, math.MaxInt64)
		}
		if err != nil {
			return err
		}
		return w.q.SetBucketUsage(ctx, gen.SetBucketUsageParams{
			ID: id, LatestBytes: orig.LatestBytes + w.d.latest, VersionBytes: orig.VersionBytes + w.d.versions, Files: orig.Files + w.d.files,
		})
	})
	if err != nil {
		return 0, err
	}
	for _, v := range w.drop {
		if err := s.backend.Delete(context.WithoutCancel(ctx), w.key(v)); err != nil {
			s.logger.WarnContext(ctx, "delete evicted bytes", "version", v, "error", err)
		}
	}
	if purge {
		s.removeEmpty(ctx, g.ID, id)
	}
	return -(w.d.latest + w.d.versions), nil
}
