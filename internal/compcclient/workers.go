package compcclient

import (
	"context"
	"net/http"
)

// ListWorkers lists tenant's workers the caller sees.
func (c *Client) ListWorkers(ctx context.Context, tenant string) (WorkerList, error) {
	return call[WorkerList](ctx, c, http.MethodGet, apiPath("tenants", tenant, "workers"), nil)
}

// CreateWorker creates a worker of tenant with its approved revision 1, bucket groups and unbuilt image (developer).
func (c *Client) CreateWorker(ctx context.Context, tenant string, body CreateWorkerInBody) (Worker, error) {
	return call[Worker](ctx, c, http.MethodPost, apiPath("tenants", tenant, "workers"), body)
}

// CloneWorker creates a worker of tenant from worker's role, flags, current revision and memory (developer).
func (c *Client) CloneWorker(ctx context.Context, tenant, worker string, body CloneWorkerInBody) (Worker, error) {
	return call[Worker](ctx, c, http.MethodPost, apiPath("tenants", tenant, "workers", worker, "clone"), body)
}

// GetWorker returns a worker of tenant.
func (c *Client) GetWorker(ctx context.Context, tenant, worker string) (Worker, error) {
	return call[Worker](ctx, c, http.MethodGet, apiPath("tenants", tenant, "workers", worker), nil)
}

// UpdateWorker patches a worker of tenant (developer).
func (c *Client) UpdateWorker(ctx context.Context, tenant, worker string, body UpdateWorkerInBody) (Worker, error) {
	return call[Worker](ctx, c, http.MethodPatch, apiPath("tenants", tenant, "workers", worker), body)
}

// DeleteWorker deletes a worker of tenant with its principal, tokens, revisions, runs and images; its groups and board stay, unplugged (developer).
func (c *Client) DeleteWorker(ctx context.Context, tenant, worker string) error {
	return c.do(ctx, http.MethodDelete, apiPath("tenants", tenant, "workers", worker), nil, nil)
}

// RepairWorker creates the worker's bucket groups its storage node lacks, idempotently (developer).
func (c *Client) RepairWorker(ctx context.Context, tenant, worker string) (Worker, error) {
	return call[Worker](ctx, c, http.MethodPost, apiPath("tenants", tenant, "workers", worker, "repair"), nil)
}

// RebuildWorkerImage has compc build the worker's sandbox image again from its current revision (human member who may use the worker, developer, or for an action VM a worker that may call an action of it).
func (c *Client) RebuildWorkerImage(ctx context.Context, tenant, worker string) (Worker, error) {
	return call[Worker](ctx, c, http.MethodPost, apiPath("tenants", tenant, "workers", worker, "rebuild-image"), nil)
}

// ListWorkerGrants lists the users, then workers, granted use of a worker of tenant (the worker itself or developer).
func (c *Client) ListWorkerGrants(ctx context.Context, tenant, worker string) (WorkerGrantList, error) {
	return call[WorkerGrantList](ctx, c, http.MethodGet, apiPath("tenants", tenant, "workers", worker, "grants"), nil)
}

// GrantWorker grants the user or worker (kind) name use of a worker of tenant, idempotently; answers its grants (developer).
func (c *Client) GrantWorker(ctx context.Context, tenant, worker string, kind WorkerGrantKind, name string) (WorkerGrantList, error) {
	return call[WorkerGrantList](ctx, c, http.MethodPut, apiPath("tenants", tenant, "workers", worker, "grants", string(kind), name), nil)
}

// RevokeWorkerGrant revokes the user's or worker's (kind) grant on a worker of tenant; 404 when it has none (developer).
func (c *Client) RevokeWorkerGrant(ctx context.Context, tenant, worker string, kind WorkerGrantKind, name string) error {
	return c.do(ctx, http.MethodDelete, apiPath("tenants", tenant, "workers", worker, "grants", string(kind), name), nil, nil)
}
