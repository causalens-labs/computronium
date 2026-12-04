package satchelfsclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Client calls one satchelfs_service with an admin credential or bucket token.
type Client struct {
	http    *http.Client
	baseURL string
	token   string
}

// New returns a client for the service at baseURL; httpClient comes from webclient.New.
func New(httpClient *http.Client, baseURL, token string) *Client {
	return &Client{http: httpClient, baseURL: strings.TrimRight(baseURL, "/"), token: token}
}

// StatusError is a non-2xx response with its decoded problem body, if any.
type StatusError struct {
	Code    int
	Problem ErrorModel
}

func (e *StatusError) Error() string {
	var msg strings.Builder
	msg.WriteString("satchelfs_service returned " + strconv.Itoa(e.Code) + " " + http.StatusText(e.Code))
	if e.Problem.Detail != nil && *e.Problem.Detail != "" {
		msg.WriteString(": " + *e.Problem.Detail)
	}
	if e.Problem.Errors != nil {
		for _, d := range *e.Problem.Errors {
			if d.Message != nil && d.Location != nil {
				msg.WriteString("; " + *d.Location + ": " + *d.Message)
			}
		}
	}
	return msg.String()
}

// Limit names the violated limit (e.g. "max_files") of a 409 response, or "".
func (e *StatusError) Limit() string {
	if e.Code != http.StatusConflict || e.Problem.Errors == nil {
		return ""
	}
	for _, d := range *e.Problem.Errors {
		if d.Location != nil {
			if name, ok := strings.CutPrefix(*d.Location, "limit."); ok {
				return name
			}
		}
	}
	return ""
}

// PreconditionFailed reports a 412: the file's hash did not match If-Match, or it exists under If-None-Match.
func PreconditionFailed(err error) bool {
	se, ok := errors.AsType[*StatusError](err)
	return ok && se.Code == http.StatusPreconditionFailed
}

// CursorExpired reports a 410 from Changes: the feed no longer reaches back to the cursor, so the bucket must be listed again.
func CursorExpired(err error) bool {
	se, ok := errors.AsType[*StatusError](err)
	return ok && se.Code == http.StatusGone
}

// Page is a window of a list: Limit 0 means the server default, an empty Cursor the first page.
type Page struct {
	Cursor string
	Limit  int
}

func (p Page) query(q url.Values) url.Values {
	if q == nil {
		q = url.Values{}
	}
	if p.Cursor != "" {
		q.Set("cursor", p.Cursor)
	}
	if p.Limit > 0 {
		q.Set("limit", strconv.Itoa(p.Limit))
	}
	return q
}

// Admin operations.

// ListAdmins lists admins (GET /api/admins).
func (c *Client) ListAdmins(ctx context.Context) (AdminList, error) {
	return do[AdminList](ctx, c, http.MethodGet, "/api/admins", nil, nil)
}

// CreateAdmin creates an admin; the credential is returned once.
func (c *Client) CreateAdmin(ctx context.Context, name string) (NewAdmin, error) {
	return do[NewAdmin](ctx, c, http.MethodPost, "/api/admins", nil, CreateAdminInBody{Name: name})
}

// DeleteAdmin deletes an admin.
func (c *Client) DeleteAdmin(ctx context.Context, id string) error {
	_, err := do[struct{}](ctx, c, http.MethodDelete, "/api/admins/"+url.PathEscape(id), nil, nil)
	return err
}

// Groups.

// ListGroups lists one page of groups.
func (c *Client) ListGroups(ctx context.Context, p Page) (PageGroup, error) {
	return do[PageGroup](ctx, c, http.MethodGet, "/api/groups", p.query(nil), nil)
}

// CreateGroup creates a bucket group.
func (c *Client) CreateGroup(ctx context.Context, in CreateGroupInBody) (Group, error) {
	return do[Group](ctx, c, http.MethodPost, "/api/groups", nil, in)
}

// GetGroup returns one group with its limits; any token of the group may read it.
func (c *Client) GetGroup(ctx context.Context, group string) (Group, error) {
	return do[Group](ctx, c, http.MethodGet, groupPath(group), nil, nil)
}

