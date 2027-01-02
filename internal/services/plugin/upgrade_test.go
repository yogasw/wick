package plugin

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

func TestServiceProxyWebSocket(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var u websocket.Upgrader
		c, err := u.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		k, v, err := c.ReadMessage()
		if err != nil {
			t.Error(err)
			return
		}
		if err := c.WriteMessage(k, v); err != nil {
			t.Error(err)
		}
	})
	// Exercise the actual supervisor transport and reverse proxy over loopback.
	upstream := httptest.NewServer(h)
	defer upstream.Close()
	host := NewHost(NewTokens(""), t.TempDir())
	svc := host.Add("echo", "1.0", wickplugin.ServiceModule{
		Meta:   wickplugin.ToolMeta{Key: "echo"},
		Routes: []wickplugin.ServiceRoute{{Prefix: "/ws", Auth: wickplugin.AuthPublic}},
	}, "")
	svc.Sup.status.State = StateRunning
	svc.Sup.rt = &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", upstream.Listener.Addr().String())
	}}
	server := httptest.NewServer(host)
	defer server.Close()
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/x/echo/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if svc.Sup.active.Load() == 0 {
		t.Fatal("open socket must keep service active")
	}
	if err := c.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteMessage(websocket.TextMessage, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	if _, v, err := c.ReadMessage(); err != nil || string(v) != "ping" {
		t.Fatalf("echo %q: %v", v, err)
	}
}

func TestCallbackLifecycle(t *testing.T) {
	fastIdle(t)
	tokens := NewTokens("")
	host := NewHost(tokens, t.TempDir())
	host.spawn = func(_, _ string, _ []string, _ io.Writer) (func(), wickplugin.ToolConn, <-chan struct{}, error) {
		done := make(chan struct{})
		return sync.OnceFunc(func() { close(done) }), nopConn{}, done, nil
	}
	svc := host.Add("demo", "v1", wickplugin.ServiceModule{CallbackScopes: []string{"mcp.delegate"}, AutoOff: &wickplugin.ServiceAutoOff{Supported: true, DefaultIdleSeconds: 300}}, "")
	svc.Sup.Start()
	defer svc.Sup.Stop()
	waitFor(t, "running", func() bool { return svc.Sup.Status().State == StateRunning })
	ctx := tokens.CallbackContext("demo")
	if ctx == nil {
		t.Fatal("missing process context")
	}
	waitFor(t, "sleep", func() bool { return svc.Sup.Status().State == StateSleeping })
	// Simulate the wake request without requiring the OS to open a socket.
	if _, err := svc.Sup.Transport(); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatal("prior process still authorized")
	}
	next := tokens.CallbackContext("demo")
	if next == nil || next.Err() != nil {
		t.Fatal("wake did not renew callback")
	}
	host.Remove("demo")
	if next.Err() == nil || tokens.CallbackContext("demo") != nil {
		t.Fatal("callback survived uninstall")
	}
	if _, err := svc.Sup.Transport(); err == nil {
		t.Fatal("admin stop woke up")
	}
}
