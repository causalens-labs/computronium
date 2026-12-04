package satchelfsmount

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/causalens-labs/computronium/internal/satchelfsclient"
	"github.com/causalens-labs/computronium/internal/satchelfsmountdb"
	"github.com/causalens-labs/computronium/internal/satchelfsmountdb/gen"
)

// openState prepares the work dir layout (state.db, latest/, tmp/, lock), takes the lock and checks the bucket.
func (m *Mount) openState(ctx context.Context) error {
	for _, d := range []string{"latest", "tmp"} {
		if err := os.MkdirAll(filepath.Join(m.work, d), 0o700); err != nil {
			return fmt.Errorf("make work dir: %w", err)
		}
	}
	lock, err := os.OpenFile(filepath.Join(m.work, "lock"), os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- the operator's work dir.
	if err != nil {
		return fmt.Errorf("open lock: %w", err)
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { // #nosec G115 -- fds fit in int.
		return errors.Join(fmt.Errorf("work dir %s is in use by another mount: %w", m.work, err), lock.Close())
	}
	m.lock = lock
	// Edits not yet closed when the last mount stopped are dropped; closed ones are in latest/.
	if err = os.RemoveAll(m.tmp()); err == nil {
		err = os.Mkdir(m.tmp(), 0o700)
	}
	if err != nil {
		return fmt.Errorf("clear tmp: %w", err)
	}
	if m.db, err = satchelfsmountdb.Open(ctx, filepath.Join(m.work, "state.db")); err != nil {
		return err
	}
	m.q = gen.New(m.db)
	want := m.cfg.Group + "/" + m.cfg.Bucket
	got, err := m.q.GetMeta(ctx, "bucket")
	switch {
	case errors.Is(err, sql.ErrNoRows):
		err = m.q.SetMeta(ctx, gen.SetMetaParams{Key: "bucket", Value: want})
	case err == nil && got != want:
		err = fmt.Errorf("work dir %s belongs to bucket %s, not %s", m.work, got, want)
	}
	return err
}

// closeState closes the database and releases the lock.
func (m *Mount) closeState() error {
	var err error
	if m.db != nil {
		err = m.db.Close()
	}
	if m.lock != nil {
		err = errors.Join(err, m.lock.Close())
	}
	return err
}

func (m *Mount) tmp() string { return filepath.Join(m.work, "tmp") }

func (m *Mount) latest(p string) string { return filepath.Join(m.work, "latest", p) }

// record writes p's row from the file now at latest/<p>.
func (m *Mount) record(ctx context.Context, p, base, local, state string, st os.FileInfo) error {
	return m.q.UpsertEntry(ctx, gen.UpsertEntryParams{Path: p, BaseSha: base, LocalSha: local, Size: st.Size(), MtimeNs: st.ModTime().UnixNano(), State: state})
}

// note records what the node has at p, plus rows for the parent directories it implies.
func (m *Mount) note(ctx context.Context, p string, e satchelfsclient.Entry) error {
	var dir int64
	if e.Type == satchelfsclient.Dir {
		dir = 1
	}
	err := m.q.UpsertServer(ctx, gen.UpsertServerParams{Path: p, IsDir: dir, ServerVersion: int64(e.Version), ServerSha: deref(e.Sha256), ServerSize: e.Size, ServerModifiedNs: e.ModifiedAt.UnixNano()})
	for d := path.Dir(p); err == nil && d != "."; d = path.Dir(d) {
		err = m.q.InsertDir(ctx, d)
	}
	if err != nil {
		return fmt.Errorf("record node entry %s: %w", p, err)
	}
	return nil
}

// noteLogged is note where a failure only leaves the row stale, which open's hash check tolerates.
func (m *Mount) noteLogged(ctx context.Context, p string, e satchelfsclient.Entry) {
	if err := m.note(ctx, p, e); err != nil {
		m.cfg.Logger.Warn("record node entry", "path", p, "error", err)
	}
}

// place renames a finished file into latest/<p>, clearing stale mirror entries in the way.
func (m *Mount) place(ctx context.Context, from, p string) error {
	to := m.latest(p)
	err := os.MkdirAll(filepath.Dir(to), 0o700)
	if err == nil {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
	}
	// A file where a directory now goes, or a directory where the file goes: the node changed since they were mirrored.
	segs := strings.Split(p, "/")
	for i := range segs {
		q := strings.Join(segs[:i+1], "/")
		if st, serr := os.Lstat(m.latest(q)); serr == nil && (i == len(segs)-1) == st.IsDir() {
			if m.dirtyAt(ctx, q) {
				return fmt.Errorf("place %s: a pending edit at %s is in the way: %w", p, q, err)
			}
			if cerr := m.forget(ctx, q); cerr != nil {
				return errors.Join(err, cerr)
			}
		}
	}
	if err = os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return fmt.Errorf("place %s: %w", p, err)
	}
	if err = os.Rename(from, to); err != nil {
		return fmt.Errorf("place %s: %w", p, err)
	}
	return nil
}

// dirtyAt reports a pending edit at or below p, or fails safe when the rows cannot be read.
func (m *Mount) dirtyAt(ctx context.Context, p string) bool {
	rows, err := m.q.ListDirty(ctx)
	if err != nil {
		return true
	}
	for _, r := range rows {
		if r.Path == p || strings.HasPrefix(r.Path, p+"/") {
			return true
		}
	}
	return false
}

// forget drops latest/<p> and its rows, the whole subtree for a directory.
func (m *Mount) forget(ctx context.Context, p string) error {
	return errors.Join(os.RemoveAll(m.latest(p)), m.q.DeleteTree(ctx, p))
}

// move follows a rename on the node in latest/ and the rows; a failure leaves stale rows, which openLatest's size and mtime check ignores.
func (m *Mount) move(ctx context.Context, from, to string) {
	err := m.forget(ctx, to)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(m.latest(to)), 0o700)
	}
	if err == nil {
		if err = os.Rename(m.latest(from), m.latest(to)); errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	}
	if err == nil {
		err = m.q.MoveTree(ctx, gen.MoveTreeParams{Dst: to, Src: from})
	}
	if err != nil {
		m.cfg.Logger.Warn("mirror rename", "from", from, "to", to, "error", err)
	}
}

