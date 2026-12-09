package compcclient

import (
	"context"
	"net/http"
)

// ListTenants lists every tenant (platform admin).
func (c *Client) ListTenants(ctx context.Context) (TenantList, error) {
	return call[TenantList](ctx, c, http.MethodGet, "/api/tenants", nil)
}

// CreateTenant creates a tenant (platform admin).
func (c *Client) CreateTenant(ctx context.Context, body CreateTenantInBody) (Tenant, error) {
	return call[Tenant](ctx, c, http.MethodPost, "/api/tenants", body)
}

// ListUsers lists a tenant's users (admin).
func (c *Client) ListUsers(ctx context.Context, tenant string) (UserList, error) {
	return call[UserList](ctx, c, http.MethodGet, apiPath("tenants", tenant, "users"), nil)
}

// CreateUser creates a user in tenant with at most the caller's role (admin).
func (c *Client) CreateUser(ctx context.Context, tenant string, body CreateUserInBody) (User, error) {
	return call[User](ctx, c, http.MethodPost, apiPath("tenants", tenant, "users"), body)
}

// UpdateUser changes a user's name, role or disabled state (admin).
func (c *Client) UpdateUser(ctx context.Context, tenant, username string, body UpdateUserInBody) (User, error) {
	return call[User](ctx, c, http.MethodPatch, apiPath("tenants", tenant, "users", username), body)
}

// SetUserPassword resets another user's password, ending its sessions (admin).
func (c *Client) SetUserPassword(ctx context.Context, tenant, username string, body SetUserPasswordInBody) error {
	return c.do(ctx, http.MethodPut, apiPath("tenants", tenant, "users", username, "password"), body, nil)
}

// GetTenantWorkerDefaults returns what new workers of tenant get (developer).
func (c *Client) GetTenantWorkerDefaults(ctx context.Context, tenant string) (TenantWorkerDefaultsOut, error) {
	return call[TenantWorkerDefaultsOut](ctx, c, http.MethodGet, apiPath("tenants", tenant, "config", "worker-defaults"), nil)
}

// UpdateTenantWorkerDefaults sets and clears what new workers of tenant get (developer).
func (c *Client) UpdateTenantWorkerDefaults(ctx context.Context, tenant string, body UpdateTenantWorkerDefaultsInBody) (TenantWorkerDefaultsOut, error) {
	return call[TenantWorkerDefaultsOut](ctx, c, http.MethodPatch, apiPath("tenants", tenant, "config", "worker-defaults"), body)
}
