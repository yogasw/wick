//go:build linux && !android

package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"

	"database/sql"
	"errors"
	"fmt"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// memChanges mimics Gate + R2: Gate issues seq per device, the object key
// changes/<device>/<seq>.wbk is written once (If-None-Match: *).
type memChanges struct {
	mu      sync.Mutex
	seq     map[string]uint64
	objects map[string][]byte
	fail    bool
}

func newMemChanges() *memChanges {
	return &memChanges{seq: map[string]uint64{}, objects: map[string][]byte{}}
}

func (m *memChanges) Push(_ context.Context, device string, obj []byte) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return 0, errors.New("offline")
	}
	m.seq[device]++
	key := fmt.Sprintf("changes/%s/%d.wbk", device, m.seq[device])
	if _, exists := m.objects[key]; exists {
		return 0, errors.New("precondition failed")
	}
	m.objects[key] = append([]byte(nil), obj...)
	return m.seq[device], nil
}

func (m *memChanges) Pull(_ context.Context, device string, cursors map[string]uint64) ([]pulledBatch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return nil, errors.New("offline")
	}
	var out []pulledBatch
	for dev, last := range m.seq {
		if dev == device {
			continue
		}
		for s := cursors[dev] + 1; s <= last; s++ {
			out = append(out, pulledBatch{Device: dev, Seq: s, Object: m.objects[fmt.Sprintf("changes/%s/%d.wbk", dev, s)]})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Device != out[j].Device {
			return out[i].Device < out[j].Device
		}
		return out[i].Seq < out[j].Seq
	})
	return out, nil
}

func openRW(t *testing.T, p string) *sql.DB {
	t.Helper()
	db, e := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: p, RawQuery: "mode=rwc&_pragma=journal_mode(DELETE)&_pragma=busy_timeout(5000)"}).String())
	if e != nil {
		t.Fatal(e)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func mustExec(t *testing.T, db *sql.DB, qs ...string) {
	t.Helper()
	for _, q := range qs {
		if _, e := db.Exec(q); e != nil {
			t.Fatalf("%s: %v", q, e)
		}
	}
}

type simClock struct{ at time.Time }

func (c *simClock) now() time.Time { return c.at }

func newDevice(t *testing.T, name, dbPath string, k backupV2Keyring, tr changesTransport, clock *simClock) *twoWaySync {
	t.Helper()
	side, e := openSyncSide(filepath.Join(t.TempDir(), changesSideFile))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { side.Close() })
	return &twoWaySync{device: name, live: openRW(t, dbPath), side: side, keyring: k, transport: tr,
		clock: &hlcClock{device: name, now: clock.now}, exclude: parseBackupV2Exclude("")}
}

// dump returns every row of the named tables in a canonical text form.
func dump(t *testing.T, db *sql.DB, tables ...string) string {
	t.Helper()
	var b strings.Builder
	for _, name := range tables {
		s, e := readTableShape(context.Background(), db, name)
		if e != nil {
			t.Fatal(e)
		}
		rows, e := readRows(context.Background(), db, s, "")
		if e != nil {
			t.Fatal(e)
		}
		var lines []string
		for _, r := range rows {
			lines = append(lines, fmt.Sprintf("%s %s %v", name, r.pk, r.row))
		}
		sort.Strings(lines)
		b.WriteString(strings.Join(lines, "\n") + "\n")
	}
	return b.String()
}

