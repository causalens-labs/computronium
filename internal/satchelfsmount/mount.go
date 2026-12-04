// Package satchelfsmount mounts one satchelfs bucket as a FUSE directory; see `satchelfs mount --help`.
package satchelfsmount

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"golang.org/x/sync/errgroup"

	"github.com/causalens-labs/computronium/internal/satchelfsclient"
	"github.com/causalens-labs/computronium/internal/satchelfsmountdb/gen"
)

// Config describes one mount. Client must hold a bucket token (or admin credential) for Group.
type Config struct {
	Client *satchelfsclient.Client
	Group  string
	Bucket string
	Dir    string // mountpoint, must exist
	// WorkDir holds state.db, latest/, tmp/, failed/ and lock, kept across mounts; empty makes a temp dir that a clean unmount removes.
	WorkDir string
	// Debounce is the quiet period after a close before uploading; 0 uploads on close and reports errors there.
	Debounce time.Duration
	// OnUpload, if set, runs via sh -c after each upload with SATCHELFS_KEY, SATCHELFS_VERSION and SATCHELFS_HASH.
	OnUpload   string
	AllowOther bool
	// UID and GID own every entry; zero both for the mounting process's.
	UID, GID uint32
	// ReadOnly mounts with the kernel's ro flag, so writes, creates, renames and removals fail with EROFS before reaching the node.
	ReadOnly bool
	// Presync keeps latest/ a full copy of the bucket in the background, from a listing and then the change feed; it needs WorkDir.
	Presync bool
	// PresyncInterval is how often presync reads the change feed; 0 means 15 minutes.
	PresyncInterval time.Duration
	// Sync implies Presync and serves reads from the work dir while the node is unreachable; writes then fail with EROFS.
	Sync bool
	// ProbeInterval is how often an offline mount checks whether the node answers again; 0 means 10 seconds.
	ProbeInterval time.Duration
	Logger        *slog.Logger
}

// Mount is a running mount.
type Mount struct {
	cfg     Config
	group   satchelfsclient.Group
	ctx     context.Context //nolint:containedctx // outlives requests: debounced uploads and hooks run on it
	srv     *fuse.Server
	work    string
	ownWork bool
	hooks   errgroup.Group
	lock    *os.File
	db      *sql.DB
	q       *gen.Queries
	bg      errgroup.Group
	// recovered closes once the edits pending at start are uploaded; pending holds their paths.
	recovered chan struct{}
	pending   map[string]bool
	stop      context.CancelFunc // ends presync
	busy      atomic.Int64       // unix nanos of the last foreground call to the node
	// mirrorMu serializes placing a downloaded file against publishing an edit at the same path.
	mirrorMu sync.Mutex
	offline  atomic.Bool   // a --sync mount lost the node and serves reads from the work dir
	kick     chan struct{} // starts a presync pass when the node answers again

	mu    sync.Mutex
	local map[*node]struct{} // nodes holding an edit or a published file
	stuck map[string]bool    // recovered edits the node could not take (unreachable), moved aside before their path changes
}

// Start loads the group's limits and mounts the bucket; Close unmounts it.
func Start(ctx context.Context, cfg Config) (*Mount, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	cfg.Presync = cfg.Presync || cfg.Sync
	if cfg.Presync && cfg.WorkDir == "" {
		return nil, errors.New("presync and sync need a work dir")
	}
	group, err := cfg.Client.GetGroup(ctx, cfg.Group)
	if err != nil {
		return nil, fmt.Errorf("load group %s: %w", cfg.Group, err)
	}
	m := &Mount{
		cfg: cfg, group: group, ctx: context.WithoutCancel(ctx), srv: nil, work: cfg.WorkDir, ownWork: false, hooks: errgroup.Group{},
		lock: nil, db: nil, q: nil, bg: errgroup.Group{}, recovered: make(chan struct{}), pending: map[string]bool{}, stop: func() {}, busy: atomic.Int64{},
		mirrorMu: sync.Mutex{}, offline: atomic.Bool{}, kick: make(chan struct{}, 1), mu: sync.Mutex{}, local: map[*node]struct{}{}, stuck: map[string]bool{},
	}
	if m.work == "" {
		m.ownWork = true
		if m.work, err = os.MkdirTemp("", "satchelfsmount-"); err != nil {
			return nil, fmt.Errorf("make work dir: %w", err)
		}
	} else if err = os.MkdirAll(m.work, 0o700); err != nil {
		return nil, fmt.Errorf("make work dir: %w", err)
	}
	if err = m.openState(ctx); err != nil {
		return nil, errors.Join(err, m.cleanup(nil))
	}
	var dirty []gen.Entry
	if !cfg.ReadOnly { // a read-only mount leaves pending edits for a writable one
		if dirty, err = m.q.ListDirty(ctx); err != nil {
			return nil, errors.Join(fmt.Errorf("list pending edits: %w", err), m.cleanup(nil))
		}
	}
	for _, r := range dirty {
		m.pending[r.Path] = true
	}
	// Zero timeouts make every lookup and stat ask the node (the rows while offline), so changes by other writers show at once.
	var zero time.Duration
	var mo fuse.MountOptions
	mo.FsName, mo.Name, mo.AllowOther, mo.DirectMount, mo.DisableXAttrs = "satchelfs:"+cfg.Group+"/"+cfg.Bucket, "satchelfs", cfg.AllowOther, true, true
	if cfg.ReadOnly {
		mo.Options = []string{"ro"}
	}
	var opts fs.Options
	opts.MountOptions, opts.EntryTimeout, opts.AttrTimeout, opts.NegativeTimeout, opts.NullPermissions = mo, &zero, &zero, &zero, true
	opts.UID, opts.GID = cfg.UID, cfg.GID
	if cfg.UID == 0 && cfg.GID == 0 {
		opts.UID, opts.GID = uint32(os.Getuid()), uint32(os.Getgid()) //nolint:gosec // ids fit in uint32
	}
	m.srv, err = fs.Mount(cfg.Dir, newNode(m), &opts)
	if err != nil {
		close(m.recovered)
		return nil, errors.Join(fmt.Errorf("mount %s: %w", cfg.Dir, err), m.cleanup(nil))
	}
	m.bg.Go(func() error { m.recoverDirty(dirty); return nil })
	if cfg.Presync {
		var pctx context.Context
		pctx, m.stop = context.WithCancel(context.WithoutCancel(ctx))
		m.bg.Go(func() error { m.presync(pctx); return nil })
		if cfg.Sync {
			m.bg.Go(func() error { m.watch(pctx); return nil })
		}
	}
	return m, nil
}

