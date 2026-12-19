package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOpenAIControllerRecoversOnlyUnhealthyManagedProcess(t *testing.T) {
	var live atomic.Bool
	live.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			if live.Load() {
				w.WriteHeader(http.StatusOK)
			} else {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		case "/readyz":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/health/control-plane":
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	c := newController(t.TempDir())
	c.cfg = settings{Enabled: "true", TunnelID: "test", RuntimeKey: "test", MCPURL: "http://localhost:9425/mcp"}
	ready := filepath.Join(c.dir, "openai-health.url")
	if err := os.WriteFile(ready, []byte(server.URL), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	done := make(chan struct{})
	ch := &child{
		cancel: func() { close(done) }, done: done, ready: ready,
		fingerprint: c.cfg.fingerprint(openAIProvider),
		launchedAt:  now.Add(-openAIStartupGrace),
		openAILogs:  newOpenAIClientLogs(func(openAIClientEvent) {}),
	}
	c.children[openAIProvider] = ch
	managed := func(string) bool { return false }
	external := func(string) bool { return true }
	for i := 0; i < openAIFailureLimit; i++ {
		c.superviseOpenAI(now, managed)
	}
	if c.children[openAIProvider] != ch || ch.openAIHealth.failures != 0 {
		t.Fatal("readiness or control-plane errors triggered recovery")
	}

	live.Store(false)
	ch.launchedAt = now
	for i := 0; i < openAIFailureLimit; i++ {
		c.superviseOpenAI(now, managed)
	}
	if ch.openAIHealth.failures != 0 {
		t.Fatal("liveness failed inside startup grace")
	}

	now = now.Add(openAIStartupGrace)
	for i := 0; i < openAIFailureLimit; i++ {
		c.superviseOpenAI(now, external)
	}
	if ch.openAIHealth.failures != 0 {
		t.Fatal("external systemd service was checked for a managed restart")
	}
	for i := 1; i < openAIFailureLimit; i++ {
		c.superviseOpenAI(now, managed)
		if c.children[openAIProvider] != ch {
			t.Fatal("child stopped before the failure threshold")
		}
		now = now.Add(5 * time.Second)
	}
	c.superviseOpenAI(now, managed)
	if c.children[openAIProvider] != nil || c.openAIRestarts.next != now.Add(openAIRestartMin) {
		t.Fatal("child was not stopped with the initial cooldown")
	}
}

func TestOpenAIRestartBackoff(t *testing.T) {
	var backoff openAIRestartBackoff
	var health openAIChildHealth
	now := time.Now()
	retryUntil := now.Add(10 * time.Minute)

	for i := 0; i < openAIFailureLimit; i++ {
		if backoff.observe(&health, false, now, retryUntil) {
			t.Fatal("recovery bypassed the rate-limit window")
		}
	}
	if !backoff.observe(&health, false, retryUntil, retryUntil) {
		t.Fatal("recovery did not resume after the rate-limit window")
	}

	backoff.restarted(retryUntil)
	if backoff.observe(&health, false, backoff.next.Add(-time.Second), time.Time{}) {
		t.Fatal("recovery bypassed the cooldown")
	}
	// A successful sample resets consecutive failures but not restart history.
	now = backoff.next
	if backoff.observe(&health, true, now, time.Time{}) || health.failures != 0 {
		t.Fatal("successful liveness did not reset failures")
	}
	backoff.restarted(now)
	if backoff.delay != 2*openAIRestartMin {
		t.Fatalf("restart cooldown = %s", backoff.delay)
	}
	for i := 0; i < 10; i++ {
		backoff.restarted(now)
	}
	if backoff.delay != openAIRestartMax {
		t.Fatalf("restart cooldown cap = %s", backoff.delay)
	}
	backoff.observe(&health, true, now.Add(openAIStablePeriod), time.Time{})
	if backoff.delay != 0 {
		t.Fatal("a stable period did not reset the cooldown history")
	}
}

func TestOpenAIClientLogsAllowlistAndBounds(t *testing.T) {
	var events []openAIClientEvent
	l := newOpenAIClientLogs(func(event openAIClientEvent) { events = append(events, event) })
	parts := []string{
		`{"msg":"arbitrary secret log"}` + "\n",
		`{"msg":"poll failed; backing off","error":"secret runtime key","retry_in_ms":60000,"status_`,
		"code\":429,\"private_header\":\"secret PAT\"}\n",
		`{"msg":"poll failed; backing off","retry_in_ms":120000,"status_code":429}` + "\n",
		strings.Repeat("x", openAILogLineLimit+1),
		`{"msg":"poll timed out; backing off","status_code":599}` + "\n",
		`{"msg":"poller recovered; polling operational","status_code":600,"retry_in_ms":9000000000000000000}` + "\n",
	}
	for _, part := range parts {
		n, err := l.Write([]byte(part))
		if err != nil || n != len(part) || cap(l.line) != openAILogLineLimit {
			t.Fatal("writer failed to accept input within its buffer bound")
		}
	}
	if len(events) != 2 {
		t.Fatalf("emitted %d events, want 2", len(events))
	}
	if events[0] != (openAIClientEvent{category: "poll_failed", statusCode: 429, retry: time.Minute}) {
		t.Fatalf("unexpected outbound diagnostic: %+v", events[0])
	}
	if events[1] != (openAIClientEvent{category: "poll_recovered"}) {
		t.Fatalf("unexpected outbound diagnostic: %+v", events[1])
	}
	if time.Until(l.retryDeadline()) < 90*time.Second {
		t.Fatal("rate-limited diagnostics did not extend the retry deadline")
	}
}