func TestTwoWayConvergence(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	a := filepath.Join(dir, "a.db")
	seed := openRW(t, a)
	mustExec(t, seed,
		`PRAGMA foreign_keys=ON`,
		`CREATE TABLE connectors(id TEXT PRIMARY KEY, name TEXT NOT NULL, cfg BLOB, weight REAL, created_at DATETIME)`,
		`CREATE TABLE connector_tags(connector_id TEXT NOT NULL REFERENCES connectors(id) ON DELETE CASCADE, tag TEXT NOT NULL, PRIMARY KEY(connector_id, tag))`,
		`CREATE TABLE settings(k TEXT PRIMARY KEY, v TEXT)`,
		`CREATE TABLE notes(body TEXT)`, // no primary key: synced by rowid
		`CREATE TABLE job_runs(id INTEGER PRIMARY KEY, out TEXT)`,
		`CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY)`,
		`INSERT INTO connectors VALUES ('c1','one',x'01',0.1,'2026-01-01 00:00:00'),('c2','two',NULL,2.5,NULL),('c3','three',x'',3,NULL),('c5','five',NULL,5,NULL)`,
		`INSERT INTO connector_tags VALUES ('c1','prod'),('c3','dev')`,
		`INSERT INTO settings VALUES ('k1','init'),('k2','init')`,
		`INSERT INTO notes(body) VALUES ('first')`,
		`INSERT INTO schema_migrations VALUES (1)`,
	)
	seed.Close()
	raw, _ := os.ReadFile(a)
	b := filepath.Join(dir, "b.db") // device B starts from a restored snapshot
	if e := os.WriteFile(b, raw, 0o600); e != nil {
		t.Fatal(e)
	}

	k := testBackupKeyring(t)
	tr := newMemChanges()
	clock := &simClock{at: time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)}
	devA := newDevice(t, "node-a", a, k, tr, clock)
	devB := newDevice(t, "node-b", b, k, tr, clock)
	for _, d := range []*twoWaySync{devA, devB} {
		r, e := d.once(ctx, true)
		if e != nil || !r.Baseline || r.Captured != 0 || r.Pushed != 0 {
			t.Fatalf("baseline %s: %+v %v", d.device, r, e)
		}
	}

	// A edits first.
	clock.at = clock.at.Add(time.Second)
	mustExec(t, devA.live,
		`UPDATE connectors SET name='one-a', weight=0.30000000000000004 WHERE id='c1'`, // different row
		`INSERT INTO connectors VALUES ('c4','four',x'deadbeef',4,'2026-02-02 02:02:02')`,
		`INSERT INTO connector_tags VALUES ('c4','new')`,
		`DELETE FROM connectors WHERE id='c2'`,
		`UPDATE settings SET v='from-a' WHERE k='k1'`, // same row, older
		`DELETE FROM connectors WHERE id='c5'`,        // delete vs newer update on B
		`INSERT INTO job_runs(out) VALUES ('a-only log')`,
		`INSERT INTO schema_migrations VALUES (2)`,
	)
	if r, e := devA.once(ctx, false); e != nil || r.Captured != 6 || r.Pushed != 1 {
		t.Fatalf("A capture: %+v %v", r, e)
	}
	// B edits later (its HLC wins on the shared rows).
	clock.at = clock.at.Add(time.Second)
	mustExec(t, devB.live,
		`UPDATE connectors SET name='three-b', cfg=x'0b' WHERE id='c3'`,
		`UPDATE settings SET v='from-b' WHERE k='k1'`,
		`UPDATE connectors SET name='five-b' WHERE id='c5'`,
		`INSERT INTO notes(body) VALUES ('b note')`,
		`INSERT INTO job_runs(out) VALUES ('b-only log')`,
	)
	// Push outage on B: batch stays queued and is sent on the next cycle.
	tr.fail = true
	if _, e := devB.once(ctx, true); e == nil || !strings.Contains(e.Error(), "changes_v2_push_failed") {
		t.Fatalf("offline push must fail with a reason: %v", e)
	}
	tr.fail = false
	for i := 0; i < 2; i++ {
		for _, d := range []*twoWaySync{devB, devA} {
			if _, e := d.once(ctx, true); e != nil {
				t.Fatalf("sync %s: %v", d.device, e)
			}
		}
	}

	twoWay := []string{"connectors", "connector_tags", "settings", "notes"}
	da, db := dump(t, devA.live, twoWay...), dump(t, devB.live, twoWay...)
	if da != db {
		t.Fatalf("devices did not converge:\nA:\n%s\nB:\n%s", da, db)
	}
	var v, name string
	_ = devA.live.QueryRow(`SELECT v FROM settings WHERE k='k1'`).Scan(&v)
	_ = devA.live.QueryRow(`SELECT name FROM connectors WHERE id='c5'`).Scan(&name)
	if v != "from-b" || name != "five-b" {
		t.Fatalf("last writer must win: k1=%q c5=%q", v, name)
	}
	for _, want := range []string{`"c2"`, `three-b`, `one-a`, `deadbeef`, `0.30000000000000004`, `b note`, `"c4"`} {
		if want == `"c2"` {
			if strings.Contains(da, want) {
				t.Fatal("tombstone not applied")
			}
		} else if !strings.Contains(strings.ToLower(da), strings.ToLower(want)) {
			t.Fatalf("missing %s in\n%s", want, da)
		}
	}
	// skip / backup-only tables stay local.
	var runs, migrations int
	_ = devB.live.QueryRow(`SELECT COUNT(*) FROM job_runs`).Scan(&runs)
	_ = devB.live.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&migrations)
	if runs != 1 || migrations != 1 {
		t.Fatalf("skip/backup-only tables leaked: job_runs=%d schema_migrations=%d", runs, migrations)
	}
	// Converged: further cycles capture nothing (no ping-pong).
	for _, d := range []*twoWaySync{devA, devB} {
		if r, e := d.once(ctx, true); e != nil || r.Captured != 0 || r.Pushed != 0 || r.Applied != 0 {
			t.Fatalf("not quiescent %s: %+v %v", d.device, r, e)
		}
	}
	if len(tr.objects) != 2 { // one batch per device; the failed push stayed queued
		t.Fatalf("append-only objects: %d", len(tr.objects))
	}
}

