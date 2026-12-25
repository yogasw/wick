package nodeclient

import (
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestSyncTickLostReceiptRetriesResultNotJob(t *testing.T) {
	ctx := context.Background()
	key := newKey(t)
	fp, _ := Fingerprint(&key.PublicKey)
	version := "1.21"
	now := time.Now().UnixMilli()
	node := Node{ID: "device-1", Platform: "linux", Fingerprint: fp, Version: &version, LastSeen: &now}
	job := SyncRequest{ID: "job-1", Kind: "delta", ExpiresAt: now + 60_000}
	calls := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var b struct {
			Ready   bool         `json:"deltaSyncReady"`
			Receipt *SyncReceipt `json:"syncReceipt"`
		}
		if json.NewDecoder(r.Body).Decode(&b) != nil || r.Header.Get("X-Wick-Device-Proof") == "" {
			t.Error("missing signed request")
		}
		out := SyncHeartbeatReply{Node: node}
		switch calls {
		case 1, 3:
			if !b.Ready || b.Receipt != nil {
				t.Error("wrong request poll")
			}
			out.Request = &job
		case 2, 4:
			if b.Ready || b.Receipt == nil || b.Receipt.ID != job.ID || b.Receipt.Result != SyncPublished {
				t.Error("incorrect persisted receipt")
			}
			if calls == 2 {
				w.WriteHeader(503)
				return
			}
			out.ReceiptStatus = "recorded"
		}
		jsonReply(w, 200, out)
	}))
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	c, e := New(srv.URL, testWorkspace, roots, key)
	if e != nil {
		t.Fatal(e)
	}
	s := &Session{client: c, nodeID: node.ID, fingerprint: fp, platform: node.Platform, token: tokenOfByte(5), seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	db, e := sql.Open("sqlite", filepath.Join(t.TempDir(), "journal.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	if _, e = db.Exec("PRAGMA synchronous=FULL"); e != nil {
		t.Fatal(e)
	}
	j, e := NewSyncJournal(ctx, db, testWorkspace, node.ID)
	if e != nil {
		t.Fatal(e)
	}
	runs := 0
	run := func(context.Context) (SyncResult, error) { runs++; return SyncPublished, nil }
	ready := func(context.Context) bool { return true }
	if e = s.SyncTick(ctx, version, j, ready, run); e == nil || runs != 1 {
		t.Fatal("lost receipt did not surface")
	}
	before := calls
	if e = s.SyncTick(ctx, version, j, ready, run); e == nil || runs != 1 || calls != before {
		t.Fatal("cooling retry sent network traffic or reran work")
	}
	expireGateBackoffForTest(t, c)
	if e = s.SyncTick(ctx, version, j, ready, run); e != nil || runs != 1 || calls != 4 {
		t.Fatalf("retry did not reuse persisted result: %v", e)
	}
}
