package compcclient

import (
	"context"
	"net/http"
)

const notifierPath = "/api/platform/config/notifier"

// GetNotifier returns how the platform sends email notifications, without its password.
func (c *Client) GetNotifier(ctx context.Context) (NotifierSettings, error) {
	return call[NotifierSettings](ctx, c, http.MethodGet, notifierPath, nil)
}

// SetNotifier sets how the platform sends email notifications; a nil Notifier turns them off.
func (c *Client) SetNotifier(ctx context.Context, body SetNotifierInBody) (NotifierSettings, error) {
	return call[NotifierSettings](ctx, c, http.MethodPut, notifierPath, body)
}

// SendTestEmail sends a test email with the saved notifier to to, or "" for the caller's own email.
func (c *Client) SendTestEmail(ctx context.Context, to string) error {
	body := SendTestEmailInBody{To: nil}
	if to != "" {
		body.To = &to
	}
	return c.do(ctx, http.MethodPost, notifierPath+"/test", body, nil)
}
