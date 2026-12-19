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

func TestMaskCredential(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", "Not set"},
		{"   ", "Not set"},
		{"short-val", "Stored (too short to preview)"},
		{"wick_enc_abcdef0123456789", "Not readable (wick_enc_ value: per-user token, tools cannot decrypt it)"},
		{"wick_cenc_abcdef0123456789", "Not readable (wick_cenc_ value: server key cannot decrypt it)"},
		{"sk-test-0123456789-xyz", "sk-...xyz"},
		{"  abcdefghijklmnop  ", "abc...nop"},
	} {
		if got := maskCredential(tc.in); got != tc.want {
			t.Errorf("maskCredential(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestLocalMCPURL(t *testing.T) {
	t.Setenv("WICK_PORT", "")
	t.Setenv("PORT", "")
	if got := localMCPURL(); got != "http://127.0.0.1:9425" {
		t.Errorf("default = %q", got)
	}
	t.Setenv("PORT", "8080")
	if got := localMCPURL(); got != "http://127.0.0.1:8080" {
		t.Errorf("PORT = %q", got)
	}
	t.Setenv("WICK_PORT", "9500")
	if got := localMCPURL(); got != "http://127.0.0.1:9500" {
		t.Errorf("WICK_PORT = %q", got)
	}
	t.Setenv("WICK_PORT", "not-a-port")
	if got := localMCPURL(); got != "http://127.0.0.1:8080" {
		t.Errorf("invalid WICK_PORT = %q", got)
	}
}

func TestProviderSettingsMasksCredentials(t *testing.T) {
	s := settings{TunnelID: "tunnel_example", RuntimeKey: "runtime-test-secret", WickToken: "pat-test-secret", MCPURL: "http://127.0.0.1:9425", CloudflareToken: "cloudflare-test-secret"}
	out, err := json.Marshal([][]tunnelEvidence{providerSettings(openAIProvider, s), providerSettings("cloudflare", s)})
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{s.RuntimeKey, s.WickToken, s.CloudflareToken} {
		if strings.Contains(string(out), secret) {
			t.Fatal("credential leaked")
		}
	}
	for _, want := range []string{"tunnel_example", "run...ret", "pat...ret", "clo...ret", "http://127.0.0.1:9425/mcp", "OAuth discovery disabled"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("settings missing %q: %s", want, out)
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

func TestEncryptedCredentialBlocksLaunch(t *testing.T) {
	s := settings{Enabled: "true", TunnelID: "tunnel_example", RuntimeKey: "wick_cenc_0123456789abcdef", MCPURL: "http://127.0.0.1:9425"}
	if s.valid(openAIProvider) {
		t.Fatal("an encrypted runtime key must not be launched")
	}
	if got := s.unresolvedCredential(openAIProvider); got != "OpenAI runtime key" {
		t.Fatalf("unresolved = %q", got)
	}
	s.RuntimeKey, s.WickToken = "sk-test-0123456789-xyz", "wick_enc_0123456789abcdef"
	if s.valid(openAIProvider) || s.unresolvedCredential(openAIProvider) != "Wick PAT" {
		t.Fatal("an encrypted Wick PAT must block the launch")
	}
	s.WickToken = ""
	if !s.valid(openAIProvider) {
		t.Fatal("plaintext settings must stay valid")
	}
	c := newController(t.TempDir())
	s.RuntimeKey = "wick_enc_0123456789abcdef"
	st := c.providerStatus(openAIProvider, s)
	if st.State != "attention" || !strings.Contains(st.NextAction, "OpenAI runtime key") {
		t.Fatalf("status = %+v", st)
	}
}
