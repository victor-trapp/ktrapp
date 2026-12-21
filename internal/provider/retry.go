package provider

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Delay persists across refreshes. Add positive jitter above a server's
// minimum, including when several terminals were started at once.
type retryDelay struct {
	next     time.Time
	attempts int
}

func (b *retryDelay) fail(now time.Time, minimum time.Duration) {
	wait := min(5*time.Minute, 10*time.Second<<min(b.attempts, 5))
	b.attempts++
	b.next = now.Add(max(wait, minimum) + rand.N(wait/4))
}

func retryAfter(s string, now time.Time) time.Duration {
	if sec, err := strconv.ParseUint(s, 10, 32); err == nil {
		return time.Duration(sec) * time.Second
	}
	if at, err := http.ParseTime(s); err == nil {
		return at.Sub(now)
	}
	return 0
}

// readGate shares overload state across discovery, list and streaming clients.
// It does not retry mutations or touch non-GET requests. Ignore query strings:
// changing timeout, selector or resourceVersion must not bypass a cooldown.
type readGate struct {
	now     func() time.Time
	mu      sync.Mutex
	blocked map[string]retryDelay
}

type guardedTransport struct {
	gate *readGate
	next http.RoundTripper
}

func (t guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet {
		return t.next.RoundTrip(req)
	}
	path := req.URL.Path
	g := t.gate
	now := g.now()
	g.mu.Lock()
	state, known := g.blocked[path]
	g.mu.Unlock()
	if now.Before(state.next) {
		return nil, fmt.Errorf("backing off after API failure until %s", state.next.Format("15:04:05"))
	}
	resp, err := t.next.RoundTrip(req)
	if errors.Is(req.Context().Err(), context.Canceled) {
		return resp, err
	}
	failed := err != nil || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
	if !failed && !known {
		return resp, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !failed {
		if g.blocked[path].next.Equal(state.next) {
			delete(g.blocked, path)
		}
		return resp, err
	}
	now = g.now()
	var minimum time.Duration
	if resp != nil {
		minimum = retryAfter(resp.Header.Get("Retry-After"), now)
		// We own this retry. Otherwise client-go also sleeps/retries in
		// the same refresh, consuming the deadline and duplicating work.
		resp.Header.Del("Retry-After")
	}
	if g.blocked == nil {
		g.blocked = make(map[string]retryDelay)
	}
	for k, v := range g.blocked {
		if now.Sub(v.next) > 10*time.Minute {
			delete(g.blocked, k)
		}
	}
	state.fail(now, minimum)
	if state.next.After(g.blocked[path].next) {
		g.blocked[path] = state
	}
	return resp, err
}
