package compcclient

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/coder/websocket"
)

// ConnectLane opens a websocket session of kind (e.g. "terminal") in the sandbox of a lane's running run; the
// connect-lane operation documents its messages and close codes. A refusal before the upgrade is a StatusError.
func (c *Client) ConnectLane(ctx context.Context, tenant, worker, lane, kind string) (*websocket.Conn, error) {
	target := c.baseURL + lanePath(tenant, worker, lane, "connect") + "?" + url.Values{"kind": {kind}}.Encode()
	// Not c.http or c.stream: webclient's capped body and timeouts would cut the upgraded connection (ADR 0009).
	ws, res, err := websocket.Dial(ctx, target, &websocket.DialOptions{ //nolint:exhaustruct_v5 // defaults for the rest.
		HTTPHeader: http.Header{"Authorization": {"Bearer " + c.token}},
	})
	if err == nil {
		return ws, nil
	}
	if res != nil && res.Body != nil {
		defer res.Body.Close() //nolint:errcheck // Dial's buffered copy of up to 1 KiB, enough for a problem.
	}
	if res != nil && res.StatusCode != http.StatusSwitchingProtocols {
		return nil, statusError(res)
	}
	return nil, fmt.Errorf("connect to lane %s: %w", lane, err)
}
