package nodeclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestPollVerifiedWorkerWireCommands(t *testing.T) {
	signer := newKey(t)
	wrong := newKey(t)
	const nodeID = "node-a"
	now := time.Now().UnixMilli()
	buildCommand := func(id, target string, issuedAt, expiresAt, order int64) Command {
		t.Helper()
		msg := fmt.Sprintf(`["wick-control-plane:command:v2",%q,%q,%q,"connector.pause","fixture_connector",null,%d,%d,%d]`,
			testWorkspace, target, id, issuedAt, expiresAt, order)
		d := sha256.Sum256([]byte(msg))
		r, s, err := ecdsa.Sign(rand.Reader, signer, d[:])
		if err != nil {
			t.Fatal(err)
		}
		raw := r.FillBytes(make([]byte, 32))
		raw = append(raw, s.FillBytes(make([]byte, 32))...)
		return Command{ID: id, Workspace: testWorkspace, NodeID: target, Kind: "connector.pause",
			ConnectorID: "fixture_connector", IssuedAt: issuedAt, ExpiresAt: expiresAt, Order: order, Signature: base64.RawURLEncoding.EncodeToString(raw)}
	}
	known := buildCommand("cmd1", nodeID, now-1000, now+60000, 1)
	foreign := buildCommand("cmd2", "other-node", now-1000, now+60000, 2)
	expired := buildCommand("cmd3", nodeID, now-2000, now-1000, 3)
	changed := known
	changed.Order = 2
	newer := buildCommand("cmd4", nodeID, now-1000, now+60000, 4)
	var requestCount atomic.Int64
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := requestCount.Add(1)
		if r.Method != "POST" || r.URL.Path != "/v1/nodes/node-a/poll" ||
			r.Header.Get("Authorization") != "Bearer "+tokenOfByte(11) ||
			r.Header.Get("X-Wick-Sequence") != fmt.Sprint(i) {
			t.Error("unexpected poll transport")
		}
		var cs []Command
		switch i {
		case 1, 2:
			cs = []Command{known}
		case 3:
			cs = []Command{known, foreign}
		case 4:
			cs = []Command{expired}
		case 5:
			cs = []Command{known, known}
		case 6:
			cs = []Command{changed}
		case 7:
			cs = []Command{newer, known}
		case 8:
			cs = []Command{known, newer}
		default:
			w.WriteHeader(401)
			return
		}
		jsonReply(w, 200, map[string][]Command{"commands": cs})
	}))
	defer server.Close()
	ctx := context.Background()
	session := &Session{client: testClient(t, server), nodeID: nodeID, token: tokenOfByte(11), seq: &fakeSequence{}, gate: make(chan struct{}, 1)}
	got, err := session.Poll(ctx, &signer.PublicKey)
	if err != nil || len(got) != 1 || got[0].ID != known.ID {
		t.Fatalf("verified command missing: %v", err)
	}
	for _, k := range []*ecdsa.PublicKey{&wrong.PublicKey, &signer.PublicKey, &signer.PublicKey, &signer.PublicKey, &signer.PublicKey, &signer.PublicKey} {
		if got, err := session.Poll(ctx, k); got != nil || !errors.Is(err, errCommand) {
			t.Fatalf("expected complete rejection: %v", err)
		}
	}
	if got, err := session.Poll(ctx, &signer.PublicKey); err != nil || len(got) != 2 || got[0].Order >= got[1].Order {
		t.Fatalf("signed order missing: %v", err)
	}
	var e *HTTPError
	if _, err := session.Poll(ctx, &signer.PublicKey); !errors.As(err, &e) || e.Status != 401 {
		t.Fatalf("revoked poll: %v", err)
	}
}
