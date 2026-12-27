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
// Pairing and heartbeat use the protected native device runtime. Dataset
// preview is read-only; approvals, R2/KMS and restore remain disabled.
func Module() service.Module {
	return service.Module{
		Meta: service.Meta{
			Key:         "control_plane",
			Name:        "Wick Control Plane",
			Description: "Admin-only pairing, device heartbeat and read-only SQLite dataset preview. Live R2 sync is not enabled.",
			Icon:        "🛰️",
		},
		AdminPage:  "/pairing",
		LocalSetup: localPairingSettings(),
		Routes:     []service.Route{{Prefix: "/pairing", Auth: service.Admin}, {Prefix: "/", Auth: service.Admin}},
		Configs: []entity.Config{{
			Key:         cfgSQLitePath,
			Description: "Absolute path of this node's Wick SQLite database to preview (opened read-only). Empty = preview disabled. Not available for PostgreSQL deployments.",
		},
			{Key: cfgPairState, Description: "Existing protected local device state directory, excluded from backup/restore. Leave both storage overrides empty to prepare default paths."},
			{Key: cfgPairCredential, Description: "Existing separate protected credential file path (not its contents). Leave both storage overrides empty to prepare default paths."},
			{Key: cfgPairVersion, Description: "Optional Wick build version override; defaults to the version reported by the local Wick Host API."},
			{Key: cfgJoinSourcePin, Description: "Protected independently reviewed Gate join authority public DER for the existing source; enables receipt-verified possession challenge only."},
			{Key: cfgJoinR2Runtime, Type: "checkbox", Value: "false", Description: "Reviewed R2-first Join: fetch and verify the exact owner-approved backup without importing into the live database. Disabled by default."},
			{Key: cfgJoinR2Scratch, Description: "Trusted private noswap tmpfs mount for R2 Join validation. Empty selects /dev/shm only when protected and no active swap."},
			{Key: cfgLogicalMatch, Type: "checkbox", Value: "false", Description: "Automatically attest current mapped component heads for Gate verification after reviewed sync. Disabled by default."},
			{Key: cfgLogicalRuntime, Type: "checkbox", Value: "false", Description: "Enable change-only metadata sync only after reviewed owner setup and verified cohort. Disabled by default."},
			{Key: cfgMappingSetup, Description: "Protected connected join setup profile path. Empty disables automatic setup. Only signed owner-approved public commitments are sent."},
			{Key: cfgPhysicalRuntime, Type: "checkbox", Value: "false", Description: "Request owner approval for this device’s incremental SQLite backup, verify recovery in private R2, then sync changed pages. Off by default; never authorizes another device or a full replacement backup."},
			{Key: cfgPairHeartbeat, Type: "checkbox", Value: "false", Description: "Send a proof-bound heartbeat after enrollment: ten minutes when idle with a healthy Gate wake connection, otherwise three minutes. Active work retains its shorter cadence. Disable other heartbeat supervisors first."},
		},
		AutoOff: service.AutoOff{Reason: "Keeps explicitly enabled device heartbeat, approved join setup and reviewed physical SQLite sync running."},
		Register: func(mux *http.ServeMux, env *service.Env) {
			mux.Handle(syncplan.OwnerPreviewPath, previewHandler(env.Cfg))
			registerPairing(mux, env.Cfg)
		},
	}
}

// previewHandler resolves the configured database per request (config edits
// apply without a restart) and admits only signed-in wick admins.
func previewHandler(cfg func(string) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isAdmin(r) {
			http.Error(w, "Admin access required.", http.StatusForbidden)
			return
		}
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

// isAdmin trusts X-Wick-User-Role only because wick sets it on authenticated
// admin routes and strips any client-sent X-Wick-* header before forwarding.
func isAdmin(r *http.Request) bool {
	return r.Header.Get("X-Wick-User-Role") == "admin"
}