// dropMirror is forget for cleanup after the node already changed: a failure only leaves stale files, so it is logged.
func (m *Mount) dropMirror(ctx context.Context, p string) {
	if err := m.forget(ctx, p); err != nil {
		m.cfg.Logger.Warn("drop mirrored path", "path", p, "error", err)
	}
}

// openLatest opens latest/<p> when its row says it holds sha and the file is the one the row was written for.
func (m *Mount) openLatest(ctx context.Context, p, sha string) (*os.File, bool) {
	row, err := m.q.GetEntry(ctx, p)
	if err != nil || row.State != satchelfsmountdb.StateClean || row.LocalSha != sha {
		return nil, false
	}
	f, err := os.Open(m.latest(p)) // #nosec G304 -- a bucket path below the work dir.
	if err != nil {
		return nil, false
	}
	if st, err := f.Stat(); err != nil || st.Size() != row.Size || st.ModTime().UnixNano() != row.MtimeNs {
		f.Close() //nolint:errcheck,gosec // read-only
		return nil, false
	}
	return f, true
}

// cached opens the version's bytes from latest/<p>, downloading them first when the hash is new.
func (m *Mount) cached(ctx context.Context, p string, e satchelfsclient.Entry) (*os.File, syscall.Errno) {
	m.busy.Store(time.Now().UnixNano())
	f, err := m.mirror(ctx, p, e, true)
	if err != nil {
		return nil, m.fail("download", p, err)
	}
	return f, 0
}

// mirror is cached for presync too: it returns the node error, which tells a blip apart. Only an open that downloads marks the file used.
func (m *Mount) mirror(ctx context.Context, p string, e satchelfsclient.Entry, use bool) (*os.File, error) {
	sha := deref(e.Sha256)
	if sha == "" {
		return nil, errors.New("entry has no sha256")
	}
	if f, ok := m.openLatest(ctx, p, sha); ok {
		return f, nil
	}
	dl, err := m.cfg.Client.Get(ctx, m.cfg.Group, m.cfg.Bucket, p, satchelfsclient.GetOptions{Version: e.Version, Offset: 0, Length: 0, NoTouch: !use})
	if err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(m.tmp(), "download-*")
	if err != nil {
		dl.Close() //nolint:errcheck,gosec // nothing read
		return nil, fmt.Errorf("create download file: %w", err)
	}
	_, err = io.Copy(tmp, dl)
	if err = errors.Join(err, dl.Close()); err == nil {
		_, err = tmp.Seek(0, io.SeekStart)
	}
	if err != nil {
		tmp.Close()           //nolint:errcheck,gosec // failed download
		os.Remove(tmp.Name()) //nolint:errcheck,gosec // as above
		return nil, fmt.Errorf("download: %w", err)
	}
	// Held from the dirty check to the row, so a publish cannot land in between and be replaced.
	m.mirrorMu.Lock()
	defer m.mirrorMu.Unlock()
	// Any error but no row keeps latest/<p> as it is: it may hold a pending edit.
	if row, rerr := m.q.GetEntry(ctx, p); !errors.Is(rerr, sql.ErrNoRows) && (rerr != nil || row.State == satchelfsmountdb.StateDirty) {
		os.Remove(tmp.Name()) //nolint:errcheck,gosec // a pending edit owns latest/<p>, so this copy only serves the open
		return tmp, nil
	}
	st, err := tmp.Stat()
	if err == nil {
		if err = m.place(ctx, tmp.Name(), p); err == nil {
			err = m.record(ctx, p, sha, sha, satchelfsmountdb.StateClean, st)
		}
	}
	if err == nil {
		err = m.note(ctx, p, e)
	}
	if err != nil {
		m.cfg.Logger.Warn("mirror download", "path", p, "error", err)
		os.Remove(tmp.Name()) //nolint:errcheck,gosec // the open still reads it
	}
	return tmp, nil
}

