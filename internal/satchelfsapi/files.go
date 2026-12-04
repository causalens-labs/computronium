package satchelfsapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/causalens-labs/computronium/internal/satchelfsdb/gen"
)

// versionData is a new version: stored bytes under ID.
type versionData struct {
	ID     uuid.UUID
	Size   int64
	SHA256 string
}

// sumSize is the total bytes of vs.
func sumSize(vs []gen.Version) (n int64) {
	for _, v := range vs {
		n += v.Size
	}
	return n
}

// overCap returns the existing versions of file entry e that adding a version at now leaves over the group's cap.
func (w *wtx) overCap(ctx context.Context, e gen.Entry, now time.Time) ([]gen.Version, error) {
	rows, err := w.q.EntryVersions(ctx, e.ID)
	if err != nil {
		return nil, fmt.Errorf("list versions: %w", err)
	}
	ats := make([]time.Time, len(rows), len(rows)+1)
	for i, r := range rows {
		ats[i] = r.CreatedAt
	}
	var out []gen.Version
	for _, i := range thin(append(ats, now), int(w.g.BucketMaxVersions), now) {
		out = append(out, rows[i])
	}
	return out, nil
}

// addVersion appends a version to file entry e and deletes the versions in dropped, releasing their bytes after commit.
func (w *wtx) addVersion(ctx context.Context, e gen.Entry, v versionData, dropped []gen.Version) error {
	num := e.LatestNum + 1
	if _, err := w.q.InsertVersion(ctx, gen.InsertVersionParams{ID: v.ID, EntryID: e.ID, BucketID: w.b.ID, Num: num, Size: v.Size, Sha256: v.SHA256}); err != nil {
		return fmt.Errorf("insert version: %w", err)
	}
	// The old live latest becomes garbage; a deleted file's already is.
	if err := w.q.SupersedeVersion(ctx, gen.SupersedeVersionParams{EntryID: e.ID, Num: e.LatestNum}); err != nil {
		return fmt.Errorf("supersede version: %w", err)
	}
	ids := make([]uuid.UUID, len(dropped))
	for i, d := range dropped {
		ids[i] = d.ID
	}
	w.d.versions -= sumSize(dropped)
	if err := w.q.DeleteVersions(ctx, ids); err != nil {
		return fmt.Errorf("delete versions: %w", err)
	}
	w.drop = append(w.drop, ids...)
	// The old live latest becomes a non-latest version; a deleted file's is one already.
	if !e.Deleted {
		w.d.latest -= e.LatestSize
		w.d.versions += e.LatestSize
	}
	w.d.latest += v.Size
	return w.q.SetEntryLatest(ctx, gen.SetEntryLatestParams{ID: e.ID, LatestNum: num, LatestSize: v.Size, LatestSha256: v.SHA256, Deleted: false})
}

// cond is a conditional put: IfMatch is the hash the live file must have ("*": any live file), IfNoneMatch requires no live file.
type cond struct {
	IfMatch     string
	IfNoneMatch bool
}

// commit makes stored bytes the new latest version of the file at segs, refusing when any limit or condition breaks.
// A non-nil onto is the entry id the caller resolved earlier; the path must still lead to it.
func (s *server) commit(ctx context.Context, group, bucket string, segs []string, v versionData, c cond, onto uuid.UUID) (Entry, error) {
	var out gen.Entry
	err := s.write(ctx, group, bucket, func(w *wtx) error {
		// A write past max_version_bytes under any policy but refuse evicts garbage and runs once more.
		retry, err := w.commitOnce(ctx, segs, v, c, onto, true, &out)
		if retry && err == nil {
			_, err = w.commitOnce(ctx, segs, v, c, onto, false, &out)
		}
		return err
	})
	return entryView(strings.Join(segs, "/"), out), err
}

