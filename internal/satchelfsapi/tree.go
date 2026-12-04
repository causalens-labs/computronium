package satchelfsapi

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/causalens-labs/computronium/internal/satchelfsdb/gen"
)

// wtx is a bucket in one request: its group limits, root entry and, for writes, the transaction and bytes to delete after commit.
type wtx struct {
	q    *gen.Queries
	g    gen.BucketGroup
	b    gen.Bucket
	root gen.Entry
	drop []uuid.UUID
	// d accumulates this write's change to the bucket counters.
	d usage
}

// usage is a bucket's counters, or a change to them.
type usage struct{ latest, versions, files int64 }

// key addresses a version of this bucket's bytes.
func (w *wtx) key(version uuid.UUID) Key { return Key{Group: w.g.ID, Bucket: w.b.ID, Version: version} }

func notFound(what string) error { return missing("no such " + what) }

// load fills the group, bucket and root through q; a missing group or bucket is a 404.
func (w *wtx) load(ctx context.Context, group, bucket string, lock bool) error {
	g, err := w.q.GetGroup(ctx, group)
	if err != nil {
		return found(err, "group")
	}
	// Writers lock only the bucket row, which serializes them and makes its counters exact; group limits are read unlocked.
	var b gen.Bucket
	if lock {
		b, err = w.q.GetBucketForUpdate(ctx, gen.GetBucketForUpdateParams{GroupID: g.ID, Name: bucket})
	} else {
		b, err = w.q.GetBucket(ctx, gen.GetBucketParams{GroupID: g.ID, Name: bucket})
	}
	if err != nil {
		return found(err, "bucket")
	}
	root, err := w.q.GetRoot(ctx, b.ID)
	if err != nil {
		return err
	}
	w.g, w.b, w.root = g, b, root
	return nil
}

// view opens the bucket for reading.
func (s *server) view(ctx context.Context, group, bucket string) (*wtx, error) {
	w := new(wtx)
	w.q = s.q
	if err := w.load(ctx, group, bucket, false); err != nil {
		return nil, err
	}
	return w, nil
}

// write runs fn in a transaction holding the bucket lock, applies the counter changes fn made,
// then deletes the bytes fn released once it committed.
func (s *server) write(ctx context.Context, group, bucket string, fn func(*wtx) error) error {
	return s.writeGrouped(ctx, group, bucket, false, fn)
}

// writeGrouped is write that first takes the group lock when asked (group, then bucket, is the lock order).
func (s *server) writeGrouped(ctx context.Context, group, bucket string, lockGroup bool, fn func(*wtx) error) error {
	w := new(wtx)
	err := inTx(ctx, s.pool, func(tx pgx.Tx) error {
		w.q = s.q.WithTx(tx)
		if lockGroup {
			if _, err := lockGroupByName(ctx, w.q, group); err != nil {
				return err
			}
		}
		if err := w.load(ctx, group, bucket, true); err != nil {
			return err
		}
		if err := fn(w); err != nil {
			return err
		}
		return w.q.AddBucketUsage(ctx, gen.AddBucketUsageParams{ID: w.b.ID, LatestBytes: w.d.latest, VersionBytes: w.d.versions, Files: w.d.files})
	})
	if err != nil {
		return err
	}
	for _, id := range w.drop {
		if err := s.backend.Delete(context.WithoutCancel(ctx), w.key(id)); err != nil {
			s.logger.WarnContext(ctx, "delete released bytes", "version", id, "error", err)
		}
	}
	return nil
}

// walk follows segs from the root and returns the deepest existing entry and how many segments it covers.
func (w *wtx) walk(ctx context.Context, segs []string) (gen.Entry, int, error) {
	e := w.root
	for i, name := range segs {
		if !e.IsDir {
			return e, i, conflict(fmt.Sprintf("%q is a file, not a directory", strings.Join(segs[:i], "/")))
		}
		child, err := w.q.GetChild(ctx, gen.GetChildParams{ParentID: &e.ID, Name: name})
		if errors.Is(err, pgx.ErrNoRows) {
			return e, i, nil
		}
		if err != nil {
			return e, i, err
		}
		e = child
	}
	return e, len(segs), nil
}

