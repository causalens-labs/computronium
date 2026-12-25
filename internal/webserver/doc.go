// Package webserver is the shared HTTP plumbing every service uses: telemetry, request logging, 5xx errors, rate limiting, health and serving.
// It must stay a leaf: no domain types and no imports of other internal packages.
//
// # Serving
//
// Wrap the handler in [RequestLog] and serve it with [Run]. Run sets the server timeouts, serves /livez
// (process alive, no checks; failure means restart) and /readyz (each [Check], 503 once draining; failure
// means stop routing), and drains requests before returning. Callers still own:
//
//   - signals: signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM), since containers send SIGTERM;
//   - body limits: Huma operations set MaxBodyBytes, raw mux handlers wrap r.Body in http.MaxBytesReader;
//   - dependency shutdown after Run returns: wait for background work, then close the pool.
//
// RequestLog recovers handler panics (logged with request ID, route and stack, answered with a generic 500,
// or the connection dropped if the response had started) and logs every 4xx/5xx with request ID, method,
// route, status, duration, client IP, user agent, bytes, principal and trace ID. Auth middleware names the
// principal with [SetPrincipal]; a service that keeps no IPs passes [OmitClientIP].
//
// # Errors
//
// Build unexpected-failure errors with [InternalError] or [Failure]: they log the cause with the request ID
// and return a generic 5xx, so the response never carries err.Error(). A deliberate 503 (shutting down)
// needs no cause. Client-caused 4xx need no cause either; RequestLog still logs them.
//
// # Proxying
//
// Reverse proxies go through [StreamProxy], which streams, caps the body, rejects unclean paths and maps failures to
// 413/502 problems. [SetDeadlines] extends or lifts the server's deadlines for long transfers; raw handlers answer
// errors with [WriteProblem]. Endless streams (server-sent events) also end on [Draining], so shutdown need not wait them out.
//
// # Logging
//
// Services create one [NewLogger](os.Stderr) at the top of main and inject it. It writes JSON lines that
// carry trace_id/span_id when logged with a span's context, so use the ...Context(ctx, ...) methods.
// Logs are shipped by an external agent, not OTel. CLIs use the plain slog JSON handler.
//
// # Rate limiting
//
// [NewLimiter] is a token bucket per key, bounded by idle eviction and [MaxLimiterKeys]; never hand-roll one.
//   - Attach [Limiter.ByIP] as Huma middleware ahead of auth middleware so failed attempts count, or
//     [Limiter.ByKey] for a principal or custom key.
//   - Logins count only failures: [Limiter.Blocked] at the top of the handler, [Limiter.Spend] on a wrong
//     password. Key the strict per-username limit on ClientIP(ctx)+username so nobody can lock out another
//     client's account.
//   - [ClientIP] and ByIP use RemoteAddr only (IPv6 widened to its /64); behind a reverse proxy, key on a
//     header the proxy overwrites via ByKey.
//   - Limited requests get 429 with Retry-After.
//
// # Telemetry
//
// [StartTelemetry] sets up traces and metrics from the standard OTEL_* env vars.
// Run gives HTTP server spans named by route (probes excluded), panic and readiness-failure metrics and W3C
// TraceContext propagation. A service wires it like this:
//
//   - first in RunE, defer shutdown last with its own deadline:
//     shutdown, err := webserver.StartTelemetry(ctx, logger, "my_service", buildinfo.Version(changelog)), then in a
//     defer: ctx, cancel := context.WithTimeout(context.Background(), webserver.ShutdownTimeout); defer cancel();
//     err = errors.Join(err, shutdown(ctx));
//   - this package is a leaf, so wire dependencies yourself: Postgres sets ConnConfig.Tracer = otelpgx.NewTracer()
//     on the pgxpool config, then otelpgx.RecordStats(pool); outbound HTTP uses webclient.New with requests built
//     from the request context;
//   - a service reachable by untrusted clients serves with [RunPublic] (or [ServePublic]), so callers cannot pick
//     trace IDs or force sampling through traceparent.
//
// cmd/satchelfs_service shows it with Postgres. To view locally, run
// docker.io/grafana/otel-lgtm (Grafana on 3000, OTLP on 4318) and set OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318;
// OTEL_TRACES_EXPORTER=console OTEL_METRICS_EXPORTER=console prints to stderr instead.
package webserver
