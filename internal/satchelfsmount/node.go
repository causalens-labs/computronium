package satchelfsmount

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"github.com/sethvargo/go-retry"

	"github.com/causalens-labs/computronium/internal/satchelfsclient"
	"github.com/causalens-labs/computronium/internal/satchelfsglob"
	"github.com/causalens-labs/computronium/internal/satchelfsmountdb"
)

const renameNoReplace = 1

// orphanPath matches the placeholder go-fuse (Inode.Path) puts at the start of a path for an unlinked inode.
var orphanPath = regexp.MustCompile(`^\.go-fuse\.\d+/deleted`)

// uploadRetries and uploadBackoff ride out a storage blip: waits of 1s, 2s and 4s, jittered, between four tries.
const (
	uploadRetries = 3
	uploadBackoff = time.Second
)

// truncateDelay lets the open(O_TRUNC) that follows a path truncate join its upload.
const truncateDelay = 200 * time.Millisecond

// node is a file or directory; a file holds f from its first write open until the last upload is done.
// f is an edit in tmp/ until a close or fsync publishes it as latest/<path>; a later write copies it to a new edit first.
type node struct {
	fs.Inode
	m *Mount

	mu        sync.Mutex
	f         *os.File                // nil when none
	published bool                    // f is latest/<path>, recorded as a dirty row until uploaded
	rd        atomic.Pointer[os.File] // f for handle reads, which take no lock so they never wait behind an upload
	old       []*os.File              // files f moved past; open until settle, as a read may still use one
	base      string                  // sha256 the edit started from; "" for a file not yet on the node
	dirty     bool
	opens     int
	gone      bool // unlinked: never upload
	timer     *time.Timer
	gen       int // bumped whenever the timer is stopped or replaced, so a stale callback does nothing
}

var (
	_ fs.NodeLookuper  = (*node)(nil)
	_ fs.NodeGetattrer = (*node)(nil)
	_ fs.NodeSetattrer = (*node)(nil)
	_ fs.NodeReaddirer = (*node)(nil)
	_ fs.NodeOpener    = (*node)(nil)
	_ fs.NodeCreater   = (*node)(nil)
	_ fs.NodeMkdirer   = (*node)(nil)
	_ fs.NodeUnlinker  = (*node)(nil)
	_ fs.NodeRmdirer   = (*node)(nil)
	_ fs.NodeRenamer   = (*node)(nil)
)

func newNode(m *Mount) *node {
	return &node{Inode: fs.Inode{}, m: m, mu: sync.Mutex{}, f: nil, published: false, rd: atomic.Pointer[os.File]{}, old: nil, base: "", dirty: false, opens: 0, gone: false, timer: nil, gen: 0}
}

func (n *node) path() string { return n.Path(n.Root()) }

func (n *node) child(name string) string { return path.Join(n.path(), name) }

// api is the client for foreground operations, which presync yields to.
func (n *node) api() *satchelfsclient.Client {
	n.m.busy.Store(time.Now().UnixNano())
	return n.m.cfg.Client
}

// errnoOf maps a node error to the errno tools see: limits and name rules get their own, auth failures EACCES.
func errnoOf(err error) syscall.Errno {
	if err == nil {
		return 0
	}
	if errors.Is(err, context.Canceled) {
		return syscall.EINTR // the caller interrupted the request; the kernel restarts or reports it
	}
	se, ok := errors.AsType[*satchelfsclient.StatusError](err)
	if !ok {
		return syscall.EIO
	}
	switch se.Code {
	case 401, 403:
		return syscall.EACCES
	case 404:
		return syscall.ENOENT
	case 409:
		switch se.Limit() {
		case "":
			if strings.Contains(se.Error(), "not empty") {
				return syscall.ENOTEMPTY
			}
			return syscall.EEXIST
		case "name_rules", "max_depth":
			return syscall.EACCES
		case "max_files", "max_buckets":
			return syscall.ENOSPC
		default: // the byte limits: max_file_size, max_latest_bytes, max_version_bytes, max_bytes
			return syscall.EDQUOT
		}
	case 412: // lost the conditional put (IfMatch / IfNoneMatch); the local copy is kept
		return syscall.EIO
	}
	return syscall.EIO
}

