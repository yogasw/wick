package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// Use a separate RPC so neither payloads nor headers enter operation history.
const httpMethod = "/wick.connector.HTTP/Serve"

type httpInvoker interface {
	Invoke(context.Context, string, any, any, ...grpc.CallOption) error
}
type HTTPClient interface {
	ForwardHTTP(http.ResponseWriter, *http.Request, string, string, string)
}
type httpEnvelope struct {
	Method, Path, Auth, User string
	Header                   http.Header
	Status                   int
}

// Keep bodies binary. JSON/base64 would exceed the 64 MiB frame for 50 MiB files.
func (e httpEnvelope) pack(body []byte) (*wrapperspb.BytesValue, error) {
	h, err := json.Marshal(e)
	if err != nil || len(h) > 64<<10 || len(body) > 51<<20 {
		return nil, errors.New("invalid HTTP frame")
	}
	return wrapperspb.Bytes(append(append(h, '\n'), body...)), nil
}
func (e *httpEnvelope) unpack(v *wrapperspb.BytesValue) ([]byte, error) {
	h, b, ok := bytes.Cut(v.Value, []byte{'\n'})
	if !ok || len(h) > 64<<10 || json.Unmarshal(h, e) != nil {
		return nil, errors.New("invalid HTTP metadata")
	}
	return b, nil
}

func (c *grpcClient) ForwardHTTP(w http.ResponseWriter, r *http.Request, path, auth, user string) {
	h := make(http.Header)
	for k, vs := range r.Header {
		if strings.HasPrefix(k, "X-Connector-") || k == "Content-Type" || k == "Sec-Fetch-Site" {
			h[k] = vs
		}
	}
	// Anonymous routes accept only small control requests. Large uploads
	// require a verified caller before allocating the transport buffer.
	limit := int64(51 << 20)
	if auth == "public" {
		limit = 64 << 10
	}
	if r.Method == http.MethodGet {
		limit = 0
	}
	if r.ContentLength > limit {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		w.WriteHeader(413)
		return
	}
	in, err := (httpEnvelope{Method: r.Method, Path: path, Auth: auth, User: user, Header: h}).pack(body)
	if err != nil {
		w.WriteHeader(400)
		return
	}
	out := new(wrapperspb.BytesValue)
	if c.httpConn.Invoke(r.Context(), httpMethod, in, out, grpc.MaxCallRecvMsgSize(MaxGRPCMessageBytes), grpc.MaxCallSendMsgSize(MaxGRPCMessageBytes)) != nil {
		w.WriteHeader(502)
		return
	}
	var res httpEnvelope
	data, err := res.unpack(out)
	if err != nil || res.Status < 200 || res.Status > 599 {
		w.WriteHeader(502)
		return
	}
	for k, vs := range res.Header {
		switch k {
		case "Content-Type", "Content-Disposition", "Content-Security-Policy", "Cache-Control", "Referrer-Policy", "X-Content-Type-Options":
		default:
			if !strings.HasPrefix(k, "X-Connector-") {
				continue
			}
		}
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(res.Status)
	_, _ = w.Write(data)
}

func registerHTTP(s *grpc.Server, impl *grpcServer) {
	s.RegisterService(&grpc.ServiceDesc{ServiceName: "wick.connector.HTTP", HandlerType: (*interface{})(nil), Methods: []grpc.MethodDesc{{MethodName: "Serve", Handler: handleHTTP}}, Streams: []grpc.StreamDesc{httpStreamDescriptor, httpDuplexDescriptor}}, impl)
}
func handleHTTP(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	v := new(wrapperspb.BytesValue)
	if err := dec(v); err != nil {
		return nil, err
	}
	call := func(ctx context.Context, msg any) (any, error) {
		mod := srv.(*grpcServer).mod
		var req httpEnvelope
		b, err := req.unpack(msg.(*wrapperspb.BytesValue))
		// Recheck the leased worker's policy in case the manifest just changed.
		if err != nil || mod.HTTP == nil || slices.Contains(mod.HTTPDuplexRoutes, req.Method+" "+req.Path) || req.Auth == "" || mod.HTTPRoutes[req.Method+" "+req.Path] != req.Auth || (req.Auth != "public" && req.User == "") {
			return nil, status.Error(codes.PermissionDenied, "route unavailable")
		}
		r, err := http.NewRequestWithContext(ctx, req.Method, req.Path, bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		r.Header = req.Header
		if r.Header == nil {
			r.Header = make(http.Header)
		}
		r = r.WithContext(context.WithValue(ctx, callerHTTPKey{}, req.User))
		w := httptest.NewRecorder()
		mod.HTTP.ServeHTTP(w, r)
		return (httpEnvelope{Status: w.Code, Header: w.Header()}).pack(w.Body.Bytes())
	}
	if interceptor != nil {
		return interceptor(ctx, v, &grpc.UnaryServerInfo{Server: srv, FullMethod: httpMethod}, call)
	}
	return call(ctx, v)
}

type callerHTTPKey struct{}

// HTTPCaller returns the verified caller (empty for public routes) and whether
// this request came through the Wick connector transport.
func HTTPCaller(r *http.Request) (string, bool) {
	uid, ok := r.Context().Value(callerHTTPKey{}).(string)
	return uid, ok
}
