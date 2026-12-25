package sandboxapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sethvargo/go-retry"
)

const (
	// basePackTTL is how long a base image's pack is used without asking the registry, and how long an unused one is kept.
	// It outlasts any build, so a pack a build started from is never deleted under it.
	basePackTTL = 7 * 24 * time.Hour
	// basePackTimeout bounds making a base pack, so a stalled registry leaves the build time to go on without it.
	basePackTimeout = 10 * time.Minute
	// basePackRetries tries a rate-limited first download again, after basePackBackoff, twice that and so on: 75 s in all.
	basePackRetries = 4
	basePackBackoff = 5 * time.Second
	// basePackPause is how long builds go on without a new base pack after a download failed, so they don't each wait for it.
	basePackPause = 10 * time.Minute
)

// basePack is a pack of an unchanged base image, in PacksDir/base as <hash of the ref>-<unix time made>.smolmachine.
// Its mtime is its last use.
type basePack struct {
	path string
	made time.Time
}

// localImage reports whether smolvm reads image from a host path, which may change at any time and needs no registry.
func localImage(image string) bool {
	return strings.HasPrefix(image, "/") || strings.HasPrefix(image, ".")
}

func (l *SmolvmLauncher) basePacksDir() string              { return filepath.Join(l.cfg.PacksDir, "base") }
func (l *SmolvmLauncher) basePackMachine(key string) string { return l.cfg.Prefix + "p-" + key }

// basePackKey names image's packs, and basePackLock their lock: whoever reads, marks, makes or deletes one holds it.
func basePackKey(image string) string {
	sum := sha256.Sum256([]byte(image))
	return hex.EncodeToString(sum[:16])
}
func basePackLock(key string) string { return "base/" + key }

// createOnBase creates a build's machine from its base image's pack, or from the image itself when there is none. It holds
// the pack's lock throughout, as smolvm fails when anything about the pack changes, even its mtime, while it verifies it.
func (l *SmolvmLauncher) createOnBase(ctx context.Context, machine string, spec ImageSpec, log io.Writer) error {
	key := basePackKey(spec.BaseImage)
	unlock, err := l.lockPack(ctx, basePackLock(key))
	if err != nil {
		return err
	}
	defer unlock()
	base, err := l.baseImagePack(ctx, key, spec, log)
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		// The build VM then gets the image itself.
		l.cfg.Logger.WarnContext(ctx, "no base image pack, building without", "image", spec.BaseImage, "error", err)
	}
	_, err = l.smolvm(ctx, log, nil, buildCreateArgs(machine, spec, base, l.cfg.NetBackend)...)
	return err
}

// baseImagePack returns the pack to build spec on instead of pulling its base image: the last one when made within
// basePackTTL, else a new one, else, when the registry fails, the last one however old. The caller holds key's lock, so
// builds that need the same new pack make it once.
func (l *SmolvmLauncher) baseImagePack(ctx context.Context, key string, spec ImageSpec, log io.Writer) (string, error) {
	image := spec.BaseImage
	last, found, err := l.lastBasePack(key)
	if err != nil {
		return "", err
	}
	if found {
		// Before a refresh, so another image's prune leaves it as the fallback.
		now := time.Now()
		if err = os.Chtimes(last.path, now, now); err != nil {
			return "", fmt.Errorf("mark base pack used: %w", err)
		}
	}
	if !found || time.Since(last.made) > basePackTTL {
		path, merr := l.refreshBasePack(ctx, key, spec, !found, log)
		if merr == nil {
			return path, nil
		}
		if !found || ctx.Err() != nil {
			return "", merr
		}
		l.cfg.Logger.WarnContext(ctx, "refresh base image pack, using the last one", "image", image, "made", last.made, "error", merr)
	}
	if _, err = fmt.Fprintf(log, "using %s as downloaded on %s\n", image, last.made.UTC().Format(time.DateOnly)); err != nil {
		return "", fmt.Errorf("write build log: %w", err)
	}
	return last.path, nil
}

// lastBasePack finds the newest pack of key.
func (l *SmolvmLauncher) lastBasePack(key string) (last basePack, found bool, err error) {
	paths, err := filepath.Glob(filepath.Join(l.basePacksDir(), key+"-*"+packFileExt))
	if err != nil {
		return last, false, fmt.Errorf("list base packs: %w", err)
	}
	for _, path := range paths {
		unix, perr := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), key+"-"), packFileExt), 10, 64)
		if perr != nil {
			// An unfinished one, see makeBasePack.
			continue
		}
		if made := time.Unix(unix, 0); !found || made.After(last.made) {
			last, found = basePack{path: path, made: made}, true
		}
	}
	return last, found, nil
}

