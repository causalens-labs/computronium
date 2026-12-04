package webserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httputil"
	"path"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// StreamProxy streams requests through transport to where rewrite addresses them, flushing every write, with bodies capped
// at maxBody (0: uncapped). It answers an unclean path with 400, a body over maxBody with 413 and a failed upstream with a
// 502 naming upstream; a caller that went away gets nothing. modify may be nil.
func StreamProxy(transport http.RoundTripper, upstream string, maxBody int64, rewrite func(*httputil.ProxyRequest), modify func(*http.Response) error) http.Handler {
	proxy := new(httputil.ReverseProxy)
	proxy.Transport, proxy.FlushInterval, proxy.Rewrite, proxy.ModifyResponse = transport, -1, rewrite, modify
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		if r.Context().Err() != nil {
			return
		}
		if maxErr, ok := errors.AsType[*http.MaxBytesError](err); ok {
			WriteProblem(w, r, huma.Error413RequestEntityTooLarge("request body over "+strconv.FormatInt(maxErr.Limit, 10)+" bytes"))
			return
		}
		WriteProblem(w, r, Failure(r.Context(), http.StatusBadGateway, upstream+" unreachable", err))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Rewrites append the path to an upstream route, so dot segments must never reach it.
		if c := path.Clean(r.URL.Path); c != r.URL.Path && c+"/" != r.URL.Path {
			WriteProblem(w, r, huma.Error400BadRequest("request path is not clean"))
			return
		}
		if maxBody > 0 {
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		}
		proxy.ServeHTTP(w, r)
	})
}

// SetDeadlines sets the server's read and write deadlines for the request w answers; the zero time lifts them.
// When the read deadline fires, the request context is cancelled.
func SetDeadlines(ctx context.Context, w http.ResponseWriter, deadline time.Time) {
	controller := http.NewResponseController(w)
	if err := errors.Join(controller.SetReadDeadline(deadline), controller.SetWriteDeadline(deadline)); err != nil {
		LoggerFrom(ctx).WarnContext(ctx, "set request deadlines", "error", err)
	}
}

// WriteProblem answers with problem as application/problem+json, with its Huma status, else a logged 500.
func WriteProblem(w http.ResponseWriter, r *http.Request, problem error) {
	status := http.StatusInternalServerError
	if se, ok := errors.AsType[huma.StatusError](problem); ok {
		status = se.GetStatus()
	} else {
		problem = InternalError(r.Context(), "unexpected problem", problem)
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(problem); err != nil {
		LoggerFrom(r.Context()).ErrorContext(r.Context(), "write problem response", "error", err)
	}
}
