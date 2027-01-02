//go:build linux && !android

package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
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

// memChanges mimics Gate + R2 in the commit model: objects go to
// pending/<device>/<sha>.wbk (If-None-Match), commit is a compare-and-swap
// of the device head, peers see only referenced commits in chain order.
type memChanges struct {
	mu      sync.Mutex
	heads   map[string]string
	chain   map[string][]string // device -> commit shas in order
	objects map[string][]byte
	fail    bool
	commits int
}

func newMemChanges() *memChanges {
	return &memChanges{heads: map[string]string{}, chain: map[string][]string{}, objects: map[string][]byte{}}
}

func (m *memChanges) Commit(_ context.Context, c commitRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("offline")
	}
	dev := strings.SplitN(c.HLCTo, ".", 3)[2]
	key := "pending/" + dev + "/" + c.SHA256 + ".wbk"
	if _, exists := m.objects[key]; !exists {
		m.objects[key] = append([]byte(nil), c.Object...)
	}
	if m.heads[dev] != c.Parent {
		return &nonFastForward{Head: m.heads[dev]}
	}
	m.heads[dev] = c.SHA256
	m.chain[dev] = append(m.chain[dev], c.SHA256)
	m.commits++
	return nil
}

func (m *memChanges) Pull(_ context.Context, cursors map[string]string) ([]pulledCommit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return nil, errors.New("offline")
	}
	var devs []string
	for d := range m.chain {
		devs = append(devs, d)
	}
	sort.Strings(devs)
	var out []pulledCommit
	for _, d := range devs {
		start := 0
		for i, sha := range m.chain[d] {
			if sha == cursors[d] {
				start = i + 1
			}
		}
		for _, sha := range m.chain[d][start:] {
			out = append(out, pulledCommit{Device: d, SHA256: sha, Object: m.objects["pending/"+d+"/"+sha+".wbk"]})
		}
	}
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
	if r, e := devA.once(ctx, false); e != nil || r.Captured != 6 || r.Pushed != 6 || r.Head == "" {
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
	if tr.commits != 2 || len(tr.objects) != 2 { // one coalesced commit per device; the failed push stayed queued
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
	base     string
	objects  map[string][]byte
	head     string
	list     nodeclient.ChangesList
	gotINM   string
	lastList map[string]string
}

func (f *fakeChangesAPI) ChangesPresignPut(_ context.Context, sum string, size int64) (nodeclient.ChangesPresignPut, error) {
	b, _ := hex.DecodeString(sum)
	key := "pending/node-a/" + sum + ".wbk"
	return nodeclient.ChangesPresignPut{Key: key, URL: f.base + "/" + key,
		Headers: map[string]string{"if-none-match": "*", "x-amz-checksum-sha256": base64.StdEncoding.EncodeToString(b), "x-amz-meta-sha256": sum}}, nil
}
func (f *fakeChangesAPI) ChangesCommit(_ context.Context, in nodeclient.ChangesCommitRequest) (nodeclient.ChangesCommitResult, error) {
	if int64(len(f.objects["pending/node-a/"+in.SHA256+".wbk"])) != in.Size {
		return nodeclient.ChangesCommitResult{}, errors.New("missing")
	}
	if in.Parent != f.head {
		return nodeclient.ChangesCommitResult{Head: f.head, Rejected: true}, nil
	}
	f.head = in.SHA256
	return nodeclient.ChangesCommitResult{Head: f.head}, nil
}
func (f *fakeChangesAPI) ChangesList(_ context.Context, cur map[string]string, _ *nodeclient.ChangesUsage) (nodeclient.ChangesList, error) {
	f.lastList = cur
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
	obj := []byte("commit-1")
	sum := sha256.Sum256(obj)
	sha := hex.EncodeToString(sum[:])
	if e := g.Commit(context.Background(), commitRequest{Object: obj, SHA256: sha}); e != nil || f.gotINM != "*" || f.head != sha {
		t.Fatalf("commit: %v if-none-match=%q head=%s", e, f.gotINM, f.head)
	}
	// Same content again (retry after a lost reply): object exists (412), commit is non-fast-forward.
	var nff *nonFastForward
	if e := g.Commit(context.Background(), commitRequest{Object: obj, SHA256: sha}); !errors.As(e, &nff) || nff.Head != sha {
		t.Fatalf("stale parent must be a non-fast-forward with Gate's head: %v", e)
	}
	if e := g.Commit(context.Background(), commitRequest{Object: obj, SHA256: strings.Repeat("0", 64)}); e == nil || e.Error() != "changes_v2_sha256_mismatch" {
		t.Fatalf("wrong sha must fail: %v", e)
	}
	f.list = nodeclient.ChangesList{Items: []nodeclient.ChangesItem{{Device: "node-a", SHA256: sha, Size: int64(len(obj)), URL: srv.URL + "/pending/node-a/" + sha + ".wbk"}}}
	got, e := g.Pull(context.Background(), map[string]string{"node-a": ""})
	if e != nil || len(got) != 1 || string(got[0].Object) != "commit-1" {
		t.Fatalf("pull: %v %v", got, e)
	}
	f.list.Items[0].SHA256 = strings.Repeat("0", 64)
	if _, e := g.Pull(context.Background(), nil); e == nil || e.Error() != "changes_v2_sha256_mismatch" {
		t.Fatalf("tampered commit must fail: %v", e)
	}
	f.list = nodeclient.ChangesList{Resync: []string{"node-a"}}
	if _, e := g.Pull(context.Background(), nil); e == nil || !strings.Contains(e.Error(), "changes_v2_resync_required") {
		t.Fatalf("resync must be reported: %v", e)
	}
}

func TestTwoWayPolicy(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "a.db")
	db := openRW(t, p)
	mustExec(t, db, `CREATE TABLE settings(k TEXT PRIMARY KEY, v TEXT)`, `INSERT INTO settings VALUES ('k','1')`)
	clock := &simClock{at: time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)}
	tr := newMemChanges()
	d := newDevice(t, "node-a", p, testBackupKeyring(t), tr, clock)
	d.dbPath = p
	d.net = netPolicy{Coalesce: 10 * time.Second, DailyCap: 1, Clock: clock.now}
	if r, e := d.once(ctx, false); e != nil || !r.Baseline || !r.Scanned {
		t.Fatalf("baseline: %+v %v", r, e)
	}
	// Unchanged DB: no scan, no network.
	if r, e := d.once(ctx, true); e != nil || r.Scanned || r.Paused != "" || r.Captured != 0 {
		t.Fatalf("idle: %+v %v", r, e)
	}
	// Change inside the coalesce window: captured, not yet committed.
	mustExec(t, d.live, `UPDATE settings SET v='2'`)
	clock.at = clock.at.Add(time.Second)
	if r, e := d.once(ctx, false); e != nil || r.Captured != 1 || !r.Pending || tr.commits != 0 {
		t.Fatalf("coalesce: %+v %v commits=%d", r, e, tr.commits)
	}
	clock.at = clock.at.Add(11 * time.Second) // no new edits: the coalesce window has passed
	// Window passed, but the daily cap (1 byte) pauses the upload with a reason.
	if r, e := d.once(ctx, false); e != nil || r.Paused != "changes_v2_paused_daily_byte_cap" || tr.commits != 0 {
		t.Fatalf("cap: %+v %v", r, e)
	}
	d.net.DailyCap = 0
	d.net.WifiOnly, d.net.Metered = true, true
	if r, e := d.once(ctx, false); e != nil || r.Paused != "changes_v2_paused_metered_network" {
		t.Fatalf("metered: %+v %v", r, e)
	}
	d.net.Metered = false
	r, e := d.once(ctx, false)
	if e != nil || tr.commits != 1 || r.Pushed != 1 || r.BytesUp == 0 {
		t.Fatalf("coalesced commit: %+v %v commits=%d", r, e, tr.commits)
	}
	if day, up, _ := d.usage(ctx); day != "2027-01-02" || up != r.BytesUp {
		t.Fatalf("usage not recorded: %s %d", day, up)
	}
	// Sidecar lost its head (e.g. restored): Gate rejects, the device adopts Gate's head and retries.
	if _, e := d.side.Exec(`UPDATE meta SET v='' WHERE k='head'`); e != nil {
		t.Fatal(e)
	}
	mustExec(t, d.live, `UPDATE settings SET v='4'`)
	clock.at = clock.at.Add(time.Minute)
	if _, e := d.once(ctx, false); e != nil {
		t.Fatal(e)
	}
	clock.at = clock.at.Add(time.Minute)
	if r, e := d.once(ctx, false); e != nil || tr.commits != 2 || r.Head != tr.heads["node-a"] {
		t.Fatalf("non-fast-forward recovery: %+v %v commits=%d", r, e, tr.commits)
	}
	// Supervisor decisions.
	now := clock.at
	st := twoWayStatus{LastPullAt: now.Add(-time.Hour)}
	if run, _ := twoWayDue(now, st, "fp", "fp", false); run {
		t.Fatal("idle must not run")
	}
	if run, pull := twoWayDue(now, st, "fp", "fp", true); !run || !pull {
		t.Fatal("a wake must pull")
	}
	if run, pull := twoWayDue(now, st, "fp2", "fp", false); !run || pull {
		t.Fatal("a DB change runs capture without pull")
	}
	if run, pull := twoWayDue(now, twoWayStatus{LastPullAt: now.Add(-7 * time.Hour)}, "fp", "fp", false); !run || !pull {
		t.Fatal("6h fallback pull")
	}
	if run, _ := twoWayDue(now, twoWayStatus{LastPullAt: now, Pending: true, LastChangeAt: now.Add(-11 * time.Second)}, "fp", "fp", false); !run {
		t.Fatal("coalesced commit due")
	}
	if parseByteCap("") != 20<<20 || parseByteCap("0") != 0 {
		t.Fatal("byte cap default")
	}
}

