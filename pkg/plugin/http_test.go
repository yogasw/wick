package plugin

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yogasw/wick/pkg/connector"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

func TestConnectorHTTPTransport(t *testing.T) {
	l := bufconn.Listen(1 << 20)
	s := grpcServerWithLimits(nil)
	mod := connector.Module{HTTPRoutes: map[string]string{"POST /file": "session"}, HTTP: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uid, ok := HTTPCaller(r)
		if !ok || uid != "alice" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Wick-Caller") != "" || r.Header.Get("X-Connector-Action") != "send" {
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Set-Cookie", "x=evil")
		_, _ = io.Copy(w, r.Body)
	})}
	registerHTTP(s, NewServer(mod).(*grpcServer))
	go s.Serve(l)
	defer s.Stop()
	cc, err := grpc.NewClient("passthrough:///test", grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return l.Dial() }), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	c := &grpcClient{httpConn: cc}
	for _, auth := range []string{"session", "public"} {
		r := httptest.NewRequest("POST", "/file", strings.NewReader("raw\x00data"))
		r.Header.Set("Cookie", "private")
		r.Header.Set("Authorization", "Bearer secret")
		r.Header.Set("X-Wick-Caller", "mallory")
		r.Header.Set("X-Connector-Action", "send")
		w := httptest.NewRecorder()
		c.ForwardHTTP(w, r, "/file", auth, "alice")
		if auth == "public" && w.Code != 502 || auth == "session" && (w.Code != 200 || w.Body.String() != "raw\x00data" || w.Header().Get("Set-Cookie") != "") {
			t.Fatalf("%s: %d", auth, w.Code)
		}
	}
}