// fail logs a failed operation with its full error chain, as the tool only sees the errno, and returns that errno.
// Not-found and interrupted requests are routine and stay quiet.
func (m *Mount) fail(op, p string, err error) syscall.Errno {
	m.lost(err)
	errno := errnoOf(err)
	if errno != syscall.ENOENT && errno != syscall.EINTR {
		m.cfg.Logger.Warn("operation failed", "op", op, "path", p, "errno", errno.Error(), "error", err)
	}
	return errno
}

// reject logs a local check that refused a path and returns its errno.
func (m *Mount) reject(p string, errno syscall.Errno, reason string) syscall.Errno {
	m.cfg.Logger.Warn("refused by group limits", "path", p, "errno", errno.Error(), "reason", reason)
	return errno
}

// checkName applies the group's name rules and depth to a path about to be created.
func (m *Mount) checkName(p string) syscall.Errno {
	g := m.group
	if g.BucketMaxDepth != nil && strings.Count(p, "/")+1 > int(*g.BucketMaxDepth) {
		return m.reject(p, syscall.EACCES, fmt.Sprintf("deeper than max depth %d", *g.BucketMaxDepth))
	}
	if g.ForbidPatterns != nil {
		if pat, hit := satchelfsglob.Matches(*g.ForbidPatterns, p); hit {
			return m.reject(p, syscall.EACCES, "matches forbidden pattern "+pat)
		}
	}
	if g.AllowPatterns != nil && len(*g.AllowPatterns) > 0 {
		if _, ok := satchelfsglob.Matches(*g.AllowPatterns, p); !ok {
			return m.reject(p, syscall.EACCES, "matches no allowed pattern")
		}
	}
	return 0
}

// checkSize refuses a file that would pass the bucket's max file size.
func (m *Mount) checkSize(p string, size int64) syscall.Errno {
	if limit := m.group.BucketMaxFileSize; limit != nil && size > *limit {
		return m.reject(p, syscall.EDQUOT, fmt.Sprintf("size %d over max file size %d", size, *limit))
	}
	return 0
}

func fillAttr(out *fuse.Attr, dir bool, size int64, mtime time.Time) {
	out.Mode, out.Size = syscall.S_IFREG|0o600, uint64(max(size, 0))
	if dir {
		out.Mode = syscall.S_IFDIR | 0o700
	}
	sec := uint64(max(mtime.Unix(), 0))
	out.Mtime, out.Atime, out.Ctime = sec, sec, sec
	out.Nlink = 1
}

func (n *node) Getattr(ctx context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	if n.IsDir() {
		fillAttr(&out.Attr, true, 0, time.Now())
		return 0
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.f != nil {
		st, err := n.f.Stat()
		if err != nil {
			return syscall.EIO
		}
		fillAttr(&out.Attr, false, st.Size(), st.ModTime())
		return 0
	}
	e, errno := n.entry(ctx, n.path())
	if errno != 0 {
		return errno
	}
	fillAttr(&out.Attr, false, e.Size, e.ModifiedAt)
	return 0
}

// modeOf is the file type bits of an entry.
func modeOf(e satchelfsclient.Entry) uint32 {
	if e.Type == satchelfsclient.EntryType("dir") {
		return syscall.S_IFDIR
	}
	return syscall.S_IFREG
}

func (n *node) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if c := n.GetChild(name); c != nil {
		if cn, ok := c.Operations().(*node); ok && cn.hasLocal() {
			var a fuse.AttrOut
			if errno := cn.Getattr(ctx, nil, &a); errno != 0 {
				return nil, errno
			}
			out.Attr = a.Attr
			return c, 0
		}
	}
	e, errno := n.entry(ctx, n.child(name))
	if errno != 0 {
		return nil, errno
	}
	mode := modeOf(e)
	fillAttr(&out.Attr, mode == syscall.S_IFDIR, e.Size, e.ModifiedAt)
	// Reuse the known inode so open handles and local copies stay attached to it.
	if c := n.GetChild(name); c != nil && c.Mode()&syscall.S_IFMT == mode {
		return c, 0
	}
	return n.NewInode(ctx, newNode(n.m), fs.StableAttr{Mode: mode, Ino: 0, Gen: 0}), 0
}

