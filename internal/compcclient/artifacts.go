package compcclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

// artifactsPath is a thread's artifacts route on worker's board; q gets shared=true to reach the worker's shared files instead.
func artifactsPath(tenant, worker string, thread int32, rest string, shared bool, q url.Values) string {
	if shared {
		q.Set("shared", "true")
	}
	return apiPath("tenants", tenant, "workers", worker, "threads", strconv.Itoa(int(thread)), "artifacts", rest)
}

// ListThreadEntries lists one page of a directory of a thread's artifacts, or with shared the worker's shared files (dir "" is the root).
func (c *Client) ListThreadEntries(ctx context.Context, tenant, worker string, thread int32, shared bool, dir string, limit int, cursor string) (PageEntry, error) {
	q := url.Values{}
	if dir != "" {
		q.Set("path", dir)
	}
	p := artifactsPath(tenant, worker, thread, "entries", shared, q)
	return call[PageEntry](ctx, c, http.MethodGet, p+query(limit, cursor, q), nil)
}

// ReadThreadArtifact streams the latest bytes of a thread's file, or with shared a shared one; the caller closes it.
func (c *Client) ReadThreadArtifact(ctx context.Context, tenant, worker string, thread int32, shared bool, path string) (io.ReadCloser, error) {
	q := url.Values{"path": {path}}
	p := artifactsPath(tenant, worker, thread, "files", shared, q)
	return c.raw(ctx, p+query(0, "", q))
}

// UploadThreadArtifact writes body as the next version of a thread's file, or with shared a shared one.
func (c *Client) UploadThreadArtifact(ctx context.Context, tenant, worker string, thread int32, shared bool, path string, body io.Reader) (Entry, error) {
	q := url.Values{"path": {path}}
	p := artifactsPath(tenant, worker, thread, "files", shared, q) + query(0, "", q)
	res, err := c.sendBody(ctx, c.stream, http.MethodPut, p, body, "application/octet-stream")
	if err != nil {
		return Entry{}, err
	}
	var e Entry
	err = json.NewDecoder(res.Body).Decode(&e)
	return e, errors.Join(err, res.Body.Close())
}
