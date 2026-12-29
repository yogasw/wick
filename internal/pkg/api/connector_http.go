package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	"github.com/yogasw/wick/internal/credentialpause"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/services/plugin/hostapi"
	"github.com/yogasw/wick/pkg/connector"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/pkg/tool"
)

type mountedConnectors interface {
	Module(string) (connector.Module, bool)
	TypeEnabled(string) bool
	ListByKey(context.Context, string) ([]entity.Connector, error)
	IsVisibleTo(context.Context, string, string, []string, bool) (bool, error)
}
type mountState interface{ EnabledErr(string) (bool, error) }

// Resolve both the route and worker on every request. Never bind a plugin
// binary or closure into the process-wide ServeMux.
func connectorHTTP(s mountedConnectors, store mountState, get connplugin.ConnGetter, gate func(http.Handler) http.Handler, tags func(context.Context, string) []string, allowed func(context.Context, string, string, bool) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("key")
		path := strings.TrimPrefix(r.URL.Path, "/c/"+key)
		m, ok := s.Module(key)
		auth := m.HTTPRoutes[r.Method+" "+path]
		if !ok || !m.Meta.Fixed || !s.TypeEnabled(key) || auth == "" || strings.Contains(key, "/") {
			http.NotFound(w, r)
			return
		}
		enabled, err := store.EnabledErr(key)
		if err != nil || !enabled {
			http.NotFound(w, r)
			return
		}
		if !allowed(r.Context(), key, r.Method+" "+path, auth == "public") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		rows, err := s.ListByKey(r.Context(), key)
		if err != nil || len(rows) != 1 || rows[0].Disabled {
			http.NotFound(w, r)
			return
		}
		forward := func(uid string, admin bool) {
			if auth != "public" {
				visible, err := s.IsVisibleTo(r.Context(), rows[0].ID, uid, tags(r.Context(), uid), admin)
				if uid == "" || err != nil || !visible {
					w.WriteHeader(403)
					return
				}
			}
			lease, err := get(key)
			if err != nil {
				w.WriteHeader(503)
				return
			}
			defer lease.Release()
			route := r.Method + " " + path
			if slices.Contains(m.HTTPDuplexRoutes, route) {
				client, supported := lease.Conn.(wickplugin.HTTPDuplexClient)
				instanceID := rows[0].ID
				if instanceID == "" || !supported || auth != "public" || r.Method != http.MethodGet {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				current := func(ctx context.Context) bool {
					if ctx.Err() != nil || !allowed(ctx, key, route, true) || !s.TypeEnabled(key) {
						return false
					}
					mod, ok := s.Module(key)
					if !ok || !mod.Meta.Fixed || mod.HTTPRoutes[route] != "public" || !slices.Contains(mod.HTTPDuplexRoutes, route) {
						return false
					}
					on, err := store.EnabledErr(key)
					if err != nil || !on {
						return false
					}
					rows, err := s.ListByKey(ctx, key)
					return err == nil && len(rows) == 1 && rows[0].ID == instanceID && !rows[0].Disabled
				}
				client.ForwardHTTPDuplex(w, r, path, auth, current)
				return
			}
			if r.Header.Get(wickplugin.HTTPStreamHeader) != "" {
				client, supported := lease.Conn.(wickplugin.HTTPStreamClient)
				route := r.Method + " " + path
				instanceID := rows[0].ID
				if instanceID == "" || !supported || auth != "public" || r.Method != http.MethodPost ||
					r.Header.Get(wickplugin.HTTPStreamHeader) != "1" || !slices.Contains(m.HTTPStreamRoutes, route) {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				// Recheck the exact current route, permission, and enabled instance
				// before each emitted frame; the plugin independently checks its
				// scoped bearer. This stream never authorizes a normal route.
				current := func(ctx context.Context) bool {
					if ctx.Err() != nil || !allowed(ctx, key, route, true) || !s.TypeEnabled(key) {
						return false
					}
					mod, ok := s.Module(key)
					if !ok || !mod.Meta.Fixed || mod.HTTPRoutes[route] != "public" ||
						!slices.Contains(mod.HTTPStreamRoutes, route) {
						return false
					}
					on, err := store.EnabledErr(key)
					if err != nil || !on {
						return false
					}
					rows, err := s.ListByKey(ctx, key)
					return err == nil && len(rows) == 1 && rows[0].ID == instanceID && !rows[0].Disabled
				}
				client.ForwardHTTPStream(w, r, path, auth, current)
				return
			}
			client, ok := lease.Conn.(wickplugin.HTTPClient)
			if !ok {
				http.NotFound(w, r)
				return
			}
			client.ForwardHTTP(w, r, path, auth, uid)
		}
		switch auth {
		case "session":
			gate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u := login.GetUser(r.Context())
				if u == nil || !u.Approved {
					w.WriteHeader(401)
					return
				}
				forward(u.ID, u.IsAdmin())
			})).ServeHTTP(w, r)
		case "token":
			token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || token == "" {
				w.WriteHeader(401)
				return
			}
			u, ok, err := tool.ResolveTokenWithError(r.Context(), token)
			if errors.Is(err, credentialpause.ErrPaused) {
				credentialpause.WriteResponse(w, credentialpause.TokenPage, false)
				return
			}
			if err != nil || !ok {
				w.WriteHeader(401)
				return
			}
			forward(u.ID, u.IsAdmin)
		case "public":
			forward("", false)
		default:
			http.NotFound(w, r)
		}
	})
}

func (h *hostAPI) allowConnectorHTTP(ctx context.Context, key, item string, public bool) bool {
	if h == nil || h.admin == nil || h.admin.Perms == nil || h.admin.Plugins == nil || (h.bridge != nil && h.bridge.Revoked(key)) {
		return false
	}
	p, ok := h.admin.Plugins.Plugin(key)
	if !ok || p.Kind != wickplugin.KindConnector {
		return false
	}
	scope := wickplugin.ScopeHostHTTPMount
	if public {
		if !h.admin.Perms.Decide(ctx, p, scope, "").Allowed {
			return false
		}
		scope = wickplugin.ScopeHostHTTPMountPublic
	}
	return h.admin.Perms.Decide(ctx, p, scope, item).Status == hostapi.StatusAllowed
}
