package snapshotstream

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestProductionChunkManifestPinsGraphAndPolicyEpoch(t *testing.T) {
	body := []byte{1, 2}
	sum := sha256.Sum256(body)
	i := BaselineIntent{Scope: Scope{Workspace: "lab", Sender: "node", Receiver: "node", Dataset: "all", SnapshotID: "snapshot", KeyID: "key", PlainBytes: 1}, Generation: 1, KeyEpoch: 1, GraphID: strings.Repeat("a", 64), PolicyEpoch: 3}
	m, err := buildChunkManifest(t.Context(), i, bytes.NewReader(body), int64(len(body)), hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	digest, err := chunkManifestDigest(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyPreparedChunkManifest(i, m, digest); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(raw, []byte(`"graphId":"`+i.GraphID+`","policyEpoch":3}`)) {
		t.Fatal("production manifest fields not canonical")
	}
	changed := i
	changed.PolicyEpoch++
	if err := VerifyPreparedChunkManifest(changed, m, digest); err == nil {
		t.Fatal("old epoch accepted")
	}
	changed = i
	changed.GraphID = strings.Repeat("b", 64)
	if err := VerifyPreparedChunkManifest(changed, m, digest); err == nil {
		t.Fatal("different graph accepted")
	}
	changed = i
	changed.PolicyEpoch = 0
	if _, err := buildChunkManifest(t.Context(), changed, bytes.NewReader(body), int64(len(body)), hex.EncodeToString(sum[:])); err == nil {
		t.Fatal("missing epoch accepted")
	}
	legacy := i
	legacy.GraphID = ""
	legacy.PolicyEpoch = 0
	old, err := buildChunkManifest(t.Context(), legacy, bytes.NewReader(body), int64(len(body)), hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	oldRaw, _ := json.Marshal(old)
	if bytes.Contains(oldRaw, []byte("graphId")) || bytes.Contains(oldRaw, []byte("policyEpoch")) {
		t.Fatal("legacy synthetic shape changed")
	}
}