// refreshBasePack makes a new pack of key and prunes the unused ones, unless making one failed within basePackPause. With
// wait, it waits out a registry's rate limit. The caller holds key's lock.
func (l *SmolvmLauncher) refreshBasePack(ctx context.Context, key string, spec ImageSpec, wait bool, log io.Writer) (string, error) {
	l.packLocksMu.Lock()
	failed := l.baseFailed[key]
	l.packLocksMu.Unlock()
	if time.Since(failed) < basePackPause {
		return "", fmt.Errorf("pack base image %s: failed at %s, not tried again yet", spec.BaseImage, failed.UTC().Format(time.TimeOnly))
	}
	retries := uint64(0)
	if wait {
		retries = basePackRetries
	}
	tctx, cancel := context.WithTimeout(ctx, l.baseTimeout)
	defer cancel()
	backoff := retry.WithJitterPercent(20, retry.WithMaxRetries(retries, retry.NewExponential(l.baseBackoff)))
	path, err := retry.DoValue(tctx, backoff, func(ctx context.Context) (string, error) {
		path, merr := l.makeBasePack(ctx, key, spec, log)
		if rateLimited(merr) {
			return "", retry.RetryableError(merr)
		}
		return path, merr
	})
	if err != nil {
		// A cancelled build says nothing about the registry.
		if ctx.Err() == nil {
			l.packLocksMu.Lock()
			l.baseFailed[key] = time.Now()
			l.packLocksMu.Unlock()
		}
		return "", fmt.Errorf("pack base image %s: %w", spec.BaseImage, err)
	}
	l.pruneBasePacks(ctx, key)
	return path, nil
}

// makeBasePack boots a machine from spec's base image, which downloads it, and packs that unchanged. It is a machine of
// ours, not pack create --image's own, which smolvm leaves running when its CLI is killed.
func (l *SmolvmLauncher) makeBasePack(ctx context.Context, key string, spec ImageSpec, log io.Writer) (path string, err error) {
	if err = os.MkdirAll(l.basePacksDir(), 0o700); err != nil {
		return "", fmt.Errorf("create base packs dir: %w", err)
	}
	machine := l.basePackMachine(key)
	// Made under another name, so a crash leaves nothing that looks finished; Cleanup deletes it.
	stub := filepath.Join(l.basePacksDir(), key+unfinishedBase)
	defer func() { err = errors.Join(err, l.remove(ctx, machine), l.removeUnfinishedBases(key)) }()
	// Only the download uses the network, so the build's egress limits do not apply.
	spec.EgressHosts = nil
	for _, args := range [][]string{
		buildCreateArgs(machine, spec, "", l.cfg.NetBackend),
		{"machine", "start", "--name", machine},
		{"machine", "stop", "--name", machine},
	} {
		if _, err = l.smolvm(ctx, log, nil, args...); err != nil {
			return "", err
		}
	}
	if _, err = l.smolvm(ctx, log, exportHelperEnv, "pack", "create", "--from-vm", machine, "-o", stub); err != nil {
		return "", err
	}
	path = filepath.Join(l.basePacksDir(), key+"-"+strconv.FormatInt(time.Now().Unix(), 10)+packFileExt)
	if err = os.Rename(stub+packFileExt, path); err != nil {
		return "", fmt.Errorf("store base pack: %w", err)
	}
	return path, nil
}

// unfinishedBase ends the name of a base pack being made, and of its stub.
const unfinishedBase = "-new"

// removeUnfinishedBases deletes what makeBasePack left of key's pack, or of every pack for key "*".
func (l *SmolvmLauncher) removeUnfinishedBases(key string) error {
	left, err := filepath.Glob(filepath.Join(l.basePacksDir(), key+unfinishedBase+"*"))
	if err != nil {
		return fmt.Errorf("list unfinished base packs: %w", err)
	}
	for _, path := range left {
		if rmErr := os.Remove(path); rmErr != nil {
			err = errors.Join(err, fmt.Errorf("delete unfinished base pack: %w", rmErr))
		}
	}
	return err
}

// rateLimited reports whether smolvm failed on a registry's 429, as its host fetch or the guest's crane words it.
func rateLimited(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "TOOMANYREQUESTS") || strings.Contains(msg, "returned 429") || strings.Contains(msg, "status code 429")
}

// pruneBasePacks deletes the base packs no build used within basePackTTL; one in use, or that it fails to delete, stays for
// the next prune. The caller holds the lock of held.
func (l *SmolvmLauncher) pruneBasePacks(ctx context.Context, held string) {
	entries, err := os.ReadDir(l.basePacksDir())
	if err != nil {
		l.cfg.Logger.WarnContext(ctx, "list base packs to prune", "error", err)
		return
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) != packFileExt {
			continue
		}
		if err := l.pruneBasePack(ctx, e, held); err != nil {
			l.cfg.Logger.WarnContext(ctx, "prune base pack", "pack", e.Name(), "error", err)
		}
	}
}

func (l *SmolvmLauncher) pruneBasePack(ctx context.Context, e os.DirEntry, held string) error {
	if key, _, _ := strings.Cut(e.Name(), "-"); key != held {
		// Never waits: two builds that prune would wait for each other's lock.
		unlock, ok := l.tryLockPack(basePackLock(key))
		if !ok {
			return nil
		}
		defer unlock()
	}
	path := filepath.Join(l.basePacksDir(), e.Name())
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		// Another build pruned it first.
		return nil
	}
	if err != nil {
		return fmt.Errorf("read base pack's last use: %w", err)
	}
	if time.Since(info.ModTime()) <= basePackTTL {
		return nil
	}
	return l.removePack(ctx, path)
}
