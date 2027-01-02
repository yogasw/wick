package plugin

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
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
	svc := host.Add("realtime", "1.0", wickplugin.ServiceModule{
		Meta:   wickplugin.ToolMeta{Key: "realtime"},
		Routes: []wickplugin.ServiceRoute{{Prefix: "/ws", Auth: wickplugin.AuthPublic}},
	}, "")
	svc.Sup.status.State = StateRunning
	svc.Sup.rt = &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", upstream.Listener.Addr().String())
	}}
	server := httptest.NewServer(host)
	defer server.Close()
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/x/realtime/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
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
