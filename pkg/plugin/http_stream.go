package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// HTTPStreamHeader explicitly opts into server streaming on an already
// declared exact mounted route. It is not an authentication credential.
const HTTPStreamHeader = "X-Connector-Stream"

const (
	httpStreamMethod       = "/wick.connector.HTTP/Stream"
	httpStreamDuration     = 60 * time.Second
	httpStreamReadTimeout  = 5 * time.Second
	httpStreamWriteTimeout = 5 * time.Second
	httpStreamFrameLimit   = 16 << 10
	httpStreamTotalLimit   = 256 << 10
	httpStreamRequestLimit = 64 << 10
)

var httpStreamSlots = make(chan struct{}, 64)

// HTTPStreamClient is optional; existing unary connector clients stay intact.
type HTTPStreamClient interface {
	ForwardHTTPStream(http.ResponseWriter, *http.Request, string, string, func(context.Context) bool)
}

type streamInvoker interface {
	NewStream(context.Context, *grpc.StreamDesc, string, ...grpc.CallOption) (grpc.ClientStream, error)
}

var httpStreamDescriptor = grpc.StreamDesc{StreamName: "Stream", ServerStreams: true, Handler: handleHTTPStream}

func validateHTTPStreamRoutes(streams []string, routes map[string]string) error {
	if len(streams) > 8 {
		return errors.New("at most eight connector stream routes")
	}
	seen := map[string]bool{}
	for _, route := range streams {
		if seen[route] || !strings.HasPrefix(route, "POST ") || routes[route] != "public" {
			return fmt.Errorf("stream route %q must be a unique existing public POST mount", route)
		}
		seen[route] = true
	}
	return nil
}

// HTTPStreaming reports whether this request actually arrived over the
// streaming RPC, not a unary recorder or client-supplied header.
func HTTPStreaming(r *http.Request) bool {
	v, _ := r.Context().Value(streamHTTPKey{}).(bool)
	return v
}

type streamHTTPKey struct{}

// Reject without draining an untrusted incomplete request body. In HTTP/1,
// prevent reuse of the connection; leave any installed read deadline in
// effect for net/http's automatic body.Close. A fresh write deadline allows
// the failure response to be sent even after the read deadline expired.
func rejectStreamBody(w http.ResponseWriter, r *http.Request, controller *http.ResponseController, code int) {
	if r.ProtoMajor == 1 {
		r.Close = true
		w.Header().Set("Connection", "close")
	}
	_ = controller.SetWriteDeadline(time.Now().Add(httpStreamWriteTimeout))
	w.WriteHeader(code)
}