// walkNew is walk for a write that creates below segs: a deleted file in the way is removed, as if absent,
// and a live sibling whose name differs only in ASCII case is refused unless it is self, the entry being renamed.
func (w *wtx) walkNew(ctx context.Context, segs []string, self uuid.UUID) (gen.Entry, int, error) {
	e, n, err := w.walk(ctx, segs)
	if err != nil && !e.IsDir && e.Deleted {
		if err = w.remove(ctx, e); err != nil {
			return e, n, err
		}
		return w.walkNew(ctx, segs, self)
	}
	if err != nil || n == len(segs) {
		return e, n, err
	}
	other, err := w.q.GetChildFolded(ctx, gen.GetChildFoldedParams{ParentID: &e.ID, Name: segs[n]})
	switch {
	case errors.Is(err, pgx.ErrNoRows) || (other.ID == self && n == len(segs)-1):
		return e, n, nil
	case err != nil:
		return e, n, err
	case !other.IsDir && other.Deleted:
		if err = w.remove(ctx, other); err != nil {
			return e, n, err
		}
		return e, n, nil
	}
	return e, n, conflict(fmt.Sprintf("%q differs only in case from existing %q", segs[n], other.Name))
}

// remove deletes an entry with its subtree and all versions, adjusting counters and releasing bytes after commit.
func (w *wtx) remove(ctx context.Context, e gen.Entry) error {
	gone, err := w.q.SubtreeUsage(ctx, e.ID)
	if err != nil {
		return err
	}
	ids, err := w.q.SubtreeVersionIDs(ctx, e.ID)
	if err != nil {
		return err
	}
	w.d.latest -= gone.LatestBytes
	w.d.versions -= gone.VersionBytes
	w.d.files -= gone.Files
	w.drop = append(w.drop, ids...)
	return w.q.DeleteEntry(ctx, e.ID)
}

// find returns the entry at segs, or a 404; a deleted file is still found.
func (w *wtx) find(ctx context.Context, segs []string) (gen.Entry, error) {
	e, n, err := w.walk(ctx, segs)
	if err == nil && n < len(segs) {
		err = notFound("path")
	}
	return e, err
}

// live is find that treats a deleted file as missing.
func (w *wtx) live(ctx context.Context, segs []string) (gen.Entry, error) {
	e, err := w.find(ctx, segs)
	if err == nil && !e.IsDir && e.Deleted {
		err = notFound("path")
	}
	return e, err
}

// mkdirs creates the directories names below parent and returns the deepest one.
func (w *wtx) mkdirs(ctx context.Context, parent gen.Entry, names []string) (gen.Entry, error) {
	for _, name := range names {
		var err error
		if parent, err = w.q.InsertEntry(ctx, gen.InsertEntryParams{
			ID: uuid.Must(uuid.NewV7()), BucketID: w.b.ID, GroupID: w.g.ID, ParentID: &parent.ID, Name: name, IsDir: true,
		}); err != nil {
			return parent, fmt.Errorf("create directory %q: %w", name, err)
		}
		w.d.files++
	}
	return parent, nil
}

// checkFiles refuses when add more entries would pass max_files.
func (w *wtx) checkFiles(add int) error {
	if w.b.Files+int64(add) > int64(w.g.BucketMaxFiles) {
		return limitErr("max_files", fmt.Sprintf("bucket has %d of %d entries, %d more needed", w.b.Files, w.g.BucketMaxFiles, add))
	}
	return nil
}

// Entry is a file or directory; a deleted file keeps its versions.
type Entry struct {
	Path       string     `json:"path"`
	Type       string     `json:"type" enum:"file,dir"`
	Size       int64      `json:"size"`
	SHA256     string     `json:"sha256,omitempty"`
	Version    int32      `json:"version" doc:"Number of the latest version; 0 for directories"`
	Deleted    bool       `json:"deleted"`
	ModifiedAt time.Time  `json:"modified_at"`
	UsedAt     *time.Time `json:"used_at,omitempty" doc:"Files only: the last write, or the last read when it came over an hour after the previous use; lru eviction deletes the oldest first"`
}

func entryView(path string, e gen.Entry) Entry {
	v := Entry{Path: path, Type: "file", Size: e.LatestSize, SHA256: e.LatestSha256, Version: e.LatestNum, Deleted: e.Deleted, ModifiedAt: e.UpdatedAt, UsedAt: &e.UsedAt}
	if e.IsDir {
		v.Type, v.UsedAt = "dir", nil
	}
	return v
}

func joinPath(segs []string, name string) string {
	return strings.Join(append(append([]string(nil), segs...), name), "/")
}

// PathIn addresses a path inside a bucket.
type PathIn struct {
	BucketIn
	Path string `query:"path" doc:"Path inside the bucket, without a leading slash"`
}

type entryOut struct{ Body Entry }

