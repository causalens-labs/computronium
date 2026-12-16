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

// CreateInviteLink makes a user's 7-day SSO invite link (admin).
func (c *Client) CreateInviteLink(ctx context.Context, tenant, username string) (LoginLink, error) {
	return call[LoginLink](ctx, c, http.MethodPost, apiPath("tenants", tenant, "users", username, "invite-link"), nil)
}

// CreateRecoveryLink makes a user's 15-minute one-time sign-in link (platform admin).
func (c *Client) CreateRecoveryLink(ctx context.Context, tenant, username string) (LoginLink, error) {
	return call[LoginLink](ctx, c, http.MethodPost, apiPath("tenants", tenant, "users", username, "recovery-link"), nil)
}

// ListIdentityProviders lists tenant's identity providers and the callback URL to register at them (admin).
func (c *Client) ListIdentityProviders(ctx context.Context, tenant string) (IdentityProviderList, error) {
	return call[IdentityProviderList](ctx, c, http.MethodGet, apiPath("tenants", tenant, "identity-providers"), nil)
}

// CreateIdentityProvider adds an OpenID Connect provider to tenant (admin; domains platform admin).
func (c *Client) CreateIdentityProvider(ctx context.Context, tenant string, body CreateIdentityProviderInBody) (IdentityProvider, error) {
	return call[IdentityProvider](ctx, c, http.MethodPost, apiPath("tenants", tenant, "identity-providers"), body)
}

// GetIdentityProvider returns tenant's provider slug (admin).
func (c *Client) GetIdentityProvider(ctx context.Context, tenant, slug string) (IdentityProvider, error) {
	return call[IdentityProvider](ctx, c, http.MethodGet, apiPath("tenants", tenant, "identity-providers", slug), nil)
}

// UpdateIdentityProvider changes tenant's provider slug (admin; domains platform admin).
func (c *Client) UpdateIdentityProvider(ctx context.Context, tenant, slug string, body UpdateIdentityProviderInBody) (IdentityProvider, error) {
	return call[IdentityProvider](ctx, c, http.MethodPatch, apiPath("tenants", tenant, "identity-providers", slug), body)
}

// DeleteIdentityProvider deletes tenant's provider slug and the identities linked at it (admin).
func (c *Client) DeleteIdentityProvider(ctx context.Context, tenant, slug string) error {
	return c.do(ctx, http.MethodDelete, apiPath("tenants", tenant, "identity-providers", slug), nil, nil)
}

// GetLoginSettings returns how tenant's users sign in (admin).
func (c *Client) GetLoginSettings(ctx context.Context, tenant string) (LoginSettings, error) {
	return call[LoginSettings](ctx, c, http.MethodGet, apiPath("tenants", tenant, "login-settings"), nil)
}

// UpdateLoginSettings sets how tenant's users sign in (admin).
func (c *Client) UpdateLoginSettings(ctx context.Context, tenant string, body LoginSettings) (LoginSettings, error) {
	return call[LoginSettings](ctx, c, http.MethodPut, apiPath("tenants", tenant, "login-settings"), body)
}
