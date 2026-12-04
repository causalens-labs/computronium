// Package webclient builds every outbound HTTP client: per-attempt timeout, OTel spans, bounded response bodies and opt-in retry.
//
// [New] defaults to a [DefaultTimeout] per attempt, a [DefaultMaxBody] response cap (reading past it fails
// with [ErrBodyTooLarge], see [WithMaxBody]) and no retry. Bound the whole call, retries included, with the
// request context, and build requests with it so the callee joins the trace.
//
// [WithRetry] replaces hand-written retry loops. It retries GET/HEAD/OPTIONS on transport errors, per-attempt
// timeouts and 502/503/504 with jittered exponential backoff, and returns the last response once retries run
// out. Add [RetryWrites] only for writes the server makes idempotent, since a write whose response was lost
// may already have taken effect.
//
// Calling another service: generate the models for the operations you call from its openapi.yaml into
// internal/<service>client and hand-write the few calls on a webclient client (ADR 0009).
package webclient