// commitOnce is one attempt of commit; with canEvict it evicts garbage instead of refusing max_version_bytes and asks for a retry.
func (w *wtx) commitOnce(ctx context.Context, segs []string, v versionData, c cond, onto uuid.UUID, canEvict bool, out *gen.Entry) (retry bool, err error) {
	g := w.g
	if v.Size > g.BucketMaxFileSize {
		return false, limitErr("max_file_size", fmt.Sprintf("file is %d bytes, the limit is %d", v.Size, g.BucketMaxFileSize))
	}
	if err = checkName(g, segs); err != nil {
		return false, err
	}
	e, n, err := w.walkNew(ctx, segs, uuid.Nil)
	if err != nil {
		return false, err
	}
	exists := n == len(segs)
	if onto != uuid.Nil && !exists {
		return false, notFound("path")
	}
	if onto != uuid.Nil && e.ID != onto {
		return false, conflict("the file at this path changed; retry")
	}
	if exists && e.IsDir {
		return false, conflict("a directory exists at this path")
	}
	live := exists && !e.Deleted
	if (c.IfNoneMatch && live) || (c.IfMatch != "" && (!live || (c.IfMatch != "*" && e.LatestSha256 != c.IfMatch))) {
		return false, huma.Error412PreconditionFailed("the file does not match the precondition")
	}
	var oldLive, freed int64
	var dropped []gen.Version
	newEntries := len(segs) - n
	if exists {
		newEntries = 0
		if e.Deleted {
			newEntries = 1
		}
	}
	if err = w.checkFiles(newEntries); err != nil {
		return false, err
	}
	if exists {
		if dropped, err = w.overCap(ctx, e, time.Now()); err != nil {
			return false, err
		}
		freed = sumSize(dropped)
	}
	if live {
		oldLive = e.LatestSize
	}
	if over := w.versionOvershoot(oldLive, freed); canEvict && over > 0 && w.g.Eviction != evictRefuse {
		// Thinning on the retry may free less than counted now, so evict as if it frees nothing.
		return true, w.evictGarbage(ctx, w.versionOvershoot(oldLive, 0))
	}
	if err = w.checkLimits(v.Size, oldLive, freed); err != nil {
		return false, err
	}
	if e.Deleted {
		w.d.files++
	}
	if !exists {
		if e, err = w.mkdirs(ctx, e, segs[n:len(segs)-1]); err != nil {
			return false, err
		}
		if e, err = w.q.InsertEntry(ctx, gen.InsertEntryParams{ID: uuid.Must(uuid.NewV7()), BucketID: w.b.ID, GroupID: w.g.ID, ParentID: &e.ID, Name: segs[len(segs)-1], IsDir: false}); err != nil {
			return false, fmt.Errorf("create file entry: %w", err)
		}
		w.d.files++
	}
	if err = w.addVersion(ctx, e, v, dropped); err != nil {
		return false, err
	}
	e.LatestNum, e.LatestSize, e.LatestSha256, e.Deleted, e.UpdatedAt = e.LatestNum+1, v.Size, v.SHA256, false, time.Now().UTC()
	e.UsedAt = e.UpdatedAt
	*out = e
	return false, w.logChange(ctx, Change{Op: "put", Path: strings.Join(segs, "/"), To: "", SHA256: v.SHA256, Size: v.Size, Version: e.LatestNum, ModifiedAt: time.Time{}})
}

// versionOvershoot is how far a write that replaces oldLive bytes of latest file and releases freed bytes
// pushes version storage past its limit; storage that does not grow never overshoots.
func (w *wtx) versionOvershoot(oldLive, freed int64) int64 {
	if oldLive <= freed {
		return 0
	}
	return max(0, w.b.VersionBytes+oldLive-freed-w.g.BucketMaxVersionBytes)
}

// checkLimits tests a write of size bytes that replaces oldLive bytes of latest file and releases freed bytes, against the counters.
func (w *wtx) checkLimits(size, oldLive, freed int64) error {
	b := w.b
	if latest := b.LatestBytes - oldLive + size; latest > w.g.BucketMaxLatestBytes {
		return limitErr("max_latest_bytes", fmt.Sprintf("latest files would reach %d bytes, the limit is %d", latest, w.g.BucketMaxLatestBytes))
	}
	// Version storage may already overshoot after deletes; overwrites that grow it are refused (or evict garbage under any policy but refuse).
	if versions := b.VersionBytes + oldLive - freed; versions > w.g.BucketMaxVersionBytes && versions > b.VersionBytes {
		return limitErr("max_version_bytes", fmt.Sprintf("version storage would reach %d bytes, the limit is %d", versions, w.g.BucketMaxVersionBytes))
	}
	// Soft: the group's stored bytes lag writes by up to one reconcile interval.
	if total := w.g.Bytes + size - freed; total > w.g.MaxBytes {
		return limitErr("max_bytes", fmt.Sprintf("group would reach %d bytes, the limit is %d", total, w.g.MaxBytes))
	}
	return nil
}

// duplicate stores a copy of src's bytes as the new latest version at dst.
func (s *server) duplicate(ctx context.Context, view *wtx, group, bucket string, src gen.Version, dst []string, onto uuid.UUID) (Entry, error) {
	f, err := s.backend.Open(ctx, view.key(src.ID))
	if errors.Is(err, fs.ErrNotExist) {
		return Entry{}, conflict("the version's bytes are gone")
	}
	if err != nil {
		return Entry{}, err
	}
	defer f.Close() //nolint:errcheck // read-only handle
	id := uuid.Must(uuid.NewV7())
	st, err := s.backend.Put(ctx, view.key(id), f)
	if err != nil {
		return Entry{}, err
	}
	out, err := s.commit(ctx, group, bucket, dst, versionData{ID: id, Size: st.Size, SHA256: st.SHA256}, cond{IfMatch: "", IfNoneMatch: false}, onto)
	s.releaseIfRejected(ctx, view.key(id), err)
	return out, err
}

