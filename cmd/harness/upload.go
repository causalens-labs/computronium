package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/causalens-labs/computronium/internal/compcclient"
	"github.com/causalens-labs/computronium/internal/harness"
	"github.com/causalens-labs/computronium/internal/trace"
	"github.com/causalens-labs/computronium/internal/webclient"
)

// Upload timing: a failed post waits firstRetryWait, doubling to maxRetryWait; the end of the turn leaves drainTimeout for the rest. Tests shorten them.
var (
	firstRetryWait = time.Second
	maxRetryWait   = 30 * time.Second
	drainTimeout   = 15 * time.Second
)

// uploader posts a turn's assistant text, thinking and tool calls to compc's lane run, in order, off the parser's goroutine. A
// tool call is posted when it starts and its result added to that element when it ends; one that comes finished is posted once.
// It is best effort: a failed post is retried, never failing the turn, and what is left when the drain ends is reported.
type uploader struct {
	client *compcclient.Client
	// started holds started tool calls until their result arrives; only event touches it.
	started map[string]startedCall
	// harnessSessionID is the harness's conversation id, once known; only event and sessionID touch it.
	harnessSessionID string
	// parent, for a sub-agent's run, is the tool_id of its subagent call, which every other element nests under.
	parent string
	wake   chan struct{}
	ended  chan struct{} // closed by wait
	done   chan struct{}
	stop   context.CancelFunc
	mu     sync.Mutex
	queue  []queued
	// Only loop writes these; wait reads them after done.
	dropped int
	lastErr error
}

// queued is an element to post with its idempotency key, the same on every retry, and the harness session it came from; end
// adds a tool call's result to the element posted under key instead.
type queued struct {
	key              string
	item             harness.Item
	harnessSessionID string
	end              bool
	// start, when set, is a new_session element to post instead of item.
	start *harness.SessionStart
	// rejected, when set, is a rejected element's text, the reason, to post instead of item.
	rejected *string
}

// startedCall is a tool call posted at its start: its element's key, and its input, which its result comes without.
type startedCall struct {
	key   string
	input json.RawMessage
}

// newUploader checks COMPC_URL and COMPC_TOKEN, so a misconfigured run fails before its turn starts.
func newUploader(cfg config) (*uploader, error) {
	if cfg.CompcURL == "" || cfg.CompcToken == "" {
		return nil, errors.New("--upload-to-compc requires COMPC_URL and COMPC_TOKEN")
	}
	if u, err := url.Parse(cfg.CompcURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("COMPC_URL must be an http(s) base URL")
	}
	client := webclient.New(webclient.WithTimeout(30 * time.Second))
	return &uploader{
		client: compcclient.New(client, client, cfg.CompcURL, cfg.CompcToken), started: map[string]startedCall{}, harnessSessionID: "", parent: "",
		wake: make(chan struct{}, 1), ended: make(chan struct{}), done: make(chan struct{}), stop: nil, mu: sync.Mutex{}, queue: nil,
		dropped: 0, lastErr: nil,
	}, nil
}

// start uploads in the background with ctx's values but not its cancellation, so a cancelled turn's items still drain.
func (u *uploader) start(ctx context.Context) {
	ctx, u.stop = context.WithCancel(context.WithoutCancel(ctx))
	go u.loop(ctx)
}

// event is harness.Hooks.Events: it queues non-empty assistant text and thinking, a tool call when it starts and its result
// when it ends.
func (u *uploader) event(item harness.Item) {
	key, end := uuid.Must(uuid.NewV7()).String(), false
	switch {
	case (item.Type == harness.ItemAssistant || item.Type == harness.ItemThinking) && item.Text != "":
	case item.Type == harness.ItemTool && item.Tool.EndedAt.IsZero():
		// A call without an id cannot be matched to its result, which is posted whole.
		if item.Tool.ID == "" {
			return
		}
		u.started[item.Tool.ID] = startedCall{key: key, input: item.Tool.Input}
	case item.Type == harness.ItemTool:
		// A result comes without its input; a call that finished in one event has it.
		call := *item.Tool
		if s, ok := u.started[call.ID]; ok {
			call.Input, key, end = s.input, s.key, true
			delete(u.started, call.ID)
		}
		item.Tool = &call
	default:
		return
	}
	u.push(queued{key: key, item: item, harnessSessionID: u.harnessSessionID, end: end, start: nil, rejected: nil})
}

