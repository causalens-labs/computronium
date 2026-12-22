package satchelfsapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/google/uuid"
)

// Stored describes bytes a backend has fully stored.
type Stored struct {
	Size   int64
	SHA256 string
}

// Key addresses one version's bytes; ids, not names, so renames never move bytes.
type Key struct{ Group, Bucket, Version uuid.UUID }

// Backend stores version bytes by key; the metadata in PostgreSQL decides which keys are live.
type Backend interface {
	// Put stores r under k and returns its size and hash; nothing is visible under k unless Put succeeds.
	Put(ctx context.Context, k Key, r io.Reader) (Stored, error)
	// Open returns the bytes stored under k, or an error wrapping fs.ErrNotExist.
	Open(ctx context.Context, k Key) (io.ReadSeekCloser, error)
	// Delete removes k's bytes; a missing key is not an error.
	Delete(ctx context.Context, k Key) error
	// RemoveEmpty drops leftover empty containers of a bucket, or of the group when bucket is uuid.Nil.
	RemoveEmpty(ctx context.Context, group, bucket uuid.UUID) error
}

// LocalBackend keeps each version as <group>/<bucket>/<shard>/<version> under a directory.
type LocalBackend struct{ root *os.Root }

// NewLocalBackend creates dir if needed; the root keeps every access inside it.
func NewLocalBackend(dir string) (*LocalBackend, error) {
	// tmp lives beside the group dirs so the publishing Rename stays on one filesystem.
	if err := os.MkdirAll(filepath.Join(dir, "tmp"), 0o750); err != nil {
		return nil, fmt.Errorf("create backend dir: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open backend dir: %w", err)
	}
	return &LocalBackend{root: root}, nil
}

// path shards by the random tail of the version id, since UUIDv7 prefixes are time-ordered.
func (b *LocalBackend) path(k Key) (dir, file string) {
	s := k.Version.String()
	dir = filepath.Join(k.Group.String(), k.Bucket.String(), s[34:])
	return dir, filepath.Join(dir, s)
}

// Close releases the directory handle.
func (b *LocalBackend) Close() error {
	if err := b.root.Close(); err != nil {
		return fmt.Errorf("close backend dir: %w", err)
	}
	return nil
}

// syncDir fsyncs a directory so its entries survive a crash. Windows cannot flush a directory, and NTFS journals
// its entries itself.
func (b *LocalBackend) syncDir(name string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := b.root.Open(name)
	if err != nil {
		return fmt.Errorf("open dir: %w", err)
	}
	return errors.Join(d.Sync(), d.Close())
}

// Put writes to a temp file and renames it into place, so a partial upload is never readable.
func (b *LocalBackend) Put(_ context.Context, k Key, r io.Reader) (_ Stored, err error) {
	tmpName := filepath.Join("tmp", k.Version.String())
	tmp, err := b.root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return Stored{}, fmt.Errorf("create temp file: %w", err)
	}
	closed := false
	defer func() {
		if err != nil {
			if !closed {
				err = errors.Join(err, tmp.Close())
			}
			err = errors.Join(err, b.root.Remove(tmpName))
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), r)
	if err != nil {
		return Stored{}, fmt.Errorf("write upload: %w", err)
	}
	if err = tmp.Sync(); err != nil {
		return Stored{}, fmt.Errorf("sync upload: %w", err)
	}
	closed = true
	if err = tmp.Close(); err != nil {
		return Stored{}, fmt.Errorf("close upload: %w", err)
	}
	if err = b.publish(tmpName, k); err != nil {
		return Stored{}, err
	}
	return Stored{Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// publish renames tmpName to k's path and fsyncs the directory entries it created or changed.
func (b *LocalBackend) publish(tmpName string, k Key) error {
	shard, file := b.path(k)
	// A concurrent RemoveEmpty may delete the shard dir between MkdirAll and Rename, so retry once.
	for attempt := 0; ; attempt++ {
		_, statErr := b.root.Stat(shard)
		if err := b.root.MkdirAll(shard, 0o750); err != nil {
			return fmt.Errorf("create shard dir: %w", err)
		}
		err := b.root.Rename(tmpName, file)
		if errors.Is(err, fs.ErrNotExist) && attempt == 0 {
			continue
		}
		if err != nil {
			return fmt.Errorf("publish upload: %w", err)
		}
		dirs := []string{shard}
		if statErr != nil {
			// MkdirAll created some parents; syncing each ancestor up to the root is cheap and exact enough.
			dirs = append(dirs, filepath.Dir(shard), filepath.Dir(filepath.Dir(shard)), ".")
		}
		for _, d := range dirs {
			if err = b.syncDir(d); err != nil {
				return fmt.Errorf("sync dir %q: %w", d, err)
			}
		}
		return nil
	}
}

// Open implements Backend.
func (b *LocalBackend) Open(_ context.Context, k Key) (io.ReadSeekCloser, error) {
	_, file := b.path(k)
	f, err := b.root.Open(file)
	if err != nil {
		return nil, fmt.Errorf("open version %s: %w", k.Version, err)
	}
	return f, nil
}

// Delete implements Backend.
func (b *LocalBackend) Delete(_ context.Context, k Key) error {
	_, file := b.path(k)
	if err := b.root.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("delete version %s: %w", k.Version, err)
	}
	return nil
}

// RemoveEmpty implements Backend; non-empty directories are left alone.
func (b *LocalBackend) RemoveEmpty(_ context.Context, group, bucket uuid.UUID) error {
	dir := group.String()
	if bucket != uuid.Nil {
		dir = filepath.Join(dir, bucket.String())
		shards, err := fs.ReadDir(b.root.FS(), dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("list bucket dir: %w", err)
		}
		for _, sh := range shards {
			_ = b.root.Remove(filepath.Join(dir, sh.Name())) //nolint:errcheck // fails while the shard has bytes
		}
	}
	if err := b.root.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) && !isNotEmpty(err) {
		return fmt.Errorf("remove %s: %w", dir, err)
	}
	return nil
}

func isNotEmpty(err error) bool { return errors.Is(err, syscall.ENOTEMPTY) }
