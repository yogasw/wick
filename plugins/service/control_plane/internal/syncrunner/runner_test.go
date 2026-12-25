package syncrunner

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitedelta"
)

func TestRunnerSourceBaselineCaptureAndRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "source.sqlite")
	open := func(path string) *sql.DB {
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		t.Cleanup(func() { db.Close() })
		return db
	}
	source := open(path)
	receiver := open(filepath.Join(t.TempDir(), "detached.sqlite"))
	schema := `{"mode":"strict","access":{"row_filter":"none"},"columns":[{"id":"c1","type":"int"}]}`
	d := sha256.Sum256([]byte(schema))
	scope := sqlitedelta.Scope{Stream: "fixture-stream", Workspace: "lab", Source: "node", Receiver: "receiver", Slug: "metrics", Owner: "owner", SchemaDigest: hex.EncodeToString(d[:]), BaselineDigest: strings.Repeat("a", 64), BaselineGeneration: 1, KeyEpoch: 1, Columns: []sqlitedelta.Column{{ID: "c1", Kind: "int"}}}
	_, err := source.Exec(`CREATE TABLE wick_data_tables(slug TEXT PRIMARY KEY,created_by TEXT,mode TEXT,schema_json TEXT);
 CREATE TABLE wick_data_table_rows(table_slug TEXT,id INTEGER,data TEXT,PRIMARY KEY(table_slug,id));
 INSERT INTO wick_data_tables VALUES('metrics','owner','strict',?);
 INSERT INTO wick_data_table_rows VALUES('metrics',1,'{"c1":7}');`, schema)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := source.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlitedelta.Install(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := sqlitedelta.InstallDeltaSpool(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	codec, err := sqlitedelta.NewDeltaCodec(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	healthy := true
	authorized := true
	fenced := false
	policy := func(context.Context, sqlitedelta.Scope) error {
		if !authorized {
			return ErrNotReady
		}
		return nil
	}
	fence := func(context.Context, sqlitedelta.Scope) error {
		if !fenced {
			return ErrNotReady
		}
		return nil
	}
	// Test-only receiver enrollment binds exact projection, not a general DB.
	verify := func(_ context.Context, s sqlitedelta.Scope, b []byte) error {
		if s.BaselineDigest != scope.BaselineDigest || string(b) != `[{"row_id":1,"values":{"c1":7}}]` {
			return ErrNotReady
		}
		return nil
	}
	if err := sqlitedelta.RegisterDetachedBaseline(ctx, receiver, scope, []sqlitedelta.Change{{RowID: 1, Values: map[string]int64{"c1": 7}}}, verify); err != nil {
		t.Fatal(err)
	}
	var first []byte
	var firstID string
	attempts := 0
	transport := func(ctx context.Context, d sqlitedelta.EncryptedDelta) (sqlitedelta.DeltaAcknowledgement, error) {
		attempts++
		if attempts == 1 {
			first = bytes.Clone(d.Ciphertext)
			firstID = d.Manifest.RequestID
		}
		if attempts == 2 && (!bytes.Equal(first, d.Ciphertext) || firstID != d.Manifest.RequestID) {
			t.Fatal("retry resealed ciphertext")
		}
		ack, err := codec.ApplyEncryptedDetached(ctx, receiver, scope, d, func(context.Context, sqlitedelta.DeltaSenderIntent) (sqlitedelta.DeltaSenderLease, error) {
			return func(context.Context, sqlitedelta.DeltaSenderIntent) error {
				if !authorized {
					return ErrNotReady
				}
				return nil
			}, nil
		}, key)
		if err == nil && attempts == 1 {
			return sqlitedelta.DeltaAcknowledgement{}, errors.New("synthetic lost response")
		}
		return ack, err
	}
	makeRunner := func(db *sql.DB) *Runner {
		r, err := New([]Stream{{Database: db, Scope: scope, Authorize: policy, VerifyFence: fence, VerifyTransport: func(context.Context, sqlitedelta.Scope) error {
			if !healthy {
				return ErrNotReady
			}
			return nil
		}, Codec: codec, Receiver: &key.PublicKey, Transport: transport}})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := makeRunner(source)
	if r.Ready(ctx) {
		t.Fatal("unfenced stream ready")
	}
	if result, err := r.Run(ctx); err == nil || result != nodeclient.SyncFailed || attempts != 0 {
		t.Fatal("unfenced run")
	}
	fenced = true
	if r.Ready(ctx) {
		t.Fatal("unregistered baseline ready")
	}
	if err := sqlitedelta.RegisterSourceBaseline(ctx, source, scope, verify); err != nil {
		t.Fatal(err)
	}
	healthy = false
	if r.Ready(ctx) {
		t.Fatal("disconnected transport ready")
	}
	healthy = true
	if !r.Ready(ctx) {
		t.Fatal("fixture not ready")
	}
	if result, err := r.Run(ctx); err != nil || result != nodeclient.SyncUpToDate || attempts != 0 {
		t.Fatalf("empty run: %v %v", result, err)
	}
	authWrite := func(context.Context, sqlitedelta.Scope, []int64) error { return nil }
	for _, q := range []string{"UPDATE wick_data_table_rows SET data='{\"c1\":8}' WHERE id=1", "DELETE FROM wick_data_table_rows WHERE id=1"} {
		if err := sqlitedelta.CaptureDataTableTransaction(ctx, source, scope, []int64{1}, authWrite, func(ctx context.Context, tx sqlitedelta.DataTableMutationTx) error {
			_, err := tx.ExecContext(ctx, q)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if result, err := r.Run(ctx); err == nil || result != nodeclient.SyncFailed {
		t.Fatalf("lost response: %v %v", result, err)
	}
	var pending int
	if err := source.QueryRow("SELECT count(*) FROM wick_cp_sqlitedelta_cipher_spool").Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("cipher spool: %d %v", pending, err)
	}
	source.Close()
	source = open(path)
	r = makeRunner(source)
	authorized = false
	if r.Ready(ctx) {
		t.Fatal("revoked stream ready")
	}
	if result, err := r.Run(ctx); err == nil || result != nodeclient.SyncFailed || attempts != 1 {
		t.Fatalf("revoked retry: %v %v", result, err)
	}
	authorized = true
	if result, err := r.Run(ctx); err != nil || result != nodeclient.SyncPublished {
		t.Fatalf("retry: %v %v", result, err)
	}
	if err := source.QueryRow("SELECT count(*) FROM wick_cp_sqlitedelta_cipher_spool").Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("ack prune: %d %v", pending, err)
	}
	if result, err := r.Run(ctx); err != nil || result != nodeclient.SyncPublished {
		t.Fatalf("delete: %v %v", result, err)
	}
	if result, err := r.Run(ctx); err != nil || result != nodeclient.SyncUpToDate || attempts != 3 {
		t.Fatalf("empty: %v %v (%d)", result, err, attempts)
	}
	if err := receiver.QueryRow("SELECT count(*) FROM wick_cp_sqlitedelta_restore_row").Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("delete replay: %d %v", pending, err)
	}
	// Real enrolled node heartbeat supervisor: schedule and owner's request
	// drain successive queue heads; lost heartbeat receipt replays journal,
	// not the increment. TLS and device key are isolated synthetic fixtures.
	for _, q := range []string{"INSERT INTO wick_data_table_rows VALUES('metrics',2,'{\"c1\":9}')", "UPDATE wick_data_table_rows SET data='{\"c1\":10}' WHERE id=2"} {
		if err := sqlitedelta.CaptureDataTableTransaction(ctx, source, scope, []int64{2}, authWrite, func(ctx context.Context, tx sqlitedelta.DataTableMutationTx) error {
			_, err := tx.ExecContext(ctx, q)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	device, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	fp, err := nodeclient.Fingerprint(&device.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	version := "1.0"
	now := time.Now().UnixMilli()
	node := nodeclient.Node{ID: "node", Platform: "linux", Fingerprint: fp, Version: &version, LastSeen: &now}
	job := nodeclient.SyncRequest{ID: "job", Kind: "delta", ExpiresAt: now + 60000}
	calls := 0
	token := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.URL.Path == "/v1/enroll" {
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(map[string]any{"node": node, "token": token, "workspace": "lab"})
			return
		}
		if req.URL.Path != "/v1/nodes/node/heartbeat" {
			w.WriteHeader(404)
			return
		}
		if req.Header.Get("X-Wick-Device-Proof") == "" {
			t.Error("missing device proof")
			w.WriteHeader(401)
			return
		}
		var b struct {
			Ready   bool                    `json:"deltaSyncReady"`
			Receipt *nodeclient.SyncReceipt `json:"syncReceipt"`
		}
		if json.NewDecoder(req.Body).Decode(&b) != nil {
			t.Error("heartbeat body")
		}
		calls++
		reply := nodeclient.SyncHeartbeatReply{Node: node}
		switch calls {
		case 1, 3:
			if !b.Ready || b.Receipt != nil {
				t.Error("expected ready poll")
			}
			reply.Request = &job
		case 5:
			w.WriteHeader(503)
			return
		case 2, 4:
			if b.Ready || b.Receipt == nil || b.Receipt.ID != job.ID || b.Receipt.Result != nodeclient.SyncPublished {
				t.Error("expected exact published journal receipt")
			}
			if calls == 2 {
				// A real transport disconnect loses the acknowledgement
				// without asserting that the provider is quota limited.
				h, ok := w.(http.Hijacker)
				if !ok {
					t.Error("test server cannot simulate a lost response")
					return
				}
				conn, _, err := h.Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				conn.Close()
				return
			}
			reply.ReceiptStatus = "recorded"
		}
		json.NewEncoder(w).Encode(reply)
	}))
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	client, err := nodeclient.NewWithDeviceProof(srv.URL, "lab", roots, device)
	if err != nil {
		t.Fatal(err)
	}
	state := open(filepath.Join(t.TempDir(), "journal.sqlite"))
	seq, err := nodeclient.NewSQLiteSequences(ctx, state)
	if err != nil {
		t.Fatal(err)
	}
	session, _, err := client.EnrollWithDeviceProof(ctx, token, "linux", seq)
	if err != nil {
		t.Fatal(err)
	}
	if err := seq.Initialize(ctx, "lab", "node"); err != nil {
		t.Fatal(err)
	}
	journal, err := nodeclient.NewSyncJournal(ctx, state, "lab", "node")
	if err != nil {
		t.Fatal(err)
	}
	supervisor := &Supervisor{Session: session, Journal: journal, Runner: r, Version: version}
	if err := supervisor.Tick(ctx); err == nil || attempts != 5 || calls != 2 {
		t.Fatalf("lost heartbeat receipt: %v, sends %d, calls %d", err, attempts, calls)
	}
	if err := supervisor.Tick(ctx); err != nil || attempts != 5 || calls != 4 {
		t.Fatalf("journal retry: %v, sends %d, calls %d", err, attempts, calls)
	}
	if err := supervisor.Tick(ctx); err == nil || attempts != 5 || calls != 5 {
		t.Fatal("provider failure not surfaced")
	}
	if err := supervisor.Tick(ctx); err == nil || attempts != 5 || calls != 5 {
		t.Fatal("cooling supervisor sent traffic or replayed data")
	}

}