func (n *node) hasLocal() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.f != nil && !n.gone
}

func (n *node) Readdir(ctx context.Context) (fs.DirStream, syscall.Errno) {
	if errno := n.m.await(ctx, n.path()); errno != 0 {
		return nil, errno
	}
	entries, errno := n.list(ctx)
	if errno != 0 {
		return nil, errno
	}
	seen := map[string]bool{}
	list := make([]fuse.DirEntry, 0, len(entries))
	for _, e := range entries {
		seen[path.Base(e.Path)] = true
		list = append(list, fuse.DirEntry{Name: path.Base(e.Path), Mode: modeOf(e), Ino: 0, Off: 0})
	}
	// Files written but not uploaded yet exist only locally.
	for name, c := range n.Children() {
		if cn, ok := c.Operations().(*node); ok && !seen[name] && cn.hasLocal() {
			list = append(list, fuse.DirEntry{Name: name, Mode: syscall.S_IFREG, Ino: 0, Off: 0})
		}
	}
	return fs.NewListDirStream(list), 0
}

// list reads the directory from the node, or from the rows while offline.
func (n *node) list(ctx context.Context) ([]satchelfsclient.Entry, syscall.Errno) {
	if n.m.offline.Load() {
		return n.m.rowList(ctx, n.path())
	}
	entries, err := satchelfsclient.All(func(p satchelfsclient.Page) (*[]satchelfsclient.Entry, *string, error) {
		page, err := n.api().ListEntries(ctx, n.m.cfg.Group, n.m.cfg.Bucket, n.path(), false, p)
		return page.Items, page.NextCursor, err
	})
	if err != nil {
		if n.m.lost(err) {
			return n.m.rowList(ctx, n.path())
		}
		return nil, n.m.fail("readdir", n.path(), err)
	}
	return entries, 0
}

func (n *node) Mkdir(ctx context.Context, name string, _ uint32, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	p := n.child(name)
	if errno := n.m.writable(); errno != 0 {
		return nil, errno
	}
	if errno := n.m.checkName(p); errno != 0 {
		return nil, errno
	}
	e, err := n.api().MakeDir(ctx, n.m.cfg.Group, n.m.cfg.Bucket, p)
	if err != nil {
		return nil, n.m.fail("mkdir", p, err)
	}
	n.m.mkdirMirror(ctx, p, e)
	fillAttr(&out.Attr, true, 0, time.Now())
	return n.NewInode(ctx, newNode(n.m), fs.StableAttr{Mode: syscall.S_IFDIR, Ino: 0, Gen: 0}), 0
}

func (n *node) Rmdir(ctx context.Context, name string) syscall.Errno {
	p := n.child(name)
	if errno := n.m.writable(); errno != 0 {
		return errno
	}
	if errno := n.m.await(ctx, p); errno != 0 {
		return errno
	}
	err := n.api().DeleteEntry(ctx, n.m.cfg.Group, n.m.cfg.Bucket, p)
	if err == nil {
		n.m.rescue(ctx, p)
		n.m.dropMirror(ctx, p)
		return 0
	}
	return n.m.fail("rmdir", p, err)
}

func (n *node) Unlink(ctx context.Context, name string) syscall.Errno {
	p := n.child(name)
	if errno := n.m.writable(); errno != 0 {
		return errno
	}
	if errno := n.m.await(ctx, p); errno != 0 {
		return errno
	}
	err := n.api().DeleteEntry(ctx, n.m.cfg.Group, n.m.cfg.Bucket, p)
	if err != nil && errnoOf(err) != syscall.ENOENT {
		return n.m.fail("unlink", p, err) // the local copy stays
	}
	n.m.rescue(ctx, p)
	n.m.dropMirror(ctx, p)
	if c := n.GetChild(name); c != nil {
		if cn, ok := c.Operations().(*node); ok && cn.discard() {
			return 0 // possibly never uploaded
		}
	}
	return errnoOf(err)
}

