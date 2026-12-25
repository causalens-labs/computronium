package webserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
)

// Counters on the global MeterProvider; they record nothing until StartTelemetry enables metrics.
var (
	meter             = otel.Meter("github.com/causalens-labs/computronium/internal/webserver")
	panics            = mustCounter(meter.Int64Counter("webserver.panics", metric.WithUnit("{panic}"), metric.WithDescription("Handler panics recovered by RequestLog")))
	readinessFailures = mustCounter(meter.Int64Counter("webserver.readiness.failures", metric.WithUnit("{failure}"), metric.WithDescription("Failed /readyz dependency checks")))
)

// mustCounter panics on an invalid constant instrument name, like regexp.MustCompile.
func mustCounter(counter metric.Int64Counter, err error) metric.Int64Counter {
	if err != nil {
		panic(err)
	}
	return counter
}

// Server limits; every service gets the same hardening.
const (
	ReadHeaderTimeout = 10 * time.Second
	ReadTimeout       = 30 * time.Second
	WriteTimeout      = 30 * time.Second
	IdleTimeout       = time.Minute
	ShutdownTimeout   = 10 * time.Second
	// ReadyTimeout bounds all readiness probes of one /readyz request.
	ReadyTimeout = 2 * time.Second
)

type loggerKey struct{}

// LoggerFrom returns the request-scoped logger set by RequestLog, which carries the request ID.
func LoggerFrom(ctx context.Context) *slog.Logger {
	return loggerFromValue(ctx.Value(loggerKey{}))
}

// loggerFromValue also serves Huma middleware, whose huma.Context is not a context.Context.
func loggerFromValue(value any) *slog.Logger {
	if logger, ok := value.(*slog.Logger); ok {
		return logger
	}
	return slog.Default()
}

// Failure logs the cause of an unexpected error and returns a Huma error carrying only msg.
func Failure(ctx context.Context, status int, msg string, err error) error {
	LoggerFrom(ctx).ErrorContext(ctx, msg, "status", status, "error", err) //nolint:sloglint // msg is also the client response, so it may name the resource
	return huma.NewError(status, msg)
}

// InternalError is Failure with status 500.
func InternalError(ctx context.Context, msg string, err error) error {
	return Failure(ctx, http.StatusInternalServerError, msg, err)
}

type principalKey struct{}

// SetPrincipal records who made r for RequestLog's line; call it from auth middleware on the request goroutine.
// It is a no-op outside RequestLog; pass a username or similar, never a credential.
func SetPrincipal(r *http.Request, principal string) {
	if holder, ok := r.Context().Value(principalKey{}).(*string); ok {
		*holder = principal
	}
}

// RequestLogOption changes what RequestLog's response line carries.
type RequestLogOption int

// OmitClientIP leaves client_ip out, for a service that promises to keep no IPs; ClientIP and the limiters still work.
const OmitClientIP RequestLogOption = 1

// RequestLog assigns a request ID, scopes the logger to it, records ClientIP, recovers panics, and logs every response.
// The response line carries client_ip (unless OmitClientIP), user_agent, bytes and principal; trace_id and span_id come from NewLogger's handler.
func RequestLog(logger *slog.Logger, next http.Handler, options ...RequestLogOption) http.Handler {
	omitIP := slices.Contains(options, OmitClientIP)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id, err := uuid.NewV7()
		if err != nil {
			logger.ErrorContext(r.Context(), "generate request ID", "error", err)
		}
		requestLogger := logger.With("request_id", id.String())
		w.Header().Set("X-Request-ID", id.String())
		writer := &statusWriter{ResponseWriter: w, status: http.StatusOK, wroteHeader: false, bytes: 0}
		principal := new(string)
		ctx := context.WithValue(context.WithValue(r.Context(), loggerKey{}, requestLogger), clientIPKey{}, clientKey(r.RemoteAddr))
		ctx = context.WithValue(ctx, principalKey{}, principal)
		req := r.WithContext(ctx)
		abort := serveRecovering(ctx, next, writer, req, requestLogger)
		// Outer middleware such as otelhttp reads the routed pattern from the request it passed in.
		r.Pattern = req.Pattern
		level := slog.LevelInfo
		if writer.status >= 400 || abort != nil {
			level = slog.LevelWarn
		}
		if writer.status >= 500 {
			level = slog.LevelError
		}
		attrs := []any{
			"method", r.Method, "route", route(req), "status", writer.status, "duration", time.Since(start),
			"user_agent", truncate(r.UserAgent(), maxUserAgentLen), "bytes", writer.bytes,
		}
		if !omitIP {
			attrs = append(attrs, "client_ip", remoteHost(r.RemoteAddr))
		}
		if *principal != "" {
			attrs = append(attrs, "principal", *principal)
		}
		if abort != nil {
			attrs = append(attrs, "aborted", true)
		}
		requestLogger.Log(ctx, level, "request", attrs...)
		if abort != nil {
			// net/http drops the connection and suppresses its own stack log for ErrAbortHandler.
			panic(abort)
		}
	})
}