func (s *server) statEntry(ctx context.Context, in *PathIn) (*entryOut, error) {
	segs, err := splitPath(in.Path)
	if err != nil {
		return nil, err
	}
	w, err := s.view(ctx, in.Group, in.Bucket)
	if err != nil {
		return nil, err
	}
	e, err := w.find(ctx, segs)
	if err != nil {
		return nil, err
	}
	return &entryOut{entryView(strings.Join(segs, "/"), e)}, nil
}

// entryCursor is the opaque keyset position of a listing: a kind byte (d or f) then the name, base64url encoded.
func entryCursor(e gen.Entry) string {
	kind := "f"
	if e.IsDir {
		kind = "d"
	}
	return base64.RawURLEncoding.EncodeToString([]byte(kind + e.Name))
}

func decodeEntryCursor(c string) (isFile bool, name string, err error) {
	if c == "" {
		return false, "", nil
	}
	raw, derr := base64.RawURLEncoding.DecodeString(c)
	if derr != nil || len(raw) < 2 || (raw[0] != 'd' && raw[0] != 'f') {
		return false, "", invalid("malformed cursor")
	}
	return raw[0] == 'f', string(raw[1:]), nil
}

type listEntriesIn struct {
	PathIn
	PageIn
	IncludeDeleted bool `query:"include_deleted" doc:"Also list deleted files"`
}

func (s *server) listEntries(ctx context.Context, in *listEntriesIn) (*pageOut[Entry], error) {
	segs, err := splitPath(in.Path)
	if err != nil {
		return nil, err
	}
	w, err := s.view(ctx, in.Group, in.Bucket)
	if err != nil {
		return nil, err
	}
	dir, err := w.find(ctx, segs)
	if err == nil && !dir.IsDir {
		err = invalid("path is a file, not a directory")
	}
	if err != nil {
		return nil, err
	}
	afterIsFile, afterName, err := decodeEntryCursor(in.Cursor)
	if err != nil {
		return nil, err
	}
	rows, err := w.q.ListChildren(ctx, gen.ListChildrenParams{ParentID: &dir.ID, AfterIsFile: afterIsFile, AfterName: afterName, IncludeDeleted: in.IncludeDeleted, PageLimit: in.Limit + 1})
	if err != nil {
		return nil, fmt.Errorf("list entries: %w", err)
	}
	return listPage(rows, in.Limit, entryCursor, func(e gen.Entry) Entry { return entryView(joinPath(segs, e.Name), e) }), nil
}

type makeDirIn struct {
	BucketIn
	Body struct {
		Path string `json:"path" doc:"Directory to create, with any missing parents; a sibling differing only in ASCII case is a conflict"`
	}
}

func (s *server) makeDir(ctx context.Context, in *makeDirIn) (*entryOut, error) {
	segs, err := nonRoot(in.Body.Path)
	if err != nil {
		return nil, err
	}
	var out gen.Entry
	werr := s.write(ctx, in.Group, in.Bucket, func(w *wtx) error {
		e, n, err := w.walkNew(ctx, segs, uuid.Nil)
		if err == nil && n == len(segs) && e.Deleted && !e.IsDir {
			if err = w.remove(ctx, e); err == nil {
				e, n, err = w.walk(ctx, segs)
			}
		}
		if err != nil {
			return err
		}
		if n == len(segs) {
			if !e.IsDir {
				return conflict("a file exists at this path")
			}
			out = e
			return nil
		}
		if err = checkName(w.g, segs); err != nil {
			return err
		}
		if err = w.checkFiles(len(segs) - n); err != nil {
			return err
		}
		if out, err = w.mkdirs(ctx, e, segs[n:]); err != nil {
			return err
		}
		return w.logChange(ctx, Change{Op: "mkdir", Path: strings.Join(segs, "/"), To: "", SHA256: "", Size: 0, Version: 0, ModifiedAt: time.Time{}})
	})
	if werr != nil {
		return nil, werr
	}
	return &entryOut{entryView(strings.Join(segs, "/"), out)}, nil
}

