package compcclient

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// LanesFilter narrows a lanes list; zero fields filter nothing.
type LanesFilter struct {
	Running bool
	Since   time.Time
	Exclude string
}

// ListLanes lists a page of worker's lanes, most recent activity first, within f.
func (c *Client) ListLanes(ctx context.Context, tenant, worker string, f LanesFilter, limit, offset int) (OffsetPageLaneListItem, error) {
	q := url.Values{}
	if f.Running {
		q.Set("running", "true")
	}
	if !f.Since.IsZero() {
		q.Set("since", f.Since.UTC().Format(time.RFC3339))
	}
	if f.Exclude != "" {
		q.Set("exclude", f.Exclude)
	}
	return call[OffsetPageLaneListItem](ctx, c, http.MethodGet, lanePath(tenant, worker)+offsetQuery(limit, offset, q), nil)
}

// SearchLanes returns a page of the messages, connector events and text of worker's lanes that match query, best match first.
func (c *Client) SearchLanes(ctx context.Context, tenant, worker, query string, limit, offset int) (OffsetPageLaneSearchHit, error) {
	path := apiPath("tenants", tenant, "workers", worker, "lane-search")
	return call[OffsetPageLaneSearchHit](ctx, c, http.MethodGet, path+offsetQuery(limit, offset, url.Values{"q": {query}}), nil)
}

// GetLane returns a lane of worker with its queue and working counts and its live run.
func (c *Client) GetLane(ctx context.Context, tenant, worker, lane string) (LaneDetail, error) {
	return call[LaneDetail](ctx, c, http.MethodGet, lanePath(tenant, worker, lane), nil)
}

// UpdateLane sets a lane's summary (status_message) or lane_env.
func (c *Client) UpdateLane(ctx context.Context, tenant, worker, lane string, body UpdateLaneInBody) (LaneDetail, error) {
	return call[LaneDetail](ctx, c, http.MethodPatch, lanePath(tenant, worker, lane), body)
}

// ListLaneTrace lists a page of a lane's rows, oldest first: its trace, then the live run's working rows, then its queue;
// newest pages backwards from the newest row. Total counts all of them.
func (c *Client) ListLaneTrace(ctx context.Context, tenant, worker, lane string, newest bool, limit, offset int) (LaneTracePage, error) {
	q := url.Values{}
	if newest {
		q.Set("order", "newest")
	}
	return call[LaneTracePage](ctx, c, http.MethodGet, lanePath(tenant, worker, lane, "trace")+offsetQuery(limit, offset, q), nil)
}

// GrepLaneTrace returns the positions of a lane's trace and working rows whose text holds every word, oldest first.
func (c *Client) GrepLaneTrace(ctx context.Context, tenant, worker, lane, words string) (LaneGrep, error) {
	return call[LaneGrep](ctx, c, http.MethodGet, lanePath(tenant, worker, lane, "trace-grep")+"?"+url.Values{"q": {words}}.Encode(), nil)
}

// TranscriptQuery picks a transcript's rows: the newest Limit before position Before (0 for none), only the live run's
// working rows when New, no tool calls or thinking when NoTools.
type TranscriptQuery struct {
	Limit, Before int
	New, NoTools  bool
}

// GetLaneTranscript returns a lane's trace rows tq picks as the conversation its worker reads.
func (c *Client) GetLaneTranscript(ctx context.Context, tenant, worker, lane string, tq TranscriptQuery) (LaneTranscript, error) {
	q := url.Values{"limit": {strconv.Itoa(tq.Limit)}}
	if tq.New {
		q.Set("new", "true")
	}
	if tq.NoTools {
		q.Set("no_tools", "true")
	}
	if tq.Before > 0 {
		q.Set("before", strconv.Itoa(tq.Before))
	}
	return call[LaneTranscript](ctx, c, http.MethodGet, lanePath(tenant, worker, lane, "transcript")+"?"+q.Encode(), nil)
}

// ListLaneQueue lists a page of a lane's queued events, oldest first.
func (c *Client) ListLaneQueue(ctx context.Context, tenant, worker, lane string, limit, offset int) (OffsetPageLaneQueued, error) {
	return call[OffsetPageLaneQueued](ctx, c, http.MethodGet, lanePath(tenant, worker, lane, "queue")+offsetQuery(limit, offset, url.Values{}), nil)
}

// ListLaneRuns lists a page of a lane's runs, newest first.
func (c *Client) ListLaneRuns(ctx context.Context, tenant, worker, lane string, limit, offset int) (OffsetPageLaneRun, error) {
	return call[OffsetPageLaneRun](ctx, c, http.MethodGet, lanePath(tenant, worker, lane, "runs")+offsetQuery(limit, offset, url.Values{}), nil)
}

// CancelLane ends the lane's live run cancelled and drops its queue into the trace.
func (c *Client) CancelLane(ctx context.Context, tenant, worker, lane string) (LaneDetail, error) {
	return call[LaneDetail](ctx, c, http.MethodPost, lanePath(tenant, worker, lane, "cancel"), nil)
}