// serveRecovering turns a handler panic into a logged 500 and returns a value to re-panic with when the connection must be aborted instead.
func serveRecovering(ctx context.Context, next http.Handler, w *statusWriter, r *http.Request, logger *slog.Logger) (abort any) {
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		if err, ok := recovered.(error); ok && errors.Is(err, http.ErrAbortHandler) {
			abort = http.ErrAbortHandler
			return
		}
		logger.ErrorContext(ctx, "panic", "method", r.Method, "route", route(r),
			"panic", fmt.Sprint(recovered), "stack", string(debug.Stack()))
		attrs := []attribute.KeyValue{semconv.HTTPRequestMethodKey.String(r.Method)}
		if route, ok := routePath(r); ok {
			attrs = append(attrs, semconv.HTTPRoute(route))
		}
		panics.Add(ctx, 1, metric.WithAttributes(attrs...))
		if w.wroteHeader {
			// Part of the response is out, so only dropping the connection tells the client it is incomplete.
			abort = http.ErrAbortHandler
			return
		}
		writeInternalError(ctx, w, logger)
	}()
	next.ServeHTTP(w, r)
	return nil
}

func writeInternalError(ctx context.Context, w http.ResponseWriter, logger *slog.Logger) {
	body, err := json.Marshal(huma.NewError(http.StatusInternalServerError, "internal server error"))
	if err != nil {
		logger.ErrorContext(ctx, "marshal panic response", "error", err)
	}
	// Headers the handler set before panicking describe a response that never happens.
	header := w.Header()
	id := header.Get("X-Request-ID")
	clear(header)
	header.Set("X-Request-ID", id)
	header.Set("Content-Type", "application/problem+json")
	header.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusInternalServerError)
	if _, err = w.Write(body); err != nil {
		logger.ErrorContext(ctx, "write panic response", "error", err)
	}
}

func route(r *http.Request) string {
	if r.Pattern != "" {
		return r.Pattern
	}
	return r.URL.Path
}

// maxUserAgentLen bounds a client-controlled header in every request line.
const maxUserAgentLen = 256

// truncate cuts s to at most n bytes without splitting a UTF-8 rune.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// remoteHost is the IP of remoteAddr without its port.
func remoteHost(remoteAddr string) string {
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		return host
	}
	return remoteAddr
}

type statusWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	// bytes counts only Write; a ReadFrom or Unwrap passthrough would bypass it.
	bytes int
}

func (w *statusWriter) WriteHeader(status int) {
	if !w.wroteHeader {
		w.status = status
		w.wroteHeader = true
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *statusWriter) Write(body []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(body)
	w.bytes += n
	return n, err
}

// Flush lets streaming handlers (SSE) push buffered bytes through RequestLog.
func (w *statusWriter) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	//nolint:errcheck // http.Flusher has no error to report; a writer without flush support keeps buffering.
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// SetReadDeadline lets long-running handlers lift the server's ReadTimeout via http.ResponseController.
func (w *statusWriter) SetReadDeadline(deadline time.Time) error {
	if err := http.NewResponseController(w.ResponseWriter).SetReadDeadline(deadline); err != nil {
		return fmt.Errorf("set read deadline: %w", err)
	}
	return nil
}

// SetWriteDeadline lets long-running handlers lift the server's WriteTimeout via http.ResponseController.
func (w *statusWriter) SetWriteDeadline(deadline time.Time) error {
	if err := http.NewResponseController(w.ResponseWriter).SetWriteDeadline(deadline); err != nil {
		return fmt.Errorf("set write deadline: %w", err)
	}
	return nil
}

// Hijack lets websocket upgrades through RequestLog, which logs them as 101.
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, fmt.Errorf("hijack: %w", err)
	}
	w.status, w.wroteHeader = http.StatusSwitchingProtocols, true
	return conn, rw, nil
}

// Check is a named readiness probe, e.g. a database pool ping.
type Check struct {
	Name  string
	Probe func(context.Context) error
}

