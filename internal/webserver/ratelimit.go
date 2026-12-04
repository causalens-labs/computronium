package webserver

import (
	"context"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"golang.org/x/time/rate"
)

// MaxLimiterKeys caps how many keys a Limiter tracks; past it the least recently used key is dropped.
const MaxLimiterKeys = 100_000

const rateLimitedMsg = "too many requests"

// Limiter is a per-key token bucket whose map is bounded by idle eviction and MaxLimiterKeys.
type Limiter struct {
	limit   rate.Limit
	burst   int
	idle    time.Duration
	maxKeys int
	now     func() time.Time

	mu   sync.Mutex
	keys map[string]*limiterEntry
	// recency is the sentinel of a circular list ordered most to least recently used.
	recency limiterEntry
}

type limiterEntry struct {
	key        string
	bucket     *rate.Limiter
	lastUsed   time.Time
	prev, next *limiterEntry
}

// NewLimiter allows burst requests per key, refilling at r; keys unused for idle are forgotten.
// Choose idle at least burst/r so eviction never refills a bucket early.
func NewLimiter(r rate.Limit, burst int, idle time.Duration) *Limiter {
	l := &Limiter{
		limit: r, burst: burst, idle: idle, maxKeys: MaxLimiterKeys, now: time.Now,
		mu: sync.Mutex{}, keys: make(map[string]*limiterEntry), recency: limiterEntry{key: "", bucket: nil, lastUsed: time.Time{}, prev: nil, next: nil},
	}
	l.recency.prev, l.recency.next = &l.recency, &l.recency
	return l
}

// Allow takes a token for key, or reports how long until one is available without consuming it.
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	entry := l.touch(key, now)
	reservation := entry.bucket.ReserveN(now, 1)
	if !reservation.OK() {
		return false, l.idle
	}
	if delay := reservation.DelayFrom(now); delay > 0 {
		reservation.CancelAt(now)
		return false, delay
	}
	return true, 0
}

// Spend takes a token for key even if none is left, so the next wait grows.
func (l *Limiter) Spend(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.touch(key, now).bucket.ReserveN(now, 1)
}

// wait reports how long until key has a token, without taking one.
func (l *Limiter) wait(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	missing := 1 - l.touch(key, now).bucket.TokensAt(now)
	switch {
	case missing <= 0:
		return 0
	case l.limit <= 0:
		return l.idle
	default:
		return time.Duration(missing / float64(l.limit) * float64(time.Second))
	}
}

// touch returns key's entry marked as used at now, evicting idle and over-cap entries.
func (l *Limiter) touch(key string, now time.Time) *limiterEntry {
	for oldest := l.recency.prev; oldest != &l.recency && now.Sub(oldest.lastUsed) >= l.idle; oldest = l.recency.prev {
		l.remove(oldest)
	}
	entry, ok := l.keys[key]
	if ok {
		unlink(entry)
	} else {
		if len(l.keys) >= l.maxKeys {
			l.remove(l.recency.prev)
		}
		entry = &limiterEntry{key: key, bucket: rate.NewLimiter(l.limit, l.burst), lastUsed: now, prev: nil, next: nil}
		l.keys[key] = entry
	}
	entry.lastUsed = now
	entry.prev, entry.next = &l.recency, l.recency.next
	l.recency.next.prev = entry
	l.recency.next = entry
	return entry
}

func (l *Limiter) remove(entry *limiterEntry) {
	unlink(entry)
	delete(l.keys, entry.key)
}

func unlink(entry *limiterEntry) {
	entry.prev.next, entry.next.prev = entry.next, entry.prev
}

// Check takes a token for key, or returns a Huma 429 carrying Retry-After.
// Use it in handlers whose key is only known after parsing the body.
func (l *Limiter) Check(key string) error {
	if ok, wait := l.Allow(key); !ok {
		return tooManyRequests(wait)
	}
	return nil
}

// Blocked returns a Huma 429 carrying Retry-After if key has no token left, without taking one.
// Pair it with Spend to count only failures, e.g. wrong passwords, so legitimate use is never limited.
func (l *Limiter) Blocked(key string) error {
	if wait := l.wait(key); wait > 0 {
		return tooManyRequests(wait)
	}
	return nil
}

func tooManyRequests(wait time.Duration) error {
	return huma.ErrorWithHeaders(huma.Error429TooManyRequests(rateLimitedMsg), http.Header{"Retry-After": {retryAfter(wait)}})
}

// ByKey returns Huma middleware limiting on key(ctx); an empty key is not limited.
func (l *Limiter) ByKey(api huma.API, key func(huma.Context) string) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		k := key(ctx)
		if k == "" {
			next(ctx)
			return
		}
		ok, wait := l.Allow(k)
		if ok {
			next(ctx)
			return
		}
		ctx.SetHeader("Retry-After", retryAfter(wait))
		if err := huma.WriteErr(api, ctx, http.StatusTooManyRequests, rateLimitedMsg); err != nil {
			loggerFromValue(ctx.Context().Value(loggerKey{})).Error("write rate limit error", "error", err)
		}
	}
}

// ByIP returns Huma middleware limiting per client (see ClientIP).
func (l *Limiter) ByIP(api huma.API) func(huma.Context, func(huma.Context)) {
	return l.ByKey(api, func(ctx huma.Context) string { return clientKey(ctx.RemoteAddr()) })
}

type clientIPKey struct{}

// ClientIP returns the rate-limit key of the request's client, as set by RequestLog.
func ClientIP(ctx context.Context) string {
	if ip, ok := ctx.Value(clientIPKey{}).(string); ok {
		return ip
	}
	return ""
}

// clientKey is the host of remoteAddr, widened to its /64 for IPv6 since one client usually owns a whole /64.
// Only RemoteAddr is used: proxy headers are spoofable.
func clientKey(remoteAddr string) string {
	host := remoteHost(remoteAddr)
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	addr = addr.Unmap()
	if prefix, err := addr.Prefix(64); err == nil && addr.Is6() {
		return prefix.String()
	}
	return addr.String()
}

// retryAfter formats wait as whole seconds, rounded up and at least 1.
func retryAfter(wait time.Duration) string {
	return strconv.Itoa(max(1, int(math.Ceil(wait.Seconds()))))
}
