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

// Backup v2 and the switch for the old physical/rebaseline loop.
const (
	cfgBackupV2        = "backup_v2_runtime"
	cfgBackupV2Exclude = "backup_v2_exclude"
	cfgLegacySyncLoop  = "legacy_sync_loop"
	cfgTwoWaySync      = "two_way_sync"
	cfgTwoWayModes     = "two_way_sync_tables"
	cfgTwoWayWifiOnly  = "two_way_wifi_only"
	cfgTwoWayMetered   = "two_way_network_metered"
	cfgTwoWayDailyCap  = "two_way_daily_byte_cap"
)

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
			Description: "Absolute path of this node's Wick SQLite database to preview (opened read-only). Empty = preview disabled; Backup v2 and two-way sync then fall back to the host Wick DB when DATABASE_URL or WICK_DATA_DIR names a SQLite file (else status sqlite_path_missing). Not available for PostgreSQL deployments.",
		},
			{Key: cfgPairState, Description: "Existing protected local device state directory, excluded from backup/restore. Leave both storage overrides empty to prepare default paths."},
			{Key: cfgPairCredential, Description: "Existing separate protected credential file path (not its contents). Leave both storage overrides empty to prepare default paths."},
			{Key: cfgPairVersion, Description: "Optional Wick build version override; defaults to the version reported by the local Wick Host API."},
			{Key: cfgJoinSourcePin, Description: "Protected independently reviewed Gate join authority public DER for the existing source; enables receipt-verified possession challenge only."},
			{Key: cfgJoinR2Runtime, Type: "checkbox", Value: "true", Description: "Reviewed R2-first Join and detached rebaseline validation: fetch and verify the exact owner-approved backup without importing into the live database. On by default; uncheck (false) to turn it off on this node."},
			{Key: cfgJoinR2Scratch, Description: "Optional override for the plaintext scratch root of R2 Join validation: an existing owner-only (0700) private noswap tmpfs, no symlinks, outside device state and credential dirs. Empty = ~/.local/state/wick-control-plane/join-scratch, created 0700 with a private tmpfs (nosuid,nodev,noexec; noswap when swap is active) mounted by the plugin."},
			{Key: cfgMirrorRuntime, Description: "Physical mirror follower. Empty = runs automatically once `control_plane join` has written the root-owned /etc/wick/control-plane/mirror-follower.json; false keeps it off; true forces the old explicit switch."},
			{Key: cfgPhysicalRuntime, Type: "checkbox", Value: "false", Description: "Request owner approval for this device’s incremental SQLite backup, verify recovery in private R2, then sync changed pages. Off by default; never authorizes another device or a full replacement backup."},
			{Key: cfgBackupV2, Type: "checkbox", Value: "true", Description: "Backup v2 (on by default; uncheck to turn off): logical per-table export of the database at sqlite_path, encrypted to a node subkey (HKDF \"wick-backup-v2\" of the local-custody recovery key) and to the shared workspace key (KMS release restores on a new server), uploaded to R2 through a Gate presigned URL. Runs only when the database changed (at most every 15 minutes) plus once a day; idle = no network calls."},
			{Key: cfgBackupV2Exclude, Description: "Backup v2 tables to skip: comma separated names or patterns. Empty = plugin_host_calls, connector_runs, job_runs, code_mode_runs, *_runs, *_calls, *_logs. New tables are included unless they match."},
			{Key: cfgTwoWaySync, Type: "checkbox", Value: "false", Description: "Two-way sync: capture changed rows of two-way tables at sqlite_path every minute (local scan; upload only when rows changed) and pull + merge other devices' changes every 5 minutes, last writer wins. Start a new device from a restored backup v2 snapshot. Off by default."},
			{Key: cfgTwoWayModes, Description: "Two-way sync table modes: table=two-way|backup-only|skip, comma separated, names or patterns. Defaults: log tables (backup v2 exclude list) skip; schema_migrations, *_sessions, *_cache, *_locks, *_leases, *_queue backup-only; everything else two-way."},
			{Key: cfgTwoWayWifiOnly, Type: "checkbox", Value: "false", Description: "Two-way sync: pause uploads and downloads while the host reports a metered network (best effort)."},
			{Key: cfgTwoWayMetered, Type: "checkbox", Value: "false", Description: "Set by the host when the current network is metered (mobile data). WICK_NETWORK_METERED=1 works too."},
			{Key: cfgTwoWayDailyCap, Value: "20971520", Description: "Two-way sync daily data cap in bytes (upload + download, UTC day). Reaching it pauses sync with reason changes_v2_paused_daily_byte_cap. 0 = unlimited."},
			{Key: cfgLegacySyncLoop, Type: "checkbox", Value: "false", Description: "Old physical/rebaseline sync loop, replaced by backup v2. Off by default (empty = off); check (true) to turn it back on. Nothing is deleted."},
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

// backupV2On: empty (no explicit value) = on; only "false" turns it off.
func backupV2On(v string) bool { return strings.TrimSpace(v) != "false" }

// legacySyncOffValue: empty (no explicit value) = off; only "true" keeps the
// old physical/rebaseline loop running.
func legacySyncOffValue(v string) bool { return strings.TrimSpace(v) != "true" }