type healthBody struct {
	Status string   `json:"status"`
	Failed []string `json:"failed,omitempty"`
}

// withHealth serves /livez and /readyz ahead of next, so they bypass its auth and request logging.
func withHealth(next http.Handler, logger *slog.Logger, draining <-chan struct{}, checks []Check) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/livez" && r.URL.Path != "/readyz" {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body, status := healthBody{Status: "ok", Failed: nil}, http.StatusOK
		if r.URL.Path == "/readyz" {
			if body.Failed = probe(r.Context(), logger, draining, checks); body.Failed != nil {
				body.Status, status = "unavailable", http.StatusServiceUnavailable
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(body); err != nil {
			logger.Error("write health response", "path", r.URL.Path, "error", err)
		}
	})
}

// probe returns the names of failed checks, logging each cause; error text never reaches the client.
func probe(ctx context.Context, logger *slog.Logger, draining <-chan struct{}, checks []Check) []string {
	select {
	case <-draining:
		return []string{"draining"}
	default:
	}
	ctx, cancel := context.WithTimeout(ctx, ReadyTimeout)
	defer cancel()
	var failed []string
	for _, check := range checks {
		if err := check.Probe(ctx); err != nil {
			logger.WarnContext(ctx, "readiness check failed", "check", check.Name, "error", err)
			readinessFailures.Add(ctx, 1, metric.WithAttributes(attribute.String("webserver.check", check.Name)))
			failed = append(failed, check.Name)
		}
	}
	return failed
}

type drainingKey struct{}

// Draining is closed once the server answering ctx's request starts draining, so a stream that never ends on its own can
// end then instead of holding up shutdown; nil, never closing, outside Serve.
func Draining(ctx context.Context) <-chan struct{} {
	if done, ok := ctx.Value(drainingKey{}).(<-chan struct{}); ok {
		return done
	}
	return nil
}

// Run serves handler on addr, traced by otelhttp, until ctx is done, then drains in-flight requests before returning.
// It also serves /livez and /readyz; /readyz runs checks and reports 503 once draining starts.
// Callers close dependencies such as database pools only after Run returns.
func Run(ctx context.Context, addr string, handler http.Handler, logger *slog.Logger, checks ...Check) error {
	listener, err := new(net.ListenConfig).Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	return Serve(ctx, listener, handler, logger, checks...)
}

// publicEndpoint links an incoming trace as a span link instead of joining it as parent.
var publicEndpoint = otelhttp.WithPublicEndpointFn(func(*http.Request) bool { return true })

// RunPublic is Run for an internet-facing service: server spans never join an incoming traceparent, so clients cannot choose trace
// ids or force sampling.
func RunPublic(ctx context.Context, addr string, handler http.Handler, logger *slog.Logger, checks ...Check) error {
	listener, err := new(net.ListenConfig).Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	return serve(ctx, listener, handler, logger, checks, publicEndpoint)
}

// Serve is Run on an open listener, for callers that need the bound address (port 0) or a unix socket; it closes listener.
func Serve(ctx context.Context, listener net.Listener, handler http.Handler, logger *slog.Logger, checks ...Check) error {
	return serve(ctx, listener, handler, logger, checks)
}

// ServePublic is RunPublic on an open listener.
func ServePublic(ctx context.Context, listener net.Listener, handler http.Handler, logger *slog.Logger, checks ...Check) error {
	return serve(ctx, listener, handler, logger, checks, publicEndpoint)
}

func serve(ctx context.Context, listener net.Listener, handler http.Handler, logger *slog.Logger, checks []Check, traceOpts ...otelhttp.Option) error {
	for _, check := range checks {
		if check.Name == "" || check.Probe == nil {
			return errors.Join(errors.New("readiness checks need a name and probe"), listener.Close())
		}
	}
	addr := listener.Addr().String()
	server := new(http.Server)
	server.Addr, server.Handler = addr, withHealth(otelhttp.NewHandler(routeTagger(handler), "http.server", traceOpts...), logger, ctx.Done(), checks)
	server.ReadHeaderTimeout, server.ReadTimeout = ReadHeaderTimeout, ReadTimeout
	server.WriteTimeout, server.IdleTimeout = WriteTimeout, IdleTimeout
	server.ErrorLog = slog.NewLogLogger(logger.Handler(), slog.LevelError)
	server.BaseContext = func(net.Listener) context.Context {
		return context.WithValue(context.WithoutCancel(ctx), drainingKey{}, ctx.Done())
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	logger.Info("shutting down", "addr", addr)
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ShutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return errors.Join(err, server.Close())
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
