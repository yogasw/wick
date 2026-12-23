package nodeclient

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestChunkProofExactIntentAndSequence(t *testing.T) {
	client, err := NewWithDeviceProof("https://fixture.example", testWorkspace, nil, newKey(t))
	if err != nil {
		t.Fatal(err)
	}
	seq := new(fakeSequence)
	s := &Session{client: client, nodeID: "fixture", token: tokenOfByte(6), fingerprint: client.device.fingerprint, seq: seq, gate: make(chan struct{}, 1)}
	index := 0
	i := ChunkSyncIntent{Action: "stage", Workspace: testWorkspace, ActorNode: s.nodeID, ManifestSHA256: strings.Repeat("a", 64), Index: &index, ChunkSHA256: strings.Repeat("b", 64)}
	callback := func(_ context.Context, a SyncAuthorization, got ChunkSyncIntent) error {
		raw, err := json.Marshal(got)
		if err != nil || string(raw) != `{"action":"stage","workspace":"`+testWorkspace+`","actor_node":"fixture","manifestSHA256":"`+strings.Repeat("a", 64)+`","index":0,"chunkSHA256":"`+strings.Repeat("b", 64)+`"}` || a.sequence != 1 || len(a.proof) != 86 {
			t.Fatalf("unexpected exact proof intent: %s", raw)
		}
		return nil
	}
	if err := s.UseChunkAuthorization(t.Context(), testWorkspace, s.nodeID, i, callback); err != nil {
		t.Fatal(err)
	}
	i.Index = nil
	if err := s.UseChunkAuthorization(t.Context(), testWorkspace, s.nodeID, i, callback); err == nil || seq.counter.Load() != 1 {
		t.Fatal("missing index was accepted")
	}
	if err := s.withNodeSequence(t.Context(), func(n uint64) error {
		if n != 2 {
			t.Fatal("chunk proof used a separate sequence")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
