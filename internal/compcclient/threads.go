package compcclient

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// ListThreads lists a page of worker's unarchived foreground threads, plus its archived ones with archived and its
// background ones with background, newest first.
func (c *Client) ListThreads(ctx context.Context, tenant, worker string, archived, background bool, limit int, cursor string) (PageThread, error) {
	q := url.Values{}
	if archived {
		q.Set("archived", "true")
	}
	if background {
		q.Set("background", "true")
	}
	return call[PageThread](ctx, c, http.MethodGet, apiPath("tenants", tenant, "workers", worker, "threads")+query(limit, cursor, q), nil)
}

// ArchiveThread archives a thread of worker's board, moving or deleting its active reminders as reminders says, move or
// delete; "" is a 409 listing them when it has any.
func (c *Client) ArchiveThread(ctx context.Context, tenant, worker string, thread int32, reminders string) (Thread, error) {
	return call[Thread](ctx, c, http.MethodPost, apiPath("tenants", tenant, "workers", worker, "threads", strconv.Itoa(int(thread)), "archive")+remindersQuery(reminders), nil)
}

// UnarchiveThread unarchives a thread of worker's board.
func (c *Client) UnarchiveThread(ctx context.Context, tenant, worker string, thread int32) (Thread, error) {
	return call[Thread](ctx, c, http.MethodPost, apiPath("tenants", tenant, "workers", worker, "threads", strconv.Itoa(int(thread)), "unarchive"), nil)
}

// remindersQuery is an archive's reminders choice as a query, "" without one.
func remindersQuery(reminders string) string {
	if reminders == "" {
		return ""
	}
	return "?" + url.Values{"reminders": {reminders}}.Encode()
}

// ReopenThread reopens a thread of worker's board its rejection check closed.
func (c *Client) ReopenThread(ctx context.Context, tenant, worker string, thread int32) (Thread, error) {
	return call[Thread](ctx, c, http.MethodPost, apiPath("tenants", tenant, "workers", worker, "threads", strconv.Itoa(int(thread)), "reopen"), nil)
}

// DeleteThread deletes a thread of worker's board for good, with its run, VM, buckets and messages.
func (c *Client) DeleteThread(ctx context.Context, tenant, worker string, thread int32) error {
	return c.do(ctx, http.MethodDelete, apiPath("tenants", tenant, "workers", worker, "threads", strconv.Itoa(int(thread))), nil, nil)
}

// SetThreadBackground moves a thread of worker's board to the background, or to the foreground.
func (c *Client) SetThreadBackground(ctx context.Context, tenant, worker string, thread int32, background bool) (Thread, error) {
	op := "foreground"
	if background {
		op = "background"
	}
	return call[Thread](ctx, c, http.MethodPost, apiPath("tenants", tenant, "workers", worker, "threads", strconv.Itoa(int(thread)), op), nil)
}

// CreateThread starts a thread on worker's board with its first message, or empty with no body.
func (c *Client) CreateThread(ctx context.Context, tenant, worker string, body CreateThreadInBody) (Thread, error) {
	return call[Thread](ctx, c, http.MethodPost, apiPath("tenants", tenant, "workers", worker, "threads"), body)
}

// UpdateThread replaces a thread's lane_env, and its lane's when the lane exists.
func (c *Client) UpdateThread(ctx context.Context, tenant, worker string, thread int32, laneEnv map[string]string) (Thread, error) {
	path := apiPath("tenants", tenant, "workers", worker, "threads", strconv.Itoa(int(thread)))
	return call[Thread](ctx, c, http.MethodPatch, path, UpdateThreadInBody{LaneEnv: laneEnv})
}

// CancelThread cancels the worker's work on a thread: its lane's live run ends cancelled and its queued posts drop.
func (c *Client) CancelThread(ctx context.Context, tenant, worker string, thread int32) error {
	return c.do(ctx, http.MethodPost, apiPath("tenants", tenant, "workers", worker, "threads", strconv.Itoa(int(thread)), "cancel"), nil, nil)
}

// RenameThread sets a thread's title; auto only replaces a default title, once.
func (c *Client) RenameThread(ctx context.Context, tenant, worker string, thread int32, title string, auto bool) (Thread, error) {
	path := apiPath("tenants", tenant, "workers", worker, "threads", strconv.Itoa(int(thread)), "rename")
	return call[Thread](ctx, c, http.MethodPost, path, RenameThreadInBody{Title: title, Auto: &auto})
}

// GetThread returns a thread of worker's board with a page of its messages, oldest first.
func (c *Client) GetThread(ctx context.Context, tenant, worker string, thread int32, limit int, cursor, message string) (ThreadMessages, error) {
	path := apiPath("tenants", tenant, "workers", worker, "threads", strconv.Itoa(int(thread))) + query(limit, cursor, fromMessage(message))
	return call[ThreadMessages](ctx, c, http.MethodGet, path, nil)
}