func (n *node) Rename(ctx context.Context, name string, newParent fs.InodeEmbedder, newName string, flags uint32) syscall.Errno {
	dst, ok := newParent.(*node)
	if !ok {
		return syscall.EXDEV
	}
	if flags&^renameNoReplace != 0 {
		return syscall.EINVAL // RENAME_EXCHANGE and the like are not supported
	}
	from, to := n.child(name), dst.child(newName)
	if errno := n.m.writable(); errno != 0 {
		return errno
	}
	if errno := n.m.checkName(to); errno != 0 {
		return errno
	}
	if errno := n.m.await(ctx, from); errno != 0 {
		return errno
	}
	if errno := n.m.await(ctx, to); errno != 0 {
		return errno
	}
	// Pending uploads would otherwise land on the old path.
	if err := n.m.flushAll(ctx); err != nil {
		n.m.cfg.Logger.Error("flush before rename", "error", err)
		return syscall.EIO
	}
	if _, err := n.api().Rename(ctx, n.m.cfg.Group, n.m.cfg.Bucket, from, to, flags&renameNoReplace == 0); err != nil {
		return n.m.fail("rename", from+" -> "+to, err)
	}
	n.m.rescue(ctx, from)
	n.m.rescue(ctx, to)
	n.m.move(ctx, from, to)
	// An overwritten destination must not upload over the renamed file later.
	if c := dst.GetChild(newName); c != nil && c != n.GetChild(name) {
		if cn, ok := c.Operations().(*node); ok {
			cn.discard()
		}
	}
	return 0
}

// Setattr honors truncate; mode, owner and times are accepted and ignored.
func (n *node) Setattr(ctx context.Context, f fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	if size, ok := in.GetSize(); ok && !n.IsDir() {
		sz := int64(min(size, math.MaxInt64))
		if errno := n.m.checkSize(n.path(), sz); errno != 0 {
			return errno
		}
		n.mu.Lock()
		errno := n.truncate(ctx, sz, f != nil)
		n.mu.Unlock()
		if errno != 0 {
			return errno
		}
	}
	return n.Getattr(ctx, f, out)
}

// truncate resizes the edit; without an open handle it also publishes it and schedules the upload.
func (n *node) truncate(ctx context.Context, size int64, haveHandle bool) syscall.Errno {
	if !haveHandle {
		if errno := n.m.writable(); errno != 0 {
			return errno
		}
		if errno := n.openLocal(ctx, size == 0); errno != 0 {
			return errno
		}
		n.opens++
		defer func() { n.opens--; n.settle() }()
	}
	if err := n.editable(size); err != nil {
		return n.m.fail("truncate", n.path(), err)
	}
	if err := n.f.Truncate(size); err != nil {
		return syscall.EIO
	}
	n.dirty = true
	if haveHandle {
		return 0
	}
	if errno := n.publish(ctx); errno != 0 {
		return errno
	}
	n.schedule(max(n.m.cfg.Debounce, truncateDelay))
	return 0
}

func (n *node) Create(ctx context.Context, name string, _ uint32, _ uint32, out *fuse.EntryOut) (*fs.Inode, fs.FileHandle, uint32, syscall.Errno) {
	if errno := n.m.writable(); errno != 0 {
		return nil, nil, 0, errno
	}
	if errno := n.m.checkName(n.child(name)); errno != 0 {
		return nil, nil, 0, errno
	}
	c := newNode(n.m)
	f, err := os.CreateTemp(n.m.tmp(), "edit-*")
	if err != nil {
		return nil, nil, 0, n.m.fail("create edit", n.child(name), err)
	}
	c.f, c.dirty, c.opens = f, true, 1 // an empty file uploads on close
	c.rd.Store(f)
	n.m.track(c)
	fillAttr(&out.Attr, false, 0, time.Now())
	return n.NewInode(ctx, c, fs.StableAttr{Mode: syscall.S_IFREG, Ino: 0, Gen: 0}), &handle{n: c, ro: nil}, 0, 0
}

