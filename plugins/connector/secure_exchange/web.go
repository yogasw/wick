package main

import (
	"context"
	"errors"
	"flag"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

// Wick connector workers are pooled and reaped. Only the explicit --web
// invocation listens, so installing or listing the connector opens no port.
func runWeb(args []string) error {
	flags := flag.NewFlagSet("web", flag.ContinueOnError)
	site := flags.String("origin", "", "public HTTPS origin serving /exchange/")
	issuer := flags.String("wick", "", "trusted Wick HTTPS origin")
	addr := flags.String("listen", "127.0.0.1:9462", "loopback address")
	if err := flags.Parse(args); err != nil {
		return err
	}
	public, err := origin(*site)
	if err != nil {
		return err
	}
	wick, err := origin(*issuer)
	if err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("web listener must use a loopback IP")
	}
	dir := wickplugin.DataDir(key)
	if dir == filepath.Join(os.TempDir(), "wick-plugins", key) && os.Getenv(wickplugin.EnvDataDir) == "" {
		return errors.New("set WICK_PLUGIN_DATA_DIR when running outside an installed connector directory")
	}
	s, err := openStore(dir)
	if err != nil {
		return err
	}
	auth, err := newLogin(dir, public, wick)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.WriteFile(filepath.Join(dir, "web-origin"), []byte(public), 0600); err != nil {
		return err
	}
	mux := http.NewServeMux()
	auth.register(mux)
	s.Register(mux, auth.gate, auth.session, auth.terminal)
	go func() {
		for {
			_ = s.Sweep(context.Background())
			time.Sleep(10 * time.Minute)
		}
	}()
	server := http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 3 * time.Minute,
		WriteTimeout: 4 * time.Minute, IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10}
	return server.Serve(listener)
}

func (a *login) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.session(r) == "" {
			private(w)
			if r.Method == "GET" {
				// Only preserve a non-secret receipt ID. Never send an URL fragment
				// containing sensitive material to the OAuth provider.
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; frame-ancestors 'none'; base-uri 'none'")
				_, _ = w.Write([]byte(`<!doctype html><title>Wick</title><script src="/exchange/login.js"></script>`))
				return
			}
			w.WriteHeader(401)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *login) terminal(r *http.Request) string {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return ""
	}
	return a.identity(r.Context(), token)
}