// deleteEntry hides a file and moves its latest into version storage, or removes a directory holding no live entries (its deleted files go with it).
func (s *server) deleteEntry(ctx context.Context, in *PathIn) (*struct{}, error) {
	segs, err := nonRoot(in.Path)
	if err != nil {
		return nil, err
	}
	werr := s.write(ctx, in.Group, in.Bucket, func(w *wtx) error {
		e, err := w.live(ctx, segs)
		if err == nil {
			err = w.logChange(ctx, Change{Op: "delete", Path: strings.Join(segs, "/"), To: "", SHA256: "", Size: 0, Version: 0, ModifiedAt: time.Time{}})
		}
		if err != nil {
			return err
		}
		if e.IsDir {
			n, err := w.q.CountLiveChildren(ctx, &e.ID)
			if err != nil {
				return err
			}
			if n > 0 {
				return conflict("directory is not empty")
			}
			dead, err := w.q.DeletedChildren(ctx, &e.ID)
			if err != nil {
				return err
			}
			for _, d := range dead {
				if err = w.remove(ctx, d); err != nil {
					return err
				}
			}
			w.d.files--
			return w.q.DeleteEntry(ctx, e.ID)
		}
		w.d.files--
		w.d.latest -= e.LatestSize
		w.d.versions += e.LatestSize
		if serr := w.q.SupersedeVersion(ctx, gen.SupersedeVersionParams{EntryID: e.ID, Num: e.LatestNum}); serr != nil {
			return serr
		}
		return w.q.SetEntryLatest(ctx, gen.SetEntryLatestParams{ID: e.ID, LatestNum: e.LatestNum, LatestSize: e.LatestSize, LatestSha256: e.LatestSha256, Deleted: true})
	})
	return nil, werr
}

// renameEntry moves a file or directory by changing one entry's parent and name; bytes and history stay put.
func (s *server) renameEntry(ctx context.Context, in *renameIn) (*entryOut, error) {
	from, err := nonRoot(in.Body.From)
	if err != nil {
		return nil, err
	}
	to, err := nonRoot(in.Body.To)
	if err != nil {
		return nil, err
	}
	var moved gen.Entry
	werr := s.write(ctx, in.Group, in.Bucket, func(w *wtx) error {
		src, err := w.live(ctx, from)
		if err != nil {
			return err
		}
		parent, n, err := w.walkNew(ctx, to, src.ID)
		if err != nil {
			return err
		}
		var replaced *gen.Entry
		if n == len(to) {
			d := parent
			switch {
			case d.ID == src.ID:
				return conflict("destination is the source")
			case d.IsDir:
				return conflict("destination is a directory")
			case !d.Deleted && (!in.Body.Overwrite || src.IsDir):
				return conflict("destination exists; overwrite replaces a file")
			}
			replaced = &d
			if parent, _, err = w.walk(ctx, to[:len(to)-1]); err != nil {
				return err
			}
			n = len(to) - 1
		}
		if err = checkName(w.g, to); err != nil {
			return err
		}
		inside, err := w.q.IsDescendant(ctx, gen.IsDescendantParams{Ancestor: src.ID, Candidate: parent.ID})
		if err != nil {
			return err
		}
		if inside {
			return invalid("cannot move a directory into itself")
		}
		height, err := w.q.SubtreeHeight(ctx, src.ID)
		if err != nil {
			return err
		}
		if depth := len(to) + int(height); depth > int(w.g.BucketMaxDepth) {
			return limitErr("max_depth", fmt.Sprintf("destination would nest %d levels, the limit is %d", depth, w.g.BucketMaxDepth))
		}
		if err = w.checkFiles(len(to) - 1 - n); err != nil {
			return err
		}
		if parent, err = w.mkdirs(ctx, parent, to[n:len(to)-1]); err != nil {
			return err
		}
		if replaced != nil {
			if err = w.remove(ctx, *replaced); err != nil {
				return err
			}
		}
		if err = w.q.MoveEntry(ctx, gen.MoveEntryParams{ID: src.ID, ParentID: &parent.ID, Name: to[len(to)-1]}); err != nil {
			return err
		}
		if err = w.logChange(ctx, Change{Op: "rename", Path: strings.Join(from, "/"), To: strings.Join(to, "/"), SHA256: "", Size: 0, Version: 0, ModifiedAt: time.Time{}}); err != nil {
			return err
		}
		moved = src
		return nil
	})
	if werr != nil {
		return nil, werr
	}
	return &entryOut{entryView(strings.Join(to, "/"), moved)}, nil
}

type moveIn struct {
	BucketIn
	Body struct {
		From string `json:"from"`
		To   string `json:"to" doc:"Must not exist, even differing only in ASCII case, or be deleted; missing parent directories are created"`
	}
}

type renameIn struct {
	BucketIn
	Body struct {
		From      string `json:"from"`
		To        string `json:"to" doc:"A deleted file here is replaced; a live sibling differing only in ASCII case is a conflict unless it is the source; missing parent directories are created"`
		Overwrite bool   `json:"overwrite,omitempty" doc:"Also replace a live file, dropping its history; directories are never replaced"`
	}
}
