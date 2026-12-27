package plugin

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

// No worker should be reached until bounded stream admission succeeds.
type noStreamInvoker struct {
	calls atomic.Int32
}

func (*noStreamInvoker) Invoke(context.Context, string, any, any, ...grpc.CallOption) error {
	return errors.New("unexpected unary call")
}
func (c *noStreamInvoker) NewStream(context.Context, *grpc.StreamDesc, string, ...grpc.CallOption) (grpc.ClientStream, error) {
	c.calls.Add(1)
	return nil, errors.New("unexpected stream call")
}

func TestHTTPStreamBoundedBodyAdmission(t *testing.T) {
	transport := &noStreamInvoker{}
	client := &grpcClient{httpConn: transport}
	done := make(chan struct{}, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { done <- struct{}{} }()
		client.ForwardHTTPStream(w, r, "/relay", "public", func(context.Context) bool { return true })
	}))
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "http://")
	before := len(httpStreamSlots)
	check := func(headers string, code int, max time.Duration) {
		t.Helper()
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err = conn.SetDeadline(time.Now().Add(max)); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		raw := "POST /relay HTTP/1.1\r\nHost: " + addr + "\r\nX-Connector-Stream: 1\r\n" + headers
		if _, err = io.WriteString(conn, raw); err != nil {
			t.Fatal(err)
		}
		res, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: "POST"})
		if err != nil {
			t.Fatalf("missing bounded HTTP %d response: %v", code, err)
		}
		res.Body.Close()
		if res.StatusCode != code || time.Since(start) > max {
			t.Fatalf("admission result %d after %s; want %d within %s", res.StatusCode, time.Since(start), code, max)
		}
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("stream handler/lease did not return")
		}
		if len(httpStreamSlots) != before {
			t.Fatal("stream slot retained")
		}
	}
	// The client deliberately sends NO declared body.
	check("Content-Length: 65537\r\n\r\n", http.StatusRequestEntityTooLarge, 2*time.Second)
	// Incomplete chunk: client leaves TCP open, never sends the final bytes.
	check("Transfer-Encoding: chunked\r\n\r\n4\r\nx", http.StatusRequestTimeout, 8*time.Second)
	if transport.calls.Load() != 0 {
		t.Fatal("rejected body reached worker")
	}
	// Unsupported response adapters fail closed before reading.
	req := httptest.NewRequest("POST", "/relay", strings.NewReader("synthetic"))
	req.Header.Set(HTTPStreamHeader, "1")
	w := httptest.NewRecorder()
	client.ForwardHTTPStream(w, req, "/relay", "public", func(context.Context) bool { return true })
	if w.Code != http.StatusNotImplemented || transport.calls.Load() != 0 || len(httpStreamSlots) != before {
		t.Fatal("unsupported deadline adapter did not fail closed")
	}
	data, err := io.ReadAll(req.Body)
	if err != nil || string(data) != "synthetic" {
		t.Fatal("unsupported adapter consumed body")
	}
}

// net.Pipe provides a real Go HTTP server with a deterministic zero-buffer
// slow-client connection: the client submits its request, then never reads
// the response. The host write deadline must release both worker and slot.
type singleHTTPListener struct {
	ready  chan net.Conn
	closed chan struct{}
	once   sync.Once
	addr   net.Addr
}

func (l *singleHTTPListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ready:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *singleHTTPListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *singleHTTPListener) Addr() net.Addr { return l.addr }

func TestHTTPStreamSlowConsumerCancelsWorker(t *testing.T) {
	workerStarted, workerDone := make(chan struct{}), make(chan struct{})
	mod := connector.Module{
		HTTPRoutes:       map[string]string{"POST /relay": "public"},
		HTTPStreamRoutes: []string{"POST /relay"},
		HTTP: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(workerStarted)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			close(workerDone)
		}),
	}
	rpcListener := bufconn.Listen(1 << 20)
	rpcServer := grpcServerWithLimits(nil)
	registerHTTP(rpcServer, NewServer(mod).(*grpcServer))
	go rpcServer.Serve(rpcListener)
	defer rpcServer.Stop()
	rpc, err := grpc.NewClient("passthrough:///test", grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return rpcListener.Dial() }), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer rpc.Close()
	client := &grpcClient{httpConn: rpc}
	serverConn, rawClient := net.Pipe()
	defer rawClient.Close()
	listener := &singleHTTPListener{ready: make(chan net.Conn, 1), closed: make(chan struct{}), addr: serverConn.LocalAddr()}
	listener.ready <- serverConn
	handlerDone := make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		client.ForwardHTTPStream(w, r, "/relay", "public", func(context.Context) bool { return true })
	})}
	go server.Serve(listener)
	defer server.Close()
	before := len(httpStreamSlots)
	if err = rawClient.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(rawClient, "POST /relay HTTP/1.1\r\nHost: fixture\r\nX-Connector-Stream: 1\r\nContent-Length: 2\r\n\r\n{}"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-workerStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("worker not reached")
	}
	// No reads from rawClient: flush/write must hit the bounded deadline.
	select {
	case <-handlerDone:
	case <-time.After(8 * time.Second):
		t.Fatal("slow consumer pinned stream handler")
	}
	select {
	case <-workerDone:
	case <-time.After(time.Second):
		t.Fatal("failed HTTP flush did not cancel worker")
	}
	if len(httpStreamSlots) != before {
		t.Fatal("slow consumer retained stream slot")
	}
}