func TestSyncTableModes(t *testing.T) {
	ex := parseBackupV2Exclude("")
	over := parseSyncModes("settings=backup-only, audit_*=skip, job_runs=two-way, bogus=sideways")
	for name, want := range map[string]string{
		"connectors": syncModeTwoWay, "settings": syncModeBackupOnly, "audit_trail": syncModeSkip,
		"job_runs": syncModeTwoWay, "connector_runs": syncModeSkip, "plugin_host_calls": syncModeSkip,
		"schema_migrations": syncModeBackupOnly, "user_sessions": syncModeBackupOnly, "sqlite_sequence": syncModeSkip, "bogus": syncModeTwoWay,
	} {
		if got := syncTableMode(name, over, ex); got != want {
			t.Fatalf("%s: %s, want %s", name, got, want)
		}
	}
	c := &hlcClock{device: "d", now: func() time.Time { return time.UnixMilli(1000) }}
	h1, h2 := c.next(), c.next()
	c.observe(formatHLC(5000, 7, "x"))
	h3 := c.next()
	if !(h1 < h2 && h2 < h3) || !strings.HasPrefix(h3, formatHLC(5000, 8, "")) {
		t.Fatalf("hlc order: %s %s %s", h1, h2, h3)
	}
	if reflect.DeepEqual(parseSyncModes(""), nil) {
		t.Fatal("empty modes map expected")
	}
}

type fakeChangesAPI struct {
	base    string
	objects map[string][]byte
	seq     uint64
	list    nodeclient.ChangesList
	gotINM  string
}

func (f *fakeChangesAPI) ChangesPresignPut(_ context.Context, sum string, size int64) (nodeclient.ChangesPresignPut, error) {
	f.seq++
	b, _ := hex.DecodeString(sum)
	key := fmt.Sprintf("changes/node-a/%d.wbk", f.seq)
	return nodeclient.ChangesPresignPut{Seq: f.seq, Key: key, URL: f.base + "/" + key,
		Headers: map[string]string{"if-none-match": "*", "x-amz-checksum-sha256": base64.StdEncoding.EncodeToString(b), "x-amz-meta-sha256": sum}}, nil
}
func (f *fakeChangesAPI) ChangesComplete(_ context.Context, seq uint64, key, sum string, size int64) error {
	if int64(len(f.objects[key])) != size {
		return errors.New("missing")
	}
	return nil
}
func (f *fakeChangesAPI) ChangesList(context.Context, map[string]uint64) (nodeclient.ChangesList, error) {
	return f.list, nil
}

func TestGateChangesTransport(t *testing.T) {
	f := &fakeChangesAPI{objects: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/")
		if r.Method == http.MethodPut {
			f.gotINM = r.Header.Get("If-None-Match")
			if _, exists := f.objects[key]; exists {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			b, _ := io.ReadAll(r.Body)
			f.objects[key] = b
			return
		}
		_, _ = w.Write(f.objects[key])
	}))
	defer srv.Close()
	f.base = srv.URL
	g := gateChanges{api: f, http: http.DefaultClient}
	seq, e := g.Push(context.Background(), "node-a", []byte("batch-1"))
	if e != nil || seq != 1 || f.gotINM != "*" {
		t.Fatalf("push: %d %v if-none-match=%q", seq, e, f.gotINM)
	}
	f.seq = 0 // a reused seq must not overwrite the stored object
	if _, e := g.Push(context.Background(), "node-a", []byte("batch-x")); e == nil || !strings.Contains(e.Error(), "backup_v2_upload_status_412") {
		t.Fatalf("overwrite must be refused: %v", e)
	}
	sum := sha256.Sum256([]byte("batch-1"))
	f.list = nodeclient.ChangesList{Items: []nodeclient.ChangesItem{{Device: "node-a", Seq: 1, SHA256: hex.EncodeToString(sum[:]), Size: 7, URL: srv.URL + "/changes/node-a/1.wbk"}}}
	got, e := g.Pull(context.Background(), "node-b", nil)
	if e != nil || len(got) != 1 || string(got[0].Object) != "batch-1" {
		t.Fatalf("pull: %v %v", got, e)
	}
	f.list.Items[0].SHA256 = strings.Repeat("0", 64)
	if _, e := g.Pull(context.Background(), "node-b", nil); e == nil || e.Error() != "changes_v2_sha256_mismatch" {
		t.Fatalf("tampered batch must fail: %v", e)
	}
	f.list = nodeclient.ChangesList{Resync: []string{"node-a"}}
	if _, e := g.Pull(context.Background(), "node-b", nil); e == nil || !strings.Contains(e.Error(), "changes_v2_resync_required") {
		t.Fatalf("resync must be reported: %v", e)
	}
}
