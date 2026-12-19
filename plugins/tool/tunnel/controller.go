package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/yogasw/wick/pkg/plugin/proto/hostpb"
	"github.com/yogasw/wick/pkg/plugin/toolplugin"
	"github.com/yogasw/wick/pkg/safeexec"
)

const openAIProvider = "openai-mcp"

type settings struct{ Enabled, TunnelID, RuntimeKey, WickToken, MCPURL, CloudflareEnabled, CloudflareToken string }

func (s settings) enabled(p string) bool {
	if p == openAIProvider {
		return strings.EqualFold(s.Enabled, "true")
	}
	return strings.EqualFold(s.CloudflareEnabled, "true")
}
func (s settings) fingerprint(p string) [32]byte {
	if p == openAIProvider {
		return sha256.Sum256([]byte(fmt.Sprintf("%q", []string{s.Enabled, s.TunnelID, s.RuntimeKey, s.WickToken, s.MCPURL})))
	}
	return sha256.Sum256([]byte(fmt.Sprintf("%q", []string{s.CloudflareEnabled, s.CloudflareToken})))
}

func (s settings) valid(p string) bool {
	if p == openAIProvider {
		return strings.TrimSpace(s.TunnelID) != "" && strings.TrimSpace(s.RuntimeKey) != "" && validMCPURL(s.MCPURL)
	}
	return strings.TrimSpace(s.CloudflareToken) != ""
}
func cfg(c interface{ Cfg(string) string }) settings {
	return settings{c.Cfg("openai_enabled"), c.Cfg("openai_tunnel_id"), c.Cfg("openai_runtime_key"), c.Cfg("openai_wick_token"), c.Cfg("openai_mcp_url"), c.Cfg("cloudflare_enabled"), c.Cfg("cloudflare_token")}
}
func validMCPURL(raw string) bool {
	u, e := url.Parse(strings.TrimSpace(raw))
	return e == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}
func normalizeMCP(raw string) string {
	u, _ := url.Parse(strings.TrimSpace(raw))
	if !strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/mcp") {
		u.Path = strings.TrimRight(u.Path, "/") + "/mcp"
	}
	return u.String()
}

type providerState struct {
	External bool      `json:"external,omitempty"`
	Provider string    `json:"provider"`
	Enabled  bool      `json:"enabled"`
	State    string    `json:"state"`
	Detail   string    `json:"detail,omitempty"`
	Source   string    `json:"binary_source,omitempty"`
	Updated  time.Time `json:"updated_at,omitempty"`
}
type child struct {
	cmd          *exec.Cmd
	cancel       context.CancelFunc
	done         chan struct{}
	ready        string
	fingerprint  [32]byte
	launchedAt   time.Time
	openAIHealth openAIChildHealth
	openAILogs   *openAIClientLogs
}
type controller struct {
	mu             sync.Mutex
	reconcileMu    sync.Mutex
	dir            string
	cfg            settings
	children       map[string]*child
	stopped        map[string]bool
	errors         map[string]string
	updated        map[string]time.Time
	started        map[string]bool
	openAIRestarts openAIRestartBackoff
}

