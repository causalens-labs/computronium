package compcclient

import (
	"context"
	"net/http"
)

// CallerSwarm names the swarm of the thread whose run's token a worker calls with.
const CallerSwarm = "-"

// ListSwarms lists a page of the swarms the caller sees, newest first.
func (c *Client) ListSwarms(ctx context.Context, tenant string, limit int, cursor string) (PageSwarm, error) {
	return call[PageSwarm](ctx, c, http.MethodGet, apiPath("tenants", tenant, "swarms")+query(limit, cursor, nil), nil)
}

// GetSwarm returns swarm, by name or CallerSwarm, with its tree of threads.
func (c *Client) GetSwarm(ctx context.Context, tenant, swarm string) (Swarm, error) {
	return call[Swarm](ctx, c, http.MethodGet, apiPath("tenants", tenant, "swarms", swarm), nil)
}

// SetSwarmLimits sets swarm's limits, the nil ones kept, and returns it with its tree.
func (c *Client) SetSwarmLimits(ctx context.Context, tenant, swarm string, body SetSwarmLimitsInBody) (Swarm, error) {
	return call[Swarm](ctx, c, http.MethodPatch, apiPath("tenants", tenant, "swarms", swarm), body)
}

// CancelSwarm cancels the current run of every thread of swarm.
func (c *Client) CancelSwarm(ctx context.Context, tenant, swarm string) (SwarmChange, error) {
	return call[SwarmChange](ctx, c, http.MethodPost, apiPath("tenants", tenant, "swarms", swarm, "cancel"), nil)
}

// ArchiveSwarm archives every thread of swarm, moving or deleting their active reminders as reminders says, as
// ArchiveThread does.
func (c *Client) ArchiveSwarm(ctx context.Context, tenant, swarm, reminders string) (SwarmChange, error) {
	return call[SwarmChange](ctx, c, http.MethodPost, apiPath("tenants", tenant, "swarms", swarm, "archive")+remindersQuery(reminders), nil)
}
