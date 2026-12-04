package satchelfsmount

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/causalens-labs/computronium/internal/satchelfsclient"
	"github.com/causalens-labs/computronium/internal/satchelfsmountdb"
	"github.com/causalens-labs/computronium/internal/satchelfsmountdb/gen"
)

// presyncEvery is how often a presynced mount reads the change feed when Config.PresyncInterval is zero.
const presyncEvery = 15 * time.Minute

// presync keeps latest/ a copy of the bucket: a full listing first, then the change feed every interval, until ctx ends.
func (m *Mount) presync(ctx context.Context) {
	select {
	case <-m.recovered:
	case <-ctx.Done():
		return
	}
	every := m.cfg.PresyncInterval
	if every <= 0 {
		every = presyncEvery
	}
	for {
		// Offline, the probe kicks a pass once the node answers.
		if !m.offline.Load() {
			if err := m.syncOnce(ctx); err != nil && ctx.Err() == nil {
				m.lost(err)
				m.cfg.Logger.Warn("presync stopped, the next pass retries", "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		case <-m.kick:
		}
	}
}

// syncOnce applies the change feed from the stored cursor, or lists the whole bucket without one or when it expired.
func (m *Mount) syncOnce(ctx context.Context) error {
	cursor, err := m.q.GetMeta(ctx, "cursor")
	if errors.Is(err, sql.ErrNoRows) {
		return m.relist(ctx)
	}
	for more := true; err == nil && more; {
		if err = m.yield(ctx); err != nil {
			return err
		}
		var page satchelfsclient.ChangesOutBody
		page, err = m.cfg.Client.Changes(ctx, m.cfg.Group, m.cfg.Bucket, cursor)
		if satchelfsclient.CursorExpired(err) {
			return m.relist(ctx)
		}
		if err != nil {
			return fmt.Errorf("read change feed: %w", err)
		}
		changes := deref(page.Changes)
		for i, c := range changes {
			if err = m.apply(ctx, c, changes[i+1:]); errors.Is(err, errRelist) {
				return m.relist(ctx)
			} else if err != nil {
				return err
			}
		}
		cursor, more = page.Cursor, page.More
		err = m.q.SetMeta(ctx, metaCursor(cursor))
	}
	return err
}

// relist mirrors the whole bucket and drops clean rows it no longer holds; the cursor is taken first, so changes during the walk replay next pass.
func (m *Mount) relist(ctx context.Context) error {
	head, err := m.cfg.Client.Changes(ctx, m.cfg.Group, m.cfg.Bucket, "")
	if err != nil {
		return fmt.Errorf("read change feed: %w", err)
	}
	seen := map[string]bool{}
	if err = m.listTree(ctx, "", seen); err != nil {
		return err
	}
	m.mirrorMu.Lock()
	defer m.mirrorMu.Unlock()
	rows, err := m.q.ListEntries(ctx)
	if err != nil {
		return fmt.Errorf("list rows: %w", err)
	}
	// A row stays while a pending edit is at or below it.
	var dirty []string
	for _, r := range rows {
		if r.State == satchelfsmountdb.StateDirty {
			dirty = append(dirty, r.Path)
		}
	}
	for _, r := range rows {
		if !seen[r.Path] && !slices.ContainsFunc(dirty, func(d string) bool { return d == r.Path || strings.HasPrefix(d, r.Path+"/") }) {
			m.dropMirror(ctx, r.Path)
		}
	}
	return m.q.SetMeta(ctx, metaCursor(head.Cursor))
}

// listTree mirrors directory dir and everything below it, adding each path to seen.
func (m *Mount) listTree(ctx context.Context, dir string, seen map[string]bool) error {
	page := satchelfsclient.Page{Cursor: "", Limit: 1000}
	for {
		if err := m.yield(ctx); err != nil {
			return err
		}
		list, err := m.cfg.Client.ListEntries(ctx, m.cfg.Group, m.cfg.Bucket, dir, false, page)
		if err != nil {
			return fmt.Errorf("list %q: %w", dir, err)
		}
		for _, e := range deref(list.Items) {
			seen[e.Path] = true
			if e.Type == satchelfsclient.Dir {
				m.mkdirMirror(ctx, e.Path, e)
				err = m.listTree(ctx, e.Path, seen)
			} else {
				err = m.fetch(ctx, e)
			}
			if err != nil {
				return err
			}
		}
		if page.Cursor = deref(list.NextCursor); page.Cursor == "" {
			return nil
		}
	}
}

// apply mirrors one change; later lets a put skip a download that a later change replaces. Only a blip fails it, so the pass retries.
func (m *Mount) apply(ctx context.Context, c satchelfsclient.Change, later []satchelfsclient.Change) error {
	p, to := c.Path, deref(c.To)
	switch c.Op {
	case satchelfsclient.Put:
		for _, l := range later { // a later change at p or above it makes this version moot; a rename resyncs its target
			if l.Path == p || strings.HasPrefix(p, l.Path+"/") {
				return nil
			}
		}
		return m.fetch(ctx, satchelfsclient.Entry{Path: p, Sha256: c.Sha256, Version: deref(c.Version), Size: deref(c.Size), ModifiedAt: c.ModifiedAt, Type: satchelfsclient.File, Deleted: false, UsedAt: nil})
	case satchelfsclient.Mkdir:
		m.mkdirMirror(ctx, p, satchelfsclient.Entry{Path: p, Type: satchelfsclient.Dir, Sha256: nil, Version: 0, Deleted: false, Size: 0, ModifiedAt: c.ModifiedAt, UsedAt: nil})
	case satchelfsclient.Delete:
		m.mirrorMu.Lock()
		defer m.mirrorMu.Unlock()
		switch {
		case p == "":
			return errRelist
		case m.dirtyAt(ctx, p):
			m.cfg.Logger.Info("presync keeps a pending edit the node deleted", "path", p)
		default:
			m.dropMirror(ctx, p)
		}
	case satchelfsclient.Rename:
		m.mirrorMu.Lock()
		// This mount's own renames are already mirrored, so from is gone; a pending edit stays where it is.
		if m.known(ctx, p) && !m.dirtyAt(ctx, p) && !m.dirtyAt(ctx, to) {
			m.move(ctx, p, to)
		}
		m.mirrorMu.Unlock()
		return m.resync(ctx, to)
	}
	return nil
}

// resync mirrors p as the node has it now, which a moved copy may not match; unchanged files cost no download.
func (m *Mount) resync(ctx context.Context, p string) error {
	if err := m.yield(ctx); err != nil {
		return err
	}
	e, err := m.cfg.Client.GetEntry(ctx, m.cfg.Group, m.cfg.Bucket, p)
	if err != nil && (blip(err) || errnoOf(err) == syscall.EACCES) {
		return fmt.Errorf("stat %q: %w", p, err)
	}
	if err != nil || e.Deleted {
		return nil //nolint:nilerr // gone again: a later change in the feed says what happened
	}
	if e.Type == satchelfsclient.Dir {
		m.mkdirMirror(ctx, p, e)
		return m.listTree(ctx, p, map[string]bool{})
	}
	return m.fetch(ctx, e)
}

func metaCursor(c string) gen.SetMetaParams { return gen.SetMetaParams{Key: "cursor", Value: c} }

// errRelist makes a pass list the whole bucket, after its content was purged.
var errRelist = errors.New("bucket purged")

// fetch records the node's version of p and downloads it into latest/<p>, unless it is there already or a pending edit owns the path.
func (m *Mount) fetch(ctx context.Context, e satchelfsclient.Entry) error {
	p, sha := e.Path, deref(e.Sha256)
	m.noteLogged(ctx, p, e)
	if row, err := m.q.GetEntry(ctx, p); err == nil && row.State == satchelfsmountdb.StateDirty {
		return nil
	}
	if f, ok := m.openLatest(ctx, p, sha); ok {
		return f.Close() //nolint:wrapcheck // read-only
	}
	if err := m.yield(ctx); err != nil {
		return err
	}
	f, err := m.mirror(ctx, p, e, false)
	if err == nil {
		return f.Close() //nolint:wrapcheck // read-only
	}
	if blip(err) || ctx.Err() != nil || errnoOf(err) == syscall.EACCES { // an expired token ends the pass without moving the cursor
		return err
	}
	m.cfg.Logger.Warn("presync download", "path", p, "error", err)
	return nil
}

// mkdirMirror creates latest/<p> and its row from the node's entry e; a failure only costs the empty directory, so it is logged.
func (m *Mount) mkdirMirror(ctx context.Context, p string, e satchelfsclient.Entry) {
	if err := os.MkdirAll(m.latest(p), 0o700); err != nil {
		m.cfg.Logger.Warn("mirror mkdir", "path", p, "error", err)
	}
	m.noteLogged(ctx, p, e)
}

// known reports that this mount has p, as a row or in latest/.
func (m *Mount) known(ctx context.Context, p string) bool {
	if _, err := os.Lstat(m.latest(p)); err == nil {
		return true
	}
	_, err := m.q.GetEntry(ctx, p)
	return err == nil
}

// yield paces presync before each call to the node: at least presyncGap, and until no foreground operation called the node for a second.
func (m *Mount) yield(ctx context.Context) error {
	wait := presyncGap
	for {
		select {
		case <-ctx.Done():
			return ctx.Err() //nolint:wrapcheck // the pass just ends
		case <-time.After(wait):
		}
		if wait = time.Second - time.Since(time.Unix(0, m.busy.Load())); wait <= 0 {
			return nil
		}
	}
}

// presyncGap spaces presync's calls to the node, at most 20 a second.
const presyncGap = 50 * time.Millisecond
