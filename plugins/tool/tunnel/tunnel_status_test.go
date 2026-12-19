package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpenAIHealthEvidence(t *testing.T) {
	now := time.Date(2026, 12, 19, 13, 0, 0, 0, time.UTC)
	recent := now.Add(-time.Minute)
	old := now.Add(-4 * time.Minute)
	retry := now.Add(40 * time.Second)
	for _, tt := range []struct {
		name       string
		live       int
		ready      int
		poll       map[string]any
		wantState  string
		wantLabel  string
		wantAuth   string
		wantDetail string
	}{
		{
			name: "running without poll proof", live: 200, ready: 200,
			poll: map[string]any{"status": "unknown", "state": "starting"}, wantState: "running",
			wantAuth: "Unknown", wantDetail: "Starting",
		},
		{
			name: "polling verified", live: 200, ready: 200,
			poll:      map[string]any{"status": "ok", "state": "idle", "details": map[string]any{"last_success": recent}},
			wantState: "connected", wantAuth: "OpenAI accepted the last successful poll", wantDetail: formatTunnelTime(recent),
		},
		{
			name: "stale success", live: 200, ready: 200,
			poll:      map[string]any{"status": "ok", "state": "polling", "details": map[string]any{"last_success": old}},
			wantState: "running", wantAuth: "OpenAI accepted the last successful poll", wantDetail: formatTunnelTime(old),
		},
		{
			name: "unverified liveness", live: 503, ready: 200,
			poll:      map[string]any{"status": "ok", "state": "polling", "details": map[string]any{"last_success": recent}},
			wantState: "connecting", wantAuth: "OpenAI accepted the last successful poll", wantDetail: "HTTP 503",
		},
		{
			name: "rejected authentication", live: 200, ready: 200,
			poll:      map[string]any{"status": "degraded", "state": "backoff", "details": map[string]any{"http_status": 401, "last_error": now}},
			wantState: "attention", wantAuth: "OpenAI rejected authentication · HTTP 401", wantDetail: formatTunnelTime(now),
		},
		{
			name: "access denied", live: 200, ready: 200,
			poll:      map[string]any{"status": "degraded", "state": "backoff", "details": map[string]any{"http_status": 403}},
			wantState: "attention", wantAuth: "OpenAI denied access · HTTP 403", wantDetail: "last failure HTTP 403",
		},
		{
			name: "rate limited", live: 200, ready: 200,
			poll:      map[string]any{"status": "degraded", "state": "backoff", "details": map[string]any{"http_status": 429, "next_retry": retry}},
			wantState: "backoff", wantLabel: "OpenAI rate limited", wantAuth: "Unknown", wantDetail: formatTunnelTime(retry),
		},
		{
			name: "local backpressure", live: 200, ready: 200,
			poll:      map[string]any{"status": "ok", "state": "backpressured", "details": map[string]any{"last_success": recent}},
			wantState: "running", wantLabel: "Polling paused",
			wantAuth: "OpenAI accepted the last successful poll", wantDetail: "Paused while the local queue drains",
		},
		{
			name: "unknown provider strings are redacted", live: 200, ready: 200,
			poll:      map[string]any{"status": "degraded", "state": "raw-test-secret", "details": map[string]any{"failure_category": "raw-test-secret"}},
			wantState: "running", wantAuth: "Unknown", wantDetail: "Unknown",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/healthz":
					w.WriteHeader(tt.live)
				case "/readyz":
					w.WriteHeader(tt.ready)
					_, _ = w.Write([]byte("raw-test-secret"))
				case "/health/control-plane":
					tt.poll["raw_body"] = "raw-test-secret"
					_ = json.NewEncoder(w).Encode(tt.poll)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			file := filepath.Join(t.TempDir(), "health.url")
			if err := os.WriteFile(file, []byte(server.URL), 0600); err != nil {
				t.Fatal(err)
			}

			p := providerState{Evidence: []tunnelEvidence{
				{"Process liveness", ""}, {"Local readiness", ""}, {"OpenAI polling", ""},
				{"OpenAI runtime authentication", ""}, {"ChatGPT MCP round trip", "Unverified"},
			}}
			p.applyOpenAIHealth(file, now)
			if p.State != tt.wantState || (tt.wantLabel != "" && p.Label != tt.wantLabel) || p.NextAction == "" {
				t.Fatalf("state = %q, label = %q, next = %q", p.State, p.Label, p.NextAction)
			}
			if got := p.Evidence[3].Value; got != tt.wantAuth {
				t.Fatalf("authentication = %q, want %q", got, tt.wantAuth)
			}
			out, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{tt.wantDetail, "Unverified"} {
				if !strings.Contains(string(out), want) {
					t.Errorf("evidence missing %q: %s", want, out)
				}
			}
			if strings.Contains(string(out), "raw-test-secret") {
				t.Fatal("raw client data was exposed")
			}
		})
	}
}

func TestCloudflareRouteEvidence(t *testing.T) {
	for _, tc := range []struct{ url, want string }{
		{"", "Not determined"},
		{"http://127.1.0.1:9425/redacted", "N/A · configured endpoint is loopback"},
		{"http://[::1]:9425/mcp", "N/A · configured endpoint is loopback"},
		{"https://localhost/mcp", "N/A · configured endpoint is loopback"},
		{"https://wick.example/private-mcp", "Unknown · configured endpoint is not loopback"},
	} {
		if got := cloudflareRoute(tc.url); got != tc.want {
			t.Errorf("route %q = %q, want %q", tc.url, got, tc.want)
		}
	}
}

func TestTunnelEventHistoryBoundsAndRedaction(t *testing.T) {
	var history tunnelEventHistory
	logs := newOpenAIClientLogs(history.record)
	if _, err := logs.Write([]byte(`{"msg":"poll failed; backing off","error":"raw-test-secret","status_code":429,"retry_in_ms":1200}` + "\n")); err != nil {
		t.Fatal(err)
	}
	events := history.recent()
	if len(events) != 1 || events[0].HTTPStatus != 429 || events[0].RetryMS != 1200 || events[0].Label != "OpenAI poll failed" {
		t.Fatalf("unexpected event: %+v", events)
	}
	encoded, err := json.Marshal(events)
	if err != nil || strings.Contains(string(encoded), "raw-test-secret") {
		t.Fatal("raw client data was exposed in events")
	}

	for i := 0; i < tunnelEventLimit+1; i++ {
		history.record(openAIClientEvent{category: "poll_timeout"})
	}
	events = history.recent()
	if len(events) != tunnelEventLimit || events[0].Label != "OpenAI poll timed out" || events[len(events)-1].HTTPStatus != 0 {
		t.Fatalf("unexpected bounded event history: %+v", events)
	}
}
