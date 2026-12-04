package satchelfsmount

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/causalens-labs/computronium/internal/satchelfsclient"
	"github.com/causalens-labs/computronium/internal/satchelfsmountdb"
	"github.com/causalens-labs/computronium/internal/satchelfsmountdb/gen"
)

// probeEvery is how often an offline mount asks whether the node answers again, when Config.ProbeInterval is zero.
const probeEvery = 10 * time.Second

// unreachable reports a node call that got no answer (a transport error or timeout) or a 502, 503 or 504; local failures are not.
func unreachable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if ue, ok := errors.AsType[*url.Error](err); ok && ue != nil {
		return true
	}
	se, ok := errors.AsType[*satchelfsclient.StatusError](err)
	return ok && blip(se)
}

// lost marks a --sync mount offline after err, when the node did not answer; the probe brings it back.
func (m *Mount) lost(err error) bool {
	if !m.cfg.Sync || !unreachable(err) {
		return false
	}
	if m.offline.CompareAndSwap(false, true) {
		m.cfg.Logger.Warn("node unreachable, serving reads from the work dir until it answers", "error", err)
	}
	return true
}

// watch probes the node while the mount is offline; any answer but a blip brings it back online and starts a presync pass.
func (m *Mount) watch(ctx context.Context) {
	every := m.cfg.ProbeInterval
	if every <= 0 {
		every = probeEvery
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
		if !m.offline.Load() {
			continue
		}
		if _, err := m.cfg.Client.Changes(ctx, m.cfg.Group, m.cfg.Bucket, ""); !unreachable(err) && ctx.Err() == nil {
			m.offline.Store(false)
			m.cfg.Logger.Info("node answers again, back online")
			select {
			case m.kick <- struct{}{}:
			default:
			}
		}
	}
}

// writable refuses a change to the bucket while offline.
func (m *Mount) writable() syscall.Errno {
	if m.offline.Load() {
		return syscall.EROFS
	}
	return 0
}

// rowEntry is p's entry as the rows last saw it, served while offline; a pending edit shows its local size and time.
func (m *Mount) rowEntry(ctx context.Context, p string) (satchelfsclient.Entry, syscall.Errno) {
	r, err := m.q.GetEntry(ctx, p)
	if errors.Is(err, sql.ErrNoRows) {
		return satchelfsclient.Entry{}, syscall.ENOENT
	}
	if err != nil {
		m.cfg.Logger.Warn("read row while offline", "path", p, "error", err)
		return satchelfsclient.Entry{}, syscall.EIO
	}
	return entryOf(r), 0
}

func entryOf(r gen.Entry) satchelfsclient.Entry {
	e := satchelfsclient.Entry{Path: r.Path, Type: satchelfsclient.File, Sha256: &r.ServerSha, Version: int32(r.ServerVersion), Size: r.ServerSize, //nolint:gosec // versions fit in int32
		Deleted: false, ModifiedAt: time.Unix(0, r.ServerModifiedNs), UsedAt: nil}
	switch {
	case r.IsDir == 1:
		e.Type = satchelfsclient.Dir
	case r.State == satchelfsmountdb.StateDirty:
		e.Size, e.ModifiedAt = r.Size, time.Unix(0, r.MtimeNs)
	}
	return e
}

// rowList lists dir from the rows while offline.
func (m *Mount) rowList(ctx context.Context, dir string) ([]satchelfsclient.Entry, syscall.Errno) {
	lo, hi := dir+"/", dir+"0" // '0' sorts right after '/'
	if dir == "" {
		lo, hi = "", string(utf8.MaxRune)
	}
	rows, err := m.q.ListChildren(ctx, gen.ListChildrenParams{Lo: lo, Hi: hi})
	if err != nil {
		m.cfg.Logger.Warn("list rows while offline", "path", dir, "error", err)
		return nil, syscall.EIO
	}
	out := make([]satchelfsclient.Entry, 0, len(rows))
	for _, r := range rows {
		out = append(out, entryOf(r))
	}
	return out, 0
}

// openOffline opens latest/<p> while offline: a pending edit, or a copy of the node's version as last seen; EIO without one.
func (m *Mount) openOffline(ctx context.Context, p string) (*os.File, syscall.Errno) {
	r, err := m.q.GetEntry(ctx, p)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, syscall.ENOENT
	case err != nil:
		m.cfg.Logger.Warn("read row while offline", "path", p, "error", err)
		return nil, syscall.EIO
	case r.State == satchelfsmountdb.StateDirty:
		f, err := os.Open(m.latest(p)) // #nosec G304 -- a bucket path below the work dir.
		if err != nil {
			m.cfg.Logger.Warn("open pending edit while offline", "path", p, "error", err)
			return nil, syscall.EIO
		}
		return f, 0
	}
	if f, ok := m.openLatest(ctx, p, r.ServerSha); ok {
		return f, 0
	}
	m.cfg.Logger.Warn("no local copy of the node's version while offline", "path", p)
	return nil, syscall.EIO
}