// PatchGroup changes limits and name rules; omitted fields are kept.
func (c *Client) PatchGroup(ctx context.Context, group string, in PatchGroupInBody) (Group, error) {
	return do[Group](ctx, c, http.MethodPatch, groupPath(group), nil, in)
}

// DeleteGroup deletes an empty group.
func (c *Client) DeleteGroup(ctx context.Context, group string) error {
	_, err := do[struct{}](ctx, c, http.MethodDelete, groupPath(group), nil, nil)
	return err
}

// GetGroupUsage returns a group's total bytes and bucket count.
func (c *Client) GetGroupUsage(ctx context.Context, group string) (GroupUsage, error) {
	return do[GroupUsage](ctx, c, http.MethodGet, groupPath(group)+"/usage", nil, nil)
}

// ListTokens lists one page of a group's tokens.
func (c *Client) ListTokens(ctx context.Context, group string, p Page) (PageTokenInfo, error) {
	return do[PageTokenInfo](ctx, c, http.MethodGet, groupPath(group)+"/tokens", p.query(nil), nil)
}

// Buckets.

// ListBuckets lists one page of a group's buckets.
func (c *Client) ListBuckets(ctx context.Context, group string, p Page) (PageBucket, error) {
	return do[PageBucket](ctx, c, http.MethodGet, groupPath(group)+"/buckets", p.query(nil), nil)
}

// CreateBucket creates a bucket.
func (c *Client) CreateBucket(ctx context.Context, group, name string) (Bucket, error) {
	return do[Bucket](ctx, c, http.MethodPost, groupPath(group)+"/buckets", nil, CreateBucketInBody{Name: name})
}

// DeleteBucket deletes an empty bucket.
func (c *Client) DeleteBucket(ctx context.Context, group, bucket string) error {
	_, err := do[struct{}](ctx, c, http.MethodDelete, bucketPath(group, bucket), nil, nil)
	return err
}

// GetBucketUsage returns a bucket's latest bytes, version bytes and file count.
func (c *Client) GetBucketUsage(ctx context.Context, group, bucket string) (BucketUsage, error) {
	return do[BucketUsage](ctx, c, http.MethodGet, bucketPath(group, bucket)+"/usage", nil, nil)
}

// Entries.

// ListEntries lists a directory; includeDeleted also returns deleted files.
func (c *Client) ListEntries(ctx context.Context, group, bucket, dir string, includeDeleted bool, p Page) (PageEntry, error) {
	q := url.Values{"path": {dir}}
	if includeDeleted {
		q.Set("include_deleted", "true")
	}
	return do[PageEntry](ctx, c, http.MethodGet, bucketPath(group, bucket)+"/entries", p.query(q), nil)
}

// Changes returns the bucket's changes after cursor, in order; an empty cursor returns none and the current cursor.
func (c *Client) Changes(ctx context.Context, group, bucket, cursor string) (ChangesOutBody, error) {
	return do[ChangesOutBody](ctx, c, http.MethodGet, bucketPath(group, bucket)+"/changes", url.Values{"cursor": {cursor}}, nil)
}

// GetEntry returns one entry's metadata.
func (c *Client) GetEntry(ctx context.Context, group, bucket, path string) (Entry, error) {
	return do[Entry](ctx, c, http.MethodGet, bucketPath(group, bucket)+"/entry", url.Values{"path": {path}}, nil)
}

// DeleteEntry deletes a file (keeping its versions) or an empty directory.
func (c *Client) DeleteEntry(ctx context.Context, group, bucket, path string) error {
	_, err := do[struct{}](ctx, c, http.MethodDelete, bucketPath(group, bucket)+"/entry", url.Values{"path": {path}}, nil)
	return err
}

// MakeDir creates a directory.
func (c *Client) MakeDir(ctx context.Context, group, bucket, path string) (Entry, error) {
	return do[Entry](ctx, c, http.MethodPost, bucketPath(group, bucket)+"/dirs", nil, MakeDirInBody{Path: path})
}

