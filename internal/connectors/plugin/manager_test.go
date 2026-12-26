package plugin

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/pqwrap"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

func TestPluginCommandRunsNativeWithDNSOverride(t *testing.T) {
	t.Setenv("TERMUX_VERSION", "test")
	m := &Manager{dnsServers: func() string { return "8.8.8.8,8.8.4.4" }}
	cmd := m.pluginCommand("playwright_browser", os.Args[0])

	if strings.Contains(cmd.Path, "proot") {
		t.Fatalf("plugin command must run natively, got %q", cmd.Path)
	}
	found := false
	for _, item := range cmd.Env {
		if item == "WICK_DNS_SERVERS=8.8.8.8,8.8.4.4" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("plugin command did not receive WICK_DNS_SERVERS")
	}
}

func TestPluginCommandPassesDataDir(t *testing.T) {
	t.Setenv("WICK_PLUGINS_DIR", "")
	t.Setenv("WICK_PLUGINS_ROOT", filepath.Join(t.TempDir(), "plugins"))
	m := &Manager{}
	cmd := m.pluginCommand("playwright_browser", os.Args[0])

	want := wickplugin.EnvDataDir + "=" + DataDirFor("playwright_browser")
	for _, item := range cmd.Env {
		if item == want {
			return
		}
	}
	t.Fatalf("plugin command env lacks %q", want)
}

func TestManagerEvictsIdle(t *testing.T) {
	killed := map[string]bool{}
	m := &Manager{
		idleTimeout: 10 * time.Millisecond,
		entries:     map[string]*entry{},
		killFn:      func(key string) { killed[key] = true },
		now:         func() time.Time { return time.Unix(100, 0) },
	}
	m.entries["github"] = &entry{lastUsed: time.Unix(0, 0)}
	m.entries["slack"] = &entry{lastUsed: time.Unix(100, 0)}

	m.sweep()

	if !killed["github"] {
		t.Fatal("expected idle plugin github to be killed")
	}
	if killed["slack"] {
		t.Fatal("fresh plugin slack must not be killed")
	}
	if _, ok := m.entries["github"]; ok {
		t.Fatal("killed entry must be removed from the map")
	}
}

func TestIsPlugin(t *testing.T) {
	m := &Manager{binaries: map[string]string{"slack": "/x/slack"}}
	if !m.IsPlugin("slack") {
		t.Fatal("slack should be a plugin")
	}
	if m.IsPlugin("github") {
		t.Fatal("github is not a plugin")
	}
}

func TestKillAllIsIdempotent(t *testing.T) {
	m := NewManager(map[string]string{}, time.Minute)
	m.KillAll()
	m.KillAll() // must not panic on second call
}

func TestSetAndRemoveBinary(t *testing.T) {
	m := &Manager{
		entries:  map[string]*entry{},
		binaries: map[string]string{},
		now:      func() time.Time { return time.Unix(0, 0) },
		stop:     make(chan struct{}),
	}
	m.killFn = m.kill
	m.SetBinary("slack", "/x/slack")
	if !m.IsPlugin("slack") {
		t.Fatal("SetBinary should register the key")
	}
	m.RemoveBinary("slack")
	if m.IsPlugin("slack") {
		t.Fatal("RemoveBinary should drop the key")
	}
}

func TestNewManagerCreatesSocketDir(t *testing.T) {
	dir := t.TempDir() + "/run"
	t.Setenv("WICK_PLUGIN_SOCKET_DIR", dir)
	m := NewManager(map[string]string{}, time.Minute)
	defer m.KillAll()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("socket dir not created: %v", err)
	}
	// Unix permission bits aren't honored on Windows (MkdirAll's mode is
	// effectively ignored — the dir always reports 0777), so only assert the
	// 0700 mode on platforms where it's meaningful.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Fatalf("socket dir perm = %o, want 0700", info.Mode().Perm())
	}
	if m.socketDir != dir {
		t.Fatalf("manager socketDir = %q, want %q", m.socketDir, dir)
	}
}

func TestPluginCommandLimitsRemoteBootstrapToCoreConsumer(t *testing.T) {
	t.Setenv(pqwrap.ModeEnv, pqwrap.ModeRemote)
	t.Setenv(pqwrap.BootstrapEnv, "/fixture/owner-only-bootstrap")
	m := &Manager{}
	for _, key := range []string{"unrelated_connector", pqwrap.ExchangeStore} {
		t.Run(key, func(t *testing.T) {
			if !m.connectorClientConfig(key).SkipHostEnv {
				t.Fatal("go-plugin could re-add the removed bootstrap environment")
			}
			var modes, paths int
			for _, item := range m.pluginCommand(key, os.Args[0]).Env {
				switch item {
				case pqwrap.ModeEnv + "=" + pqwrap.ModeRemote:
					modes++
				case pqwrap.BootstrapEnv + "=/fixture/owner-only-bootstrap":
					paths++
				}
			}
			if modes != 1 || (paths == 1) != (key == pqwrap.ExchangeStore) || paths > 1 {
				t.Fatal("unexpected RKMS mode or bootstrap env scope")
			}
		})
	}
	t.Setenv(pqwrap.ModeEnv, "local")
	if m.connectorClientConfig(pqwrap.ExchangeStore).SkipHostEnv {
		t.Fatal("local startup changed its connector environment policy")
	}
}
