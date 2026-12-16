package compcclient

import (
	"context"
	"net/http"
)

// ListMCPConnections lists a tenant's MCP connections.
func (c *Client) ListMCPConnections(ctx context.Context, tenant string) (MCPConnectionList, error) {
	return call[MCPConnectionList](ctx, c, http.MethodGet, apiPath("tenants", tenant, "mcp-connections"), nil)
}

// GetMCPConnection returns a tenant's MCP connection.
func (c *Client) GetMCPConnection(ctx context.Context, tenant, slug string) (MCPConnection, error) {
	return call[MCPConnection](ctx, c, http.MethodGet, apiPath("tenants", tenant, "mcp-connections", slug), nil)
}

// ConnectMCPConnection returns a new URL to connect an MCP connection.
func (c *Client) ConnectMCPConnection(ctx context.Context, tenant, slug string) (MCPConnectStart, error) {
	return call[MCPConnectStart](ctx, c, http.MethodPost, apiPath("tenants", tenant, "mcp-connections", slug, "connect"), nil)
}

// CompleteMCPConnection finishes a connect from the redirect URL the browser failed to reach.
func (c *Client) CompleteMCPConnection(ctx context.Context, tenant, slug string, body CompleteMCPConnectionBody) (MCPConnection, error) {
	return call[MCPConnection](ctx, c, http.MethodPost, apiPath("tenants", tenant, "mcp-connections", slug, "complete"), body)
}

// UpdateMCPConnection patches an MCP connection's scopes, which apply on its next connect.
func (c *Client) UpdateMCPConnection(ctx context.Context, tenant, slug string, body UpdateMCPConnectionBody) (MCPConnection, error) {
	return call[MCPConnection](ctx, c, http.MethodPatch, apiPath("tenants", tenant, "mcp-connections", slug), body)
}

// ListOAuthClients lists a tenant's OAuth clients.
func (c *Client) ListOAuthClients(ctx context.Context, tenant string) (OAuthClientList, error) {
	return call[OAuthClientList](ctx, c, http.MethodGet, apiPath("tenants", tenant, "oauth-clients"), nil)
}

// CreateOAuthClient creates a manual OAuth client.
func (c *Client) CreateOAuthClient(ctx context.Context, tenant string, body CreateOAuthClientBody) (OAuthClient, error) {
	return call[OAuthClient](ctx, c, http.MethodPost, apiPath("tenants", tenant, "oauth-clients"), body)
}

// UpdateOAuthClient patches a manual OAuth client's id or secret.
func (c *Client) UpdateOAuthClient(ctx context.Context, tenant, id string, body UpdateOAuthClientBody) (OAuthClient, error) {
	return call[OAuthClient](ctx, c, http.MethodPatch, apiPath("tenants", tenant, "oauth-clients", id), body)
}

// DeleteOAuthClient deletes an OAuth client no connection uses.
func (c *Client) DeleteOAuthClient(ctx context.Context, tenant, id string) error {
	return c.do(ctx, http.MethodDelete, apiPath("tenants", tenant, "oauth-clients", id), nil, nil)
}
