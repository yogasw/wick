package snapshotstream

import (
	"bytes"
	"crypto/hpke"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
)

func TestWorkspaceDeltaEnvelopeRoundTripAndScope(t *testing.T) {
	workspace, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	other, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	scope := ChunkKeyScope{Workspace: "lab", Dataset: "db", Sender: "source", Receiver: chunkwire.KeyEnvelopeWorkspace, KeyID: "delta", KeyEpoch: 2, RecoveryFingerprint: recoveryFingerprint(workspace.PublicKey())}
	delta := bytes.Repeat([]byte{0x42}, 32)
	s, raw, err := PrepareWorkspaceDeltaEnvelope(scope, delta, workspace.PublicKey().Bytes())
	if err != nil || s.Purpose != chunkwire.KeyEnvelopeWorkspaceDelta {
		t.Fatal("prepare", err)
	}
	got, err := OpenWorkspaceDeltaEnvelope(s, raw, workspace)
	if err != nil || !bytes.Equal(got, delta) {
		t.Fatal("open mismatch", err)
	}
	adopted := s
	adopted.EnvelopeSHA256 = AdoptedCopy
	if got, err := OpenWorkspaceDeltaEnvelope(adopted, raw, workspace); err != nil || !bytes.Equal(got, delta) {
		t.Fatal("adopted-copy open", err)
	}
	if _, err := OpenWorkspaceDeltaEnvelope(s, raw, other); err == nil {
		t.Fatal("opened with a different key")
	}
	if _, err := OpenDeltaRecoveryEnvelope(s, raw, workspace); err == nil {
		t.Fatal("workspace-delta opened as a local delta envelope")
	}
	in := s.intent(chunkwire.ReadKeyEnvelope)
	for name, c := range map[string]struct {
		actor string
		ok    bool
	}{"mirror": {"mirror-b", true}, "source": {"source", false}, "custody": {chunkwire.KeyEnvelopeWorkspace, false}} {
		in.ActorNode = c.actor
		if in.Valid() != c.ok {
			t.Fatal("read intent", name)
		}
	}
	bad := s
	bad.KeyScope.Receiver = "mirror-b"
	if bad.intent(chunkwire.StoreKeyEnvelope).Valid() {
		t.Fatal("workspace-delta to a node receiver accepted")
	}
}
