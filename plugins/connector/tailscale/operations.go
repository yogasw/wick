package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/safeexec"
)

const (
	apiBaseURL       = "https://api.tailscale.com/api/v2"
	maxResponseSize  = 2 << 20
	maxCommandOutput = 256 << 10
	maxRequestSize   = 1 << 20
)

var (
	secretTokenPattern = regexp.MustCompile(`tskey-[A-Za-z0-9_-]+`)
	usernamePattern    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,63}$`)
)

func apiGet(c *connector.Ctx) (any, error) {
	endpoint, err := resolveEndpoint(c, c.Input("endpoint"))
	if err != nil {
		return nil, err
	}
	query, err := parseQuery(c.Input("query_json"))
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(apiBaseURL + endpoint)
	if err != nil {
		return nil, fmt.Errorf("build Tailscale API URL: %w", err)
	}
	u.RawQuery = query.Encode()
	return callAPI(c, http.MethodGet, u.String(), nil)
}

func apiWrite(c *connector.Ctx) (any, error) {
	method := strings.ToUpper(strings.TrimSpace(c.Input("method")))
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return nil, errors.New("method must be POST, PUT, PATCH, or DELETE")
	}
	endpoint, err := resolveEndpoint(c, c.Input("endpoint"))
	if err != nil {
		return nil, err
	}
	body := []byte(c.Input("body_json"))
	if len(body) > maxRequestSize {
		return nil, errors.New("body_json exceeds the 1 MiB limit")
	}
	if len(bytes.TrimSpace(body)) > 0 && !json.Valid(body) {
		return nil, errors.New("body_json must contain valid JSON")
	}
	query, err := parseQuery(c.Input("query_json"))
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(apiBaseURL + endpoint)
	if err != nil {
		return nil, fmt.Errorf("build Tailscale API URL: %w", err)
	}
	u.RawQuery = query.Encode()
	var requestBody io.Reader
	if len(body) > 0 {
		requestBody = bytes.NewReader(body)
	}
	return callAPI(c, method, u.String(), requestBody)
}

func resolveEndpoint(c *connector.Ctx, raw string) (string, error) {
	endpoint := strings.TrimSpace(raw)
	if endpoint == "" || len(endpoint) > 4096 || !strings.HasPrefix(endpoint, "/") || strings.HasPrefix(endpoint, "//") {
		return "", errors.New("endpoint must be a path under /api/v2")
	}
	if strings.ContainsAny(endpoint, "?#\\\x00") {
		return "", errors.New("endpoint must not contain a query, fragment, backslash, or NUL; use query_json for query parameters")
	}
	for _, segment := range strings.Split(endpoint, "/") {
		decoded, decodeErr := url.PathUnescape(segment)
		if decodeErr != nil || decoded == "." || decoded == ".." || strings.ContainsAny(decoded, "/\\\x00") {
			return "", errors.New("endpoint must not contain dot path segments")
		}
	}
	u, err := url.ParseRequestURI(endpoint)
	if err != nil || u.IsAbs() || u.Host != "" {
		return "", errors.New("endpoint must be a relative API path")
	}
	if strings.Contains(endpoint, "{tailnet}") {
		tailnet := strings.TrimSpace(c.Cfg("tailnet"))
		if tailnet == "" {
			tailnet = "-"
		}
		endpoint = strings.ReplaceAll(endpoint, "{tailnet}", url.PathEscape(tailnet))
	}
	return endpoint, nil
}

func parseQuery(raw string) (url.Values, error) {
	values := make(map[string]string)
	if strings.TrimSpace(raw) == "" {
		return url.Values{}, nil
	}
	if len(raw) > 64*1024 {
		return nil, errors.New("query_json exceeds 64 KiB")
	}
	if err := json.Unmarshal([]byte(raw), &values); err != nil || values == nil {
		return nil, errors.New("query_json must be a JSON object containing string values")
	}
	query := make(url.Values, len(values))
	for key, value := range values {
		if strings.TrimSpace(key) == "" {
			return nil, errors.New("query parameter names cannot be empty")
		}
		query.Set(key, value)
	}
	return query, nil
}

func callAPI(c *connector.Ctx, method, endpoint string, body io.Reader) (any, error) {
	req, err := http.NewRequestWithContext(c.Context(), method, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("create Tailscale API request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.Cfg("api_key"))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	} else if client.Timeout == 0 {
		boundedClient := *client
		boundedClient.Timeout = 30 * time.Second
		client = &boundedClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Tailscale API request failed: %w", err)
	}
	defer resp.Body.Close()
	response, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize+1))
	if err != nil {
		return nil, fmt.Errorf("read Tailscale API response: %w", err)
	}
	if len(response) > maxResponseSize {
		return nil, errors.New("Tailscale API response exceeds the 2 MiB limit")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message := maskSecrets(c, strings.TrimSpace(string(response)))
		if len(message) > 1000 {
			message = message[:1000] + "…"
		}
		return nil, fmt.Errorf("Tailscale API %s returned HTTP %d: %s", method, resp.StatusCode, message)
	}
	if len(bytes.TrimSpace(response)) == 0 {
		return map[string]any{"status": resp.StatusCode}, nil
	}
	var decoded any
	if json.Unmarshal(response, &decoded) == nil {
		return maskJSON(c, decoded), nil
	}
	return maskSecrets(c, string(response)), nil
}

func maskJSON(c *connector.Ctx, value any) any {
	switch typed := value.(type) {
	case string:
		return maskSecrets(c, typed)
	case []any:
		for i := range typed {
			typed[i] = maskJSON(c, typed[i])
		}
		return typed
	case map[string]any:
		for key, item := range typed {
			typed[key] = maskJSON(c, item)
		}
		return typed
	default:
		return value
	}
}

func maskSecrets(c *connector.Ctx, value string) string {
	tokens := secretTokenPattern.FindAllString(value, -1)
	if len(tokens) == 0 {
		return value
	}
	return c.Mask(value, tokens)
}

func runCLI(c *connector.Ctx) (any, error) {
	args, err := parseArgs(c.Input("args_json"))
	if err != nil {
		return nil, err
	}
	bin, err := resolveTailscale(c.Cfg("tailscale_path"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := commandContext(c.Context(), c.Input("timeout_seconds"))
	defer cancel()
	recovered, err := maybeRecoverLocalDaemon(ctx, c, bin)
	if err != nil {
		return nil, err
	}
	cmd := safeexec.CommandContext(ctx, bin, args...)
	cmd.Env = safeCommandEnv()
	var stdout, stderr cappedBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	result := map[string]any{
		"stdout":           maskSecrets(c, stdout.String()),
		"stderr":           maskSecrets(c, stderr.String()),
		"truncated":        stdout.Truncated() || stderr.Truncated(),
		"daemon_recovered": recovered,
	}
	if ctx.Err() != nil {
		return result, fmt.Errorf("Tailscale CLI timed out or was canceled: %w", ctx.Err())
	}
	if err != nil {
		return result, fmt.Errorf("run Tailscale CLI: %w", err)
	}
	return result, nil
}

func runDaemonRecovery(c *connector.Ctx) (any, error) {
	servicePath, configured, err := configuredRunitService(c)
	if err != nil {
		return nil, err
	}
	if !configured {
		return nil, errors.New("configure tailscale_service_path before recovering the local daemon")
	}
	tailscaleBin, err := resolveTailscale(c.Cfg("tailscale_path"))
	if err != nil {
		return nil, err
	}
	svBin, err := resolveExecutable(c.Cfg("runit_sv_path"), "sv", "runit sv")
	if err != nil {
		return nil, err
	}
	ctx, cancel := commandContext(c.Context(), c.Input("timeout_seconds"))
	defer cancel()
	return recoverLocalDaemon(ctx, tailscaleBin, svBin, servicePath)
}

func configuredRunitService(c *connector.Ctx) (string, bool, error) {
	rawPath := strings.TrimSpace(c.Cfg("tailscale_service_path"))
	if rawPath == "" {
		return "", false, nil
	}
	servicePath, err := validateServicePath(rawPath)
	if err != nil {
		return "", false, err
	}
	info, err := os.Stat(servicePath)
	if err != nil {
		return "", false, fmt.Errorf("inspect tailscale_service_path: %w", err)
	}
	if !info.IsDir() {
		return "", false, errors.New("tailscale_service_path must be an existing directory")
	}
	return servicePath, true, nil
}

func maybeRecoverLocalDaemon(ctx context.Context, c *connector.Ctx, tailscaleBin string) (bool, error) {
	servicePath, configured, err := configuredRunitService(c)
	if err != nil || !configured {
		return false, err
	}
	statusCmd := safeexec.CommandContext(ctx, tailscaleBin, "status")
	statusCmd.Env = safeCommandEnv()
	if err := statusCmd.Run(); err == nil {
		return false, nil
	}
	if ctx.Err() != nil {
		return false, fmt.Errorf("check local Tailscale daemon: %w", ctx.Err())
	}
	svBin, err := resolveExecutable(c.Cfg("runit_sv_path"), "sv", "runit sv")
	if err != nil {
		return false, err
	}
	if _, err := recoverLocalDaemon(ctx, tailscaleBin, svBin, servicePath); err != nil {
		return false, fmt.Errorf("local Tailscale daemon is unavailable; automatic recovery failed: %w", err)
	}
	return true, nil
}

func validateServicePath(path string) (string, error) {
	if strings.ContainsAny(path, "\x00\r\n") {
		return "", errors.New("tailscale_service_path must be an absolute path without control characters")
	}
	path = strings.TrimSpace(path)
	if path == "" || !filepath.IsAbs(path) {
		return "", errors.New("tailscale_service_path must be an absolute path without control characters")
	}
	return filepath.Clean(path), nil
}

func recoverLocalDaemon(ctx context.Context, tailscaleBin, svBin, servicePath string) (any, error) {
	var svOut, svErr cappedBuffer
	svCmd := safeexec.CommandContext(ctx, svBin, "up", servicePath)
	svCmd.Env = safeCommandEnv()
	svCmd.Stdout = &svOut
	svCmd.Stderr = &svErr
	if err := svCmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("local Tailscale recovery timed out or was canceled: %w", ctx.Err())
		}
		return map[string]any{
			"service_path": servicePath,
			"stdout":       svOut.String(),
			"stderr":       svErr.String(),
		}, fmt.Errorf("bring up local Tailscale service with runit: %w", err)
	}

	readyBy := time.Now().Add(10 * time.Second)
	for {
		var statusOut, statusErr cappedBuffer
		statusCmd := safeexec.CommandContext(ctx, tailscaleBin, "status")
		statusCmd.Env = safeCommandEnv()
		statusCmd.Stdout = &statusOut
		statusCmd.Stderr = &statusErr
		err := statusCmd.Run()
		if err == nil {
			return map[string]any{
				"service_path": servicePath,
				"service":      "up",
				"status":       statusOut.String(),
				"stderr":       statusErr.String(),
				"truncated":    statusOut.Truncated() || statusErr.Truncated() || svOut.Truncated() || svErr.Truncated(),
			}, nil
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("local Tailscale recovery timed out or was canceled: %w", ctx.Err())
		}
		if time.Now().After(readyBy) {
			return map[string]any{
				"service_path": servicePath,
				"service":      "up",
				"stdout":       statusOut.String(),
				"stderr":       statusErr.String(),
			}, fmt.Errorf("runit accepted the service start, but local Tailscale status stayed unavailable: %w", err)
		}
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("local Tailscale recovery timed out or was canceled: %w", ctx.Err())
		case <-timer.C:
		}
	}
}

func runSSH(c *connector.Ctx) (any, error) {
	host := strings.TrimSpace(c.Input("host"))
	user := strings.TrimSpace(c.Input("user"))
	command := c.Input("command")
	if !validHost(host) {
		return nil, errors.New("host must be a MagicDNS hostname or Tailscale IP address")
	}
	if user != "" && !usernamePattern.MatchString(user) {
		return nil, errors.New("user contains unsupported characters")
	}
	if strings.TrimSpace(command) == "" || len(command) > 64*1024 || strings.ContainsRune(command, 0) {
		return nil, errors.New("command is required, must be at most 64 KiB, and cannot contain NUL")
	}
	tailscaleBin, err := resolveTailscale(c.Cfg("tailscale_path"))
	if err != nil {
		return nil, err
	}
	sshBin, err := resolveSSH(c.Cfg("ssh_path"))
	if err != nil {
		return nil, err
	}
	args, err := buildSSHArgs(host, user, command, c.Cfg("ssh_known_hosts_path"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := commandContext(c.Context(), c.Input("timeout_seconds"))
	defer cancel()
	recovered, err := maybeRecoverLocalDaemon(ctx, c, tailscaleBin)
	if err != nil {
		return nil, err
	}
	cmd := safeexec.CommandContext(ctx, sshBin, args...)
	cmd.Env = prependPath(safeCommandEnv(), filepath.Dir(tailscaleBin))
	var stdout, stderr cappedBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	result := map[string]any{
		"host":             host,
		"user":             user,
		"stdout":           maskSecrets(c, stdout.String()),
		"stderr":           maskSecrets(c, stderr.String()),
		"truncated":        stdout.Truncated() || stderr.Truncated(),
		"daemon_recovered": recovered,
	}
	if ctx.Err() != nil {
		return result, fmt.Errorf("OpenSSH command timed out or was canceled: %w", ctx.Err())
	}
	if err != nil {
		return result, fmt.Errorf("OpenSSH command failed: %w", err)
	}
	return result, nil
}

func buildSSHArgs(host, user, command, knownHostsPath string) ([]string, error) {
	if knownHostsPath != "" && (strings.ContainsAny(knownHostsPath, "\x00\r\n") || !filepath.IsAbs(knownHostsPath)) {
		return nil, errors.New("SSH known-hosts path must be an absolute path without NUL or newlines")
	}
	destination := host
	if user != "" {
		destination = user + "@" + host
	}
	args := []string{
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=8",
		"-o", "StrictHostKeyChecking=yes",
	}
	if knownHostsPath != "" {
		args = append(args, "-o", "UserKnownHostsFile="+knownHostsPath)
	}
	args = append(args, "-o", "ProxyCommand=tailscale nc %h %p")
	return append(args, destination, command), nil
}

func prependPath(env []string, dir string) []string {
	if dir == "" {
		return env
	}
	for i, entry := range env {
		if strings.HasPrefix(entry, "PATH=") {
			env[i] = "PATH=" + dir + string(os.PathListSeparator) + strings.TrimPrefix(entry, "PATH=")
			return env
		}
	}
	return append(env, "PATH="+dir)
}

func validHost(host string) bool {
	if host == "" || len(host) > 253 || strings.ContainsAny(host, " /\\\t\r\n\x00@") || strings.HasPrefix(host, "-") {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

func resolveTailscale(configuredPath string) (string, error) {
	return resolveExecutable(configuredPath, "tailscale", "Tailscale")
}

func resolveSSH(configuredPath string) (string, error) {
	return resolveExecutable(configuredPath, "ssh", "OpenSSH")
}

func resolveExecutable(configuredPath, defaultName, label string) (string, error) {
	name := strings.TrimSpace(configuredPath)
	if name == "" {
		name = defaultName
	}
	if strings.ContainsAny(name, "\x00\r\n") {
		return "", fmt.Errorf("invalid %s executable path", label)
	}
	if strings.ContainsAny(name, "/\\") && !filepath.IsAbs(name) {
		return "", fmt.Errorf("%s executable path must be absolute", label)
	}
	bin, err := safeexec.ResolveBin(name)
	if err != nil {
		return "", fmt.Errorf("resolve %s executable: %w", label, err)
	}
	if !filepath.IsAbs(bin) {
		return "", fmt.Errorf("%s executable must resolve to an absolute path", label)
	}
	return bin, nil
}

func parseArgs(raw string) ([]string, error) {
	if len(raw) > 64*1024 {
		return nil, errors.New("args_json exceeds 64 KiB")
	}
	var args []string
	if err := json.Unmarshal([]byte(raw), &args); err != nil || args == nil || len(args) > 128 {
		return nil, errors.New("args_json must be a JSON array of at most 128 strings")
	}
	for _, arg := range args {
		if strings.ContainsRune(arg, 0) {
			return nil, errors.New("args_json cannot contain NUL characters")
		}
	}
	return args, nil
}

func safeCommandEnv() []string {
	allowed := map[string]bool{
		"PATH": true, "HOME": true, "USERPROFILE": true, "TMPDIR": true,
		"TMP": true, "TEMP": true, "LANG": true, "LC_ALL": true,
		"SYSTEMROOT": true, "WINDIR": true, "PATHEXT": true, "TS_SOCKET": true,
	}
	var env []string
	for _, entry := range os.Environ() {
		key, _, ok := strings.Cut(entry, "=")
		if ok && allowed[key] {
			env = append(env, entry)
		}
	}
	return env
}

func commandContext(parent context.Context, secondsRaw string) (context.Context, context.CancelFunc) {
	seconds := 30
	if strings.TrimSpace(secondsRaw) != "" {
		parsed, err := strconv.Atoi(strings.TrimSpace(secondsRaw))
		if err != nil || parsed <= 0 {
			seconds = 30
		} else {
			seconds = parsed
		}
	}
	if seconds > 300 {
		seconds = 300
	}
	return context.WithTimeout(parent, time.Duration(seconds)*time.Second)
}

type cappedBuffer struct {
	bytes.Buffer
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	originalLen := len(p)
	remaining := maxCommandOutput - b.Len()
	if remaining <= 0 {
		b.truncated = true
		return originalLen, nil
	}
	if len(p) > remaining {
		p = p[:remaining]
		b.truncated = true
	}
	_, _ = b.Buffer.Write(p)
	return originalLen, nil
}

func (b *cappedBuffer) Truncated() bool { return b.truncated }