// releaseIfRejected deletes uploaded bytes after a failed commit; unknown-outcome bytes are left for orphan cleanup.
func (s *server) releaseIfRejected(ctx context.Context, k Key, err error) {
	if err != nil && !errors.Is(err, errOutcomeUnknown) {
		s.release(ctx, k)
	}
}

// release deletes bytes that never became a version, even when the request was cancelled.
func (s *server) release(ctx context.Context, k Key) {
	if err := s.backend.Delete(context.WithoutCancel(ctx), k); err != nil {
		s.logger.WarnContext(ctx, "delete orphan bytes", "version", k.Version, "error", err)
	}
}

// writeJSON and writeError serve the raw file routes the way Huma serves the rest.
func (s *server) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		s.logger.Warn("write response", "error", err)
	}
}

func (s *server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	status, _ := errors.AsType[huma.StatusError](s.fail(r.Context(), err))
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status.GetStatus())
	if err = json.NewEncoder(w).Encode(status); err != nil {
		s.logger.Warn("write error response", "error", err)
	}
}

// putFile stores the request body as a new version; If-Match "<sha256>" or *, and If-None-Match *, make it conditional.
func (s *server) putFile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	group, bucket := r.PathValue("group"), r.PathValue("bucket")
	out, err := func() (Entry, error) {
		if err := s.access(ctx, r.Header.Get("Authorization"), group, bucket, true); err != nil {
			return Entry{}, err
		}
		segs, err := nonRoot(r.URL.Query().Get("path"))
		if err != nil {
			return Entry{}, err
		}
		view, err := s.view(ctx, group, bucket)
		if err != nil {
			return Entry{}, err
		}
		if err = checkName(view.g, segs); err != nil {
			return Entry{}, err
		}
		limit := view.g.BucketMaxFileSize
		if r.ContentLength > limit {
			return Entry{}, limitErr("max_file_size", fmt.Sprintf("file is %d bytes, the limit is %d", r.ContentLength, limit))
		}
		id := uuid.Must(uuid.NewV7())
		st, err := s.backend.Put(ctx, view.key(id), http.MaxBytesReader(w, r.Body, limit))
		if tooBig, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return Entry{}, limitErr("max_file_size", fmt.Sprintf("body exceeds the limit of %d bytes", tooBig.Limit))
		}
		if err != nil {
			return Entry{}, err
		}
		c := cond{IfMatch: strings.Trim(r.Header.Get("If-Match"), `"`), IfNoneMatch: r.Header.Get("If-None-Match") == "*"}
		out, err := s.commit(ctx, group, bucket, segs, versionData{ID: id, Size: st.Size, SHA256: st.SHA256}, c, uuid.Nil)
		s.releaseIfRejected(ctx, view.key(id), err)
		return out, err
	}()
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, out)
}

// getFile serves a version's bytes with Range support; ?version=N picks an older one, the ETag is the sha256.
// It marks the file used unless ?no_touch=true, at most once per touchEvery.
func (s *server) getFile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	group, bucket := r.PathValue("group"), r.PathValue("bucket")
	var key func(uuid.UUID) Key
	v, err := func() (gen.Version, error) {
		if err := s.access(ctx, r.Header.Get("Authorization"), group, bucket, false); err != nil {
			return gen.Version{}, err
		}
		segs, err := nonRoot(r.URL.Query().Get("path"))
		if err != nil {
			return gen.Version{}, err
		}
		view, err := s.view(ctx, group, bucket)
		if err != nil {
			return gen.Version{}, err
		}
		key = view.key
		e, err := view.find(ctx, segs)
		if err == nil && e.IsDir {
			err = invalid("path is a directory")
		}
		if err != nil {
			return gen.Version{}, err
		}
		num := e.LatestNum
		if raw := r.URL.Query().Get("version"); raw != "" {
			n, perr := strconv.ParseInt(raw, 10, 32)
			if perr != nil || n < 1 {
				return gen.Version{}, invalid("invalid version")
			}
			num = int32(n)
		} else if e.Deleted {
			return gen.Version{}, missing("file is deleted; ask for a version or restore it")
		}
		v, err := view.version(ctx, e.ID, num)
		if err == nil && r.URL.Query().Get("no_touch") != "true" {
			s.touchFile(ctx, e)
		}
		return v, err
	}()
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	f, err := s.backend.Open(ctx, key(v.ID))
	if errors.Is(err, fs.ErrNotExist) {
		// A concurrent write dropped the blob after the version row was read.
		s.writeError(w, r, notFound("version"))
		return
	}
	if err != nil {
		s.writeError(w, r, fmt.Errorf("open stored bytes: %w", err))
		return
	}
	defer f.Close() //nolint:errcheck // read-only handle
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("ETag", `"`+v.Sha256+`"`)
	w.Header().Set("X-Satchelfs-Version", strconv.Itoa(int(v.Num)))
	http.ServeContent(w, r, "", v.CreatedAt, f)
}

