package main

import (
	"context"
	"github.com/yogasw/wick/pkg/safeexec"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

// Cloudflare remotely managed tunnels receive their ingress rules from Cloudflare.
func cloudflareCmd(ctx context.Context, binary, token, metrics string) *exec.Cmd {
	cmd := safeexec.CommandContext(ctx, binary, "tunnel", "--no-autoupdate", "--metrics", metrics, "run")
	cmd.Env = []string{"TUNNEL_TOKEN=" + token}
	return cmd
}
func cloudflareConnected(ctx context.Context, metrics string) bool {
	if host, _, err := net.SplitHostPort(strings.TrimSpace(metrics)); err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, "GET", "http://"+metrics+"/ready", nil)
	if e != nil {
		return false
	}
	r, e := http.DefaultClient.Do(req)
	if e != nil {
		return false
	}
	defer r.Body.Close()
	return r.StatusCode == http.StatusOK
}
