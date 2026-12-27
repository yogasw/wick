package plugin

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yogasw/wick/pkg/connector"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

func TestHTTPStreamTransport(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	cancelled := make(chan struct{})
	mod := connector.Module{
		HTTPRoutes:       map[string]string{"POST /relay": "public", "POST /other": "public"},
		HTTPStreamRoutes: []string{"POST /relay"},
		HTTP: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !HTTPStreaming(r) {
				w.WriteHeader(400)
				return
			}
			body, _ := io.ReadAll(r.Body)
			uid, ok := HTTPCaller(r)
			if !ok || uid != "" || string(body) != "{\"token\":\"synthetic\"}" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
				w.WriteHeader(403)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Set-Cookie", "forbidden=test")
			_, _ = io.WriteString(w, "data: {\"revision\":1}\n\n")
			w.(http.Flusher).Flush()
			close(started)
			select {
			case <-r.Context().Done():
				close(cancelled)
				return
			case <-release:
			}
			_, _ = io.WriteString(w, "data: {\"revision\":2}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			close(cancelled)
		}),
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
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client.ForwardHTTPStream(w, r, r.URL.Path, "public", func(context.Context) bool { return allowed.Load() })
	}))
	defer httpServer.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, httpServer.URL+"/other", strings.NewReader("{\"token\":\"synthetic\"}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(HTTPStreamHeader, "1")
	res, err := httpServer.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 502 {
		t.Fatalf("undeclared stream: %d", res.StatusCode)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, httpServer.URL+"/relay", strings.NewReader("{\"token\":\"synthetic\"}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(HTTPStreamHeader, "1")
	req.Header.Set("Cookie", "private")
	req.Header.Set("Authorization", "Bearer private")
	res, err = httpServer.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Set-Cookie") != "" || res.Header.Get("Cache-Control") != "no-store, no-transform" {
		t.Fatalf("invalid transport metadata: %v", res.Header)
	}
	reader := bufio.NewReader(res.Body)
	first, err := reader.ReadString('\n')
	if err != nil || first != "data: {\"revision\":1}\n" {
		t.Fatalf("first frame: %q %v", first, err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("handler did not stream")
	}
	if blank, err := reader.ReadString('\n'); err != nil || blank != "\n" {
		t.Fatal("missing SSE delimiter")
	}
	close(release)
	second, err := reader.ReadString('\n')
	if err != nil || second != "data: {\"revision\":2}\n" {
		t.Fatalf("second frame: %q %v", second, err)
	}
	// A host permission revocation closes even a silent stream, without
	// waiting for the handler to return or requiring another HTTP request.
	allowed.Store(false)
	select {
	case <-cancelled:
	case <-time.After(7 * time.Second):
		t.Fatal("revocation did not cancel worker")
	}
}
func TestHTTPStreamRouteValidation(t *testing.T) {
	routes := map[string]string{"POST /relay": "public", "GET /relay": "public", "POST /private": "session"}
	for _, streams := range [][]string{{"POST /missing"}, {"GET /relay"}, {"POST /private"}, {"POST /relay", "POST /relay"}} {
		if validateHTTPStreamRoutes(streams, routes) == nil {
			t.Errorf("accepted %v", streams)
		}
	}
	if err := validateHTTPStreamRoutes([]string{"POST /relay"}, routes); err != nil {
		t.Fatal(err)
	}
}
