package compcclient

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

// GroupRef names a tenant's bucket group on a storage node.
type GroupRef struct {
	NodeRef
	Group string
}

func (g GroupRef) path(rest ...string) string {
	return g.NodeRef.path(append([]string{"groups", g.Group}, rest...)...)
}

// ListBucketGroups lists tenant's bucket groups on a node.
func (c *Client) ListBucketGroups(ctx context.Context, n NodeRef) (BucketGroupList, error) {
	return call[BucketGroupList](ctx, c, http.MethodGet, n.path("groups"), nil)
}

// CreateBucketGroup creates a bucket group with default limits on a node.
func (c *Client) CreateBucketGroup(ctx context.Context, n NodeRef, slug string) (BucketGroup, error) {
	return call[BucketGroup](ctx, c, http.MethodPost, n.path("groups"), CreateBucketGroupInBody{Slug: slug})
}

// GetBucketGroup returns a bucket group with its limits and usage.
func (c *Client) GetBucketGroup(ctx context.Context, g GroupRef) (BucketGroup, error) {
	return call[BucketGroup](ctx, c, http.MethodGet, g.path(), nil)
}

// DeleteBucketGroup deletes a bucket group without buckets.
func (c *Client) DeleteBucketGroup(ctx context.Context, g GroupRef) error {
	return c.do(ctx, http.MethodDelete, g.path(), nil, nil)
}

// ListBuckets lists one page of a group's buckets.
func (c *Client) ListBuckets(ctx context.Context, g GroupRef, limit int, cursor string) (PageBucket, error) {
	return call[PageBucket](ctx, c, http.MethodGet, g.path("buckets")+query(limit, cursor, nil), nil)
}

// CreateBucket creates a bucket in a group.
func (c *Client) CreateBucket(ctx context.Context, g GroupRef, name string) (Bucket, error) {
	return call[Bucket](ctx, c, http.MethodPost, g.path("buckets"), CreateBucketInBody{Name: name})
}

// DeleteBucket deletes an empty bucket.
func (c *Client) DeleteBucket(ctx context.Context, g GroupRef, bucket string) error {
	return c.do(ctx, http.MethodDelete, g.path("buckets", bucket), nil, nil)
}

// ListEntries lists one page of a bucket's directory dir ("" is the root).
func (c *Client) ListEntries(ctx context.Context, g GroupRef, bucket, dir string, limit int, cursor string) (PageEntry, error) {
	return call[PageEntry](ctx, c, http.MethodGet, g.path("buckets", bucket, "entries")+query(limit, cursor, url.Values{"path": {dir}}), nil)
}

// GetEntry returns a file's or directory's metadata.
func (c *Client) GetEntry(ctx context.Context, g GroupRef, bucket, path string) (Entry, error) {
	return call[Entry](ctx, c, http.MethodGet, g.path("buckets", bucket, "entry")+query(0, "", url.Values{"path": {path}}), nil)
}

// ReadFile streams a file's latest bytes; the caller closes it.
func (c *Client) ReadFile(ctx context.Context, g GroupRef, bucket, path string) (io.ReadCloser, error) {
	return c.raw(ctx, g.path("buckets", bucket, "files")+query(0, "", url.Values{"path": {path}}))
}

// query encodes q plus a page's limit and cursor when set, with its leading "?".
func query(limit int, cursor string, q url.Values) string {
	if q == nil {
		q = url.Values{}
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}
