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

// SetBlobStore points new capability payloads, action scripts and calls' files at a storage node's bucket group.
func (c *Client) SetBlobStore(ctx context.Context, node, group string) (PlatformConfig, error) {
	return call[PlatformConfig](ctx, c, http.MethodPut, "/api/platform/config/blob-store", BlobStore{Node: node, BucketGroup: group})
}

// GetWorkerDefaults returns what a new worker gets when its creator gives none, nil while compc_service runs without a runtime dir.
func (c *Client) GetWorkerDefaults(ctx context.Context) (*WorkerDefaults, error) {
	out, err := call[struct {
		WorkerDefaults *WorkerDefaults `json:"worker_defaults,omitempty"`
	}](ctx, c, http.MethodGet, "/api/platform/worker-defaults", nil)
	return out.WorkerDefaults, err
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

// CreateCapabilityVersion creates a version from a manifest, its payload to upload next.
func (c *Client) CreateCapabilityVersion(ctx context.Context, r CapabilityRef, body CreateVersionBody) (CapabilityVersion, error) {
	return call[CapabilityVersion](ctx, c, http.MethodPost, r.path("versions"), body)
}

// CreateCapabilityVersionRaw is CreateCapabilityVersion with the manifest as raw JSON, so compc sees fields this client does
// not know; latest moves latest to it, replace replaces an existing version, both once its payload is uploaded.
func (c *Client) CreateCapabilityVersionRaw(ctx context.Context, r CapabilityRef, manifest json.RawMessage, version string, latest, replace bool) (CapabilityVersion, error) {
	body := struct {
		Manifest json.RawMessage `json:"manifest"`
		Version  string          `json:"version"`
		Latest   bool            `json:"latest,omitempty"`
		Replace  bool            `json:"replace,omitempty"`
	}{Manifest: manifest, Version: version, Latest: latest, Replace: replace}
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

// GetCapabilityVersion returns the version ref (a version string or latest) names, with its manifest.
func (c *Client) GetCapabilityVersion(ctx context.Context, r CapabilityRef, ref string) (CapabilityVersion, error) {
	return call[CapabilityVersion](ctx, c, http.MethodGet, r.path("versions", ref), nil)
}

// ReadCapabilityPayload streams the tar.gz payload of the version ref names; the caller closes it.
func (c *Client) ReadCapabilityPayload(ctx context.Context, r CapabilityRef, ref string) (io.ReadCloser, error) {
	return c.raw(ctx, r.path("versions", ref, "payload"))
}

// ReadCapabilityVersionPayload streams the tar.gz payload of a version by id of the tenant's or the platform's capabilities; the caller closes it.
func (c *Client) ReadCapabilityVersionPayload(ctx context.Context, tenant, version string) (io.ReadCloser, error) {
	return c.raw(ctx, "/api/tenants/"+url.PathEscape(tenant)+"/capability-versions/"+url.PathEscape(version)+"/payload")
}

// DeleteCapabilityVersion deletes the version ref names, with its payload.
func (c *Client) DeleteCapabilityVersion(ctx context.Context, r CapabilityRef, ref string) error {
	return c.do(ctx, http.MethodDelete, r.path("versions", ref), nil, nil)
}

// SetCapabilityLatest points latest at version.
func (c *Client) SetCapabilityLatest(ctx context.Context, r CapabilityRef, version string) (CapabilityVersion, error) {
	return call[CapabilityVersion](ctx, c, http.MethodPut, r.path("latest"), SetLatestBody{Version: version})
}

// ReviewCapabilityVersion marks the version ref names reviewed, so workers may approve their own revisions pinning it (developer).
func (c *Client) ReviewCapabilityVersion(ctx context.Context, r CapabilityRef, ref string) (CapabilityVersion, error) {
	return call[CapabilityVersion](ctx, c, http.MethodPost, r.path("versions", ref, "review"), nil)
}

// ForkCapabilityVersion copies the manifest and payload of the version from names ([platform:|tenant:]slug@version) into
// a new version with version string version.
func (c *Client) ForkCapabilityVersion(ctx context.Context, r CapabilityRef, from, version string) (CapabilityVersion, error) {
	// Through stream, as compc copies the payload before answering.
	res, err := c.send(ctx, c.stream, http.MethodPost, r.path("fork"), ForkBody{From: from, Version: version})
	if err != nil {
		return CapabilityVersion{}, err
	}
	var v CapabilityVersion
	err = json.NewDecoder(res.Body).Decode(&v)
	return v, errors.Join(err, res.Body.Close())
}

// GetPlatformUpdates compares agora's built-in capabilities and integration templates with the platform's.
func (c *Client) GetPlatformUpdates(ctx context.Context) (PlatformUpdates, error) {
	return call[PlatformUpdates](ctx, c, http.MethodGet, "/api/platform/updates", nil)
}

// ImportPlatformUpdates imports items from agora, or every new and updated one when items is empty.
func (c *Client) ImportPlatformUpdates(ctx context.Context, items []ImportItem) (ImportResults, error) {
	// Through stream, as compc downloads the payloads before answering.
	res, err := c.send(ctx, c.stream, http.MethodPost, "/api/platform/updates/import", ImportUpdatesBody{Items: &items})
	if err != nil {
		return ImportResults{}, err
	}
	var out ImportResults
	err = json.NewDecoder(res.Body).Decode(&out)
	return out, errors.Join(err, res.Body.Close())
}