func (n *node) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	write := flags&(syscall.O_WRONLY|syscall.O_RDWR) != 0
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.f == nil && !write {
		e, errno := n.entry(ctx, n.path())
		if errno != 0 {
			return nil, 0, errno
		}
		var ro *os.File
		if !n.m.offline.Load() {
			ro, errno = n.m.cached(ctx, n.path(), e)
		}
		if ro == nil && n.m.offline.Load() {
			ro, errno = n.m.openOffline(ctx, n.path())
		}
		return &handle{n: n, ro: ro}, 0, errno
	}
	if errno := n.m.writable(); write && errno != 0 { // a held edit opens for reading only
		return nil, 0, errno
	}
	trunc := flags&syscall.O_TRUNC != 0
	if errno := n.openLocal(ctx, trunc); errno != 0 {
		return nil, 0, errno
	}
	if write && trunc {
		if err := n.editable(0); err != nil {
			return nil, 0, n.m.fail("truncate", n.path(), err)
		}
		if err := n.f.Truncate(0); err != nil {
			return nil, 0, syscall.EIO
		}
		n.dirty = true
	}
	n.opens++
	return &handle{n: n, ro: nil}, 0, 0
}

// entry reads metadata detached from the request: a signal on the caller must not fail lookups ahead of local checks, and the client timeout bounds it.
func (n *node) entry(ctx context.Context, p string) (satchelfsclient.Entry, syscall.Errno) {
	if errno := n.m.await(ctx, p); errno != 0 {
		return satchelfsclient.Entry{}, errno
	}
	if n.m.offline.Load() {
		return n.m.rowEntry(ctx, p)
	}
	e, err := n.api().GetEntry(context.WithoutCancel(ctx), n.m.cfg.Group, n.m.cfg.Bucket, p)
	if err != nil {
		if n.m.lost(err) {
			return n.m.rowEntry(ctx, p)
		}
		return e, n.m.fail("stat", p, err)
	}
	if e.Deleted {
		return e, syscall.ENOENT
	}
	return e, 0
}

// openLocal makes an edit from the node's current version (empty when trunc); mu is held.
func (n *node) openLocal(ctx context.Context, trunc bool) syscall.Errno {
	if n.f != nil {
		return 0
	}
	e, errno := n.entry(ctx, n.path())
	if errno == 0 {
		errno = n.m.writable() // went offline just now
	}
	if errno != 0 {
		return errno
	}
	f, err := os.CreateTemp(n.m.tmp(), "edit-*")
	if err != nil {
		return n.m.fail("create edit", n.path(), err)
	}
	if !trunc {
		src, errno := n.m.cached(ctx, n.path(), e)
		if errno == 0 {
			_, err = io.Copy(f, src)
			if err = errors.Join(err, src.Close()); err != nil {
				errno = n.m.fail("copy to edit", n.path(), err)
			}
		}
		if errno != 0 {
			f.Close()           //nolint:errcheck,gosec // discarded
			os.Remove(f.Name()) //nolint:errcheck,gosec // discarded
			return errno
		}
	}
	n.f, n.base = f, deref(e.Sha256)
	n.rd.Store(f)
	n.m.track(n)
	return 0
}

func (m *Mount) track(n *node) {
	m.mu.Lock()
	m.local[n] = struct{}{}
	m.mu.Unlock()
}

// commit publishes the edit, then uploads now (sync, or no debounce) or schedules the debounced upload; mu is held.
func (n *node) commit(ctx context.Context, now bool) syscall.Errno {
	n.stopTimer()
	if !n.dirty || n.gone {
		return 0
	}
	if errno := n.publish(ctx); errno != 0 {
		return errno
	}
	if now || n.m.cfg.Debounce <= 0 {
		return n.upload(ctx)
	}
	n.schedule(n.m.cfg.Debounce)
	return 0
}

// stopTimer cancels a pending debounced upload; mu is held.
func (n *node) stopTimer() {
	if n.timer != nil {
		n.timer.Stop()
		n.timer = nil
	}
	n.gen++
}

// schedule uploads after a quiet period of d; mu is held.
func (n *node) schedule(d time.Duration) {
	n.stopTimer()
	gen := n.gen
	n.timer = time.AfterFunc(d, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.gen == gen && n.dirty {
			n.timer = nil
			if errno := n.upload(n.m.ctx); errno != 0 {
				n.m.cfg.Logger.Warn("debounced upload failed", "key", n.path(), "errno", errno.Error())
			}
		}
		n.settle()
	})
}

