package compcclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// CapabilityRef names a capability: Tenant "" means the platform's.
type CapabilityRef struct {
	Tenant string
	Slug   string
}

func (r CapabilityRef) path(parts ...string) string {
	escaped := []string{capabilitiesPath(r.Tenant), url.PathEscape(r.Slug)}
	for _, part := range parts {
		escaped = append(escaped, url.PathEscape(part))
	}
	return strings.Join(escaped, "/")
}

func capabilitiesPath(tenant string) string {
	if tenant == "" {
		return "/api/platform/capabilities"
	}
	return "/api/tenants/" + url.PathEscape(tenant) + "/capabilities"
}

// GetPlatformConfig returns the platform-wide settings.
func (c *Client) GetPlatformConfig(ctx context.Context) (PlatformConfig, error) {
	return call[PlatformConfig](ctx, c, http.MethodGet, "/api/platform/config", nil)
}

// SetBlobStore points new capability payloads at a storage node's bucket group.
func (c *Client) SetBlobStore(ctx context.Context, node, group string) (PlatformConfig, error) {
	return call[PlatformConfig](ctx, c, http.MethodPut, "/api/platform/config/blob-store", BlobStore{Node: node, BucketGroup: group})
}

// SetWorkerDefaults sets the base image and SOP command a new worker gets when its creator gives none, and its default capabilities.
func (c *Client) SetWorkerDefaults(ctx context.Context, defaults WorkerDefaults) (PlatformConfig, error) {
	return call[PlatformConfig](ctx, c, http.MethodPut, "/api/platform/config/worker-defaults", defaults)
}

// GetWorkerDefaults returns what a new worker gets when its creator gives none, nil until a platform admin sets them.
func (c *Client) GetWorkerDefaults(ctx context.Context) (*WorkerDefaults, error) {
	out, err := call[struct {
		WorkerDefaults *WorkerDefaults `json:"worker_defaults,omitempty"`
	}](ctx, c, http.MethodGet, "/api/platform/worker-defaults", nil)
	return out.WorkerDefaults, err
}

// ResetWorkerDefaults sets the worker defaults to those of compc_service's runtime dir.
func (c *Client) ResetWorkerDefaults(ctx context.Context) (PlatformConfig, error) {
	return call[PlatformConfig](ctx, c, http.MethodPost, "/api/platform/worker-defaults/reset", nil)
}

// ListCapabilities lists a page of tenant's capabilities ("" for the platform's).
func (c *Client) ListCapabilities(ctx context.Context, tenant string, limit int, cursor string) (PageCapability, error) {
	return call[PageCapability](ctx, c, http.MethodGet, capabilitiesPath(tenant)+query(limit, cursor, nil), nil)
}

// SearchCapabilities finds the platform's and tenant's capabilities matching query, best match first.
func (c *Client) SearchCapabilities(ctx context.Context, tenant, query string, limit, offset int) (OffsetPageCapabilityMatch, error) {
	path := apiPath("tenants", tenant, "capability-search")
	return call[OffsetPageCapabilityMatch](ctx, c, http.MethodGet, path+offsetQuery(limit, offset, url.Values{"q": {query}}), nil)
}

// CreateCapability creates a capability without versions.
func (c *Client) CreateCapability(ctx context.Context, tenant string, body CreateCapabilityBody) (Capability, error) {
	return call[Capability](ctx, c, http.MethodPost, capabilitiesPath(tenant), body)
}

// GetCapability returns a capability.
func (c *Client) GetCapability(ctx context.Context, r CapabilityRef) (Capability, error) {
	return call[Capability](ctx, c, http.MethodGet, r.path(), nil)
}

// UpdateCapability changes a capability's name or description.
func (c *Client) UpdateCapability(ctx context.Context, r CapabilityRef, body UpdateCapabilityBody) (Capability, error) {
	return call[Capability](ctx, c, http.MethodPatch, r.path(), body)
}

// DeleteCapability deletes a capability with its versions and payloads.
func (c *Client) DeleteCapability(ctx context.Context, r CapabilityRef) error {
	return c.do(ctx, http.MethodDelete, r.path(), nil, nil)
}

// ListCapabilityVersions lists a page of a capability's versions, newest first.
func (c *Client) ListCapabilityVersions(ctx context.Context, r CapabilityRef, limit int, cursor string) (PageCapabilityVersion, error) {
	return call[PageCapabilityVersion](ctx, c, http.MethodGet, r.path("versions")+query(limit, cursor, nil), nil)
}

// CreateCapabilityVersion creates a version from an uploaded blob and a manifest, pointing tags at it.
func (c *Client) CreateCapabilityVersion(ctx context.Context, r CapabilityRef, body CreateVersionBody) (CapabilityVersion, error) {
	return call[CapabilityVersion](ctx, c, http.MethodPost, r.path("versions"), body)
}

