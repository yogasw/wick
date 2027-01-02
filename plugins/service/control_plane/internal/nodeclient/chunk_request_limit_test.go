package nodeclient

import "testing"

func TestChunkControlActionsOutliveStagedProofPass(t *testing.T) {
	for _, a := range []string{"receipt", "begin", "commit", "renew_receipt"} {
		if got := chunkRequestLimit(a); got != chunkControlRequestLimit || got <= requestLimit {
			t.Fatalf("%s limit = %v, want control limit %v", a, got, chunkControlRequestLimit)
		}
	}
	if chunkRequestLimit("ensure") != compactChunkRequestLimit || chunkRequestLimit("ensure_range") != compactChunkRequestLimit {
		t.Fatal("compact transfer limit changed")
	}
	for _, a := range []string{"stage", "status", "promote", "verify", "read_chunk"} {
		if chunkRequestLimit(a) != requestLimit {
			t.Fatalf("%s must keep the device request limit", a)
		}
	}
}
