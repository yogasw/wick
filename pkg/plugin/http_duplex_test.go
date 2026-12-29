package plugin

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/yogasw/wick/pkg/connector"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

func TestHTTPDuplexTransport(t *testing.T) {
	var calls atomic.Int32
	cancelled := make(chan struct{}, 1)
	mod := connector.Module{
		HTTPRoutes:       map[string]string{"GET /relay": "public", "GET /other": "public"},
		HTTPDuplexRoutes: []string{"GET /relay"},
		HTTPDuplex: func(ctx context.Context, path string, s connector.DuplexSession) error {
			calls.Add(1)
			defer func() { cancelled <- struct{}{} }()
			if path != "/relay" {
				return errors.New("unexpected route")
			}
			msg, err := s.Receive()
			if err != nil || string(msg) != `{"auth":"synthetic"}` {
				return errors.New("not authorized")
			}
			if err = s.Send([]byte(`{"ready":true}`)); err != nil {
				return err
			}
			for {
				msg, err = s.Receive()
				if err != nil {
					return nil
				}
				if err = s.Send(msg); err != nil {
					return err
				}
			}
		},
	}
	listener := bufconn.Listen(1 << 20)
	server := grpcServerWithLimits(nil)
	registerHTTP(server, NewServer(mod).(*grpcServer))
	go server.Serve(listener)
	defer server.Stop()
	conn, err := grpc.NewClient("passthrough:///test", grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := &grpcClient{httpConn: conn}
	var allowed atomic.Bool
	allowed.Store(true)
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client.ForwardHTTPDuplex(w, r, r.URL.Path, "public", func(context.Context) bool { return allowed.Load() })
	}))
	defer host.Close()
	dialer := websocket.Dialer{HandshakeTimeout: 2 * time.Second, Subprotocols: []string{HTTPDuplexProtocol}}
	base := "ws" + strings.TrimPrefix(host.URL, "http")
	headers := http.Header{"Origin": []string{"chrome-extension://" + strings.Repeat("a", 32)}, "Cookie": []string{"secret=not-forwarded"}}
	for _, x := range []struct {
		url    string
		header http.Header
		code   int
	}{
		{base + "/relay?bearer=forbidden", headers, 403},
		{base + "/relay", http.Header{"Origin": []string{"https://evil.invalid"}}, 403},
		{base + "/other", headers, 502},
	} {
		ws, res, e := dialer.Dial(x.url, x.header)
		if ws != nil {
			ws.Close()
		}
		if e == nil || res == nil || res.StatusCode != x.code {
			t.Fatalf("unapproved route: expected %d", x.code)
		}
		res.Body.Close()
	}
	ws, _, err := dialer.Dial(base+"/relay", headers)
	if err != nil {
		t.Fatal(err)
	}
	if ws.Subprotocol() != HTTPDuplexProtocol {
		t.Fatal("subprotocol not negotiated")
	}
	defer ws.Close()
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err = ws.WriteMessage(websocket.TextMessage, []byte(`{"auth":"synthetic"}`)); err != nil {
		t.Fatal(err)
	}
	_, body, err := ws.ReadMessage()
	if err != nil || string(body) != `{"ready":true}` {
		t.Fatalf("handshake failed: %v", err)
	}
	for i := 0; i < 3; i++ {
		if err = ws.WriteMessage(websocket.TextMessage, []byte(`{"heartbeat":true}`)); err != nil {
			t.Fatal(err)
		}
		_, body, err = ws.ReadMessage()
		if err != nil || string(body) != `{"heartbeat":true}` {
			t.Fatal("frame failed")
		}
	}
	allowed.Store(false)
	if _, _, err = ws.ReadMessage(); err == nil {
		t.Fatal("idle revocation kept socket open")
	}
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("worker not cancelled")
	}
	if calls.Load() != 1 {
		t.Fatalf("unexpected worker handlers %d", calls.Load())
	}
}
func TestHTTPDuplexRouteValidation(t *testing.T) {
	routes := map[string]string{"GET /relay": "public", "GET /private": "session", "POST /relay": "public"}
	for _, v := range [][]string{{"GET /other"}, {"GET /private"}, {"POST /relay"}, {"GET /relay", "GET /relay"}} {
		if validateHTTPDuplexRoutes(v, routes) == nil {
			t.Fatal("invalid route accepted")
		}
	}
	if err := validateHTTPDuplexRoutes([]string{"GET /relay"}, routes); err != nil {
		t.Fatal(err)
	}
}