// recoverDirty uploads edits a previous mount closed but did not upload, then releases operations waiting on them.
func (m *Mount) recoverDirty(rows []gen.Entry) {
	defer close(m.recovered)
	for _, r := range rows {
		m.recoverOne(r)
	}
}

func (m *Mount) recoverOne(r gen.Entry) {
	ctx := m.ctx
	f, err := os.Open(m.latest(r.Path)) // #nosec G304 -- a bucket path below the work dir.
	if err != nil {
		m.cfg.Logger.Error("pending edit lost, its file is gone", "path", r.Path, "error", err)
		m.dropMirror(ctx, r.Path)
		return
	}
	defer f.Close() //nolint:errcheck // read-only
	st, err := f.Stat()
	if err != nil {
		m.cfg.Logger.Warn("stat pending edit", "path", r.Path, "error", err)
		return
	}
	e, err := m.put(ctx, r.Path, f, st.Size(), r.BaseSha)
	switch {
	case err == nil:
		if err = m.record(ctx, r.Path, deref(e.Sha256), deref(e.Sha256), satchelfsmountdb.StateClean, st); err != nil {
			m.cfg.Logger.Warn("record uploaded edit", "path", r.Path, "error", err)
		}
		m.noteLogged(ctx, r.Path, e)
		m.runHook(r.Path, e)
	case blip(err):
		m.cfg.Logger.Warn("pending edit not uploaded, node unreachable; the next mount retries", "path", r.Path, "error", err)
		m.mu.Lock()
		m.stuck[r.Path] = true
		m.mu.Unlock()
	default:
		m.moveAside(ctx, r.Path, err)
	}
}

// moveAside moves a pending edit the node will not take to failed/<p> and drops its row.
func (m *Mount) moveAside(ctx context.Context, p string, cause error) {
	aside := filepath.Join(m.work, "failed", p)
	if _, err := os.Lstat(aside); err == nil { // an earlier one for the same path stays
		aside += "." + strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	err := os.MkdirAll(filepath.Dir(aside), 0o700)
	if err == nil {
		err = os.Rename(m.latest(p), aside)
	}
	if err == nil {
		err = m.q.DeleteTree(ctx, p)
	}
	m.cfg.Logger.Error("pending edit not uploaded, moved aside", "path", p, "file", aside, "error", cause, "move_error", err)
}

// rescue moves stuck edits at or below p aside before this mount replaces, removes or renames p.
func (m *Mount) rescue(ctx context.Context, p string) {
	m.mu.Lock()
	var hit []string
	for q := range m.stuck {
		if q == p || strings.HasPrefix(q, p+"/") {
			hit = append(hit, q)
			delete(m.stuck, q)
		}
	}
	m.mu.Unlock()
	for _, q := range hit {
		m.moveAside(ctx, q, errors.New("its path changed in this mount before the node took the edit"))
	}
}

// await holds an operation on p until restart recovery is done, when an edit at or below p is still pending.
func (m *Mount) await(ctx context.Context, p string) syscall.Errno {
	select {
	case <-m.recovered:
		return 0
	default:
	}
	for q := range m.pending {
		if p == "" || q == p || strings.HasPrefix(q, p+"/") {
			select {
			case <-m.recovered:
				return 0
			case <-ctx.Done():
				return syscall.EINTR
			}
		}
	}
	return 0
}
