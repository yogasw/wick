package main

import (
	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"net/http"
	"strings"
)

const mount = "/c/" + key

func mounted(w http.ResponseWriter, r *http.Request) {
	s, err := local()
	if err != nil {
		w.WriteHeader(503)
		return
	}
	// Only the host supplies this identity, never the browser or PAT holder.
	identity := func(r *http.Request) string { id, _ := wickplugin.HTTPCaller(r); return id }
	for name, vs := range r.Header {
		if name, ok := strings.CutPrefix(name, "X-Connector-"); ok && (strings.HasPrefix(name, "Exchange-") || name == "Password-Bytes") {
			r.Header["X-"+name] = vs
		}
	}
	mux := http.NewServeMux()
	s.Register(mux, func(next http.Handler) http.Handler { return next }, identity, identity)
	r.URL.Path = base + strings.Replace(r.URL.Path, "/open/static/", "/static/", 1)
	mux.ServeHTTP(w, r)
}

func webBase(r *http.Request) string {
	if _, ok := wickplugin.HTTPCaller(r); ok {
		return mount
	}
	return base
}