// Run mounts and serves until ctx ends or the directory is unmounted externally, then closes.
func Run(ctx context.Context, cfg Config) error {
	m, err := Start(ctx, cfg)
	if err != nil {
		return err
	}
	done := make(chan struct{})
	go func() { m.srv.Wait(); close(done) }()
	select {
	case <-ctx.Done():
	case <-done:
	}
	return m.Close(ctx)
}

// Close unmounts, uploads what is still pending and reports any failure; the work dir is kept then.
// A busy mount (a process still inside) stays up, but its pending files still upload.
func (m *Mount) Close(ctx context.Context) error {
	if err := m.srv.Unmount(); err != nil { // still serving, so the state stays open for it and a later Close
		err = errors.Join(fmt.Errorf("unmount %s: %w", m.cfg.Dir, err), m.flushAll(context.WithoutCancel(ctx)))
		_ = m.hooks.Wait() //nolint:errcheck // hooks log their own failures
		return err
	}
	m.srv.Wait()
	m.stop()
	return m.cleanup(m.flushAll(context.WithoutCancel(ctx)))
}

// cleanup waits for recovery and upload hooks, closes the state and removes an owned work dir unless uploads failed.
func (m *Mount) cleanup(failed error) error {
	_ = m.bg.Wait()    //nolint:errcheck // recovery logs its own failures
	_ = m.hooks.Wait() //nolint:errcheck // hooks log their own failures
	if err := m.closeState(); err != nil {
		failed = errors.Join(failed, fmt.Errorf("close state: %w", err))
	}
	if failed == nil && m.ownWork {
		if err := os.RemoveAll(m.work); err != nil {
			return fmt.Errorf("remove work dir: %w", err)
		}
	}
	return failed
}

// flushAll uploads every dirty file; the error lists those that failed and where their local copies are.
func (m *Mount) flushAll(ctx context.Context) error {
	m.mu.Lock()
	nodes := make([]*node, 0, len(m.local))
	for n := range m.local {
		nodes = append(nodes, n)
	}
	m.mu.Unlock()
	var errs []error
	for _, n := range nodes {
		n.mu.Lock()
		if errno := n.commit(ctx, true); errno != 0 {
			errs = append(errs, fmt.Errorf("upload %s failed, local copy kept at %s: %w", n.path(), m.latest(n.path()), errno))
		}
		n.settle()
		n.mu.Unlock()
	}
	return errors.Join(errs...)
}

// runHook runs the --on-upload command for one uploaded version.
func (m *Mount) runHook(key string, e satchelfsclient.Entry) {
	if m.cfg.OnUpload == "" {
		return
	}
	cmd := exec.CommandContext(m.ctx, "sh", "-c", m.cfg.OnUpload) // #nosec G204 -- the command is the operator's own flag.
	cmd.Env = append(os.Environ(), "SATCHELFS_KEY="+key, "SATCHELFS_VERSION="+strconv.Itoa(int(e.Version)), "SATCHELFS_HASH="+deref(e.Sha256))
	m.hooks.Go(func() error {
		if out, err := cmd.CombinedOutput(); err != nil {
			m.cfg.Logger.Warn("on-upload command failed", "key", key, "error", err, "output", string(out))
		}
		return nil
	})
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
