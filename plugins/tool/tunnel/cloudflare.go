package main

import (
	"context"
	"net"
	"os/exec"
	"strings"
	"time"

	"github.com/yogasw/wick/pkg/safeexec"
)

// Cloudflare remotely managed tunnels receive their ingress rules from Cloudflare.
func cloudflareCmd(ctx context.Context, binary, token, metrics string) *exec.Cmd {
	cmd := safeexec.CommandContext(ctx, binary, "tunnel", "--no-autoupdate", "--metrics", metrics, "run")
	cmd.Env = []string{"TUNNEL_TOKEN=" + token}
	return cmd
}
func cloudflareReadiness(ctx context.Context, metrics string) int {
	if host, _, err := net.SplitHostPort(strings.TrimSpace(metrics)); err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return 0
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return inspectLocalHTTP(ctx, "http://"+metrics+"/ready", nil)
}
