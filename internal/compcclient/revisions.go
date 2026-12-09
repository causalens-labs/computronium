package compcclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
)

// RawRevision is a WorkerRevision whose config stays the JSON compc sent, so it round-trips into UpdateRevision unchanged.
type RawRevision struct {
	WorkerRevision
	Config json.RawMessage `json:"config"`
}

// ListRevisions lists a page of worker's revisions, newest first.
func (c *Client) ListRevisions(ctx context.Context, tenant, worker string, limit int, cursor string) (PageWorkerRevision, error) {
	return call[PageWorkerRevision](ctx, c, http.MethodGet, apiPath("tenants", tenant, "workers", worker, "revisions")+query(limit, cursor, nil), nil)
}

// GetRevision returns worker's revision, a number or current, with its config and pins.
func (c *Client) GetRevision(ctx context.Context, tenant, worker, revision string) (RawRevision, error) {
	return call[RawRevision](ctx, c, http.MethodGet, apiPath("tenants", tenant, "workers", worker, "revisions", revision), nil)
}

// ModelPicks are a fork's model changes: a model added and made the default unless DefaultModel names another key.
type ModelPicks struct {
	Model        *WorkerModel `json:"model,omitempty"`
	DefaultModel string       `json:"default_model,omitempty"`
}

// ForkRevision proposes a copy of revision from (nil: current) or, when config is set, config, with picks applied when not nil
// and description saying what it changes and why.
func (c *Client) ForkRevision(ctx context.Context, tenant, worker string, from *int32, config json.RawMessage, picks *ModelPicks, description string) (WorkerRevision, error) {
	body := struct {
		From        *int32          `json:"from,omitempty"`
		Config      json.RawMessage `json:"config,omitempty"`
		Description string          `json:"description,omitempty"`
		*ModelPicks
	}{from, config, description, picks}
	return call[WorkerRevision](ctx, c, http.MethodPost, apiPath("tenants", tenant, "workers", worker, "revisions"), body)
}

// UpdateRevision replaces a proposal's config, and its description unless empty, if its etag is still etag.
func (c *Client) UpdateRevision(ctx context.Context, tenant, worker, revision, etag string, config json.RawMessage, description string) (WorkerRevision, error) {
	var q url.Values
	if description != "" {
		q = url.Values{"description": {description}}
	}
	var out WorkerRevision
	err := c.do(ctx, http.MethodPut, apiPath("tenants", tenant, "workers", worker, "revisions", revision)+query(0, "", q), config, &out, header{"If-Match", `"` + etag + `"`})
	return out, err
}

// AbandonRevision deletes a proposal.
func (c *Client) AbandonRevision(ctx context.Context, tenant, worker, revision string) error {
	return c.do(ctx, http.MethodDelete, apiPath("tenants", tenant, "workers", worker, "revisions", revision), nil, nil)
}

// ApproveRevision makes a proposal, or an older approved revision, current, if its etag is still etag.
func (c *Client) ApproveRevision(ctx context.Context, tenant, worker, revision, etag string) (WorkerRevision, error) {
	var out WorkerRevision
	err := c.do(ctx, http.MethodPost, apiPath("tenants", tenant, "workers", worker, "revisions", revision, "approve"), nil, &out, header{"If-Match", `"` + etag + `"`})
	return out, err
}

// ListSOPFiles lists the SOP static files of worker's revision, a number or current.
func (c *Client) ListSOPFiles(ctx context.Context, tenant, worker, revision string) (SOPFiles, error) {
	return call[SOPFiles](ctx, c, http.MethodGet, apiPath("tenants", tenant, "workers", worker, "revisions", revision, "files"), nil)
}

// ReadSOPFile streams a SOP static file of worker's revision, a number or current; the caller closes it.
func (c *Client) ReadSOPFile(ctx context.Context, tenant, worker, revision, path string) (io.ReadCloser, error) {
	return c.raw(ctx, apiPath("tenants", tenant, "workers", worker, "revisions", revision, "file")+query(0, "", url.Values{"path": {path}}))
}
