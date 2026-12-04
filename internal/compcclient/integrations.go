package compcclient

import (
	"context"
	"net/http"
	"net/url"
)

// ListIntegrations lists a page of tenant's integrations with their status.
func (c *Client) ListIntegrations(ctx context.Context, tenant string, limit int, cursor string) (PageIntegration, error) {
	return call[PageIntegration](ctx, c, http.MethodGet, apiPath("tenants", tenant, "integrations")+query(limit, cursor, nil), nil)
}

// GetIntegration returns tenant's integration with its pieces and status.
func (c *Client) GetIntegration(ctx context.Context, tenant, slug string) (Integration, error) {
	return call[Integration](ctx, c, http.MethodGet, apiPath("tenants", tenant, "integrations", slug), nil)
}

// CreateIntegration creates an integration with the secrets, MCP connections and inbound connectors it owns.
func (c *Client) CreateIntegration(ctx context.Context, tenant string, body CreateIntegrationBody) (Integration, error) {
	return call[Integration](ctx, c, http.MethodPost, apiPath("tenants", tenant, "integrations"), body)
}

// DeleteIntegration deletes an integration and everything it owns.
func (c *Client) DeleteIntegration(ctx context.Context, tenant, slug string) error {
	return c.do(ctx, http.MethodDelete, apiPath("tenants", tenant, "integrations", slug), nil, nil)
}

func templatesPath(tenant string) string {
	if tenant == "" {
		return "/api/platform/integration-templates"
	}
	return "/api/tenants/" + url.PathEscape(tenant) + "/integration-templates"
}

// ListIntegrationTemplates lists a page of the platform's then tenant's templates ("" for the platform's only).
func (c *Client) ListIntegrationTemplates(ctx context.Context, tenant string, limit int, cursor string) (PageIntegrationTemplate, error) {
	return call[PageIntegrationTemplate](ctx, c, http.MethodGet, templatesPath(tenant)+query(limit, cursor, nil), nil)
}

// SearchIntegrationTemplates finds the platform's and tenant's templates matching q, best match first.
func (c *Client) SearchIntegrationTemplates(ctx context.Context, tenant, q string, limit, offset int) (OffsetPageIntegrationTemplate, error) {
	path := apiPath("tenants", tenant, "integration-template-search")
	return call[OffsetPageIntegrationTemplate](ctx, c, http.MethodGet, path+offsetQuery(limit, offset, url.Values{"q": {q}}), nil)
}

// GetIntegrationTemplate returns a template; tenant "" means the platform's.
func (c *Client) GetIntegrationTemplate(ctx context.Context, tenant, slug string) (IntegrationTemplate, error) {
	return call[IntegrationTemplate](ctx, c, http.MethodGet, templatesPath(tenant)+"/"+url.PathEscape(slug), nil)
}

// PutIntegrationTemplate creates or replaces a template; tenant "" means the platform's.
func (c *Client) PutIntegrationTemplate(ctx context.Context, tenant, slug string, body IntegrationTemplateBody) (IntegrationTemplate, error) {
	return call[IntegrationTemplate](ctx, c, http.MethodPut, templatesPath(tenant)+"/"+url.PathEscape(slug), body)
}

// DeleteIntegrationTemplate deletes a template; tenant "" means the platform's.
func (c *Client) DeleteIntegrationTemplate(ctx context.Context, tenant, slug string) error {
	return c.do(ctx, http.MethodDelete, templatesPath(tenant)+"/"+url.PathEscape(slug), nil, nil)
}
