package compcclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// ListActionVMs lists tenant's action VMs.
func (c *Client) ListActionVMs(ctx context.Context, tenant string) (ActionVMList, error) {
	return call[ActionVMList](ctx, c, http.MethodGet, apiPath("tenants", tenant, "action-vms"), nil)
}

// CreateActionVM creates an action VM of tenant with proposal 1.
func (c *Client) CreateActionVM(ctx context.Context, tenant string, body CreateActionVMInBody) (ActionVM, error) {
	return call[ActionVM](ctx, c, http.MethodPost, apiPath("tenants", tenant, "action-vms"), body)
}

// UploadActionBundle uploads action VM vm's scripts, a tar.gz with that sha256, for a revision to name.
func (c *Client) UploadActionBundle(ctx context.Context, tenant, vm, sha256 string, bundle []byte) (ActionBundle, error) {
	res, err := c.sendBody(ctx, c.stream, http.MethodPut, apiPath("tenants", tenant, "workers", vm, "action-bundles", sha256), bytes.NewReader(bundle), "application/gzip")
	if err != nil {
		return ActionBundle{}, err
	}
	var b ActionBundle
	err = json.NewDecoder(res.Body).Decode(&b)
	return b, errors.Join(err, res.Body.Close())
}

// ReadActionBundle streams action VM vm's scripts, a tar.gz with that sha256; the caller closes it.
func (c *Client) ReadActionBundle(ctx context.Context, tenant, vm, sha256 string) (io.ReadCloser, error) {
	return c.raw(ctx, apiPath("tenants", tenant, "workers", vm, "action-bundles", sha256))
}

// RawActionCall is an ActionCall whose input and output stay the JSON compc sent, as decoding would round integers past 2^53.
type RawActionCall struct {
	ActionCall
	Input  json.RawMessage `json:"input,omitempty"`
	Output json.RawMessage `json:"output,omitempty"`
}

// RawRunningActionCall is a RunningActionCall whose input stays the JSON its caller sent.
type RawRunningActionCall struct {
	RunningActionCall
	Input json.RawMessage `json:"input"`
}

// ListActions lists tenant's actions and whether the caller may call them.
func (c *Client) ListActions(ctx context.Context, tenant string) (ActionList, error) {
	return call[ActionList](ctx, c, http.MethodGet, apiPath("tenants", tenant, "actions"), nil)
}

// GetAction returns an action of tenant with the workers that may call it.
func (c *Client) GetAction(ctx context.Context, tenant, action string) (Action, error) {
	return call[Action](ctx, c, http.MethodGet, apiPath("tenants", tenant, "actions", action), nil)
}

// CallAction calls action with input, a JSON object, and files, each then sent with UploadActionCallFile, as call id, a UUIDv7: calling again with the same id answers the first call.
func (c *Client) CallAction(ctx context.Context, tenant, action, id string, input json.RawMessage, files []CallFileSpec) (RawActionCall, error) {
	body := struct {
		ID    string          `json:"id"`
		Input json.RawMessage `json:"input"`
		Files []CallFileSpec  `json:"files,omitempty"`
	}{id, input, files}
	return call[RawActionCall](ctx, c, http.MethodPost, apiPath("tenants", tenant, "actions", action, "calls"), body)
}

// ListActionCalls lists a page of action's calls, newest first; a member's only its own and those it may approve.
func (c *Client) ListActionCalls(ctx context.Context, tenant, action string, limit int, cursor string) (PageActionCall, error) {
	return call[PageActionCall](ctx, c, http.MethodGet, apiPath("tenants", tenant, "actions", action, "calls")+query(limit, cursor, nil), nil)
}

// GetActionCall returns a call with its input and output.
func (c *Client) GetActionCall(ctx context.Context, tenant, id string) (RawActionCall, error) {
	return call[RawActionCall](ctx, c, http.MethodGet, apiPath("tenants", tenant, "action-calls", id), nil)
}

// NotifyActionCall has an open call wake the calling run's thread when it ends, and returns it: an ended one wakes nothing.
func (c *Client) NotifyActionCall(ctx context.Context, tenant, id string) (RawActionCall, error) {
	return call[RawActionCall](ctx, c, http.MethodPost, apiPath("tenants", tenant, "action-calls", id, "notify"), nil)
}

// RawActionCalls are waiting calls, their inputs as RawActionCall's.
type RawActionCalls struct {
	Items []RawActionCall `json:"items"`
}