// publish renames the edit into latest/<path> as a dirty row, so a restart uploads it if this mount cannot; mu is held.
func (n *node) publish(ctx context.Context) syscall.Errno {
	p := n.path()
	if n.published || orphanPath.MatchString(p) {
		return 0
	}
	n.m.rescue(ctx, p)
	n.m.mirrorMu.Lock()
	defer n.m.mirrorMu.Unlock()
	st, err := n.f.Stat()
	if err == nil {
		err = n.m.place(ctx, n.f.Name(), p)
	}
	if err != nil {
		return n.m.fail("publish edit", p, err)
	}
	n.published = true
	if err = n.m.record(ctx, p, n.base, "", satchelfsmountdb.StateDirty, st); err != nil {
		return n.m.fail("record edit", p, err)
	}
	return 0
}

// editable makes f a private edit before it changes, so latest/<path> stays what was closed; it keeps the first keep bytes; mu is held.
func (n *node) editable(keep int64) error {
	if !n.published {
		return nil
	}
	f, err := os.CreateTemp(n.m.tmp(), "edit-*")
	if err == nil {
		if _, err = io.Copy(f, io.NewSectionReader(n.f, 0, keep)); err != nil {
			f.Close()           //nolint:errcheck,gosec // discarded
			os.Remove(f.Name()) //nolint:errcheck,gosec // as above
		}
	}
	if err != nil {
		return fmt.Errorf("copy published file: %w", err)
	}
	n.old = append(n.old, n.f)
	n.f, n.published = f, false
	n.rd.Store(f)
	return nil
}

// upload publishes the edit and puts it as one new version, conditional on the hash it started from; mu is held.
func (n *node) upload(ctx context.Context) syscall.Errno {
	p := n.path()
	if orphanPath.MatchString(p) { // replaced or removed in the tree
		n.dirty = false
		return 0
	}
	if errno := n.publish(ctx); errno != 0 {
		return errno
	}
	st, err := n.f.Stat()
	if err != nil {
		return n.m.fail("stat edit", p, err)
	}
	if errno := n.m.checkSize(p, st.Size()); errno != 0 {
		return errno
	}
	e, err := n.m.put(ctx, p, n.f, st.Size(), n.base)
	if err != nil {
		n.m.cfg.Logger.Error("upload failed, local copy kept", "key", p, "file", n.m.latest(p), "error", err)
		return errnoOf(err)
	}
	n.base, n.dirty = deref(e.Sha256), false
	if err = n.m.record(ctx, p, n.base, n.base, satchelfsmountdb.StateClean, st); err != nil {
		n.m.cfg.Logger.Warn("record upload", "key", p, "error", err)
	}
	n.m.noteLogged(ctx, p, e)
	n.m.runHook(p, e)
	return 0
}

// put sends f's first size bytes as p, conditional on base ("": p must not exist), trying again after a storage blip.
func (m *Mount) put(ctx context.Context, p string, f *os.File, size int64, base string) (satchelfsclient.Entry, error) {
	m.busy.Store(time.Now().UnixNano())
	// Backoff is stateful, so each upload builds its own.
	backoff := retry.WithJitterPercent(20, retry.WithMaxRetries(uploadRetries, retry.NewExponential(uploadBackoff)))
	tries := 0
	return retry.DoValue(ctx, backoff, func(ctx context.Context) (satchelfsclient.Entry, error) {
		tries++
		e, err := m.cfg.Client.Put(ctx, m.cfg.Group, m.cfg.Bucket, p, io.NewSectionReader(f, 0, size),
			satchelfsclient.PutOptions{IfMatch: base, IfNoneMatch: base == ""})
		switch {
		case blip(err):
			m.cfg.Logger.Warn("upload hit a storage blip", "key", p, "try", tries, "error", err)
			return e, retry.RetryableError(err)
		case satchelfsclient.PreconditionFailed(err):
			// An earlier try, or a mount that crashed before recording it, may have stored the file already.
			if got, ok := m.stored(ctx, p, f, size); ok {
				return got, nil
			}
		}
		return e, err
	})
}

// blip reports a failure worth another try: no usable reply from the node (not reached, connection lost, undecodable), or a 502, 503 or 504.
func blip(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	se, ok := errors.AsType[*satchelfsclient.StatusError](err)
	return !ok || se.Code == http.StatusBadGateway || se.Code == http.StatusServiceUnavailable || se.Code == http.StatusGatewayTimeout
}

