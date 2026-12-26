package nodeclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestSyncHeartbeatProofAndReceipt(t *testing.T) {
	key := newKey(t)
	fp, _ := Fingerprint(&key.PublicKey)
	bearer := tokenOfByte(3)
	node := Node{ID: "device-1", Platform: "linux", Fingerprint: fp}
	now := time.Now().UnixMilli()
	version := "1.21"
	node.Version = &version
	node.LastSeen = &now
	request := SyncRequest{ID: "request-1", Kind: "delta", ExpiresAt: now + 60_000}
	var calls int
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		raw, _ := io.ReadAll(r.Body)
		sig, err := base64.RawURLEncoding.Strict().DecodeString(r.Header.Get("X-Wick-Device-Proof"))
		seq := r.Header.Get("X-Wick-Sequence")
		tokenHash, bodyHash := sha256.Sum256([]byte(bearer)), sha256.Sum256(raw)
		b64 := base64.RawURLEncoding.EncodeToString
		signed := fmt.Sprintf(`["wick-control-plane:node-request:v1",%q,"device-1","POST","/v1/nodes/device-1/heartbeat",%q,%q,%q]`, testWorkspace, seq, b64(tokenHash[:]), b64(bodyHash[:]))
		sum := sha256.Sum256([]byte(signed))
		if err != nil || len(sig) != 64 || !ecdsa.Verify(&key.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) ||
			seq != strconv.Itoa(calls) || r.Header.Get("Authorization") != "Bearer "+bearer {
			t.Error("invalid heartbeat proof")
			w.WriteHeader(401)
			return
		}
		var body struct {
			Version string
			Ready   bool         `json:"deltaSyncReady"`
			Receipt *SyncReceipt `json:"syncReceipt"`
		}
		if json.Unmarshal(raw, &body) != nil || body.Version != version {
			t.Error("unexpected request")
		}
		out := SyncHeartbeatReply{Node: node}
		switch calls {
		case 1:
			if !body.Ready || body.Receipt != nil {
				t.Error("bad readiness")
			}
			out.Request = &request
		case 2:
			if body.Receipt == nil || body.Receipt.ID != request.ID || body.Receipt.Result != SyncPublished {
				t.Error("bad receipt")
			}
			out.ReceiptStatus = "recorded"
		case 3:
			out.Request = &request // cannot deliver work to a not-ready client
		case 4:
			r := request
			r.Kind = "full"
			out.Request = &r
		case 5:
			r := request
			r.ExpiresAt = now - 1
			out.Request = &r
		case 6:
			// Missing receipt acknowledgment: retain result and retry.
		case 7:
			out.ReceiptStatus = "recorded"
			out.Request = &request
		}
		jsonReply(w, 200, out)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := New(server.URL, testWorkspace, roots, key)
	if err != nil {
		t.Fatal(err)
	}
	s := &Session{client: client, nodeID: node.ID, fingerprint: fp, platform: node.Platform, token: bearer, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	ctx := context.Background()
	reply, err := s.SyncHeartbeat(ctx, version, true, nil)
	if err != nil || reply.Request == nil || *reply.Request != request {
		t.Fatalf("request not decoded: %v", err)
	}
	receipt := &SyncReceipt{ID: request.ID, Result: SyncPublished}
	reply, err = s.SyncHeartbeat(ctx, version, true, receipt)
	if err != nil || reply.ReceiptStatus != "recorded" {
		t.Fatalf("receipt not acknowledged: %v", err)
	}
	for _, in := range []struct {
		ready   bool
		receipt *SyncReceipt
	}{{false, nil}, {true, nil}, {true, nil}, {true, receipt}, {true, receipt}} {
		if _, err := s.SyncHeartbeat(ctx, version, in.ready, in.receipt); err == nil {
			t.Fatal("accepted invalid reply")
		}
	}
	if _, err := s.SyncHeartbeat(ctx, version, true, &SyncReceipt{ID: "bad", Result: "unknown"}); err == nil || calls != 7 {
		t.Fatal("invalid receipt transmitted")
	}
	legacy, err := NewLegacyStaging(server.URL, testWorkspace, roots)
	if err != nil {
		t.Fatal(err)
	}
	s.client = legacy
	if _, err := s.SyncHeartbeat(ctx, version, true, nil); err == nil || calls != 7 {
		t.Fatal("legacy session advertised sync")
	}
}

func TestSyncWakeBounds(t *testing.T) {
	now := time.Now()
	hint := &SyncRequest{ID: "job-1", Kind: "delta", ExpiresAt: now.Add(9 * time.Minute).UnixMilli()}
	if !validSyncWake(hint, now, now.UnixMilli()) {
		t.Fatal("valid pending wake denied")
	}
	for _, h := range []*SyncRequest{nil, {ID: "bad space", Kind: "delta", ExpiresAt: hint.ExpiresAt}, {ID: "job-1", Kind: "full", ExpiresAt: hint.ExpiresAt}, {ID: "job-1", Kind: "delta", ExpiresAt: now.UnixMilli()}, {ID: "job-1", Kind: "delta", ExpiresAt: now.Add(11 * time.Minute).UnixMilli()}} {
		if validSyncWake(h, now, now.UnixMilli()) {
			t.Fatal("invalid wake accepted")
		}
	}
	if validSyncWake(hint, now, now.Add(-2*time.Minute).UnixMilli()) {
		t.Fatal("server-relative maximum lifetime bypassed")
	}
}