// ListWaitingActionCalls lists the calls waiting for the caller's approval, newest first.
func (c *Client) ListWaitingActionCalls(ctx context.Context, tenant string) (RawActionCalls, error) {
	return call[RawActionCalls](ctx, c, http.MethodGet, apiPath("tenants", tenant, "action-calls"), nil)
}

// DecideActionCall approves or rejects a waiting call, with reason when rejecting it, and returns it.
func (c *Client) DecideActionCall(ctx context.Context, tenant, id string, body DecideActionCallInBody) (RawActionCall, error) {
	return call[RawActionCall](ctx, c, http.MethodPost, apiPath("tenants", tenant, "action-calls", id, "decision"), body)
}

// UploadActionCallFile sends one of the files the call was made with; after the last one it goes on.
func (c *Client) UploadActionCallFile(ctx context.Context, tenant, id, name string, body io.Reader) error {
	return c.putFile(ctx, apiPath("tenants", tenant, "action-calls", id, "files", "in", name), body)
}

// ReadActionCallFile streams a file the call took (direction in) or gave (out); the caller closes it.
func (c *Client) ReadActionCallFile(ctx context.Context, tenant, id, direction, name string) (io.ReadCloser, error) {
	return c.raw(ctx, apiPath("tenants", tenant, "action-calls", id, "files", direction, name))
}

// putFile sends a file's bytes; body stays its caller's to close, which sending would do.
func (c *Client) putFile(ctx context.Context, path string, body io.Reader) error {
	res, err := c.sendBody(ctx, c.stream, http.MethodPut, path, io.NopCloser(body), "application/octet-stream")
	if err != nil {
		return err
	}
	if err = res.Body.Close(); err != nil {
		return fmt.Errorf("send %s: %w", path, err)
	}
	return nil
}

// GetActionCallLogs returns a call's logs, so far while it runs (developer).
func (c *Client) GetActionCallLogs(ctx context.Context, tenant, id string) (ActionCallLogs, error) {
	return call[ActionCallLogs](ctx, c, http.MethodGet, apiPath("tenants", tenant, "action-calls", id, "logs"), nil)
}

// GetRunningActionCall returns what the call of the client's token needs to run (an action call's token).
func (c *Client) GetRunningActionCall(ctx context.Context) (RawRunningActionCall, error) {
	return call[RawRunningActionCall](ctx, c, http.MethodGet, "/api/action-call", nil)
}

// ReadRunningActionBundle streams the scripts of the token's call, a tar.gz; the caller closes it.
func (c *Client) ReadRunningActionBundle(ctx context.Context) (io.ReadCloser, error) {
	return c.raw(ctx, "/api/action-call/bundle")
}

// PutActionCallOutput records what the token's call's script wrote; output nil when it wrote none.
func (c *Client) PutActionCallOutput(ctx context.Context, output json.RawMessage, why string) error {
	body := struct {
		Output json.RawMessage `json:"output,omitempty"`
		Error  string          `json:"error,omitempty"`
	}{output, why}
	return c.do(ctx, http.MethodPut, "/api/action-call/output", body, nil)
}

// ListActionCallSSHKeys lists the public halves of the ssh_key secrets of the token's call's action VM.
func (c *Client) ListActionCallSSHKeys(ctx context.Context) (SSHKeyList, error) {
	return call[SSHKeyList](ctx, c, http.MethodGet, apiPath("action-call", "ssh-keys"), nil)
}

// SignActionCallSSHKey is SignLaneRunSSHKey with an ssh_key of the token's call's action VM.
func (c *Client) SignActionCallSSHKey(ctx context.Context, publicKey string, data []byte, flags uint32) (SSHSignature, error) {
	return call[SSHSignature](ctx, c, http.MethodPost, apiPath("action-call", "ssh-keys", "sign"), signBody(publicKey, data, flags))
}

// ReadRunningActionFile streams an input file of the token's call; the caller closes it.
func (c *Client) ReadRunningActionFile(ctx context.Context, name string) (io.ReadCloser, error) {
	return c.raw(ctx, apiPath("action-call", "files", name))
}

// PutActionCallFile keeps a file the token's call's script gave.
func (c *Client) PutActionCallFile(ctx context.Context, name string, body io.Reader) error {
	return c.putFile(ctx, apiPath("action-call", "files", name), body)
}