// touchEvery is how stale a file's used_at must be before a read refreshes it.
const touchEvery = time.Hour

// touchFile records a read of file e when its used_at is stale; a failure only costs eviction order, so it is logged.
func (s *server) touchFile(ctx context.Context, e gen.Entry) {
	// The pre-check only skips the round trip; TouchEntry compares on the DB clock.
	if e.Deleted || time.Since(e.UsedAt) < touchEvery {
		return
	}
	if err := s.q.TouchEntry(ctx, e.ID); err != nil {
		s.logger.WarnContext(ctx, "touch file", "entry", e.ID, "error", err)
	}
}

// version returns version num of an entry, or a 404.
func (w *wtx) version(ctx context.Context, entry uuid.UUID, num int32) (gen.Version, error) {
	v, err := w.q.GetVersion(ctx, gen.GetVersionParams{EntryID: entry, Num: num})
	if errors.Is(err, pgx.ErrNoRows) {
		return v, notFound("version")
	}
	return v, err
}

type copyIn = moveIn

func (s *server) copyFile(ctx context.Context, in *copyIn) (*entryOut, error) {
	from, err := nonRoot(in.Body.From)
	if err != nil {
		return nil, err
	}
	to, err := nonRoot(in.Body.To)
	if err != nil {
		return nil, err
	}
	view, err := s.view(ctx, in.Group, in.Bucket)
	if err != nil {
		return nil, err
	}
	src, err := view.live(ctx, from)
	if err == nil && src.IsDir {
		err = invalid("only files can be copied")
	}
	var v gen.Version
	if err == nil {
		v, err = view.version(ctx, src.ID, src.LatestNum)
	}
	if err != nil {
		return nil, err
	}
	out, err := s.duplicate(ctx, view, in.Group, in.Bucket, v, to, uuid.Nil)
	if err != nil {
		return nil, err
	}
	return &entryOut{out}, nil
}

type restoreIn struct {
	BucketIn
	Body struct {
		Path    string `json:"path"`
		Version *int32 `json:"version,omitempty" minimum:"1" doc:"Default: the newest version"`
	}
}

// restoreFile makes an older version the new latest, which also undeletes a deleted file.
func (s *server) restoreFile(ctx context.Context, in *restoreIn) (*entryOut, error) {
	segs, err := nonRoot(in.Body.Path)
	if err != nil {
		return nil, err
	}
	view, err := s.view(ctx, in.Group, in.Bucket)
	if err != nil {
		return nil, err
	}
	e, err := view.find(ctx, segs)
	if err == nil && e.IsDir {
		err = invalid("path is a directory")
	}
	var v gen.Version
	switch {
	case err != nil:
	case in.Body.Version != nil:
		v, err = view.version(ctx, e.ID, *in.Body.Version)
	default:
		v, err = view.version(ctx, e.ID, e.LatestNum)
	}
	if err != nil {
		return nil, err
	}
	out, err := s.duplicate(ctx, view, in.Group, in.Bucket, v, segs, e.ID)
	if err != nil {
		return nil, err
	}
	return &entryOut{out}, nil
}

// VersionInfo describes one version of a file.
type VersionInfo struct {
	Version   int32     `json:"version"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type listVersionsIn struct {
	PathIn
	PageIn
}

func (s *server) listVersions(ctx context.Context, in *listVersionsIn) (*pageOut[VersionInfo], error) {
	segs, err := nonRoot(in.Path)
	if err != nil {
		return nil, err
	}
	before := int32(math.MaxInt32)
	if in.Cursor != "" {
		n, perr := strconv.ParseInt(in.Cursor, 10, 32)
		if perr != nil {
			return nil, invalid("invalid cursor")
		}
		before = int32(n)
	}
	view, err := s.view(ctx, in.Group, in.Bucket)
	if err != nil {
		return nil, err
	}
	e, err := view.find(ctx, segs)
	if err == nil && e.IsDir {
		err = invalid("path is a directory")
	}
	if err != nil {
		return nil, err
	}
	rows, err := view.q.ListVersions(ctx, gen.ListVersionsParams{EntryID: e.ID, BeforeNum: before, PageLimit: in.Limit + 1})
	if err != nil {
		return nil, fmt.Errorf("list versions: %w", err)
	}
	return listPage(rows, in.Limit, func(v gen.Version) string { return strconv.Itoa(int(v.Num)) }, func(v gen.Version) VersionInfo {
		return VersionInfo{Version: v.Num, Size: v.Size, SHA256: v.Sha256, CreatedAt: v.CreatedAt}
	}), nil
}
