package nodeclient

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestRecipientChunkProofUsesExactRecipientAndDurableSequence(t *testing.T) {
	client, err := NewWithDeviceProof("https://fixture.example", testWorkspace, nil, newKey(t))
	if err != nil {
		t.Fatal(err)
	}
	seq := new(fakeSequence)
	s := &Session{client: client, nodeID: "receiver", token: tokenOfByte(6), fingerprint: client.device.fingerprint, seq: seq, gate: make(chan struct{}, 1)}
	d := strings.Repeat("a", 64)
	i := ChunkSyncIntent{Action: "renew_receipt", Workspace: testWorkspace, ActorNode: "receiver", ManifestSHA256: d}
	callback := func(_ context.Context, a SyncAuthorization, got ChunkSyncIntent) error {
		raw, err := json.Marshal(got)
		want := `{"action":"renew_receipt","workspace":"` + testWorkspace + `","actor_node":"receiver","manifestSHA256":"` + d + `"}`
		if err != nil || string(raw) != want || a.sequence != 1 || len(a.proof) != 86 {
			t.Fatalf("unexpected recipient renewal proof: %s", raw)
		}
		return nil
	}
	if err := s.UseChunkAuthorization(t.Context(), testWorkspace, "receiver", i, callback); err != nil {
		t.Fatal(err)
	}
	i.Action = "read_chunk"
	index := 0
	i.Index = &index
	i.ChunkSHA256 = strings.Repeat("b", 64)
	if err := s.UseChunkAuthorization(t.Context(), testWorkspace, "receiver", i, func(_ context.Context, a SyncAuthorization, got ChunkSyncIntent) error {
		raw, err := json.Marshal(got)
		want := `{"action":"read_chunk","workspace":"` + testWorkspace + `","actor_node":"receiver","manifestSHA256":"` + d + `","index":0,"chunkSHA256":"` + strings.Repeat("b", 64) + `"}`
		if err != nil || string(raw) != want || a.sequence != 2 || len(a.proof) != 86 {
			t.Fatalf("unexpected recipient read proof: %s", raw)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	i.ActorNode = "source"
	if err := s.UseChunkAuthorization(t.Context(), testWorkspace, "source", i, callback); err == nil || seq.counter.Load() != 2 {
		t.Fatal("receiver signed another node's proof")
	}
}
