//go:build linux && !android

package nodeclient

import (
	"strings"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

// A mirror transport follows only the named source chain and never publishes.
func TestPhysicalDeltaMirrorIsReadOnlyAndSourceScoped(t *testing.T) {
	m := &PhysicalDeltaTransport{session: &Session{nodeID: "mirror-b", client: &Client{workspace: "lab"}}, policy: sqlitepages.PhysicalWirePolicy{GraphID: strings.Repeat("a", 64), Epoch: 1}, mirrorSource: "source-a"}
	scope := sqlitepages.DeltaScope{Workspace: "lab", Sender: "source-a", Receiver: "source-a", Dataset: "sqlite-db", KeyID: "k", KeyEpoch: 1, RootReceiptSHA256: strings.Repeat("b", 64), Generation: 2}
	if _, e := m.chain(scope); e != nil {
		t.Fatalf("mirror rejected its source chain: %v", e)
	}
	own := scope
	own.Sender, own.Receiver = "mirror-b", "mirror-b"
	if _, e := m.chain(own); e == nil {
		t.Fatal("mirror accepted its own chain")
	}
	if _, e := m.request(t.Context(), "PUT", "/publish", "publish", []byte("{}"), strings.NewReader("x"), 1, false, false); e == nil {
		t.Fatal("mirror transport allowed publish")
	}
}
