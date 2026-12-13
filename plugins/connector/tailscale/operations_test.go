package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/yogasw/wick/pkg/connector"
)

func TestResolveEndpoint(t *testing.T) {
	tests := []struct {
		name     string
		endpoint string
		wantErr  bool
	}{
		{name: "normal endpoint", endpoint: "/tailnet/-/devices"},
		{name: "reject absolute url", endpoint: "https://example.com/", wantErr: true},
		{name: "reject network path", endpoint: "//example.com/path", wantErr: true},
		{name: "reject query", endpoint: "/tailnet/-/devices?limit=2", wantErr: true},
		{name: "reject parent traversal", endpoint: "/tailnet/../devices", wantErr: true},
		{name: "reject backslash", endpoint: "/tailnet\\devices", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := connector.NewCtx(context.Background(), "", map[string]string{"tailnet": "example.com"}, nil, nil, nil, nil)
			got, err := resolveEndpoint(ctx, tt.endpoint)
			if (err != nil) != tt.wantErr {
				t.Fatalf("resolveEndpoint() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.endpoint {
				t.Fatalf("resolveEndpoint() = %q, want %q", got, tt.endpoint)
			}
		})
	}
}

type markerMasker struct{}

func (markerMasker) Mask(data string, values []string, _ bool) string {
	for _, value := range values {
		data = strings.ReplaceAll(data, value, "wick_enc_masked")
	}
	return data
}

func TestResolveEndpointUsesConfiguredTailnet(t *testing.T) {
	ctx := connector.NewCtx(context.Background(), "", map[string]string{"tailnet": "team.example.com"}, nil, nil, nil, nil)
	got, err := resolveEndpoint(ctx, "/tailnet/{tailnet}/devices")
	if err != nil {
		t.Fatal(err)
	}
	if got != "/tailnet/team.example.com/devices" {
		t.Fatalf("resolveEndpoint() = %q", got)
	}
}

func TestParseQuery(t *testing.T) {
	got, err := parseQuery(`{"limit":"10","hostname":"phone"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got.Get("limit") != "10" || got.Get("hostname") != "phone" {
		t.Fatalf("unexpected query values: %v", got)
	}
	if _, err := parseQuery(`{"limit":10}`); err == nil {
		t.Fatal("expected non-string query value to be rejected")
	}
}

func TestCallAPIUsesBearerAndReturnsJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Errorf("Authorization = %q", got)
		}
		if r.URL.Path != "/api/v2/tailnet/-/devices" {
			t.Errorf("path = %q", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"devices":[{"name":"phone"}]}`)
	}))
	defer server.Close()

	ctx := connector.NewCtx(context.Background(), "", map[string]string{"api_key": "test-token"}, nil, server.Client(), nil, nil)
	got, err := callAPI(ctx, http.MethodGet, server.URL+"/api/v2/tailnet/-/devices", nil)
	if err != nil {
		t.Fatal(err)
	}
	result, ok := got.(map[string]any)
	if !ok || result["devices"] == nil {
		t.Fatalf("unexpected response: %#v", got)
	}
}

func TestCallAPIRejectsLargeResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", maxResponseSize+1))
	}))
	defer server.Close()
	ctx := connector.NewCtx(context.Background(), "", nil, nil, server.Client(), nil, nil)
	if _, err := callAPI(ctx, http.MethodGet, server.URL, nil); err == nil {
		t.Fatal("expected oversized response to fail")
	}
}

func TestCallAPIMasksAPIKeysInResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"key":"tskey-auth-abc123"}`)
	}))
	defer server.Close()
	ctx := connector.NewCtx(context.Background(), "", nil, nil, server.Client(), nil, markerMasker{})
	got, err := callAPI(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	result := got.(map[string]any)
	if result["key"] != "wick_enc_masked" {
		t.Fatalf("API key was not masked: %#v", result)
	}
}

func TestValidHost(t *testing.T) {
	for _, host := range []string{"vps1", "vps-1.example.ts.net", "100.64.0.1", "fd7a:115c:a1e0::1"} {
		if !validHost(host) {
			t.Errorf("validHost(%q) = false", host)
		}
	}
	for _, host := range []string{"", "-flag", "host;id", "https://host", "user@host", "host name"} {
		if validHost(host) {
			t.Errorf("validHost(%q) = true", host)
		}
	}
}

func TestBuildSSHArgsUsesOpenSSHOverTailscale(t *testing.T) {
	knownHosts := filepath.Join(t.TempDir(), "palembang-known-hosts")
	got, err := buildSSHArgs("100.71.195.17", "root", "id", knownHosts)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=8",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile=" + knownHosts,
		"-o", "ProxyCommand=tailscale nc %h %p",
		"root@100.71.195.17", "id",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buildSSHArgs() = %#v, want %#v", got, want)
	}
}

func TestBuildSSHArgsRejectsRelativeKnownHostsPath(t *testing.T) {
	if _, err := buildSSHArgs("100.71.195.17", "root", "id", "known_hosts"); err == nil {
		t.Fatal("expected relative known-hosts path to be rejected")
	}
}

func TestParseArgs(t *testing.T) {
	args, err := parseArgs(`["status","--json"]`)
	if err != nil || len(args) != 2 || args[0] != "status" {
		t.Fatalf("parseArgs() = %#v, %v", args, err)
	}
	for _, raw := range []string{"", "{}", `["a\u0000b"]`} {
		if _, err := parseArgs(raw); err == nil {
			t.Errorf("parseArgs(%q) should fail", raw)
		}
	}
}

func TestValidateServicePath(t *testing.T) {
	valid := filepath.Join(t.TempDir(), "tailscaled")
	got, err := validateServicePath(valid)
	if err != nil || got != valid {
		t.Fatalf("validateServicePath(%q) = %q, %v", valid, got, err)
	}
	for _, path := range []string{"", "relative/path", "/tmp/tailscaled\n"} {
		if _, err := validateServicePath(path); err == nil {
			t.Errorf("validateServicePath(%q) should fail", path)
		}
	}
}

func TestRecoverLocalDaemonRunsRunitAndChecksStatus(t *testing.T) {
	dir := t.TempDir()
	servicePath := filepath.Join(dir, "tailscaled")
	if err := os.Mkdir(servicePath, 0o700); err != nil {
		t.Fatal(err)
	}
	svBin := filepath.Join(dir, "sv")
	tailscaleBin := filepath.Join(dir, "tailscale")
	writeTestExecutable(t, svBin, "#!/bin/sh\ntest \"$1\" = up && test \"$2\" = \""+servicePath+"\"\n")
	writeTestExecutable(t, tailscaleBin, "#!/bin/sh\ntest \"$1\" = status && echo '100.71.195.17 active'\n")

	got, err := recoverLocalDaemon(context.Background(), tailscaleBin, svBin, servicePath)
	if err != nil {
		t.Fatal(err)
	}
	result, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("unexpected recovery result type: %T", got)
	}
	status, ok := result["status"].(string)
	if !ok || result["service"] != "up" || !strings.Contains(status, "active") {
		t.Fatalf("unexpected recovery result: %#v", got)
	}
}

func writeTestExecutable(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverLocalDaemonReportsSupervisorFailure(t *testing.T) {
	dir := t.TempDir()
	svBin := filepath.Join(dir, "sv")
	tailscaleBin := filepath.Join(dir, "tailscale")
	writeTestExecutable(t, svBin, "#!/bin/sh\nexit 1\n")
	writeTestExecutable(t, tailscaleBin, "#!/bin/sh\nexit 1\n")

	if _, err := recoverLocalDaemon(context.Background(), tailscaleBin, svBin, filepath.Join(dir, "tailscaled")); err == nil {
		t.Fatal("expected runit failure to be returned")
	}
}

func TestMaybeRecoverLocalDaemonStartsConfiguredServiceOnce(t *testing.T) {
	dir := t.TempDir()
	servicePath := filepath.Join(dir, "tailscaled")
	if err := os.Mkdir(servicePath, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "started")
	svBin := filepath.Join(dir, "sv")
	tailscaleBin := filepath.Join(dir, "tailscale")
	writeTestExecutable(t, svBin, "#!/bin/sh\ntest \"$1\" = up && test \"$2\" = \""+servicePath+"\" && touch \""+marker+"\"\n")
	writeTestExecutable(t, tailscaleBin, "#!/bin/sh\nif [ -f \""+marker+"\" ]; then echo active; exit 0; fi\nexit 1\n")
	c := connector.NewCtx(context.Background(), "", map[string]string{
		"tailscale_service_path": servicePath,
		"runit_sv_path":          svBin,
	}, nil, nil, nil, nil)

	recovered, err := maybeRecoverLocalDaemon(context.Background(), c, tailscaleBin)
	if err != nil {
		t.Fatal(err)
	}
	if !recovered {
		t.Fatal("expected daemon recovery")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("runit recovery did not run: %v", err)
	}
}

func TestMaybeRecoverLocalDaemonSkipsSupervisorWhenHealthy(t *testing.T) {
	dir := t.TempDir()
	servicePath := filepath.Join(dir, "tailscaled")
	if err := os.Mkdir(servicePath, 0o700); err != nil {
		t.Fatal(err)
	}
	tailscaleBin := filepath.Join(dir, "tailscale")
	writeTestExecutable(t, tailscaleBin, "#!/bin/sh\necho active\n")
	c := connector.NewCtx(context.Background(), "", map[string]string{
		"tailscale_service_path": servicePath,
		"runit_sv_path":          filepath.Join(dir, "missing-sv"),
	}, nil, nil, nil, nil)

	recovered, err := maybeRecoverLocalDaemon(context.Background(), c, tailscaleBin)
	if err != nil {
		t.Fatal(err)
	}
	if recovered {
		t.Fatal("healthy daemon should not trigger recovery")
	}
}
