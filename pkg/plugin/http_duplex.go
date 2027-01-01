package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// HTTPDuplexProtocol identifies the transport only, never a credential.
const HTTPDuplexProtocol = "wick-connector-duplex-v1"

const (
	httpDuplexMethod     = "/wick.connector.HTTP/Duplex"
	httpDuplexLifetime   = 60 * time.Second
	httpDuplexFrameLimit = 64 << 10
	httpDuplexTotalLimit = 16 << 20
	httpDuplexHandshake  = 5 * time.Second
	httpDuplexIdle       = 15 * time.Second
)

var httpDuplexSlots = make(chan struct{}, 64)
var httpDuplexOrigin = regexp.MustCompile(`^chrome-extension://[a-p]{32}$`)
var httpDuplexDescriptor = grpc.StreamDesc{StreamName: "Duplex", ServerStreams: true, ClientStreams: true, Handler: handleHTTPDuplex}

// HTTPDuplexClient is opt-in alongside the existing unary/SSE interfaces.
type HTTPDuplexClient interface {
	ForwardHTTPDuplex(http.ResponseWriter, *http.Request, string, string, func(context.Context) bool)
}

func validateHTTPDuplexRoutes(duplex []string, routes map[string]string) error {
	if len(duplex) > 8 {
		return errors.New("at most eight connector duplex routes")
	}
	seen := map[string]bool{}
	for _, route := range duplex {
		if seen[route] || !strings.HasPrefix(route, "GET ") || routes[route] != "public" {
			return fmt.Errorf("duplex route %q must be a unique existing public GET mount", route)
		}
		seen[route] = true
	}
	return nil
}

func validDuplexFrame(data []byte) bool {
	return len(data) > 0 && len(data) <= httpDuplexFrameLimit && utf8.Valid(data) && json.Valid(data)
}

func (c *grpcClient) ForwardHTTPDuplex(w http.ResponseWriter, r *http.Request, path, auth string, revalidate func(context.Context) bool) {
	conn, ok := c.httpConn.(streamInvoker)
	// A browser WebSocket cannot set Authorization; do not admit query
	// credentials, arbitrary origin or alternate subprotocol. The worker
	// authenticates the first message, never cookies/Origin alone.
	if !ok || auth != "public" || r.Method != http.MethodGet || r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 ||
		r.Header.Get(HTTPStreamHeader) != "" || !websocket.IsWebSocketUpgrade(r) || len(r.Header.Values("Origin")) != 1 ||
		!httpDuplexOrigin.MatchString(r.Header.Get("Origin")) || !slices.Equal(websocket.Subprotocols(r), []string{HTTPDuplexProtocol}) ||
		revalidate == nil || !revalidate(r.Context()) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	select {
	case httpDuplexSlots <- struct{}{}:
		defer func() { <-httpDuplexSlots }()
	default:
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), httpDuplexLifetime)
	defer cancel()
	handshake := time.AfterFunc(httpDuplexHandshake, cancel)
	defer handshake.Stop()
	stream, err := conn.NewStream(ctx, &httpDuplexDescriptor, httpDuplexMethod, grpc.MaxCallRecvMsgSize(httpDuplexFrameLimit+1024), grpc.MaxCallSendMsgSize(httpDuplexFrameLimit+1024))
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	// Only exact route metadata is sent. No user, Cookie, Authorization,
	// Origin, URL query, websocket headers or arbitrary request body.
	meta, err := (httpEnvelope{Method: http.MethodGet, Path: path, Auth: auth}).pack(nil)
	if err != nil || stream.SendMsg(meta) != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	ready := new(wrapperspb.BytesValue)
	// The worker must independently accept its exact mounted route first.
	if stream.RecvMsg(ready) != nil || string(ready.Value) != "ready" || !revalidate(ctx) {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if !handshake.Stop() || ctx.Err() != nil {
		w.WriteHeader(http.StatusGatewayTimeout)
		return
	}
	up := websocket.Upgrader{HandshakeTimeout: httpDuplexHandshake, Subprotocols: []string{HTTPDuplexProtocol}, CheckOrigin: func(req *http.Request) bool { return httpDuplexOrigin.MatchString(req.Header.Get("Origin")) }}
	ws, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	ws.SetReadLimit(httpDuplexFrameLimit)
	_ = ws.SetReadDeadline(time.Now().Add(httpDuplexHandshake))
	// One reader, one writer. Cancel propagates in both directions, including
	// revocation while idle and blocked flow-control. No queue is accumulated.
	done := make(chan struct{}, 2)
	var workers sync.WaitGroup
	workers.Add(2)
	defer func() { cancel(); _ = ws.Close(); workers.Wait() }()
	go func() {
		defer func() { done <- struct{}{}; workers.Done() }()
		total := 0
		for {
			kind, data, err := ws.ReadMessage()
			total += len(data)
			if err != nil || kind != websocket.TextMessage || !validDuplexFrame(data) || total > httpDuplexTotalLimit || !revalidate(ctx) {
				return
			}
			if stream.SendMsg(wrapperspb.Bytes(data)) != nil {
				return
			}
			_ = ws.SetReadDeadline(time.Now().Add(httpDuplexIdle))
		}
	}()
	go func() {
		defer func() { done <- struct{}{}; workers.Done() }()
		total := 0
		for {
			frame := new(wrapperspb.BytesValue)
			if stream.RecvMsg(frame) != nil {
				return
			}
			total += len(frame.Value)
			if !validDuplexFrame(frame.Value) || total > httpDuplexTotalLimit || !revalidate(ctx) {
				return
			}
			if ws.SetWriteDeadline(time.Now().Add(httpDuplexHandshake)) != nil || ws.WriteMessage(websocket.TextMessage, frame.Value) != nil {
				return
			}
		}
	}()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case <-ticker.C:
			if !revalidate(ctx) {
				return
			}
		}
	}
}

