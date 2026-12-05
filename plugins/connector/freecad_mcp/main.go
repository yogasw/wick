// Command freecad_mcp serves a Wick connector or a standalone FreeCAD MCP server.
package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

const key = "freecad_mcp"

func main() {
	if len(os.Args) == 1 || os.Args[1] == "--dump-manifest" || os.Args[1] == "--run-op" {
		wickplugin.Serve(module())
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type options struct {
	stdio  bool
	port   int
	auth   bool
	config string
}

func parseOptions(args []string) (options, error) {
	var o options
	f := flag.NewFlagSet("freecad_mcp", flag.ContinueOnError)
	f.BoolVar(&o.stdio, "stdio", false, "Serve MCP via standard input and output")
	f.IntVar(&o.port, "port", 0, "Serve Streamable HTTP on this port")
	f.BoolVar(&o.auth, "auth", false, "Require FREECAD_MCP_TOKEN for HTTP requests")
	f.StringVar(&o.config, "config", "", "Path to the runtime JSON configuration")
	if err := f.Parse(args); err != nil {
		return o, err
	}
	if f.NArg() != 0 || o.port < 0 || o.port > 65535 ||
		(o.stdio && (o.port != 0 || o.auth)) || (!o.stdio && (o.port == 0 || !o.auth)) {
		return o, errors.New("use --stdio or --port <1-65535> --auth")
	}
	return o, nil
}

func run(ctx context.Context, args []string) error {
	o, err := parseOptions(args)
	if err != nil {
		return err
	}
	token := os.Getenv("FREECAD_MCP_TOKEN")
	if !o.stdio && (token == "" || strings.ContainsAny(token, " \t\r\n")) {
		return errors.New("HTTP mode requires a nonempty FREECAD_MCP_TOKEN without whitespace")
	}
	cfg, err := loadConfig(o.config, false)
	if err != nil {
		return err
	}
	session, err := connectBackend(ctx, cfg)
	if err != nil {
		return err
	}
	defer session.Close()
	server := proxyServer(session)
	if o.stdio {
		return server.Run(ctx, &mcp.StdioTransport{})
	}
	return serveHTTP(ctx, net.JoinHostPort("127.0.0.1", strconv.Itoa(o.port)), httpHandler(server, token))
}

func httpHandler(server *mcp.Server, token string) http.Handler {
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, &mcp.StreamableHTTPOptions{
		JSONResponse:        true,
		SessionTimeout:      10 * time.Minute,
		MaxRequestBodyBytes: 16 << 20,
	})
	mux := http.NewServeMux()
	mux.Handle("/mcp", http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := "Bearer " + token
		headers := r.Header.Values("Authorization")
		if len(headers) != 1 || subtle.ConstantTimeCompare([]byte(headers[0]), []byte(want)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})))
	return mux
}

func serveHTTP(ctx context.Context, address string, handler http.Handler) error {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen for MCP: %w", err)
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       time.Minute,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	stop := context.AfterFunc(ctx, func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
		}
	})
	defer stop()
	fmt.Fprintf(os.Stderr, "FreeCAD MCP listening at http://%s/mcp\n", listener.Addr())
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
