package compcclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Client calls compc with a personal access token.
type Client struct {
	http *http.Client
	// stream serves raw downloads, which outgrow http's body cap and timeout.
	stream  *http.Client
	baseURL string
	token   string
}

// New returns a client for compc at baseURL; both clients come from webclient.New, streamClient without a body cap or overall timeout.
func New(httpClient, streamClient *http.Client, baseURL, token string) *Client {
	return &Client{http: httpClient, stream: streamClient, baseURL: strings.TrimRight(baseURL, "/"), token: token}
}

// StatusError is a non-2xx response with its decoded problem body, if any.
type StatusError struct {
	Code    int
	Problem ErrorModel
}

func (e *StatusError) Error() string {
	var msg strings.Builder
	msg.WriteString("Computronium returned " + strconv.Itoa(e.Code) + " " + http.StatusText(e.Code))
	if e.Problem.Detail != nil && *e.Problem.Detail != "" {
		msg.WriteString(": " + *e.Problem.Detail)
	}
	if e.Problem.Errors != nil {
		for _, d := range *e.Problem.Errors {
			if d.Message != nil && d.Location != nil {
				msg.WriteString("; " + *d.Location + ": " + *d.Message)
			}
		}
	}
	return msg.String()
}

// GetMe returns the caller, a user or a worker, and its tenant.
func (c *Client) GetMe(ctx context.Context) (Me, error) {
	return call[Me](ctx, c, http.MethodGet, "/api/me", nil)
}

// UpdateMe renames the caller, a user or a worker.
func (c *Client) UpdateMe(ctx context.Context, body UpdateMeInBody) (Me, error) {
	return call[Me](ctx, c, http.MethodPatch, "/api/me", body)
}

// ListSecrets lists the secrets, without values, of tenant or, when tenant is "", of the platform.
func (c *Client) ListSecrets(ctx context.Context, tenant string) (SecretList, error) {
	return call[SecretList](ctx, c, http.MethodGet, secretsPath(tenant), nil)
}

// SearchSecrets finds the platform's and tenant's secrets declaring key, without values.
func (c *Client) SearchSecrets(ctx context.Context, tenant, key string) (SecretSearch, error) {
	return call[SecretSearch](ctx, c, http.MethodGet, "/api/tenants/"+url.PathEscape(tenant)+"/secret-search?key="+url.QueryEscape(key), nil)
}

// GetSecret returns a secret with its values; tenant "" means the platform's.
func (c *Client) GetSecret(ctx context.Context, tenant, slug string) (Secret, error) {
	return call[Secret](ctx, c, http.MethodGet, secretsPath(tenant)+"/"+url.PathEscape(slug), nil)
}

// UpdateSecret sets values of keys a secret declares; tenant "" means the platform's.
func (c *Client) UpdateSecret(ctx context.Context, tenant, slug string, body UpdateSecretBody) (Secret, error) {
	return call[Secret](ctx, c, http.MethodPatch, secretsPath(tenant)+"/"+url.PathEscape(slug), body)
}

func secretsPath(tenant string) string {
	if tenant == "" {
		return "/api/platform/secrets"
	}
	return "/api/tenants/" + url.PathEscape(tenant) + "/secrets"
}

// call sends in as JSON (nil: no body) and decodes the answer as T.
func call[T any](ctx context.Context, c *Client, method, path string, in any) (T, error) {
	var out T
	err := c.do(ctx, method, path, in, &out)
	return out, err
}

// header sets a request header.
type header struct{ key, value string }

// do sends in as JSON (nil: no body) with headers and decodes the 2xx answer into out (nil: discard), or returns a StatusError.
func (c *Client) do(ctx context.Context, method, path string, in, out any, headers ...header) (err error) {
	res, err := c.send(ctx, c.http, method, path, in, headers...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, res.Body.Close()) }()
	if out == nil {
		return nil
	}
	if err = json.NewDecoder(res.Body).Decode(out); err != nil {
		return fmt.Errorf("decode %s %s: %w", method, path, err)
	}
	return nil
}

// raw GETs path and returns the 2xx body for the caller to stream and close, for text and file endpoints.
func (c *Client) raw(ctx context.Context, path string) (io.ReadCloser, error) {
	res, err := c.send(ctx, c.stream, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	return res.Body, nil
}

// send sends in as JSON (nil: no body) through hc and returns a 2xx response, or a StatusError having closed the body.
func (c *Client) send(ctx context.Context, hc *http.Client, method, path string, in any, headers ...header) (*http.Response, error) {
	if in == nil {
		return c.sendBody(ctx, hc, method, path, nil, "", headers...)
	}
	data, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("encode %s %s: %w", method, path, err)
	}
	return c.sendBody(ctx, hc, method, path, bytes.NewReader(data), "application/json", headers...)
}

// sendBody sends body as contentType (nil: no body) through hc and returns a 2xx response, or a StatusError having closed the body.
func (c *Client) sendBody(ctx context.Context, hc *http.Client, method, path string, body io.Reader, contentType string, headers ...header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, fmt.Errorf("build %s %s: %w", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	for _, h := range headers {
		req.Header.Set(h.key, h.value)
	}
	res, err := hc.Do(req) // #nosec G704 -- the base URL is the user's own COMPC_URL.
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return res, nil
	}
	return nil, errors.Join(statusError(res), res.Body.Close())
}

// statusError is res's StatusError, with its problem body decoded when it is one.
func statusError(res *http.Response) *StatusError {
	data, readErr := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	var problem ErrorModel
	if readErr != nil || json.Unmarshal(data, &problem) != nil {
		problem = ErrorModel{Detail: nil, Errors: nil, Instance: nil, Status: nil, Title: nil, Type: nil}
	}
	return &StatusError{Code: res.StatusCode, Problem: problem}
}
