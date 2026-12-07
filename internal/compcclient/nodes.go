package compcclient

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// ListNodes lists every registered node (platform admin).
func (c *Client) ListNodes(ctx context.Context) (NodeList, error) {
	return call[NodeList](ctx, c, http.MethodGet, "/api/nodes", nil)
}

// RegisterNode registers a node with its admin token (platform admin).
func (c *Client) RegisterNode(ctx context.Context, body RegisterNodeInBody) (Node, error) {
	return call[Node](ctx, c, http.MethodPost, "/api/nodes", body)
}

// GetNode returns a registered node (platform admin).
func (c *Client) GetNode(ctx context.Context, node string) (Node, error) {
	return call[Node](ctx, c, http.MethodGet, apiPath("nodes", node), nil)
}

// DeleteNode forgets a node (platform admin).
func (c *Client) DeleteNode(ctx context.Context, node string) error {
	return c.do(ctx, http.MethodDelete, apiPath("nodes", node), nil, nil)
}

// ListNodeTenants lists the tenants a node is connected to (platform admin).
func (c *Client) ListNodeTenants(ctx context.Context, node string) (NodeTenantList, error) {
	return call[NodeTenantList](ctx, c, http.MethodGet, apiPath("nodes", node, "tenants"), nil)
}

// ConnectNode connects a node to a tenant (platform admin).
func (c *Client) ConnectNode(ctx context.Context, node, tenant string) (NodeTenant, error) {
	return call[NodeTenant](ctx, c, http.MethodPost, apiPath("nodes", node, "tenants"), ConnectNodeInBody{Tenant: tenant})
}

// DisconnectNode disconnects a node from a tenant (platform admin).
func (c *Client) DisconnectNode(ctx context.Context, node, tenant string) error {
	return c.do(ctx, http.MethodDelete, apiPath("nodes", node, "tenants", tenant), nil, nil)
}

// ListTenantNodes lists the nodes connected to tenant.
func (c *Client) ListTenantNodes(ctx context.Context, tenant string) (TenantNodeList, error) {
	return call[TenantNodeList](ctx, c, http.MethodGet, apiPath("tenants", tenant, "nodes"), nil)
}

// GetTenantNode returns a node connected to tenant.
func (c *Client) GetTenantNode(ctx context.Context, tenant, node string) (TenantNode, error) {
	return call[TenantNode](ctx, c, http.MethodGet, apiPath("tenants", tenant, "nodes", node), nil)
}

// ListNodeVMs lists every tenant's VMs on an infra node with its capacity (platform admin).
func (c *Client) ListNodeVMs(ctx context.Context, node string) (VMList, error) {
	return call[VMList](ctx, c, http.MethodGet, apiPath("nodes", node, "vms"), nil)
}

// ListTenantNodeVMs lists tenant's VMs on an infra node with its capacity.
func (c *Client) ListTenantNodeVMs(ctx context.Context, tenant, node string) (VMList, error) {
	return call[VMList](ctx, c, http.MethodGet, apiPath("tenants", tenant, "nodes", node, "vms"), nil)
}

// NodeRef names a node connected to a tenant.
type NodeRef struct{ Tenant, Node string }

func (n NodeRef) path(rest ...string) string {
	return apiPath(append([]string{"tenants", n.Tenant, "nodes", n.Node}, rest...)...)
}

// apiPath joins escaped segments under /api.
func apiPath(segments ...string) string {
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	return "/api/" + strings.Join(segments, "/")
}
