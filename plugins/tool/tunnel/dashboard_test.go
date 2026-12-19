package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/yogasw/wick/pkg/tool"
)

func TestTunnelStaticRoute(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/tools/tunnel/static/tunnel.js?v=0.1.1", nil)
	tool.StaticHandler("/tools/tunnel/static/", staticFiles).ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "tunnel-dashboard") {
		t.Fatalf("dashboard script not served: %d", w.Code)
	}
}

func TestOpenAIAuthEnv(t *testing.T) {
	if got := openAIAuthEnv(""); !reflect.DeepEqual(got, []string{"MCP_OAUTH_DISCOVERY=auto"}) {
		t.Fatalf("unexpected OAuth mode")
	}
	want := []string{"MCP_EXTRA_HEADERS=Authorization: env:WICK_MCP_AUTH_HEADER", "WICK_MCP_AUTH_HEADER=Bearer test-placeholder", "MCP_OAUTH_DISCOVERY=disabled"}
	if got := openAIAuthEnv("test-placeholder"); !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected PAT mode")
	}
}

func TestDashboardInitialValues(t *testing.T) {
	s := settings{Enabled: "true", TunnelID: "tunnel_example", RuntimeKey: "runtime-test-secret", WickToken: "pat-test-secret", MCPURL: "http://localhost:9425/sensitive-test-path", CloudflareToken: "cloudflare-test-secret"}
	d := dashboardData{Host: "linux/amd64", Config: publicConfig(s), Providers: []providerState{{Provider: openAIProvider, Enabled: true, State: "running", Label: "Running · polling unverified"}, {Provider: "cloudflare", State: "stopped"}}}
	var b bytes.Buffer
	if err := dashboardTemplate.Execute(&b, d); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{s.RuntimeKey, s.WickToken, s.CloudflareToken, "sensitive-test-path"} {
		if strings.Contains(b.String(), secret) || bytes.Contains(encoded, []byte(secret)) {
			t.Fatal("secret leaked")
		}
	}
	for _, visible := range []string{"tunnel_example", "Running · polling unverified", "OAuth discovery disabled", "/manager/tools/tunnel", "run...ret", "pat...ret", "clo...ret"} {
		if !strings.Contains(b.String(), visible) {
			t.Errorf("missing initial dashboard value %q", visible)
		}
	}
	if strings.Contains(b.String(), "text-green-600") {
		t.Error("running or stopped cards were marked green")
	}
	if strings.Contains(b.String(), "<form") {
		t.Error("duplicate settings form")
	}
}

func TestProviderFingerprintsIndependent(t *testing.T) {
	s := settings{MCPURL: "http://localhost:9425", CloudflareToken: "a"}
	next := s
	next.CloudflareToken = "b"
	if s.fingerprint(openAIProvider) != next.fingerprint(openAIProvider) {
		t.Error("Cloudflare edit must not restart OpenAI")
	}
	next = s
	next.MCPURL = "http://localhost:9426"
	if s.fingerprint("cloudflare") != next.fingerprint("cloudflare") {
		t.Error("OpenAI edit must not restart Cloudflare")
	}
}
