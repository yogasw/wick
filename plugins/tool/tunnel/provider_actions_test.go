package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestProviderControls(t *testing.T) {
	s := settings{Enabled: "true", TunnelID: "tunnel_example", RuntimeKey: "test", MCPURL: "http://localhost:9425"}
	for _, tc := range []struct {
		name, enabled, url, source, operation string
		active, external                      bool
		want                                  providerControls
	}{
		{"running even during authentication errors", "true", s.MCPURL, "managed", "", true, false, providerControls{Stop: true, Restart: true, InstallLabel: "Update client"}},
		{"stopped", "true", s.MCPURL, "PATH", "", false, false, providerControls{Start: true, InstallLabel: "Update client"}},
		{"starting", "true", s.MCPURL, "PATH", "start", false, false, providerControls{Pending: "Starting client…"}},
		{"stopping", "true", s.MCPURL, "PATH", "stop", false, false, providerControls{Pending: "Stopping client…"}},
		{"restarting", "true", s.MCPURL, "PATH", "restart", false, false, providerControls{Pending: "Restarting client…"}},
		{"external", "false", s.MCPURL, "PATH", "", true, true, providerControls{}},
		{"disabled", "false", s.MCPURL, "managed", "", false, false, providerControls{InstallLabel: "Update client"}},
		{"unconfigured", "true", "", "managed", "", false, false, providerControls{InstallLabel: "Update client"}},
		{"missing client", "true", s.MCPURL, "unavailable", "", false, false, providerControls{InstallLabel: "Install client"}},
		{"running with removed executable", "true", s.MCPURL, "unavailable", "", true, false, providerControls{Stop: true, InstallLabel: "Install client"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.Enabled, s.MCPURL = tc.enabled, tc.url
			controls := controlsForProvider(s, openAIProvider, tc.source, tc.operation, tc.active, tc.external)
			if controls != tc.want {
				t.Errorf("got %#v, want %#v", controls, tc.want)
			}
		})
	}
}

func TestRestartWaitsForPreviousProcessAndRejectsOverlappingStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX executable fixture")
	}
	dir := t.TempDir()
	const provider = "cloudflare"
	binDir := filepath.Join(dir, "bin", provider, "test")
	if err := os.MkdirAll(binDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "..", "current"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, clientName(provider)), []byte("#!/bin/sh\nexec /bin/sleep 60\n"), 0700); err != nil {
		t.Fatal(err)
	}
	c := newController(dir)
	c.cfg = settings{CloudflareEnabled: "true", CloudflareToken: "test"}
	external := func(string) bool { return false }
	cancelled := make(chan struct{})
	previous := &child{cancel: func() { close(cancelled) }, done: make(chan struct{})}
	c.children[provider] = previous
	result := make(chan int, 1)
	go func() {
		_, code, _ := c.runProviderAction(t.Context(), provider, "restart", external)
		result <- code
	}()
	select {
	case <-cancelled:
	case code := <-result:
		t.Fatalf("restart returned HTTP %d without stopping the previous process", code)
	case <-time.After(5 * time.Second):
		close(previous.done)
		t.Fatal("restart did not stop the previous process")
	}
	_, stopCode, _ := c.runProviderAction(t.Context(), provider, "stop", external)
	c.mu.Lock()
	replacementBeforeExit := c.children[provider]
	c.mu.Unlock()
	close(previous.done)
	if code := <-result; code != http.StatusOK {
		t.Fatalf("restart returned HTTP %d", code)
	}
	t.Cleanup(func() { c.stop(provider) })
	c.mu.Lock()
	replacement := c.children[provider]
	c.mu.Unlock()
	if stopCode != http.StatusConflict || replacementBeforeExit != nil || replacement == nil {
		t.Fatalf("restart did not serialize operations: overlapping stop HTTP %d, replaced early %t", stopCode, replacementBeforeExit != nil)
	}
}

func TestProviderActionRejectsExternalAndMissingClients(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	c := newController(t.TempDir())
	c.cfg = settings{CloudflareEnabled: "true", CloudflareToken: "test"}
	for _, tc := range []struct {
		action   string
		external bool
	}{
		{"start", false},
		{"start", true},
		{"stop", true},
		{"restart", true},
		{"install", true},
	} {
		_, status, err := c.runProviderAction(context.Background(), "cloudflare", tc.action, func(string) bool { return tc.external })
		if status != http.StatusConflict || err == nil {
			t.Errorf("%s (external: %t) = HTTP %d, %v, want conflict", tc.action, tc.external, status, err)
		}
	}
}
