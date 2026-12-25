package nodeclient

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestGateBackoffSingleProbeAndRetryAfter(t *testing.T) {
	now := time.Unix(1700000000, 0)
	b := &gateBackoff{now: func() time.Time { return now }, jitter: func(time.Duration) time.Duration { return 0 }}
	initial, _, err := b.begin()
	if initial || err != nil {
		t.Fatal("healthy request denied")
	}
	b.finish(false, 0, &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"900"}}}, nil)
	if _, _, e := b.begin(); e == nil {
		t.Fatal("immediate retry allowed")
	}
	now = now.Add(14 * time.Minute)
	if b.pending() == nil {
		t.Fatal("retry-after ignored")
	}
	now = now.Add(time.Minute)
	probe, generation, err := b.begin()
	if !probe || err != nil {
		t.Fatal("half-open probe unavailable")
	}
	if _, _, e := b.begin(); e == nil {
		t.Fatal("parallel probe allowed")
	}
	b.finish(false, 0, &http.Response{StatusCode: 200}, nil)
	if _, _, e := b.begin(); e == nil {
		t.Fatal("old response reopened circuit")
	}
	b.finish(true, generation, &http.Response{StatusCode: 503}, nil)
	if b.pending() == nil {
		t.Fatal("failed probe did not reopen circuit")
	}
	now = now.Add(10 * time.Minute)
	probe, generation, err = b.begin()
	if !probe || err != nil {
		t.Fatal("next half-open probe unavailable")
	}
	b.finish(true, generation, &http.Response{StatusCode: 200}, nil)
	if probe, generation, err = b.begin(); probe || err != nil {
		t.Fatal("successful probe did not restore normal operation")
	}
}

func TestGateBackoffBoundsAndIdentity(t *testing.T) {
	now := time.Now()
	if got := retryAfterDelay("99999999999999999999999999999999999", now); got != 24*time.Hour {
		t.Fatal(got)
	}
	if got := retryAfterDelay(now.Add(2*time.Hour).UTC().Format(http.TimeFormat), now); got < 119*time.Minute || got > 2*time.Hour {
		t.Fatal(got)
	}
	if retryAfterDelay("tomorrow-ish", now) != 0 {
		t.Fatal("unverified quota text interpreted")
	}
	a := sharedGateBackoff("https://gate.test", "one", "finger-a")
	if a != sharedGateBackoff("https://gate.test", "one", "finger-a") {
		t.Fatal("fresh client did not reuse breaker")
	}
	if a == sharedGateBackoff("https://gate.test", "one", "finger-b") {
		t.Fatal("different device shared breaker")
	}
	base := &backoffGateTransport{base: &http.Transport{}, backoff: a}
	cloned, closeIdle, ok := cloneGateTransport(base, time.Minute)
	defer closeIdle()
	clone, ok2 := cloned.(*backoffGateTransport)
	if !ok || !ok2 || clone.backoff != a || clone.base.ResponseHeaderTimeout != time.Minute {
		t.Fatal("clone bypasses shared breaker")
	}
	b := &gateBackoff{now: func() time.Time { return now }, jitter: func(time.Duration) time.Duration { return 0 }}
	b.finish(false, 0, &http.Response{StatusCode: 503}, nil)
	now = now.Add(5 * time.Minute)
	probe, generation, e := b.begin()
	if !probe || e != nil {
		t.Fatal(e)
	}
	b.finish(true, generation, nil, errors.New("network timeout"))
	if b.pending() == nil {
		t.Fatal("failed probe allowed immediate retry")
	}
}

func TestGateBackoffTransportDoesNotSendBlockedRequests(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	now := time.Unix(1700000000, 0)
	breaker := &gateBackoff{now: func() time.Time { return now }, jitter: func(time.Duration) time.Duration { return 0 }}
	base := &backoffGateTransport{base: server.Client().Transport.(*http.Transport), backoff: breaker}
	client := &http.Client{Transport: base}
	res, e := client.Get(server.URL)
	if e != nil || res.StatusCode != 429 {
		t.Fatalf("first response: %v", e)
	}
	res.Body.Close()
	bulk, closeIdle, ok := cloneGateTransport(base, time.Minute)
	defer closeIdle()
	if !ok {
		t.Fatal("clone unavailable")
	}
	private := &http.Client{Transport: bulk}
	for _, c := range []*http.Client{client, private, client} {
		if r, e := c.Get(server.URL); e == nil {
			r.Body.Close()
			t.Fatal("blocked request reached network")
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("blocked requests sent: %d", calls.Load())
	}
	now = now.Add(5 * time.Minute)
	res, e = private.Get(server.URL)
	if e != nil || res.StatusCode != 200 {
		t.Fatalf("probe: %v", e)
	}
	res.Body.Close()
	if calls.Load() != 2 {
		t.Fatal("one probe expected")
	}
}

// Advance only the injected test clock after checking the cooling state.
// Production never shortcuts the delay; exact retry invariants are tested
// after expiry without sleeping in the unit test.
func expireGateBackoffForTest(t *testing.T, c *Client) {
	t.Helper()
	transport, ok := c.http.Transport.(*backoffGateTransport)
	if !ok {
		t.Fatal("missing shared transport")
	}
	b := transport.backoff
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failures == 0 || !b.now().Before(b.until) {
		t.Fatal("backoff not active")
	}
	next := b.until.Add(time.Second)
	b.now = func() time.Time { return next }
}

func TestGateBackoffProbeCannotDiscardNewerFailure(t *testing.T) {
	now := time.Unix(1700000000, 0)
	b := &gateBackoff{now: func() time.Time { return now }, jitter: func(time.Duration) time.Duration { return 0 }}
	b.finish(false, 0, &http.Response{StatusCode: 503}, nil)
	now = now.Add(5 * time.Minute)
	probe, generation, err := b.begin()
	if !probe || err != nil {
		t.Fatal(err)
	}
	b.finish(false, 0, &http.Response{StatusCode: 503}, nil)
	b.finish(true, generation, &http.Response{StatusCode: 200}, nil)
	if b.pending() == nil {
		t.Fatal("probe success erased newer outage")
	}
}
