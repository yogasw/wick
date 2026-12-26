package nodeclient

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/hpke"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestDatabaseJoinHeartbeatProofAndState(t *testing.T) {
	device := newKey(t)
	recovery, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	public := recovery.PublicKey().Bytes()
	token := tokenOfByte(9)
	seq := uint64(0)
	state := "awaiting-recovery-key"
	fp, err := Fingerprint(&device.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		var body struct {
			Version        string `json:"version"`
			RecoveryPublic string `json:"joinRecoveryPublic"`
		}
		s, seqErr := strconv.ParseUint(r.Header.Get("X-Wick-Sequence"), 10, 64)
		if err == nil {
			err = json.Unmarshal(raw, &body)
		}
		pub, pubErr := base64.RawURLEncoding.DecodeString(body.RecoveryPublic)
		if err != nil || seqErr != nil || pubErr != nil || (state == "awaiting-recovery-key" && len(pub) != 0 || state != "awaiting-recovery-key" && !bytes.Equal(pub, public)) || s != seq+1 || r.URL.Path != "/v1/nodes/node/heartbeat" || r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("invalid heartbeat")
			w.WriteHeader(403)
			return
		}
		input := deviceProofInput(testWorkspace, "node", r.URL.Path, token, s, raw)
		sum := sha256.Sum256(input)
		sig, e := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Wick-Device-Proof"))
		if e != nil || len(sig) != 64 || !ecdsa.Verify(&device.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Error("recovery key not bound to proof")
			w.WriteHeader(403)
			return
		}
		seq = s
		current := int64(2000)
		version := body.Version
		node := Node{ID: "node", Platform: "linux", Fingerprint: fp, LastSeen: &current, Version: &version}
		jsonReply(w, 200, map[string]any{"node": node, "databaseJoin": DatabaseJoinProgress{State: state}})
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := NewWithDeviceProof(server.URL, testWorkspace, roots, device)
	if err != nil {
		t.Fatal(err)
	}
	session := &Session{client: client, nodeID: "node", fingerprint: fp, platform: "linux", token: token, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	if _, err = session.HeartbeatDatabaseJoin(t.Context(), "test", []byte{1}); err == nil || seq != 0 {
		t.Fatal("bad key accepted")
	}
	if p, err := session.ReadDatabaseJoinStatus(t.Context(), "test"); err != nil || p.State != state {
		t.Fatalf("status: %v state=%q", err, p.State)
	}
	state = "awaiting-authority"
	if p, err := session.HeartbeatDatabaseJoin(t.Context(), "test", public); err != nil || p.State != state {
		t.Fatalf("heartbeat: %v state=%q", err, p.State)
	}
	state = "awaiting-artifact"
	if p, err := session.HeartbeatDatabaseJoin(t.Context(), "test", public); err != nil || p.State != state || seq != 3 {
		t.Fatalf("retry: %v", err)
	}
	state = "ready"
	if _, err = session.HeartbeatDatabaseJoin(t.Context(), "test", public); err == nil {
		t.Fatal("unverified restore success accepted")
	}
}