// newSession is harness.Hooks.NewSession: it queues a new_session element ahead of the conversation's first items, unless the
// run is a sub-agent's, whose subagent call holds its harness and model instead.
func (u *uploader) newSession(start harness.SessionStart) {
	if u.parent != "" {
		return
	}
	var none harness.Item
	u.push(queued{key: uuid.Must(uuid.NewV7()).String(), item: none, harnessSessionID: u.harnessSessionID, end: false, start: &start, rejected: nil})
}

// rejected queues a rejected element whose text is reason, after the rejected turn's reply: Computronium closes the
// lane's thread on it.
func (u *uploader) rejected(reason string) {
	var none harness.Item
	u.push(queued{key: uuid.Must(uuid.NewV7()).String(), item: none, harnessSessionID: u.harnessSessionID, end: false, start: nil, rejected: &reason})
}

func (u *uploader) push(q queued) {
	u.mu.Lock()
	u.queue = append(u.queue, q)
	u.mu.Unlock()
	select {
	case u.wake <- struct{}{}:
	default:
	}
}

// sessionID is harness.Hooks.HarnessSessionID: elements queued from now on carry id.
func (u *uploader) sessionID(id string) { u.harnessSessionID = id }

// wait gives the queue drainTimeout to empty once the turn ended, then returns an error naming what was not delivered. A nil
// uploader waits for nothing.
func (u *uploader) wait() error {
	if u == nil {
		return nil
	}
	close(u.ended)
	timer := time.AfterFunc(drainTimeout, u.stop)
	<-u.done
	timer.Stop()
	u.stop()
	if n := u.dropped + len(u.queue); n > 0 {
		return fmt.Errorf("%d elements or tool results not uploaded to Computronium: %w", n, u.lastErr)
	}
	return nil
}

// loop posts the queue's head until it is delivered or refused, then the next; once the turn ended it returns on an empty
// queue, and on ctx's end.
func (u *uploader) loop(ctx context.Context) {
	defer close(u.done)
	// ended turns nil once the turn's end was seen.
	retryWait, ended := firstRetryWait, u.ended
	for {
		u.mu.Lock()
		var head queued
		ok := len(u.queue) > 0
		if ok {
			head = u.queue[0]
		}
		u.mu.Unlock()
		if !ok {
			if ended == nil {
				return
			}
			select {
			case <-u.wake:
			case <-ended:
				ended = nil
			}
			continue
		}
		err := u.post(ctx, head)
		if err == nil || refused(err) {
			if err != nil {
				u.dropped, u.lastErr = u.dropped+1, err
			}
			u.mu.Lock()
			u.queue = u.queue[1:]
			u.mu.Unlock()
			retryWait = firstRetryWait
			continue
		}
		// A post the drain's deadline cut short keeps the error before it.
		if u.lastErr == nil || ctx.Err() == nil {
			u.lastErr = err
		}
		timer := time.NewTimer(retryWait)
		select {
		case <-timer.C:
			retryWait = min(2*retryWait, maxRetryWait)
		case <-ended:
			// The turn ended: try again now, within the drain's time.
			ended = nil
		case <-ctx.Done():
		}
		timer.Stop()
		if ctx.Err() != nil {
			return
		}
	}
}

// refused is a failure no retry fixes: an element that does not encode, or compc's 4xx other than 408 and 429.
func refused(err error) bool {
	if status, ok := errors.AsType[*compcclient.StatusError](err); ok {
		return status.Code >= 400 && status.Code < 500 && status.Code != http.StatusRequestTimeout && status.Code != http.StatusTooManyRequests
	}
	return errors.Is(err, errEncode)
}

var errEncode = errors.New("encode element")

