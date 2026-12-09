package compcclient

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// RequestApproval asks for an approval on a thread of worker's board.
func (c *Client) RequestApproval(ctx context.Context, tenant, worker string, thread int32, body ApprovalRequest) (Approval, error) {
	path := apiPath("tenants", tenant, "workers", worker, "threads", strconv.Itoa(int(thread)), "approvals")
	return call[Approval](ctx, c, http.MethodPost, path, body)
}

// ListApprovals lists a page of worker's approval requests, newest first, optionally in one status or on one thread.
func (c *Client) ListApprovals(ctx context.Context, tenant, worker, status string, thread int32, limit int, cursor string) (PageApproval, error) {
	q := url.Values{}
	if status != "" {
		q.Set("status", status)
	}
	if thread > 0 {
		q.Set("thread", strconv.Itoa(int(thread)))
	}
	return call[PageApproval](ctx, c, http.MethodGet, apiPath("tenants", tenant, "workers", worker, "approvals")+query(limit, cursor, q), nil)
}

// GetApproval returns an approval request with its status and signed decision.
func (c *Client) GetApproval(ctx context.Context, tenant, worker, id string) (Approval, error) {
	return call[Approval](ctx, c, http.MethodGet, apiPath("tenants", tenant, "workers", worker, "approvals", id), nil)
}

// DecideApproval approves or denies a pending request.
func (c *Client) DecideApproval(ctx context.Context, tenant, worker, id string, decision DecideApprovalInBodyDecision, comment string) (Approval, error) {
	path := apiPath("tenants", tenant, "workers", worker, "approvals", id, "decision")
	return call[Approval](ctx, c, http.MethodPost, path, DecideApprovalInBody{Decision: decision, Comment: &comment})
}

// CancelApproval withdraws the caller's pending request.
func (c *Client) CancelApproval(ctx context.Context, tenant, worker, id string) (Approval, error) {
	return call[Approval](ctx, c, http.MethodPost, apiPath("tenants", tenant, "workers", worker, "approvals", id, "cancel"), nil)
}

// EndEscalation ends an approved request early.
func (c *Client) EndEscalation(ctx context.Context, tenant, worker, id string) (Approval, error) {
	return call[Approval](ctx, c, http.MethodPost, apiPath("tenants", tenant, "workers", worker, "approvals", id, "end"), nil)
}

// GetApprovalPublicKey returns the key that verifies approval decisions.
func (c *Client) GetApprovalPublicKey(ctx context.Context) (ApprovalPublicKey, error) {
	return call[ApprovalPublicKey](ctx, c, http.MethodGet, apiPath("approvals", "public-key"), nil)
}
