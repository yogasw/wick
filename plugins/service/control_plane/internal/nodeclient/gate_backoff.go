package nodeclient

import (
	"context"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Gate outage state is shared across proof clients recreated by each native
// supervisor tick. It is keyed by public pinned origin and device identity,
// never by credentials. No request is retried inside this transport.
type gateBackoff struct {
	mu         sync.Mutex
	failures   int
	until      time.Time
	probing    bool
	generation uint64
	now        func() time.Time
	jitter     func(time.Duration) time.Duration
}

var deviceGateBackoffs sync.Map

// gateBackoffBase is the first outage delay; each failed probe doubles it.
const gateBackoffBase = 30 * time.Second

func newGateBackoff() *gateBackoff {
	return &gateBackoff{now: time.Now, jitter: func(d time.Duration) time.Duration {
		return time.Duration(rand.Int64N(int64(d/5 + 1)))
	}}
}

func sharedGateBackoff(origin, workspace, fingerprint string) *gateBackoff {
	key := origin + "\x00" + workspace + "\x00" + fingerprint
	v, _ := deviceGateBackoffs.LoadOrStore(key, newGateBackoff())
	return v.(*gateBackoff)
}

func (b *gateBackoff) pending() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.now().Before(b.until) {
		return &GateRateLimit{RetryAfter: b.until.Sub(b.now())}
	}
	if b.probing {
		return &GateRateLimit{RetryAfter: time.Minute}
	}
	return nil
}

func (b *gateBackoff) begin() (bool, uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if now.Before(b.until) {
		return false, 0, &GateRateLimit{RetryAfter: b.until.Sub(now)}
	}
	if b.failures > 0 {
		if b.probing {
			return false, 0, &GateRateLimit{RetryAfter: time.Minute}
		}
		b.probing = true
		return true, b.generation, nil
	}
	return false, b.generation, nil
}

func retryAfterDelay(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil && seconds > 0 {
		return time.Duration(min(seconds, uint64(24*60*60))) * time.Second
	} else if number, ok := err.(*strconv.NumError); ok && number.Err == strconv.ErrRange &&
		value != "" && strings.Trim(value, "0123456789") == "" {
		return 24 * time.Hour
	}
	if t, err := http.ParseTime(value); err == nil && t.After(now) {
		return min(24*time.Hour, t.Sub(now))
	}
	return 0
}

func (b *gateBackoff) finish(probe bool, generation uint64, response *http.Response, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if probe {
		b.probing = false
	}
	outage := response != nil && (response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500)
	if probe && err != nil {
		outage = true
	}
	if !outage {
		// An earlier successful request already in flight cannot reset a
		// circuit opened by a concurrent failed request.
		if probe && generation == b.generation {
			b.failures, b.until = 0, time.Time{}
		}
		return
	}
	b.generation++
	// A single 5xx (a deploy, one cold isolate) used to silence every device
	// request for 5+ minutes, including activation polls on a deadline.
	// Start at 30 s and double per failed probe up to the same 1 h ceiling;
	// an explicit Retry-After still wins.
	b.failures = min(b.failures+1, 8)
	delay := min(time.Hour, gateBackoffBase*time.Duration(1<<(b.failures-1)))
	delay += b.jitter(delay)
	now := b.now()
	if response != nil {
		delay = max(delay, retryAfterDelay(response.Header.Get("Retry-After"), now))
	}
	b.until = maxTime(b.until, now.Add(delay))
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

type backoffGateTransport struct {
	base    *http.Transport
	backoff *gateBackoff
}

func (t *backoffGateTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	probe, generation, err := t.backoff.begin()
	if err != nil {
		return nil, err
	}
	resp, err := t.base.RoundTrip(r)
	t.backoff.finish(probe, generation, resp, err)
	return resp, err
}

func (t *backoffGateTransport) CloseIdleConnections() { t.base.CloseIdleConnections() }

func cloneGateTransport(base http.RoundTripper, limit time.Duration) (http.RoundTripper, func(), bool) {
	switch transport := base.(type) {
	case *backoffGateTransport:
		clone := transport.base.Clone()
		clone.ResponseHeaderTimeout = limit
		return &backoffGateTransport{base: clone, backoff: transport.backoff}, clone.CloseIdleConnections, true
	case *http.Transport:
		clone := transport.Clone()
		clone.ResponseHeaderTimeout = limit
		return clone, clone.CloseIdleConnections, true
	default:
		return nil, func() {}, false
	}
}

// Check before reserving a durable proof sequence for a request known to be
// locally suspended. The transport also gates races and every cloned client.
func (c *Client) gatePending(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if t, ok := c.http.Transport.(*backoffGateTransport); ok {
		return t.backoff.pending()
	}
	return nil
}

// GateRateLimit carries a bounded retry delay from Gate; callers wait rather
// than reusing a proof or polling in a busy loop.
type GateRateLimit struct{ RetryAfter time.Duration }

func (e *GateRateLimit) Error() string { return "gate rate limited" }

// proofIntent is the signed intent of a proof-bound device call.
type proofIntent struct {
	Action    string `json:"action"`
	Workspace string `json:"workspace"`
	ActorNode string `json:"actor_node"`
	Reference string `json:"reference"`
}