func newController(dir string) *controller {
	return &controller{dir: dir, children: map[string]*child{}, stopped: map[string]bool{}, errors: map[string]string{}, updated: map[string]time.Time{}, started: map[string]bool{}}
}
func (c *controller) update(s settings) {
	c.mu.Lock()
	old := c.cfg
	if !old.enabled(openAIProvider) && s.enabled(openAIProvider) {
		c.stopped[openAIProvider] = false
	}
	if !old.enabled("cloudflare") && s.enabled("cloudflare") {
		c.stopped["cloudflare"] = false
	}
	c.cfg = s
	c.mu.Unlock()
	c.reconcile()
}
func (c *controller) run() {
	c.pullConfig()
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for range t.C {
		c.pullConfig()
		c.reconcile()
		c.superviseOpenAI(time.Now(), systemdUnitActive)
	}
}
func (c *controller) reconcile() {
	c.reconcileMu.Lock()
	defer c.reconcileMu.Unlock()
	c.mu.Lock()
	s := c.cfg
	c.mu.Unlock()
	for _, p := range []string{openAIProvider, "cloudflare"} {
		c.mu.Lock()
		ch := c.children[p]
		stopped := c.stopped[p]
		c.mu.Unlock()
		want := s.enabled(p) && s.valid(p) && !stopped
		fp := s.fingerprint(p)
		if ch != nil && (!want || ch.fingerprint != fp) {
			c.stop(p)
			ch = nil
		}
		if want && systemdUnitActive(p) {
			if ch != nil {
				c.stop(p)
			}
			continue
		}
		if want && ch == nil {
			c.mu.Lock()
			busy := c.started[p] || c.children[p] != nil
			if !busy {
				c.started[p] = true
			}
			c.mu.Unlock()
			if !busy {
				go c.launch(p, s, fp)
			}
		}
	}
}
func (c *controller) launch(p string, s settings, fp [32]byte) {
	defer func() { c.mu.Lock(); c.started[p] = false; c.mu.Unlock() }()
	binary := managedBinary(c.dir, p)
	if binary == "" {
		binary, _ = safeexec.LookPath(clientName(p))
	}
	if binary == "" {
		var err error
		binary, err = installProviderClient(context.Background(), c.dir, p)
		if err != nil {
			c.fail(p, "Could not install provider client: "+err.Error())
			return
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var cmd *exec.Cmd
	var clientLogs *openAIClientLogs
	ready := ""
	if p == openAIProvider {
		file := filepath.Join(c.dir, "openai-health.url")
		_ = os.Remove(file)
		cmd = safeexec.CommandContext(ctx, binary, "run", "--control-plane.tunnel-id", s.TunnelID, "--mcp.server-url", normalizeMCP(s.MCPURL), "--health.listen-addr", "127.0.0.1:0", "--health.url-file", file)
		ready = file
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + c.dir, "CONTROL_PLANE_API_KEY=" + s.RuntimeKey, "LOG_FORMAT=json"}
		cmd.Env = append(cmd.Env, openAIAuthEnv(s.WickToken)...)
		clientLogs = newOpenAIClientLogs(logOpenAIClientEvent)
		cmd.Stdout, cmd.Stderr = clientLogs, clientLogs
		cmd.WaitDelay = time.Second
	} else {
		addr, e := freeLoopbackAddress()
		if e != nil {
			cancel()
			c.fail(p, e.Error())
			return
		}
		ready = addr
		cmd = cloudflareCmd(ctx, binary, s.CloudflareToken, addr)
	}
	configureChild(cmd)
	cmd.Dir = c.dir
	if e := cmd.Start(); e != nil {
		cancel()
		c.fail(p, "Could not start provider client: "+e.Error())
		return
	}
	ch := &child{
		cmd: cmd, cancel: cancel, done: make(chan struct{}), ready: ready,
		fingerprint: fp, launchedAt: time.Now(), openAILogs: clientLogs,
	}
	c.mu.Lock()
	if !c.cfg.enabled(p) || c.stopped[p] || c.cfg.fingerprint(p) != fp || c.children[p] != nil {
		c.mu.Unlock()
		cancel()
		_ = cmd.Wait()
		return
	}
	c.children[p] = ch
	c.updated[p] = time.Now().UTC()
	delete(c.errors, p)
	c.mu.Unlock()
	go func() {
		err := cmd.Wait()
		c.mu.Lock()
		if c.children[p] == ch {
			delete(c.children, p)
			if err != nil {
				c.errors[p] = "Provider process exited; check configuration and credentials."
			}
			c.updated[p] = time.Now().UTC()
		}
		close(ch.done)
		c.mu.Unlock()
	}()
}

// A configured Wick PAT authenticates MCP requests without public OAuth discovery.
func openAIAuthEnv(token string) []string {
	if strings.TrimSpace(token) == "" {
		return []string{"MCP_OAUTH_DISCOVERY=auto"}
	}
	return []string{
		"MCP_EXTRA_HEADERS=Authorization: env:WICK_MCP_AUTH_HEADER",
		"WICK_MCP_AUTH_HEADER=Bearer " + strings.TrimSpace(token),
		"MCP_OAUTH_DISCOVERY=disabled",
	}
}

func (c *controller) fail(p, msg string) {
	c.mu.Lock()
	c.errors[p] = msg
	c.updated[p] = time.Now().UTC()
	c.mu.Unlock()
}
func (c *controller) stop(p string) {
	c.mu.Lock()
	ch := c.children[p]
	delete(c.children, p)
	c.mu.Unlock()
	if ch == nil {
		return
	}
	ch.cancel()
	select {
	case <-ch.done:
	case <-time.After(8 * time.Second):
		_ = ch.cmd.Process.Kill()
		<-ch.done
	}
}
func (c *controller) states(s settings) []providerState {
	out := []providerState{}
	for _, p := range []string{openAIProvider, "cloudflare"} {
		x := providerState{Provider: p, Enabled: s.enabled(p), State: "stopped", Source: providerClientSource(c.dir, p)}
		c.mu.Lock()
		ch, err, upd := c.children[p], c.errors[p], c.updated[p]
		c.mu.Unlock()
		x.Updated = upd
		if !s.enabled(p) {
			x.Detail = "Enable and save this provider to start it."
		} else if systemdUnitActive(p) {
			x.State = "supervised"
			x.External = true
			x.Detail = "An external systemd provider service is active; Wick did not start a duplicate. Provider readiness is unverified."
		} else if !s.valid(p) {
			x.State = "attention"
			x.Detail = "Complete the provider settings to start."
		} else if ch != nil {
			c.mu.Lock()
			stopped := c.stopped[p]
			c.mu.Unlock()
			if stopped {
				x.Detail = "Stopping client."
				out = append(out, x)
				continue
			}
			ok := false
			if p == openAIProvider {
				ok = openAIReady(ch.ready)
			} else {
				ok = cloudflareConnected(context.Background(), ch.ready)
			}
			if !ok {
				x.State = "connecting"
				x.Detail = "Client process is running; waiting for local readiness."
			} else if p == openAIProvider {
				polled, last := openAIControlPlane(ch.ready)
				if polled && !last.IsZero() && time.Since(last) < 3*time.Minute && time.Since(last) > -15*time.Second {
					x.State = "connected"
					x.Detail = "Local readiness and recent authenticated OpenAI control-plane polling passed; this does not verify an MCP tool call."
				} else {
					x.State = "running"
					x.Detail = "Local client readiness passed; recent authenticated control-plane polling is not verified."
				}
			} else {
				x.State = "connected"
				x.Detail = "Cloudflare local tunnel readiness passed; this does not verify an MCP tool call."
			}
		} else if err != "" {
			x.State = "attention"
			x.Detail = err
		}
		out = append(out, x)
	}
	return out
}
func openAIHealthURL(file string) (string, bool) {
	b, e := os.ReadFile(file)
	if e != nil {
		return "", false
	}
	u, e := url.Parse(strings.TrimSpace(string(b)))
	if e != nil || u.Scheme != "http" || u.User != nil || u.Port() == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if !(strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())) {
		return "", false
	}
	return strings.TrimRight(u.String(), "/"), true
}
func openAIReady(file string) bool {
	return openAIHealthOK(file, "/readyz")
}

