//go:build linux && !android

package main

import (
	"context"
	"crypto/hpke"
	"crypto/rand"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

func testBackupKeyring(t *testing.T) backupV2Keyring {
	t.Helper()
	seed := make([]byte, 32)
	_, _ = rand.Read(seed)
	priv, e := hpke.MLKEM768X25519().NewPrivateKey(seed)
	if e != nil {
		t.Fatal(e)
	}
	k, e := newBackupV2Keyring(priv, 3)
	if e != nil {
		t.Fatal(e)
	}
	return k
}

func testSourceDB(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "wick.db")
	u := url.URL{Scheme: "file", Path: p, RawQuery: "mode=rwc&_pragma=journal_mode(WAL)"}
	db, e := sql.Open("sqlite", u.String())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE connectors(id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, created_at DATETIME, cfg BLOB)`,
		`CREATE INDEX connectors_name ON connectors(name)`,
		`CREATE TABLE audit_trail(id INTEGER PRIMARY KEY, note TEXT)`,
		`CREATE TRIGGER connectors_audit AFTER INSERT ON connectors BEGIN INSERT INTO audit_trail(note) VALUES('x'); END`,
		`CREATE TABLE job_runs(id INTEGER PRIMARY KEY, out TEXT)`,
		`CREATE TABLE plugin_host_calls(id INTEGER PRIMARY KEY, out TEXT)`,
		`CREATE TABLE sync_logs(id INTEGER PRIMARY KEY, out TEXT)`,
		`CREATE TABLE brand_new_table(k TEXT PRIMARY KEY, v REAL)`,
		`CREATE VIEW connector_names AS SELECT name FROM connectors`,
		`INSERT INTO connectors(name, created_at, cfg) VALUES ('alpha', '2026-01-02 03:04:05', x'00ff'), ('beta', NULL, NULL)`,
		`DELETE FROM connectors WHERE name='beta'`,
		`INSERT INTO job_runs(out) VALUES ('log line')`,
		`INSERT INTO plugin_host_calls(out) VALUES ('log line')`,
		`INSERT INTO sync_logs(out) VALUES ('log line')`,
		`INSERT INTO brand_new_table VALUES ('k1', 1.5)`,
		`PRAGMA user_version=42`,
	} {
		if _, e := db.Exec(q); e != nil {
			t.Fatalf("%s: %v", q, e)
		}
	}
	return p
}

func openTestDB(t *testing.T, p string) *sql.DB {
	t.Helper()
	db, e := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: p, RawQuery: "mode=ro"}).String())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func tableExists(t *testing.T, db *sql.DB, kind, name string) bool {
	var n int
	if e := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type=? AND name=?`, kind, name).Scan(&n); e != nil {
		t.Fatal(e)
	}
	return n == 1
}

func TestBackupV2ExportExcludesTables(t *testing.T) {
	src := testSourceDB(t)
	dst := filepath.Join(t.TempDir(), "export.db")
	tables, e := exportBackupV2(context.Background(), src, dst, parseBackupV2Exclude(""))
	if e != nil {
		t.Fatal(e)
	}
	got := map[string]backupV2Table{}
	for _, tb := range tables {
		got[tb.Name] = tb
	}
	for _, n := range []string{"job_runs", "plugin_host_calls", "sync_logs"} {
		if got[n].Included || got[n].Reason != "excluded" {
			t.Fatalf("%s should be excluded: %+v", n, got[n])
		}
	}
	if !got["brand_new_table"].Included || got["connectors"].Rows != 1 {
		t.Fatalf("new tables must be included by default: %+v", got)
	}
	db := openTestDB(t, dst)
	for _, n := range []string{"job_runs", "plugin_host_calls", "sync_logs"} {
		if tableExists(t, db, "table", n) {
			t.Fatalf("%s exported", n)
		}
	}
	if !tableExists(t, db, "index", "connectors_name") || !tableExists(t, db, "trigger", "connectors_audit") || !tableExists(t, db, "view", "connector_names") {
		t.Fatal("indexes, triggers and views of included tables must be exported")
	}
	var name, created string
	var cfg []byte
	if e := db.QueryRow(`SELECT name, created_at, cfg FROM connectors`).Scan(&name, &created, &cfg); e != nil {
		t.Fatal(e)
	}
	if name != "alpha" || !strings.HasPrefix(created, "2026-01-02") || len(cfg) != 2 {
		t.Fatalf("row not preserved: %q %q %x", name, created, cfg)
	}
	var seq, uv, audit int
	_ = db.QueryRow(`SELECT seq FROM sqlite_sequence WHERE name='connectors'`).Scan(&seq)
	_ = db.QueryRow(`PRAGMA user_version`).Scan(&uv)
	_ = db.QueryRow(`SELECT COUNT(*) FROM audit_trail`).Scan(&audit)
	if seq != 2 || uv != 42 || audit != 2 {
		t.Fatalf("sequence=%d user_version=%d audit rows=%d (trigger must not re-fire on copy)", seq, uv, audit)
	}
	// Custom exclude list replaces the defaults.
	dst2 := filepath.Join(t.TempDir(), "export2.db")
	if _, e := exportBackupV2(context.Background(), src, dst2, parseBackupV2Exclude("brand_new_table")); e != nil {
		t.Fatal(e)
	}
	db2 := openTestDB(t, dst2)
	if tableExists(t, db2, "table", "brand_new_table") || !tableExists(t, db2, "table", "job_runs") {
		t.Fatal("custom exclude list not applied")
	}
}

