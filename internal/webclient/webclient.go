package webclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"syscall"
	"time"

	"github.com/sethvargo/go-retry"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

const (
	// DefaultTimeout bounds one attempt, from sending the request to closing the response body.
	DefaultTimeout = 10 * time.Second
	// DefaultMaxBody caps a response body in bytes.
	DefaultMaxBody = 1 << 20
	// IdleConnTimeout stays below webserver.IdleTimeout, so a pooled connection is dropped before the server closes it.
	IdleConnTimeout = 30 * time.Second
)

// sharedTransport pools connections across clients, as http.DefaultTransport would.
var sharedTransport = newTransport()

func newTransport() *http.Transport {
	base := new(http.Transport)
	if defaults, ok := http.DefaultTransport.(*http.Transport); ok {
		base = defaults.Clone()
	}
	base.IdleConnTimeout = IdleConnTimeout
	return base
}

// ErrBodyTooLarge is returned when reading a response body past its cap.
var ErrBodyTooLarge = errors.New("webclient: response body too large")

// Option configures New.
type Option func(*config)

// RetryOption configures WithRetry.
type RetryOption func(*config)

type config struct {
	timeout     time.Duration
	maxBody     int64
	retries     int
	backoff     time.Duration
	retryWrites bool
	unixSocket  string
	dialControl func(network, address string, c syscall.RawConn) error
}

// WithTimeout bounds each attempt; the request context bounds the whole call including retries.
func WithTimeout(d time.Duration) Option {
	return func(c *config) { c.timeout = d }
}

// WithMaxBody caps response bodies at n bytes; reading past it returns ErrBodyTooLarge.
func WithMaxBody(n int64) Option {
	return func(c *config) { c.maxBody = n }
}

// WithRetry retries GET, HEAD and OPTIONS up to retries more times on transport errors and 502/503/504,
// with jittered exponential backoff starting at backoff.
func WithRetry(retries int, backoff time.Duration, opts ...RetryOption) Option {
	return func(c *config) {
		c.retries, c.backoff = retries, backoff
		for _, opt := range opts {
			opt(c)
		}
	}
}

// RetryWrites also retries POST, PUT, PATCH and DELETE; only for writes the server makes idempotent.
func RetryWrites() RetryOption {
	return func(c *config) { c.retryWrites = true }
}

// WithUnixSocket sends every request over the unix socket at path, whatever the URL's host, e.g. to a local agent.
func WithUnixSocket(path string) Option {
	return func(c *config) { c.unixSocket = path }
}

// WithDialControl dials directly (no proxy), calling control with each connection's resolved address before it connects,
// so control can refuse addresses whatever name resolved to them.
func WithDialControl(control func(network, address string, c syscall.RawConn) error) Option {
	return func(c *config) { c.dialControl = control }
}

// New returns a client with DefaultTimeout, DefaultMaxBody and no retry unless opts say otherwise.
func New(opts ...Option) *http.Client {
	cfg := config{timeout: DefaultTimeout, maxBody: DefaultMaxBody, retries: 0, backoff: 0, retryWrites: false, unixSocket: "", dialControl: nil}
	for _, opt := range opts {
		opt(&cfg)
	}
	base := sharedTransport
	if cfg.unixSocket != "" {
		unix := newTransport()
		unix.Proxy = nil
		unix.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", cfg.unixSocket)
		}
		base = unix
	}
	if cfg.dialControl != nil {
		guarded := newTransport()
		guarded.Proxy = nil
		dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: cfg.dialControl} //nolint:exhaustruct_v5 // defaults otherwise.
		guarded.DialContext = dialer.DialContext
		base = guarded
	}
	// Timeout stays zero: the transport applies it per attempt.
	return &http.Client{Transport: &transport{config: cfg, next: otelhttp.NewTransport(base)}, CheckRedirect: nil, Jar: nil, Timeout: 0}
}

type transport struct {
	config
	next http.RoundTripper
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.retries <= 0 || !t.retryable(req) {
		return t.attempt(req)
	}
	// Backoff is stateful, so each request builds its own.
	backoff := retry.WithJitterPercent(20, retry.WithMaxRetries(uint64(t.retries), retry.NewExponential(t.backoff)))
	tries := 0
	return retry.DoValue(req.Context(), backoff, func(context.Context) (*http.Response, error) {
		tries++
		attemptReq, err := rewound(req, tries)
		if err != nil {
			return nil, err
		}
		res, err := t.attempt(attemptReq)
		last := tries > t.retries || req.Context().Err() != nil
		switch {
		case err != nil && !last:
			return nil, retry.RetryableError(err)
		case err != nil:
			return nil, err
		case !last && (res.StatusCode == http.StatusBadGateway || res.StatusCode == http.StatusServiceUnavailable || res.StatusCode == http.StatusGatewayTimeout):
			// Drain so the connection is reused.
			_, drainErr := io.Copy(io.Discard, res.Body)
			return nil, retry.RetryableError(errors.Join(fmt.Errorf("%s %s: %s", req.Method, req.URL.Redacted(), res.Status), drainErr, res.Body.Close()))
		}
		return res, nil
	})
}

// retryable reports whether req may be sent again: a method the config allows and a body that can be replayed.
func (t *transport) retryable(req *http.Request) bool {
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		if !t.retryWrites {
			return false
		}
	default:
		return false
	}
	return req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
}

// rewound returns req for the first try and a copy with a fresh body for later ones.
func rewound(req *http.Request, tries int) (*http.Request, error) {
	if tries == 1 || req.GetBody == nil {
		return req, nil
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, fmt.Errorf("rewind request body: %w", err)
	}
	clone := req.Clone(req.Context())
	clone.Body = body
	return clone, nil
}

// attempt sends req once under the per-attempt timeout, which runs until the body is closed.
func (t *transport) attempt(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(req.Context(), t.timeout)
	res, err := t.next.RoundTrip(req.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	res.Body = &cappedBody{ReadCloser: res.Body, remaining: t.maxBody, limit: t.maxBody, cancel: cancel}
	return res, nil
}

// cappedBody fails reads past limit instead of truncating silently, and ends the attempt's timeout on Close.
type cappedBody struct {
	io.ReadCloser
	remaining int64
	limit     int64
	cancel    context.CancelFunc
}

func (b *cappedBody) Read(p []byte) (int, error) {
	if b.remaining < 0 {
		return 0, fmt.Errorf("%w: limit %d bytes", ErrBodyTooLarge, b.limit)
	}
	// Read one byte past the cap to tell an exact fit from an overflow.
	if int64(len(p)) > b.remaining+1 {
		p = p[:b.remaining+1]
	}
	n, err := b.ReadCloser.Read(p)
	if int64(n) > b.remaining {
		n, b.remaining = int(b.remaining), -1
		return n, fmt.Errorf("%w: limit %d bytes", ErrBodyTooLarge, b.limit)
	}
	b.remaining -= int64(n)
	return n, err
}

func (b *cappedBody) Close() error {
	defer b.cancel()
	if err := b.ReadCloser.Close(); err != nil {
		return fmt.Errorf("close response body: %w", err)
	}
	return nil
}