func handleHTTPDuplex(srv any, stream grpc.ServerStream) error {
	impl := srv.(*grpcServer)
	in := new(wrapperspb.BytesValue)
	if err := stream.RecvMsg(in); err != nil {
		return err
	}
	var req httpEnvelope
	data, err := req.unpack(in)
	route := req.Method + " " + req.Path
	if err != nil || len(data) != 0 || req.Method != http.MethodGet || req.Auth != "public" || req.User != "" || req.Status != 0 || len(req.Header) != 0 ||
		impl.mod.HTTPRoutes[route] != "public" || !slices.Contains(impl.mod.HTTPDuplexRoutes, route) || impl.mod.HTTPDuplex == nil {
		return status.Error(codes.PermissionDenied, "duplex route unavailable")
	}
	if err = stream.SendMsg(wrapperspb.Bytes([]byte("ready"))); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(stream.Context(), httpDuplexLifetime)
	defer cancel()
	if err := impl.mod.HTTPDuplex(ctx, req.Path, &duplexSession{ctx: ctx, stream: stream}); err != nil {
		return status.Error(codes.Aborted, "duplex session ended")
	}
	return nil
}

type duplexSession struct {
	ctx            context.Context
	stream         grpc.ServerStream
	received, sent int
}

func (d *duplexSession) Receive() ([]byte, error) {
	if err := d.ctx.Err(); err != nil {
		return nil, err
	}
	frame := new(wrapperspb.BytesValue)
	if err := d.stream.RecvMsg(frame); err != nil {
		return nil, err
	}
	d.received += len(frame.Value)
	if !validDuplexFrame(frame.Value) || d.received > httpDuplexTotalLimit {
		return nil, errors.New("invalid duplex frame")
	}
	return frame.Value, nil
}
func (d *duplexSession) Send(data []byte) error {
	if err := d.ctx.Err(); err != nil {
		return err
	}
	d.sent += len(data)
	if !validDuplexFrame(data) || d.sent > httpDuplexTotalLimit {
		return errors.New("invalid duplex frame")
	}
	return d.stream.SendMsg(wrapperspb.Bytes(data))
}
