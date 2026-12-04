package compcclient

import (
	"context"
	"net/http"
)

// ListConnectors lists the connectors of worker's current revision with their inbound connector's type and intake URL.
func (c *Client) ListConnectors(ctx context.Context, tenant, worker string) (ConnectorList, error) {
	return call[ConnectorList](ctx, c, http.MethodGet, connectorPath(tenant, worker), nil)
}

// ListConnectorDeliveries lists a page of worker's last deliveries from an inbound connector, newest first.
func (c *Client) ListConnectorDeliveries(ctx context.Context, tenant, worker, inbound string, limit int, cursor string) (PageConnectorDelivery, error) {
	return call[PageConnectorDelivery](ctx, c, http.MethodGet, connectorPath(tenant, worker, inbound, "deliveries")+query(limit, cursor, nil), nil)
}

// connectorPath is worker's connectors path, then more segments.
func connectorPath(tenant, worker string, more ...string) string {
	return apiPath(append([]string{"tenants", tenant, "workers", worker, "connectors"}, more...)...)
}

// ListInboundConnectors lists a tenant's inbound connectors.
func (c *Client) ListInboundConnectors(ctx context.Context, tenant string) (InboundConnectorList, error) {
	return call[InboundConnectorList](ctx, c, http.MethodGet, apiPath("tenants", tenant, "inbound-connectors"), nil)
}

// GetInboundConnector returns a tenant's inbound connector.
func (c *Client) GetInboundConnector(ctx context.Context, tenant, slug string) (InboundConnector, error) {
	return call[InboundConnector](ctx, c, http.MethodGet, apiPath("tenants", tenant, "inbound-connectors", slug), nil)
}

// ListInboundConnectorDeliveries lists a page of an inbound connector's deliveries with every worker's outcome, newest first.
func (c *Client) ListInboundConnectorDeliveries(ctx context.Context, tenant, slug string, limit int, cursor string) (PageConnectorDelivery, error) {
	return call[PageConnectorDelivery](ctx, c, http.MethodGet, apiPath("tenants", tenant, "inbound-connectors", slug, "deliveries")+query(limit, cursor, nil), nil)
}
