//go:build linux && !android

package main

import (
	_ "embed"
	"encoding/json"
	"strings"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

// The service emits only fixed advisory codes from its supervised state. In
// particular, no local error string, credential, identity, path or raw data is
// returned to Gate. The owner still needs independent receipt/match evidence.
func (c *pairingController) nativeRuntimeObservation() nodeclient.NativeRuntimeObservation {
	physical, _ := c.physicalObservation()
	physicalCode := physicalRuntimeCode(c.cfg(cfgPhysicalRuntime) == "true", physical)
	if physicalCode == "off" && c.mirrorRuntimeEnabled() {
		physicalCode = physicalRuntimeCode(true, c.mirrorStatus) // read-only mirror follower
	}
	restoreEnabled := c.joinR2RuntimeEnabled()
	restoreCode := restoreRuntimeCode(restoreEnabled, c.joinR2Status)
	legacy := "on"
	if c.legacySyncOff() {
		legacy = "off"
	}
	return nodeclient.NativeRuntimeObservation{PhysicalDelta: runtimeCode("physicalDelta", physicalCode, "starting"),
		R2Restore: runtimeCode("r2Restore", restoreCode, "retry"), LogicalSync: "off", // continuous logical sync was removed
		LegacySync: legacy}
}

// runtime-status.json is the single list of advisory codes (and their owner
// labels) shared with Gate (sync/native-runtime-observation.ts) and the
// dashboard. A code missing there would make Gate drop the whole observation.
//
//go:embed sync/runtime-status.json
var runtimeStatusJSON []byte

var runtimeStatusCodes = func() (m map[string]map[string]string) {
	if json.Unmarshal(runtimeStatusJSON, &m) != nil {
		panic("sync/runtime-status.json invalid")
	}
	return m
}()

// runtimeCode returns code when the shared list knows it, else fallback.
func runtimeCode(kind, code, fallback string) string {
	if _, ok := runtimeStatusCodes[kind][code]; ok {
		return code
	}
	return fallback
}

func physicalRuntimeCode(enabled bool, status string) string {
	if !enabled {
		return "off"
	}
	switch status {
	case "Off": // legacy_sync_loop is off (supervisePhysical)
		return "off"
	case "Waiting for owner", "Approval finalizing":
		return "waiting-approval"
	case "Setup required", "Setup unavailable", "Unavailable":
		return "setup-unavailable"
	case "Applying approved key", "Setup pending":
		return "installing"
	case "Verifying recovery":
		return "verifying-recovery"
	case "Syncing changes":
		return "syncing"
	case "Ready":
		return "cycle-verified"
	case "Sync paused", physicalStatusActiveBehind:
		// Activated baseline behind the live database: blocked, but not a
		// layout review. "paused" is already known to every Gate version.
		return "paused"
	case "Review baseline layout":
		return "layout-review"
	case physicalStatusRebaseline:
		return "rebaseline-in-progress"
	default:
		return "starting"
	}
}

func restoreRuntimeCode(enabled bool, status string) string {
	if !enabled {
		return "off"
	}
	switch {
	case status == "":
		return "starting"
	case strings.HasPrefix(status, "R2 snapshot verified · Gate acknowledgement"):
		return "awaiting-ack"
	case strings.HasPrefix(status, "R2 snapshot verified") || strings.HasPrefix(status, "Successor R2 snapshot verified") || strings.HasPrefix(status, "Successor R2 preview verified"):
		return "snapshot-validated"
	case strings.HasPrefix(status, "R2 download ·"):
		return "downloading"
	case strings.Contains(status, "memory scratch"):
		return "waiting-scratch"
	case strings.Contains(status, "disk space"):
		return "waiting-disk"
	case strings.Contains(status, "SQLite integrity") || strings.Contains(status, "preview verification"):
		return "validating"
	case strings.Contains(status, "scope mismatch") || strings.Contains(status, "identity mismatch") || strings.Contains(status, "receipt verification failed") || strings.Contains(status, "approval not verified"):
		return "scope-mismatch"
	case strings.Contains(status, "recovery trust") || strings.Contains(status, "source Join trust"):
		return "waiting-trust"
	case strings.Contains(status, "restore approval"):
		return "waiting-owner"
	case strings.Contains(status, "manifest"):
		return "waiting-manifest"
	case status == "R2 recovery envelope ready" || status == "R2 recovery envelope published" || strings.Contains(status, "custodian prepares"):
		return "source-preparing"
	case strings.Contains(status, "recovery envelope"):
		return "waiting-envelope"
	default:
		return "retry"
	}
}