// Rename renames a file or directory atomically; its history follows. A deleted file at to is replaced, a live one only with overwrite.
func (c *Client) Rename(ctx context.Context, group, bucket, from, to string, overwrite bool) (Entry, error) {
	return do[Entry](ctx, c, http.MethodPost, bucketPath(group, bucket)+"/rename", nil, RenameInBody{From: from, To: to, Overwrite: &overwrite})
}

// Copy stores a copy of a file as a new version at the destination.
func (c *Client) Copy(ctx context.Context, group, bucket, from, to string) (Entry, error) {
	return do[Entry](ctx, c, http.MethodPost, bucketPath(group, bucket)+"/copy", nil, MoveInBody{From: from, To: to})
}

// ListVersions lists one page of a file's versions, newest first.
func (c *Client) ListVersions(ctx context.Context, group, bucket, path string, p Page) (PageVersionInfo, error) {
	return do[PageVersionInfo](ctx, c, http.MethodGet, bucketPath(group, bucket)+"/versions", p.query(url.Values{"path": {path}}), nil)
}

// Restore makes a version (0: the newest with bytes) the latest again.
func (c *Client) Restore(ctx context.Context, group, bucket, path string, version int32) (Entry, error) {
	in := RestoreInBody{Path: path, Version: nil}
	if version > 0 {
		in.Version = &version
	}
	return do[Entry](ctx, c, http.MethodPost, bucketPath(group, bucket)+"/restore", nil, in)
}

// Prune drops old versions of a path (empty: the whole bucket).
func (c *Client) Prune(ctx context.Context, group, bucket string, in PruneInBody) (Pruned, error) {
	return do[Pruned](ctx, c, http.MethodPost, bucketPath(group, bucket)+"/prune", nil, in)
}

// Purge removes a path (empty: the whole bucket's content) with all its versions.
func (c *Client) Purge(ctx context.Context, group, bucket, path string) error {
	in := PurgeInBody{Path: nil}
	if path != "" {
		in.Path = &path
	}
	_, err := do[struct{}](ctx, c, http.MethodPost, bucketPath(group, bucket)+"/purge", nil, in)
	return err
}

// Touch marks a bucket as just used, so purge eviction empties it last.
func (c *Client) Touch(ctx context.Context, group, bucket string) error {
	_, err := do[struct{}](ctx, c, http.MethodPost, bucketPath(group, bucket)+"/touch", nil, nil)
	return err
}

// Tokens.

// MintToken creates a bucket token; an empty bucket scopes it to the whole group, ttl 0 takes the server default.
func (c *Client) MintToken(ctx context.Context, in MintInBody) (NewToken, error) {
	return do[NewToken](ctx, c, http.MethodPost, "/api/tokens", nil, in)
}

// RevokeToken revokes a token.
func (c *Client) RevokeToken(ctx context.Context, id string) error {
	_, err := do[struct{}](ctx, c, http.MethodDelete, "/api/tokens/"+url.PathEscape(id), nil, nil)
	return err
}

// File bytes (raw routes, not in the OpenAPI contract).

// PutOptions makes a Put conditional: IfMatch is the current sha256, IfNoneMatch requires that the file does not exist.
type PutOptions struct {
	IfMatch     string
	IfNoneMatch bool
}

// Put stores body as a new version of the file; a failed condition is a 412 StatusError.
func (c *Client) Put(ctx context.Context, group, bucket, path string, body io.Reader, opts PutOptions) (Entry, error) {
	header := http.Header{}
	if opts.IfMatch != "" {
		header.Set("If-Match", `"`+opts.IfMatch+`"`)
	}
	if opts.IfNoneMatch {
		header.Set("If-None-Match", "*")
	}
	res, err := c.send(ctx, http.MethodPut, bucketPath(group, bucket)+"/files", url.Values{"path": {path}}, body, header) //nolint:bodyclose // decode closes it
	if err != nil {
		return Entry{}, err
	}
	return decode[Entry](res)
}