func TestBackupV2RoundTrip(t *testing.T) {
	src := testSourceDB(t)
	work := t.TempDir()
	dst := filepath.Join(work, "export.db")
	if _, e := exportBackupV2(context.Background(), src, dst, nil); e != nil {
		t.Fatal(e)
	}
	plain, _ := os.ReadFile(dst)
	k := testBackupKeyring(t)
	obj, e := packBackupV2(plain, k)
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(obj), "alpha") {
		t.Fatal("object is not encrypted")
	}
	back, e := unpackBackupV2(obj, k, 1<<30)
	if e != nil {
		t.Fatal(e)
	}
	out := filepath.Join(work, "restored.db")
	if e := os.WriteFile(out, back, 0o600); e != nil {
		t.Fatal(e)
	}
	var name string
	if e := openTestDB(t, out).QueryRow(`SELECT name FROM connectors`).Scan(&name); e != nil || name != "alpha" {
		t.Fatalf("restored DB unreadable: %v %q", e, name)
	}
	if _, e := unpackBackupV2(obj, testBackupKeyring(t), 1<<30); e == nil || !strings.Contains(e.Error(), "backup_v2_key_mismatch") {
		t.Fatalf("other key must be refused: %v", e)
	}
	obj[len(obj)-1] ^= 1
	if _, e := unpackBackupV2(obj, k, 1<<30); e == nil || e.Error() != "backup_v2_decrypt_failed" {
		t.Fatalf("tampered object must fail: %v", e)
	}
}

type fakeBackupGate struct {
	mu       sync.Mutex
	calls    int
	base     string
	objects  map[string][]byte
	last     nodeclient.BackupV2Record
	wrongSum bool
}

func (g *fakeBackupGate) BackupV2PresignPut(_ context.Context, in nodeclient.BackupV2PresignPutRequest) (nodeclient.BackupV2PresignPut, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	key := backupV2ObjectKey("node-a", time.UnixMilli(in.CreatedAt), in.SHA256)
	return nodeclient.BackupV2PresignPut{Key: key, URL: g.base + "/" + key}, nil
}

func (g *fakeBackupGate) BackupV2Complete(_ context.Context, in nodeclient.BackupV2CompleteRequest) (nodeclient.BackupV2Record, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	if int64(len(g.objects[in.Key])) != in.Size {
		return nodeclient.BackupV2Record{}, io.ErrUnexpectedEOF
	}
	g.last = nodeclient.BackupV2Record{Key: in.Key, SHA256: in.SHA256, Size: in.Size, Verified: true, VerifiedAt: 1}
	return g.last, nil
}

func (g *fakeBackupGate) BackupV2PresignGet(context.Context, string) (nodeclient.BackupV2Get, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	rec := g.last
	if g.wrongSum {
		rec.SHA256 = strings.Repeat("0", 64)
	}
	return nodeclient.BackupV2Get{BackupV2Record: rec, URL: g.base + "/" + rec.Key}, nil
}

