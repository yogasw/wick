// Command control_plane is the node side of the Wick Control Plane, shipped
// as a service plugin so none of it lives in the core binary.
//
// It bundles the opt-in control-plane libraries under internal/ (owner
// approval, node client, snapshot capture/restore, R2 sync staging,
// credential portability) together with the Cloudflare Workers, KMS and
// dashboard sources next to it. Wick core does not import any of it.
//
// Running under wick it serves a read-only, admin-only dataset preview at
// /x/control_plane/v1/sync/preview. Run directly it also offers:
//
//	control_plane preview -db <wick.sqlite> [-mode exclude|connector|all|custom] [-include a,b] [-exclude a,b] [-count]
//
// which inspects a SQLite dataset scope without exporting or uploading data.
// Root provisioning on the source (Linux, see ARCHITECTURE.md):
//
//	control_plane rebaseline-auto enable|disable [-dry-run]
//	control_plane validation-setup -join-pin <join.der> [-receipt-pin <receipt.der>] [-dry-run]
//	control_plane rebaseline-status
//
// Device upkeep (any user that owns the device state):
//
//	control_plane doctor|repair|resync [-state DIR -credential FILE] [-db FILE]
package main

import (
	"os"

	"github.com/yogasw/wick/internal/pqwrap"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/pkg/service"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == pqwrap.NativeReleaseCommand {
		os.Exit(runNodeCLI(append([]string{"kms-unlock"}, os.Args[2:]...)))
	}
	if len(os.Args) > 1 && os.Args[1] == "node" {
		os.Exit(runNodeCLI(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "restore" {
		// Backup v2: control_plane restore --latest --target <new db> --state <dir> --credential <file>
		os.Exit(runNodeCLI(append([]string{"backup-v2-restore"}, os.Args[2:]...)))
	}
	if len(os.Args) > 1 && (os.Args[1] == "doctor" || os.Args[1] == "repair" || os.Args[1] == "resync") {
		// control_plane doctor: versions vs target, pairing, keys, backup, two-way (exit 0 ok, 1 problem, 3 unpaired)
		// control_plane repair: idempotent; force backup, then doctor
		// control_plane resync: force backup + pull two-way changes, then doctor
		os.Exit(runDeviceCLI(os.Args[1], os.Args[2:], os.Stdout))
	}
	if len(os.Args) > 1 && os.Args[1] == "join" {
		os.Exit(runJoinCommand(os.Args[2:], os.Stdout))
	}
	if len(os.Args) > 1 && (os.Args[1] == "rebaseline-auto" || os.Args[1] == "validation-setup" || os.Args[1] == "rebaseline-status") {
		os.Exit(runRebaselineCLI(os.Args[1], os.Args[2:], os.Stdout))
	}
	if len(os.Args) > 1 && os.Args[1] == "preview" {
		os.Exit(runPreview(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) == 2 && (os.Args[1] == wickplugin.LocalSetupProbe || os.Args[1] == wickplugin.LocalSetupRun) {
		os.Exit(runLocalPairingSetup(os.Args[1]))
	}
	service.ServeService(Module())
}