// stored returns the node's entry when its latest version already holds f's first size bytes.
func (m *Mount) stored(ctx context.Context, p string, f *os.File, size int64) (satchelfsclient.Entry, bool) {
	e, err := m.cfg.Client.GetEntry(ctx, m.cfg.Group, m.cfg.Bucket, p)
	if err != nil {
		m.cfg.Logger.Warn("check what the node stored", "key", p, "error", err)
		return e, false
	}
	sum := sha256.New()
	if _, err = io.Copy(sum, io.NewSectionReader(f, 0, size)); err != nil {
		return e, false
	}
	return e, !e.Deleted && deref(e.Sha256) == hex.EncodeToString(sum.Sum(nil))
}

// settle drops f once nothing holds it or still has to upload it; an unpublished edit is deleted; mu is held.
func (n *node) settle() {
	if n.f == nil || n.opens > 0 || (n.dirty && !n.gone) {
		return
	}
	n.f.Close() //nolint:errcheck,gosec // read side done
	if !n.published {
		os.Remove(n.f.Name()) //nolint:errcheck,gosec // an edit nobody closed with changes
	}
	for _, f := range n.old {
		f.Close() //nolint:errcheck,gosec // published files stay in latest/
	}
	n.f, n.published, n.old = nil, false, nil
	n.rd.Store(nil)
	n.m.mu.Lock()
	delete(n.m.local, n)
	n.m.mu.Unlock()
}

// discard cancels pending work for an unlinked file and reports whether it had a local copy.
func (n *node) discard() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	had := n.f != nil
	n.gone, n.dirty = true, false
	n.stopTimer()
	n.settle()
	return had
}

// handle is an open file: a read-only copy of a version, or the node's f.
type handle struct {
	n  *node
	ro *os.File
}

var (
	_ fs.FileReader   = (*handle)(nil)
	_ fs.FileWriter   = (*handle)(nil)
	_ fs.FileFlusher  = (*handle)(nil)
	_ fs.FileFsyncer  = (*handle)(nil)
	_ fs.FileReleaser = (*handle)(nil)
)

func (h *handle) file() *os.File {
	if h.ro != nil {
		return h.ro
	}
	return h.n.rd.Load()
}

func (h *handle) Read(_ context.Context, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	n, err := h.file().ReadAt(dest, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, syscall.EIO
	}
	return fuse.ReadResultData(dest[:n]), 0
}

func (h *handle) Write(_ context.Context, data []byte, off int64) (uint32, syscall.Errno) {
	if h.ro != nil {
		return 0, syscall.EBADF
	}
	if errno := h.n.m.checkSize(h.n.path(), off+int64(len(data))); errno != 0 {
		return 0, errno
	}
	h.n.mu.Lock() // a debounced upload must not land between the write and dirty
	defer h.n.mu.Unlock()
	if err := h.n.editable(math.MaxInt64); err != nil {
		return 0, h.n.m.fail("write", h.n.path(), err)
	}
	n, err := h.n.f.WriteAt(data, off)
	if err != nil {
		return 0, syscall.EIO
	}
	h.n.dirty = true
	return uint32(n), 0 // #nosec G115 -- n <= len(data) <= a FUSE write.
}

func (h *handle) Flush(ctx context.Context) syscall.Errno { return h.commit(ctx, false) }

func (h *handle) Fsync(ctx context.Context, _ uint32) syscall.Errno { return h.commit(ctx, true) }

func (h *handle) commit(ctx context.Context, now bool) syscall.Errno {
	if h.ro != nil {
		return 0
	}
	h.n.mu.Lock()
	defer h.n.mu.Unlock()
	return h.n.commit(context.WithoutCancel(ctx), now) // a signal must not fail close(2), which the kernel does not restart
}

func (h *handle) Release(context.Context) syscall.Errno {
	if h.ro != nil {
		h.ro.Close() //nolint:errcheck,gosec // read-only
		return 0
	}
	h.n.mu.Lock()
	defer h.n.mu.Unlock()
	h.n.opens--
	h.n.settle()
	return 0
}