func newFakeBackupGate(t *testing.T) *fakeBackupGate {
	g := &fakeBackupGate{objects: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/")
		g.mu.Lock()
		defer g.mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			g.objects[key] = b
		case http.MethodGet:
			_, _ = w.Write(g.objects[key])
		}
	}))
	t.Cleanup(srv.Close)
	g.base = srv.URL
	return g
}

func TestBackupV2IdleSkipMakesNoCalls(t *testing.T) {
	src := testSourceDB(t)
	g := newFakeBackupGate(t)
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	r := backupV2Run{gate: g, http: http.DefaultClient, keyring: testBackupKeyring(t), device: "node-a", db: src,
		stateDir: t.TempDir(), exclude: parseBackupV2Exclude(""), now: func() time.Time { return now }}
	s, e := r.once(context.Background())
	if e != nil || s.State != "verified" || !s.Verified || s.RestoreTest != "local_ok" || g.calls != 2 {
		t.Fatalf("first run: %+v %v calls=%d", s, e, g.calls)
	}
	// Unchanged DB, later inside the daily window: no Gate/R2 call at all.
	for _, d := range []time.Duration{time.Minute, 20 * time.Minute, 23 * time.Hour} {
		now = now.Add(d)
		s, e = r.once(context.Background())
		if e != nil || g.calls != 2 || (s.Reason != "unchanged" && s.Reason != "min_interval") {
			t.Fatalf("idle run after %v: %+v %v calls=%d", d, s, e, g.calls)
		}
	}
	// Forced daily run.
	now = now.Add(2 * time.Hour)
	if s, e = r.once(context.Background()); e != nil || g.calls != 4 || s.State != "verified" {
		t.Fatalf("daily run: %+v %v calls=%d", s, e, g.calls)
	}
	if run, why := backupV2Decide(now.Add(16*time.Minute), s, "changed-fingerprint"); !run || why != "changed" {
		t.Fatalf("changed DB must run after 15 min: %v %s", run, why)
	}
	if run, why := backupV2Decide(now.Add(5*time.Minute), s, "changed-fingerprint"); run || why != "min_interval" {
		t.Fatalf("changed DB must wait 15 min: %v %s", run, why)
	}
}

func TestBackupV2RestoreVerifies(t *testing.T) {
	src := testSourceDB(t)
	g := newFakeBackupGate(t)
	k := testBackupKeyring(t)
	r := backupV2Run{gate: g, http: http.DefaultClient, keyring: k, device: "node-a", db: src, stateDir: t.TempDir(), now: time.Now}
	if _, e := r.once(context.Background()); e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "restored.db")
	if _, e := backupV2Restore(context.Background(), g, http.DefaultClient, k, "", "relative.db"); e == nil || !strings.Contains(e.Error(), "target_required") {
		t.Fatalf("relative target must be refused: %v", e)
	}
	g.wrongSum = true
	if _, e := backupV2Restore(context.Background(), g, http.DefaultClient, k, "", target); e == nil || !strings.Contains(e.Error(), "backup_v2_sha256_mismatch") {
		t.Fatalf("sha256 mismatch must fail: %v", e)
	}
	if _, e := os.Lstat(target); !os.IsNotExist(e) {
		t.Fatal("failed restore wrote the target")
	}
	g.wrongSum = false
	if _, e := backupV2Restore(context.Background(), g, http.DefaultClient, testBackupKeyring(t), "", target); e == nil || !strings.Contains(e.Error(), "key_mismatch") {
		t.Fatalf("wrong key must fail: %v", e)
	}
	if _, e := backupV2Restore(context.Background(), g, http.DefaultClient, k, "", target); e != nil {
		t.Fatal(e)
	}
	var name string
	if e := openTestDB(t, target).QueryRow(`SELECT name FROM connectors`).Scan(&name); e != nil || name != "alpha" {
		t.Fatalf("restored DB: %v %q", e, name)
	}
	if _, e := backupV2Restore(context.Background(), g, http.DefaultClient, k, "", target); e == nil || !strings.Contains(e.Error(), "target_exists") {
		t.Fatalf("existing target must never be overwritten: %v", e)
	}
}
