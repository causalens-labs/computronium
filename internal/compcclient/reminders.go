package compcclient

import (
	"context"
	"net/http"
	"net/url"
)

// ListReminders lists a page of worker's reminders, active ones soonest first then done ones; state active or done keeps only those.
func (c *Client) ListReminders(ctx context.Context, tenant, worker, state string, limit, offset int) (OffsetPageReminder, error) {
	q := url.Values{}
	if state != "" {
		q.Set("state", state)
	}
	return call[OffsetPageReminder](ctx, c, http.MethodGet, reminderPath(tenant, worker)+offsetQuery(limit, offset, q), nil)
}

// GetReminder returns a reminder of worker.
func (c *Client) GetReminder(ctx context.Context, tenant, worker, reminder string) (Reminder, error) {
	return call[Reminder](ctx, c, http.MethodGet, reminderPath(tenant, worker, reminder), nil)
}

// CreateReminder creates a reminder of worker.
func (c *Client) CreateReminder(ctx context.Context, tenant, worker string, body CreateReminderInBody) (Reminder, error) {
	return call[Reminder](ctx, c, http.MethodPost, reminderPath(tenant, worker), body)
}

// UpdateReminder changes a reminder of worker; a schedule or max_repeats change recomputes its next fire.
func (c *Client) UpdateReminder(ctx context.Context, tenant, worker, reminder string, body UpdateReminderInBody) (Reminder, error) {
	return call[Reminder](ctx, c, http.MethodPatch, reminderPath(tenant, worker, reminder), body)
}

// DeleteReminder deletes a reminder of worker.
func (c *Client) DeleteReminder(ctx context.Context, tenant, worker, reminder string) error {
	return c.do(ctx, http.MethodDelete, reminderPath(tenant, worker, reminder), nil, nil)
}

// FireReminder queues the reminder's event on its lane now, leaving its schedule alone.
func (c *Client) FireReminder(ctx context.Context, tenant, worker, reminder string) (LaneQueued, error) {
	return call[LaneQueued](ctx, c, http.MethodPost, reminderPath(tenant, worker, reminder, "fire"), nil)
}

// reminderPath is worker's reminders path, then more segments.
func reminderPath(tenant, worker string, more ...string) string {
	return apiPath(append([]string{"tenants", tenant, "workers", worker, "reminders"}, more...)...)
}
