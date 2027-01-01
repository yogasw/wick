package main

import (
	"net/http"
	"path/filepath"
	"strings"

	"github.com/yogasw/wick/pkg/entity"
	"github.com/yogasw/wick/pkg/service"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/syncplan"
)

const cfgSQLitePath = "sqlite_path"

// Module describes the service. Paths are relative to /x/control_plane.
//
// Only the read-only dataset preview is served. Enrollment, approvals,
// snapshot publication and restore stay library code until their rollout
// gates are met (see contracts/rollout.md); nothing here reaches Cloudflare,
// R2 or a KMS, and nothing writes to the Wick database.
func Module() service.Module {
	return service.Module{
		Meta: service.Meta{
			Key:         "control_plane",
			Name:        "Control Plane",
			Description: "Node side of the Wick Control Plane (sync to R2, owner approval, snapshots). Serves a read-only dataset preview for admins; SQLite nodes only.",
			Icon:        "🛰️",
		},
		Routes: []service.Route{{Prefix: "/", Auth: service.Session}},
		Configs: []entity.Config{{
			Key:         cfgSQLitePath,
			Description: "Absolute path of this node's Wick SQLite database to preview (opened read-only). Empty = preview disabled. Not available for PostgreSQL deployments.",
		}},
		AutoOff: service.AutoOff{Supported: true},
		Register: func(mux *http.ServeMux, env *service.Env) {
			mux.Handle(syncplan.OwnerPreviewPath, previewHandler(env.Cfg))
		},
	}
}

// previewHandler resolves the configured database per request (config edits
// apply without a restart) and admits only signed-in wick admins.
func previewHandler(cfg func(string) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimSpace(cfg(cfgSQLitePath))
		if path == "" || !filepath.IsAbs(path) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "private, no-store")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"preview_not_configured"}` + "\n"))
			return
		}
		h, err := syncplan.OwnerPreviewHandler(path, isAdmin)
		if err != nil {
			http.Error(w, "preview unavailable", http.StatusServiceUnavailable)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// isAdmin trusts X-Wick-User-Role only because wick sets it on Session
// routes and strips any client-sent X-Wick-* header before forwarding.
func isAdmin(r *http.Request) bool {
	return r.Header.Get("X-Wick-User-Role") == "admin"
}