// CreateCapabilityVersionRaw is CreateCapabilityVersion with the manifest as raw JSON, so compc sees fields this client does not know.
func (c *Client) CreateCapabilityVersionRaw(ctx context.Context, r CapabilityRef, manifest json.RawMessage, tags []string) (CapabilityVersion, error) {
	body := struct {
		Manifest json.RawMessage `json:"manifest"`
		Tags     []string        `json:"tags"`
	}{Manifest: manifest, Tags: tags}
	return call[CapabilityVersion](ctx, c, http.MethodPost, r.path("versions"), body)
}

// UploadCapabilityPayload streams a tar.gz payload into the version with id, created without one; a non-empty sha256 is checked.
func (c *Client) UploadCapabilityPayload(ctx context.Context, r CapabilityRef, version string, payload io.Reader, sha256 string) (CapabilityVersion, error) {
	q := url.Values{}
	if sha256 != "" {
		q.Set("sha256", sha256)
	}
	res, err := c.sendBody(ctx, c.stream, http.MethodPut, r.path("payloads", version)+query(0, "", q), payload, "application/gzip")
	if err != nil {
		return CapabilityVersion{}, err
	}
	var v CapabilityVersion
	err = json.NewDecoder(res.Body).Decode(&v)
	return v, errors.Join(err, res.Body.Close())
}

// AbandonCapabilityVersion deletes the version with id, whose payload is not uploaded.
func (c *Client) AbandonCapabilityVersion(ctx context.Context, r CapabilityRef, version string) error {
	return c.do(ctx, http.MethodDelete, r.path("payloads", version), nil, nil)
}

// GetCapabilityVersion returns the version tag points at, with its manifest.
func (c *Client) GetCapabilityVersion(ctx context.Context, r CapabilityRef, tag string) (CapabilityVersion, error) {
	return call[CapabilityVersion](ctx, c, http.MethodGet, r.path("versions", tag), nil)
}

// ReadCapabilityPayload streams the tar.gz payload of the version tag points at; the caller closes it.
func (c *Client) ReadCapabilityPayload(ctx context.Context, r CapabilityRef, tag string) (io.ReadCloser, error) {
	return c.raw(ctx, r.path("versions", tag, "payload"))
}

// ReadCapabilityVersionPayload streams the tar.gz payload of a version by id of the tenant's or the platform's capabilities; the caller closes it.
func (c *Client) ReadCapabilityVersionPayload(ctx context.Context, tenant, version string) (io.ReadCloser, error) {
	return c.raw(ctx, "/api/tenants/"+url.PathEscape(tenant)+"/capability-versions/"+url.PathEscape(version)+"/payload")
}

// DeleteCapabilityVersion deletes the version tag points at, with all its tags.
func (c *Client) DeleteCapabilityVersion(ctx context.Context, r CapabilityRef, tag string) error {
	return c.do(ctx, http.MethodDelete, r.path("versions", tag), nil, nil)
}

// SetCapabilityTag points tag at the version from points at.
func (c *Client) SetCapabilityTag(ctx context.Context, r CapabilityRef, tag, from string) (CapabilityVersion, error) {
	return call[CapabilityVersion](ctx, c, http.MethodPut, r.path("tags", tag), SetTagBody{From: from})
}

// ReviewCapabilityVersion marks the version tag names reviewed, so workers may approve their own revisions pinning it (developer).
func (c *Client) ReviewCapabilityVersion(ctx context.Context, r CapabilityRef, tag string) (CapabilityVersion, error) {
	return call[CapabilityVersion](ctx, c, http.MethodPost, r.path("versions", tag, "review"), nil)
}

// DeleteCapabilityTag removes a tag; its version goes too when no tag is left and no revision pins it.
func (c *Client) DeleteCapabilityTag(ctx context.Context, r CapabilityRef, tag string) error {
	return c.do(ctx, http.MethodDelete, r.path("tags", tag), nil, nil)
}

// ForkCapabilityVersion copies the manifest and payload of the version from names ([platform:|tenant:]slug@tag) into a new version with tags.
func (c *Client) ForkCapabilityVersion(ctx context.Context, r CapabilityRef, from string, tags []string) (CapabilityVersion, error) {
	// Through stream, as compc copies the payload before answering.
	res, err := c.send(ctx, c.stream, http.MethodPost, r.path("fork"), ForkBody{From: from, Tags: &tags})
	if err != nil {
		return CapabilityVersion{}, err
	}
	var v CapabilityVersion
	err = json.NewDecoder(res.Body).Decode(&v)
	return v, errors.Join(err, res.Body.Close())
}