func (c *grpcClient) ForwardHTTPStream(w http.ResponseWriter, r *http.Request, path, auth string, revalidate func(context.Context) bool) {
	conn, ok := c.httpConn.(streamInvoker)
	if !ok || auth != "public" || r.Method != http.MethodPost || r.Header.Get(HTTPStreamHeader) != "1" || revalidate == nil || !revalidate(r.Context()) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	controller := http.NewResponseController(w)
	readDeadline := time.Now().Add(httpStreamReadTimeout)
	if r.ContentLength > httpStreamRequestLimit {
		// No body read or stream slot for a known oversized request. Keep
		// any supported deadline while net/http closes the rejected body.
		_ = controller.SetReadDeadline(readDeadline)
		rejectStreamBody(w, r, controller, http.StatusRequestEntityTooLarge)
		return
	}
	if err := controller.SetReadDeadline(readDeadline); err != nil {
		rejectStreamBody(w, r, controller, http.StatusNotImplemented)
		return
	}
	// The admission cap includes the bounded body read; otherwise many
	// unauthenticated callers could allocate 64 KiB buffers concurrently.
	select {
	case httpStreamSlots <- struct{}{}:
		defer func() { <-httpStreamSlots }()
	default:
		rejectStreamBody(w, r, controller, http.StatusTooManyRequests)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), httpStreamDuration)
	defer cancel()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, httpStreamRequestLimit))
	if err != nil {
		code := http.StatusBadRequest
		var limit *http.MaxBytesError
		var timeout net.Error
		if errors.As(err, &limit) {
			code = http.StatusRequestEntityTooLarge
		} else if errors.As(err, &timeout) && timeout.Timeout() {
			code = http.StatusRequestTimeout
		}
		rejectStreamBody(w, r, controller, code)
		return
	}
	// Only a fully consumed body can safely clear its read deadline.
	// Rejected HTTP/1 requests retain the deadline through body.Close.
	if err = controller.SetReadDeadline(time.Time{}); err != nil {
		rejectStreamBody(w, r, controller, http.StatusNotImplemented)
		return
	}
	if err = controller.SetWriteDeadline(time.Now().Add(httpStreamWriteTimeout)); err != nil {
		w.WriteHeader(http.StatusNotImplemented)
		return
	}
	writeFailed := false
	defer func() {
		// Leave a failed write's deadline in force through net/http's final
		// flush. Successful responses reset it before keep-alive reuse.
		if !writeFailed {
			_ = controller.SetWriteDeadline(time.Time{})
		}
	}()
	if ctx.Err() != nil || !revalidate(ctx) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	// Revocation also closes an idle stream; do not wait for the plugin
	// to produce a frame. The frame boundary rechecks independently.
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !revalidate(ctx) {
					cancel()
					return
				}
			}
		}
	}()
	h := make(http.Header)
	for k, vs := range r.Header {
		if strings.HasPrefix(k, "X-Connector-") || k == "Content-Type" || k == "Sec-Fetch-Site" {
			h[k] = vs
		}
	}
	in, err := (httpEnvelope{Method: r.Method, Path: path, Auth: auth, Header: h}).pack(body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	stream, err := conn.NewStream(ctx, &httpStreamDescriptor, httpStreamMethod,
		grpc.MaxCallRecvMsgSize(80<<10), grpc.MaxCallSendMsgSize(130<<10))
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if err = stream.SendMsg(in); err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if err = stream.CloseSend(); err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	// The first frame contains headers/status only. The following messages
	// are bounded body chunks. Never buffer the complete stream in the host.
	frame := new(wrapperspb.BytesValue)
	if err = stream.RecvMsg(frame); err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	var res httpEnvelope
	data, err := res.unpack(frame)
	if err != nil || len(data) != 0 || res.Status < 200 || res.Status > 599 || !revalidate(ctx) {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	// Only real SSE is accepted for a successful stream. The existing core
	// drain recognizes this MIME type and does not treat wake streams as writes.
	mediaType, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if res.Status < 300 && mediaType != "text/event-stream" {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	for k, vs := range res.Header {
		switch k {
		case "Content-Type", "Content-Security-Policy", "Referrer-Policy", "X-Content-Type-Options":
		default:
			if !strings.HasPrefix(k, "X-Connector-") {
				continue
			}
		}
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.Header().Set("Cache-Control", "no-store, no-transform")
	if err = controller.SetWriteDeadline(time.Now().Add(httpStreamWriteTimeout)); err != nil {
		writeFailed = true
		return
	}
	w.WriteHeader(res.Status)
	if err = controller.Flush(); err != nil {
		writeFailed = true
		return
	}
	total := 0
	for {
		frame = new(wrapperspb.BytesValue)
		if err = stream.RecvMsg(frame); err != nil {
			return
		}
		total += len(frame.Value)
		if len(frame.Value) == 0 || len(frame.Value) > httpStreamFrameLimit || total > httpStreamTotalLimit || !revalidate(ctx) {
			return
		}
		if err = controller.SetWriteDeadline(time.Now().Add(httpStreamWriteTimeout)); err != nil {
			writeFailed = true
			return
		}
		if _, err = w.Write(frame.Value); err != nil {
			writeFailed = true
			return
		}
		if err = controller.Flush(); err != nil {
			writeFailed = true
			return
		}
	}
}

func handleHTTPStream(srv any, stream grpc.ServerStream) error {
	impl := srv.(*grpcServer)
	in := new(wrapperspb.BytesValue)
	if err := stream.RecvMsg(in); err != nil {
		return err
	}
	var req httpEnvelope
	body, err := req.unpack(in)
	route := req.Method + " " + req.Path
	if err != nil || len(body) > httpStreamRequestLimit || req.Method != http.MethodPost || req.Auth != "public" ||
		req.User != "" || req.Header.Get(HTTPStreamHeader) != "1" || impl.mod.HTTPRoutes[route] != req.Auth ||
		!slices.Contains(impl.mod.HTTPStreamRoutes, route) || impl.mod.HTTP == nil {
		return status.Error(codes.PermissionDenied, "stream route unavailable")
	}
	ctx, cancel := context.WithTimeout(stream.Context(), httpStreamDuration)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, req.Method, req.Path, bytes.NewReader(body))
	if err != nil {
		return status.Error(codes.InvalidArgument, "invalid stream request")
	}
	r.Header = req.Header
	r = r.WithContext(context.WithValue(context.WithValue(ctx, callerHTTPKey{}, ""), streamHTTPKey{}, true))
	w := &streamHTTPWriter{stream: stream, ctx: ctx, header: make(http.Header)}
	impl.mod.HTTP.ServeHTTP(w, r)
	if !w.started && w.err == nil {
		w.WriteHeader(http.StatusOK)
	}
	return w.err
}

// The worker supports Flush but not Hijack, full duplex, or arbitrary
// trailers. SendMsg applies gRPC flow control and the host write deadline.
type streamHTTPWriter struct {
	stream  grpc.ServerStream
	ctx     context.Context
	header  http.Header
	started bool
	total   int
	err     error
}

func (w *streamHTTPWriter) Header() http.Header { return w.header }
func (w *streamHTTPWriter) WriteHeader(code int) {
	if w.started || w.err != nil {
		return
	}
	w.started = true
	if code < 200 || code > 599 {
		w.err = errors.New("invalid stream status")
		return
	}
	if w.err = w.ctx.Err(); w.err != nil {
		return
	}
	frame, err := (httpEnvelope{Status: code, Header: w.header}).pack(nil)
	if err != nil {
		w.err = err
		return
	}
	w.err = w.stream.SendMsg(frame)
}
func (w *streamHTTPWriter) Write(data []byte) (int, error) {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	if w.err != nil {
		return 0, w.err
	}
	if len(data) > httpStreamFrameLimit || w.total+len(data) > httpStreamTotalLimit {
		w.err = errors.New("stream body exceeds limit")
		return 0, w.err
	}
	if len(data) == 0 {
		return 0, nil
	}
	if w.err = w.ctx.Err(); w.err != nil {
		return 0, w.err
	}
	if w.err = w.stream.SendMsg(wrapperspb.Bytes(data)); w.err != nil {
		return 0, w.err
	}
	w.total += len(data)
	return len(data), nil
}
func (w *streamHTTPWriter) Flush() {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
}
