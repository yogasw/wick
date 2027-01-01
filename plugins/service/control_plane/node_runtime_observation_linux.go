//go:build linux && !android

package main

import (
	"strings"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

// The service emits only fixed advisory codes from its supervised state. In
// particular, no local error string, credential, identity, path or raw data is
// returned to Gate. The owner still needs independent receipt/match evidence.
func (c *pairingController) nativeRuntimeObservation() nodeclient.NativeRuntimeObservation {
	physical, _ := c.physicalObservation()
	physicalCode := physicalRuntimeCode(c.cfg(cfgPhysicalRuntime) == "true", physical)
	if physicalCode == "off" && c.cfg(cfgMirrorRuntime) == "true" {
		physicalCode = physicalRuntimeCode(true, c.mirrorStatus) // read-only mirror follower
	}
	restoreEnabled := c.cfg(cfgJoinR2Runtime) == "true"
	restoreCode := restoreRuntimeCode(restoreEnabled, c.joinR2Status)
	logicalEnabled := c.cfg(cfgLogicalRuntime) == "true" || c.r2ImportReady() || restoreEnabled && c.successorJoinFence() && c.mappingProfile == automaticMappingProfile
	logicalCode := logicalRuntimeCode(logicalEnabled, restoreEnabled, c.mappingStatus, c.logicalStatus, c.logicalMatchStatus)
	return nodeclient.NativeRuntimeObservation{PhysicalDelta: physicalCode, R2Restore: restoreCode, LogicalSync: logicalCode}
}

func physicalRuntimeCode(enabled bool, status string) string {
	if !enabled {
		return "off"
	}
	switch status {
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
	case "Sync paused":
		return "paused"
	case "Review baseline layout":
		return "layout-review"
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

func logicalRuntimeCode(enabled, restoreEnabled bool, mapping, status, match string) string {
	if !enabled {
		if restoreEnabled {
			return "waiting-restore"
		}
		return "off"
	}
	if mapping != "Owner mapping installed" {
		return "waiting-mapping"
	}
	if strings.Contains(status, "Conflict") {
		return "conflict"
	}
	if strings.Contains(status, "cohort") && strings.Contains(status, "Waiting") {
		return "waiting-cohort"
	}
	if strings.Contains(status, "paused") || strings.Contains(status, "retry") {
		return "retry"
	}
	if match == "Current component heads attested" {
		return "attested"
	}
	if match != "" {
		return "waiting-match"
	}
	if status == "" {
		return "starting"
	}
	return "syncing"
}
