package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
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
	if s.unresolvedCredential(p) != "" {
		return false
	}
	if p == openAIProvider {
		return strings.TrimSpace(s.TunnelID) != "" && strings.TrimSpace(s.RuntimeKey) != "" && validMCPURL(s.MCPURL)
	}
	return strings.TrimSpace(s.CloudflareToken) != ""
}

// unresolvedCredential names the first credential that reached the plugin
// still encrypted. Wick hands plugins plaintext; a wick_enc_/wick_cenc_
// value here means it could not be decrypted, and passing it on would only
// make the provider reject it (OpenAI answers HTTP 401).
func (s settings) unresolvedCredential(p string) string {
	creds := [][2]string{{"Cloudflare tunnel token", s.CloudflareToken}}
	if p == openAIProvider {
		creds = [][2]string{{"OpenAI runtime key", s.RuntimeKey}, {"Wick PAT", s.WickToken}}
	}
	for _, c := range creds {
		if isEncryptedValue(c[1]) {
			return c[0]
		}
	}
	return ""
}

func isEncryptedValue(v string) bool {
	v = strings.TrimSpace(v)
	return strings.HasPrefix(v, "wick_enc_") || strings.HasPrefix(v, "wick_cenc_")
}
func cfg(c interface{ Cfg(string) string }) settings {
	return settings{c.Cfg("openai_enabled"), c.Cfg("openai_tunnel_id"), c.Cfg("openai_runtime_key"), c.Cfg("openai_wick_token"), localMCPURL(), c.Cfg("cloudflare_enabled"), c.Cfg("cloudflare_token")}
}

// localMCPURL is the MCP endpoint of the Wick server that runs this plugin.
// Wick always serves MCP on its own loopback port, so it is not a setting.
func localMCPURL() string {
	for _, key := range []string{"WICK_PORT", "PORT"} {
		if port := strings.TrimSpace(os.Getenv(key)); validPort(port) {
			return "http://127.0.0.1:" + port
		}
	}
	return "http://127.0.0.1:9425"
}

func validPort(port string) bool {
	n, err := strconv.Atoi(port)
	return err == nil && n > 0 && n < 65536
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
	External   bool             `json:"external,omitempty"`
	Provider   string           `json:"provider"`
	Name       string           `json:"name"`
	Enabled    bool             `json:"enabled"`
	State      string           `json:"state"`
	Detail     string           `json:"detail,omitempty"`
	Source     string           `json:"binary_source,omitempty"`
	Updated    time.Time        `json:"updated_at,omitempty"`
	Label      string           `json:"label"`
	Active     bool             `json:"active"`
	Evidence   []tunnelEvidence `json:"evidence"`
	NextAction string           `json:"next_action,omitempty"`
	Controls   providerControls `json:"controls"`
	Settings   []tunnelEvidence `json:"settings"`
	Events     []tunnelEvent    `json:"events,omitempty"`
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
	stopping       map[string]bool
	operations     map[string]string
	openAIRestarts openAIRestartBackoff
	openAIEvents   tunnelEventHistory
}

func newController(dir string) *controller {
	return &controller{
		dir: dir, children: map[string]*child{}, stopped: map[string]bool{},
		errors: map[string]string{}, updated: map[string]time.Time{}, started: map[string]bool{},
		stopping: map[string]bool{}, operations: map[string]string{},
	}
}
func (c *controller) update(s settings) {
	c.mu.Lock()
	old := c.cfg
	if old == s {
		c.mu.Unlock()
		return
	}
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
		c.superviseOpenAI(time.Now(), systemdUnitOwnsClient)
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
		operating := c.operations[p] != ""
		c.mu.Unlock()
		if operating {
			continue
		}
		want := s.enabled(p) && s.valid(p) && !stopped
		fp := s.fingerprint(p)
		if ch != nil && (!want || ch.fingerprint != fp) {
			c.stop(p)
			ch = nil
		}
		if want && systemdUnitOwnsClient(p) {
			if ch != nil {
				c.stop(p)
			}
			continue
		}
		if want && ch == nil {
			c.mu.Lock()
			busy := c.started[p] || c.children[p] != nil || c.operations[p] != ""
			if !busy {
				c.started[p] = true
			}
			c.mu.Unlock()
			if !busy {
				go c.launchAutomatically(p, s)
			}
		}
	}
}
func (c *controller) launchAutomatically(p string, s settings) {
	defer func() {
		c.mu.Lock()
		delete(c.started, p)
		c.mu.Unlock()
	}()
	binary, _ := providerClient(c.dir, p)
	if binary == "" {
		var err error
		binary, err = installProviderClient(context.Background(), c.dir, p)
		if err != nil {
			c.fail(p, "Could not install provider client: "+err.Error())
			return
		}
	}
	c.launch(p, s, binary)
}

func (c *controller) launch(p string, s settings, binary string) bool {
	fp := s.fingerprint(p)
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
		clientLogs = newOpenAIClientLogs(func(event openAIClientEvent) {
			logOpenAIClientEvent(event)
			c.openAIEvents.record(event)
		})
		cmd.Stdout, cmd.Stderr = clientLogs, clientLogs
		cmd.WaitDelay = time.Second
	} else {
		addr, e := freeLoopbackAddress()
		if e != nil {
			cancel()
			c.fail(p, e.Error())
			return false
		}
		ready = addr
		cmd = cloudflareCmd(ctx, binary, s.CloudflareToken, addr)
	}
	configureChild(cmd)
	cmd.Dir = c.dir
	if e := cmd.Start(); e != nil {
		cancel()
		c.fail(p, "Could not start provider client: "+e.Error())
		return false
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
		return false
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
	return true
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
	if ch != nil {
		delete(c.children, p)
		c.stopping[p] = true
	}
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
	c.mu.Lock()
	delete(c.stopping, p)
	c.updated[p] = time.Now().UTC()
	c.mu.Unlock()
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
	if !isLoopbackHost(u.Hostname()) {
		return "", false
	}
	return strings.TrimRight(u.String(), "/"), true
}
func isLoopbackHost(host string) bool {
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

func openAIHealthOK(file, endpoint string) bool {
	base, ok := openAIHealthURL(file)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), openAIHealthTimeout)
	defer cancel()
	code := inspectLocalHTTP(ctx, base+endpoint, nil)
	return code == http.StatusOK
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

func systemdUnitOwnsClient(provider string) bool {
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
	if e != nil {
		return false
	}
	switch strings.TrimSpace(string(out)) {
	case "active", "activating", "deactivating", "reloading", "refreshing":
		return true
	default:
		return false
	}
}

func (c *controller) pullConfig() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	h, e := toolplugin.Host(ctx)
	if e != nil {
		return
	}
	vals := map[string]string{}
	for _, key := range []string{"openai_enabled", "openai_tunnel_id", "openai_runtime_key", "openai_wick_token", "cloudflare_enabled", "cloudflare_token"} {
		r, e := h.GetConfig(ctx, &hostpb.GetConfigRequest{Owner: "", Key: key})
		if e != nil || r == nil || r.GetWithheld() {
			return
		}
		vals[key] = r.GetValue()
	}
	c.update(settings{vals["openai_enabled"], vals["openai_tunnel_id"], vals["openai_runtime_key"], vals["openai_wick_token"], localMCPURL(), vals["cloudflare_enabled"], vals["cloudflare_token"]})
}
