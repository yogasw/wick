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
package main

import (
	"os"

	"github.com/yogasw/wick/internal/pqwrap"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/pkg/service"
)

func main() {
	wickplugin.DeclareHostAccess([]string{wickplugin.ScopeHostReplicaMetadataRead, wickplugin.ScopeHostReplicaMetadataApply}, nil)
	if len(os.Args) > 1 && os.Args[1] == pqwrap.NativeReleaseCommand {
		os.Exit(runNodeCLI(append([]string{"kms-unlock"}, os.Args[2:]...)))
	}
	if len(os.Args) > 1 && os.Args[1] == "node" {
		os.Exit(runNodeCLI(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "join" {
		os.Exit(runJoinCommand(os.Args[2:], os.Stdout))
	}
	if len(os.Args) > 1 && os.Args[1] == "preview" {
		os.Exit(runPreview(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) == 2 && (os.Args[1] == wickplugin.LocalSetupProbe || os.Args[1] == wickplugin.LocalSetupRun) {
		os.Exit(runLocalPairingSetup(os.Args[1]))
	}
	service.ServeService(Module())
}