func TestTwoWaySnapshotAnchor(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	a := filepath.Join(dir, "a.db")
	seed := openRW(t, a)
	mustExec(t, seed, `CREATE TABLE settings(k TEXT PRIMARY KEY, v TEXT)`, `INSERT INTO settings VALUES ('k1','1')`)
	k := testBackupKeyring(t)
	tr := newMemChanges()
	clock := &simClock{at: time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)}
	devA := newDevice(t, "node-a", a, k, tr, clock)
	stateA := t.TempDir()
	side, e := openSyncSide(filepath.Join(stateA, changesSideFile))
	if e != nil {
		t.Fatal(e)
	}
	devA.side = side
	if _, e := devA.once(ctx, false); e != nil {
		t.Fatal(e)
	}
	mustExec(t, devA.live, `UPDATE settings SET v='2'`, `INSERT INTO settings VALUES ('k2','x')`)
	clock.at = clock.at.Add(time.Minute)
	r, e := devA.once(ctx, false)
	if e != nil || r.Head == "" {
		t.Fatalf("commit: %+v %v", r, e)
	}
	// Snapshot of A: heads read from A's sidecar, DB copied as the clone base.
	side.Close()
	heads := twoWayHeads(ctx, stateA, "node-a")
	if heads["node-a"] != r.Head {
		t.Fatalf("snapshot heads: %v want %s", heads, r.Head)
	}
	side, _ = openSyncSide(filepath.Join(stateA, changesSideFile))
	devA.side = side
	t.Cleanup(func() { side.Close() })
	raw, _ := os.ReadFile(a)
	b := filepath.Join(dir, "b.db")
	_ = os.WriteFile(b, raw, 0o600)
	hb, _ := json.Marshal(heads)
	_ = os.WriteFile(b+twoWayAnchorSuffix, hb, 0o600)

	devB := newDevice(t, "node-b", b, k, tr, clock)
	devB.dbPath = b
	rb, e := devB.once(ctx, true)
	if e != nil || !rb.Baseline || rb.Applied != 0 || rb.Cursors["node-a"] != r.Head {
		t.Fatalf("clone must start at the snapshot heads: %+v %v", rb, e)
	}
	mustExec(t, devA.live, `UPDATE settings SET v='3' WHERE k='k1'`)
	clock.at = clock.at.Add(time.Minute)
	if _, e := devA.once(ctx, false); e != nil {
		t.Fatal(e)
	}
	if rb, e = devB.once(ctx, true); e != nil || rb.Applied != 1 {
		t.Fatalf("later commit must apply on the clone: %+v %v", rb, e)
	}
	if dump(t, devA.live, "settings") != dump(t, devB.live, "settings") {
		t.Fatal("clone diverged")
	}
}