// GetOptions picks an older Version (0: latest) and a byte range: Offset, and Length when positive, else to the end.
// NoTouch leaves the file's used_at alone, for copies that are not a real use (mirrors, presync).
type GetOptions struct {
	Version int32
	Offset  int64
	Length  int64
	NoTouch bool
}

// Download is an open download; Close it.
type Download struct {
	io.ReadCloser
	Sha256  string
	Version int32
	Size    int64 // body bytes when the node says, else -1
}

// Get opens a file's bytes.
func (c *Client) Get(ctx context.Context, group, bucket, path string, opts GetOptions) (*Download, error) {
	q := url.Values{"path": {path}}
	if opts.Version > 0 {
		q.Set("version", strconv.Itoa(int(opts.Version)))
	}
	if opts.NoTouch {
		q.Set("no_touch", "true")
	}
	header := http.Header{}
	switch {
	case opts.Length > 0:
		header.Set("Range", fmt.Sprintf("bytes=%d-%d", opts.Offset, opts.Offset+opts.Length-1))
	case opts.Offset > 0:
		header.Set("Range", fmt.Sprintf("bytes=%d-", opts.Offset))
	}
	res, err := c.send(ctx, http.MethodGet, bucketPath(group, bucket)+"/files", q, nil, header)
	if err != nil {
		return nil, err
	}
	version, err := strconv.ParseInt(res.Header.Get("X-Satchelfs-Version"), 10, 32)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("bad X-Satchelfs-Version: %w", err), res.Body.Close())
	}
	return &Download{ReadCloser: res.Body, Sha256: strings.Trim(res.Header.Get("ETag"), `"`), Version: int32(version), Size: res.ContentLength}, nil
}

// Helpers.

func groupPath(group string) string { return "/api/groups/" + url.PathEscape(group) }

func bucketPath(group, bucket string) string {
	return groupPath(group) + "/buckets/" + url.PathEscape(bucket)
}

// send returns a 2xx response with its body open, or a StatusError.
func (c *Client) send(ctx context.Context, method, path string, q url.Values, body io.Reader, header http.Header) (*http.Response, error) {
	target := c.baseURL + path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("build %s: %w", path, err)
	}
	maps.Copy(req.Header, header)
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := c.http.Do(req) // #nosec G704 -- the base URL is the user's own --server.
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return res, nil
	}
	defer res.Body.Close() //nolint:errcheck // error body already read
	data, readErr := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	var problem ErrorModel
	if readErr != nil || json.Unmarshal(data, &problem) != nil {
		problem = ErrorModel{Detail: nil, Errors: nil, Instance: nil, Status: nil, Title: nil, Type: nil}
	}
	return nil, &StatusError{Code: res.StatusCode, Problem: problem}
}

// decode reads and closes a JSON response; T struct{} discards the body.
func decode[T any](res *http.Response) (out T, err error) {
	defer func() { err = errors.Join(err, res.Body.Close()) }()
	if _, discard := any(out).(struct{}); discard {
		return out, nil
	}
	if err = json.NewDecoder(res.Body).Decode(&out); err != nil {
		return out, fmt.Errorf("decode response: %w", err)
	}
	return out, nil
}

func do[T any](ctx context.Context, c *Client, method, path string, q url.Values, in any) (T, error) {
	var body io.Reader
	header := http.Header{}
	if in != nil {
		encoded, err := json.Marshal(in)
		if err != nil {
			var zero T
			return zero, fmt.Errorf("encode %s: %w", path, err)
		}
		body = bytes.NewReader(encoded)
		header.Set("Content-Type", "application/json")
	}
	res, err := c.send(ctx, method, path, q, body, header) //nolint:bodyclose // decode closes it
	if err != nil {
		var zero T
		return zero, err
	}
	return decode[T](res)
}

// All collects every item of a paged list.
func All[T any](fetch func(Page) (items *[]T, next *string, err error)) ([]T, error) {
	var all []T
	var p Page
	for {
		items, next, err := fetch(p)
		if err != nil {
			return nil, err
		}
		if items != nil {
			all = append(all, *items...)
		}
		if next == nil || *next == "" {
			return all, nil
		}
		p.Cursor = *next
	}
}