// PostMessage posts a message on a thread of worker's board.
func (c *Client) PostMessage(ctx context.Context, tenant, worker string, thread int32, body string) (Message, error) {
	path := apiPath("tenants", tenant, "workers", worker, "threads", strconv.Itoa(int(thread)), "messages")
	return call[Message](ctx, c, http.MethodPost, path, MessageBody{Body: body, Contexts: nil})
}

// ListUnpluggedThreads lists a page of the threads of tenant's deleted workers, or of the one with slug worker when set,
// most recent activity first.
func (c *Client) ListUnpluggedThreads(ctx context.Context, tenant, worker string, limit int, cursor string) (PageThread, error) {
	q := url.Values{"worker": {worker}}
	return call[PageThread](ctx, c, http.MethodGet, apiPath("tenants", tenant, "threads", "unplugged")+query(limit, cursor, q), nil)
}

// GetThreadByID returns any thread of tenant, unplugged ones included, with a page of its messages, oldest first.
func (c *Client) GetThreadByID(ctx context.Context, tenant, thread string, limit int, cursor, message string) (ThreadMessages, error) {
	return call[ThreadMessages](ctx, c, http.MethodGet, apiPath("tenants", tenant, "threads", thread)+query(limit, cursor, fromMessage(message)), nil)
}

// fromMessage starts a page of a thread's messages at message, itself included; nil from the start.
func fromMessage(message string) url.Values {
	if message == "" {
		return nil
	}
	return url.Values{"message": {message}}
}

// PostMessageByID posts a message on a thread of tenant by id; an unplugged thread is 409.
func (c *Client) PostMessageByID(ctx context.Context, tenant, thread, body string) (Message, error) {
	return call[Message](ctx, c, http.MethodPost, apiPath("tenants", tenant, "threads", thread, "messages"), MessageBody{Body: body, Contexts: nil})
}

// ThreadRef is a thread of Tenant by ID, or else by Number on Worker's board.
type ThreadRef struct {
	Tenant, Worker, ID string
	Number             int32
}

func (t ThreadRef) path(more ...string) string {
	if t.ID != "" {
		return apiPath(append([]string{"tenants", t.Tenant, "threads", t.ID}, more...)...)
	}
	return apiPath(append([]string{"tenants", t.Tenant, "workers", t.Worker, "threads", strconv.Itoa(int(t.Number))}, more...)...)
}

// EditMessage replaces the body of the caller's own post on a thread, keeping its contexts.
func (c *Client) EditMessage(ctx context.Context, t ThreadRef, message, body string) (Message, error) {
	return call[Message](ctx, c, http.MethodPatch, t.path("messages", message), MessageEdit{Body: body})
}

// DeleteMessage deletes the caller's own post on a thread, leaving a tombstone.
func (c *Client) DeleteMessage(ctx context.Context, t ThreadRef, message string) (Message, error) {
	return call[Message](ctx, c, http.MethodDelete, t.path("messages", message), nil)
}

// ListThreadSubscriptions lists a page of a thread's subscriptions, oldest first.
func (c *Client) ListThreadSubscriptions(ctx context.Context, t ThreadRef, limit, offset int) (OffsetPageThreadSubscription, error) {
	return call[OffsetPageThreadSubscription](ctx, c, http.MethodGet, t.path("subscriptions")+offsetQuery(limit, offset, url.Values{}), nil)
}

// SubscribeThread subscribes a worker's thread, by key, to a thread, or returns the existing subscription.
func (c *Client) SubscribeThread(ctx context.Context, t ThreadRef, body SubscribeBody) (ThreadSubscription, error) {
	return call[ThreadSubscription](ctx, c, http.MethodPost, t.path("subscriptions"), body)
}

// UnsubscribeThread deletes the subscription of worker's thread key to a thread.
func (c *Client) UnsubscribeThread(ctx context.Context, t ThreadRef, worker, key string) error {
	return c.do(ctx, http.MethodDelete, t.path("subscriptions", worker, key), nil, nil)
}

// ListWorkerSubscriptions lists a page of the thread subscriptions of worker's threads, oldest first.
func (c *Client) ListWorkerSubscriptions(ctx context.Context, tenant, worker string, limit, offset int) (OffsetPageThreadSubscription, error) {
	path := apiPath("tenants", tenant, "workers", worker, "subscriptions") + offsetQuery(limit, offset, url.Values{})
	return call[OffsetPageThreadSubscription](ctx, c, http.MethodGet, path, nil)
}

// ListInbox lists a page of the caller's inbox, latest first.
func (c *Client) ListInbox(ctx context.Context, tenant string, limit, offset int) (InboxPage, error) {
	return call[InboxPage](ctx, c, http.MethodGet, apiPath("tenants", tenant, "inbox")+offsetQuery(limit, offset, url.Values{}), nil)
}

// CheckOffInbox deletes the caller's inbox row for a thread by id.
func (c *Client) CheckOffInbox(ctx context.Context, tenant, thread string) error {
	return c.do(ctx, http.MethodDelete, apiPath("tenants", tenant, "inbox", thread), nil, nil)
}
