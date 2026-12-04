package compcclient

import (
	"context"
	"net/http"
	"net/url"
)

// ListModelProviders lists the model providers of tenant or, when tenant is "", of the platform.
func (c *Client) ListModelProviders(ctx context.Context, tenant string) (ModelProviderList, error) {
	return call[ModelProviderList](ctx, c, http.MethodGet, providersPath(tenant), nil)
}

// GetModelProvider returns a model provider; tenant "" means the platform's.
func (c *Client) GetModelProvider(ctx context.Context, tenant, slug string) (ModelProvider, error) {
	return call[ModelProvider](ctx, c, http.MethodGet, providersPath(tenant)+"/"+url.PathEscape(slug), nil)
}

// CreateModelProvider creates a model provider; tenant "" means the platform's.
func (c *Client) CreateModelProvider(ctx context.Context, tenant string, body CreateModelProviderBody) (ModelProvider, error) {
	return call[ModelProvider](ctx, c, http.MethodPost, providersPath(tenant), body)
}

// UpdateModelProvider patches a model provider's extra or secret; tenant "" means the platform's.
func (c *Client) UpdateModelProvider(ctx context.Context, tenant, slug string, body UpdateModelProviderBody) (ModelProvider, error) {
	return call[ModelProvider](ctx, c, http.MethodPatch, providersPath(tenant)+"/"+url.PathEscape(slug), body)
}

// DeleteModelProvider deletes a model provider and its classes; tenant "" means the platform's.
func (c *Client) DeleteModelProvider(ctx context.Context, tenant, slug string) error {
	return c.do(ctx, http.MethodDelete, providersPath(tenant)+"/"+url.PathEscape(slug), nil, nil)
}

// DiscoverModelClasses asks the provider for its models, replacing its discovered classes, and returns every class.
func (c *Client) DiscoverModelClasses(ctx context.Context, tenant, slug string) (ModelClassList, error) {
	return call[ModelClassList](ctx, c, http.MethodPost, providersPath(tenant)+"/"+url.PathEscape(slug)+"/discover", nil)
}

// ListModelClasses lists a provider's model classes; tenant "" means the platform's.
func (c *Client) ListModelClasses(ctx context.Context, tenant, slug string) (ModelClassList, error) {
	return call[ModelClassList](ctx, c, http.MethodGet, providersPath(tenant)+"/"+url.PathEscape(slug)+"/classes", nil)
}

// CreateModelClass adds a model class to a provider by hand; tenant "" means the platform's.
func (c *Client) CreateModelClass(ctx context.Context, tenant, slug string, body CreateModelClassBody) (ModelClass, error) {
	return call[ModelClass](ctx, c, http.MethodPost, providersPath(tenant)+"/"+url.PathEscape(slug)+"/classes", body)
}

// DeleteModelClass deletes a provider's model class; tenant "" means the platform's.
func (c *Client) DeleteModelClass(ctx context.Context, tenant, slug, class string) error {
	return c.do(ctx, http.MethodDelete, providersPath(tenant)+"/"+url.PathEscape(slug)+"/classes/"+url.PathEscape(class), nil, nil)
}

func providersPath(tenant string) string {
	if tenant == "" {
		return "/api/platform/model-providers"
	}
	return "/api/tenants/" + url.PathEscape(tenant) + "/model-providers"
}

// ListUsableModels lists the tenant's and the platform's model providers, each with its scoped ref and its classes.
func (c *Client) ListUsableModels(ctx context.Context, tenant string) (UsableModelList, error) {
	return call[UsableModelList](ctx, c, http.MethodGet, apiPath("tenants", tenant, "usable-models"), nil)
}