// HoldLane starts a hold run on an idle lane, its command waiting minutes, to connect to.
func (c *Client) HoldLane(ctx context.Context, tenant, worker, lane string, minutes int) (LaneDetail, error) {
	q := url.Values{"minutes": {strconv.Itoa(minutes)}}.Encode()
	return call[LaneDetail](ctx, c, http.MethodPost, lanePath(tenant, worker, lane, "hold")+"?"+q, nil)
}

// ResetLaneVM deletes the VM a lane's runs keep, so its next run boots a new one; refused while a run is live.
func (c *Client) ResetLaneVM(ctx context.Context, tenant, worker, lane string) error {
	return c.do(ctx, http.MethodDelete, lanePath(tenant, worker, lane, "vm"), nil, nil)
}

// StopLaneVM shuts down the VM a lane's runs keep, keeping its disk for its next run to boot; refused while a run is live.
func (c *Client) StopLaneVM(ctx context.Context, tenant, worker, lane string) error {
	return c.do(ctx, http.MethodPost, lanePath(tenant, worker, lane, "vm", "stop"), nil, nil)
}

// NextLaneEvent consumes the lane's oldest queued event into the worker token's lane run; Event is nil when the queue is empty.
func (c *Client) NextLaneEvent(ctx context.Context) (LaneNext, error) {
	return call[LaneNext](ctx, c, http.MethodPost, apiPath("lane-run", "next"), nil)
}

// CountLaneQueue counts the worker token's lane's queued events without consuming any.
func (c *Client) CountLaneQueue(ctx context.Context) (LaneQueueCount, error) {
	return call[LaneQueueCount](ctx, c, http.MethodGet, apiPath("lane-run", "queue-count"), nil)
}

// ConsumeLaneUpdates consumes the worker token's lane's whole queue and returns it as transcript items.
func (c *Client) ConsumeLaneUpdates(ctx context.Context) (LaneTranscript, error) {
	return call[LaneTranscript](ctx, c, http.MethodPost, apiPath("lane-run", "updates"), nil)
}

// AddLaneElement writes element, of type text, thinking or tool_call, into the worker token's lane run; key, a UUID or "" for none,
// is its idempotency key, so a retry with the same key writes it once.
func (c *Client) AddLaneElement(ctx context.Context, key string, element AddLaneElementJSONRequestBody) (LaneItem, error) {
	var headers []header
	if key != "" {
		headers = append(headers, header{"Idempotency-Key", key})
	}
	var out LaneItem
	err := c.do(ctx, http.MethodPost, apiPath("lane-run", "elements"), element, &out, headers...)
	return out, err
}

// EndLaneToolCall adds the result to the tool_call element id the worker token's lane has without output, once.
func (c *Client) EndLaneToolCall(ctx context.Context, id string, result EndLaneToolCallJSONRequestBody) error {
	return c.do(ctx, http.MethodPatch, apiPath("lane-run", "elements", id), result, nil)
}

// CheckpointLane commits the worker token's run's working rows to its lane's trace.
func (c *Client) CheckpointLane(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, apiPath("lane-run", "checkpoint"), nil, nil)
}

// ReportLaneRunSetup marks in the worker token's lane trace that compc sop setup ended with setup.
func (c *Client) ReportLaneRunSetup(ctx context.Context, setup LaneRunSetup) error {
	return c.do(ctx, http.MethodPost, apiPath("lane-run", "setup"), setup, nil)
}

// MintLaneMounts creates the worker token's run's buckets and mints a satchelfs token for each of its mounts.
func (c *Client) MintLaneMounts(ctx context.Context) (LaneMounts, error) {
	return call[LaneMounts](ctx, c, http.MethodPost, apiPath("lane-run", "mounts"), nil)
}

// ListLaneRunSSHKeys lists the public halves of the ssh_key secrets granted to the worker token's run.
func (c *Client) ListLaneRunSSHKeys(ctx context.Context) (SSHKeyList, error) {
	return call[SSHKeyList](ctx, c, http.MethodGet, apiPath("lane-run", "ssh-keys"), nil)
}

// SignLaneRunSSHKey has compc sign data with the granted ssh_key whose authorized_keys line is publicKey; flags are ssh-agent's.
func (c *Client) SignLaneRunSSHKey(ctx context.Context, publicKey string, data []byte, flags uint32) (SSHSignature, error) {
	return call[SSHSignature](ctx, c, http.MethodPost, apiPath("lane-run", "ssh-keys", "sign"), signBody(publicKey, data, flags))
}

func signBody(publicKey string, data []byte, flags uint32) SignSSHKeyBody {
	f := SignSSHKeyBodyFlags(flags) // #nosec G115 -- ssh-agent flags are 0, 2 or 4.
	return SignSSHKeyBody{PublicKey: publicKey, Data: base64.StdEncoding.EncodeToString(data), Flags: &f}
}

// lanePath is worker's lanes path, then more segments.
func lanePath(tenant, worker string, more ...string) string {
	return apiPath(append([]string{"tenants", tenant, "workers", worker, "lanes"}, more...)...)
}

// offsetQuery is query with q and a nonzero offset.
func offsetQuery(limit, offset int, q url.Values) string {
	if offset > 0 {
		q.Set("offset", strconv.Itoa(offset))
	}
	return query(limit, "", q)
}