func openAIHealthOK(file, endpoint string) bool {
	base, ok := openAIHealthURL(file)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", base+endpoint, nil)
	resp, e := http.DefaultClient.Do(req)
	if e != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}
func openAIControlPlane(file string) (bool, time.Time) {
	base, ok := openAIHealthURL(file)
	if !ok {
		return false, time.Time{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/health/control-plane", nil)
	resp, e := http.DefaultClient.Do(req)
	if e != nil {
		return false, time.Time{}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, time.Time{}
	}
	var state struct {
		Status  string `json:"status"`
		State   string `json:"state"`
		Details struct {
			LastSuccess *time.Time `json:"last_success"`
		} `json:"details"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&state) != nil || state.Status != "ok" || state.Details.LastSuccess == nil {
		return false, time.Time{}
	}
	return state.State == "polling", *state.Details.LastSuccess
}
func freeLoopbackAddress() (string, error) {
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		return "", e
	}
	a := l.Addr().String()
	e = l.Close()
	return a, e
}
func persistentDataDir() string {
	if d := os.Getenv("WICK_DATA_DIR"); d != "" {
		_ = os.MkdirAll(d, 0700)
		return d
	}
	exe, _ := os.Executable() // .../plugins/tools/tunnel/<binary> -> .../plugins/tunnel
	d := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(exe))), "tunnel")
	if d == "." || d == "tunnel" {
		d = filepath.Join(os.TempDir(), "wick", "plugins", "tunnel")
	}
	_ = os.MkdirAll(d, 0700)
	return d
}
func systemdAvailable() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	p, e := safeexec.LookPath("systemctl")
	if e != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	cmd := safeexec.CommandContext(ctx, p, "--version")
	cmd.Env = systemctlEnv()
	return cmd.Run() == nil
}

// systemctlEnv is the environment of the systemctl probes: PATH only, so
// the plugin's own (daemon) environment, secrets included, is not handed on.
func systemctlEnv() []string { return []string{"PATH=" + os.Getenv("PATH")} }

func systemdUnitActive(provider string) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	bin, e := safeexec.LookPath("systemctl")
	if e != nil {
		return false
	}
	unit := "cloudflared.service"
	if provider == openAIProvider {
		unit = "tunnel-client.service"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	cmd := safeexec.CommandContext(ctx, bin, "show", "--property=ActiveState", "--value", unit)
	cmd.Env = systemctlEnv()
	out, e := cmd.Output()
	return e == nil && strings.TrimSpace(string(out)) == "active"
}

func (c *controller) pullConfig() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	h, e := toolplugin.Host(ctx)
	if e != nil {
		return
	}
	vals := map[string]string{}
	for _, key := range []string{"openai_enabled", "openai_tunnel_id", "openai_runtime_key", "openai_wick_token", "openai_mcp_url", "cloudflare_enabled", "cloudflare_token"} {
		r, e := h.GetConfig(ctx, &hostpb.GetConfigRequest{Owner: "", Key: key})
		if e != nil || r == nil || r.GetWithheld() {
			return
		}
		vals[key] = r.GetValue()
	}
	c.update(settings{vals["openai_enabled"], vals["openai_tunnel_id"], vals["openai_runtime_key"], vals["openai_wick_token"], vals["openai_mcp_url"], vals["cloudflare_enabled"], vals["cloudflare_token"]})
}