// scrubElement is element with its credential placeholders replaced (harness.ScrubPlaceholders): the proxy refuses a
// body holding one, and a new session that reads the lane's transcript must not get it back into its context.
func scrubElement(element compcclient.AddLaneElementJSONRequestBody) (compcclient.AddLaneElementJSONRequestBody, error) {
	data, err := json.Marshal(element)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errEncode, err)
	}
	scrubbed := harness.ScrubPlaceholders(string(data))
	if scrubbed == string(data) {
		return element, nil
	}
	var out compcclient.AddLaneElementJSONRequestBody
	if err := json.Unmarshal([]byte(scrubbed), &out); err != nil {
		return nil, fmt.Errorf("%w: %w", errEncode, err)
	}
	return out, nil
}

// newSessionElement is a new_session element, its system prompt cut to keep it under trace.MaxElementBytes.
func newSessionElement(s harness.SessionStart, harnessSessionID string) compcclient.AddLaneElementJSONRequestBody {
	prompt := s.SystemPrompt
	// The limit counts the prompt JSON-escaped, leaving 16 KiB for the other fields.
	for limit := trace.MaxElementBytes - 16<<10; ; {
		escaped, err := json.Marshal(prompt)
		if err != nil || len(escaped) <= limit {
			break
		}
		prompt = strings.ToValidUTF8(prompt[:len(prompt)*limit/len(escaped)*9/10], "") + "\n[... system prompt cut ...]"
	}
	// compc drops empty strings and nulls when it reads the element back.
	return compcclient.AddLaneElementJSONRequestBody{
		"type": "new_session", "harness": s.Harness, "harness_version": s.HarnessVersion, "model": s.Model, "effort": s.Effort,
		"lean": s.Lean, "system_prompt": prompt, "skills": s.Skills, "mcp_servers": s.MCPServers, "tools": s.Tools,
		"harness_session_id": harnessSessionID,
	}
}

// post sends q's item as a lane element, or its result to the element posted at its start, trimmed like a stored trace element:
// trace.MaxToolBytes for a tool call with its input, trace.MaxElementBytes otherwise, under compc's 256 KiB, with NULs replaced.
func (u *uploader) post(ctx context.Context, q queued) error {
	if q.start != nil {
		element, err := scrubElement(newSessionElement(*q.start, q.harnessSessionID))
		if err != nil {
			return err
		}
		_, err = u.client.AddLaneElement(ctx, q.key, element)
		return err
	}
	if q.rejected != nil {
		_, err := u.client.AddLaneElement(ctx, q.key, compcclient.AddLaneElementJSONRequestBody{"type": "rejected", "text": harness.ScrubPlaceholders(*q.rejected)})
		return err
	}
	data, err := trace.Marshal(q.item)
	var e harness.Item
	if err == nil {
		err = json.Unmarshal([]byte(harness.ScrubPlaceholders(string(data))), &e)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errEncode, err)
	}
	if q.end {
		return u.client.EndLaneToolCall(ctx, q.key, compcclient.EndLaneToolCallJSONRequestBody{Output: e.Tool.Output, IsError: &e.Tool.IsError})
	}
	element := compcclient.AddLaneElementJSONRequestBody{"type": "text", "text": e.Text}
	switch {
	case e.Type == harness.ItemThinking:
		element["type"] = "thinking"
	case e.Tool != nil && e.Tool.EndedAt.IsZero():
		element = compcclient.AddLaneElementJSONRequestBody{"type": "tool_call", "name": e.Tool.Name, "input": e.Tool.Input}
	case e.Tool != nil:
		element = compcclient.AddLaneElementJSONRequestBody{
			"type": "tool_call", "name": e.Tool.Name, "input": e.Tool.Input, "output": e.Tool.Output, "is_error": e.Tool.IsError,
		}
	}
	if e.Tool != nil && e.Tool.ID != "" {
		element["tool_id"] = e.Tool.ID
	}
	// The thread nests one level deep, so a sub-agent's own subagents' items hang under its call too.
	if u.parent != "" && (e.Tool == nil || e.Tool.ID != u.parent) {
		e.Parent = u.parent
	}
	if e.Parent != "" {
		element["parent"] = e.Parent
	}
	if q.harnessSessionID != "" {
		element["harness_session_id"] = q.harnessSessionID
	}
	_, err = u.client.AddLaneElement(ctx, q.key, element)
	return err
}
