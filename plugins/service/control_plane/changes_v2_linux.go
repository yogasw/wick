//go:build linux && !android

package main

// Two-way sync on top of backup v2.
//
// Capture: each cycle scans the two-way tables of the live wick DB and diffs
// every row against a per-device sidecar state DB (row hash + HLC). A new or
// changed row becomes an upsert, a row that disappeared becomes a tombstone.
// Nothing is added to the wick schema (no triggers).
//
// Transport: batches are encrypted like backups (packBackupV2) and written
// append-only to changes/<device>/<seq>.wbk. Gate issues seq and presigns
// the PUT with If-None-Match: *, so one seq is written exactly once.
//
// Merge: a peer batch is applied row by row with last-writer-wins on the
// HLC (wall ms, counter, device), so every device converges to the same rows.
// A per-peer cursor in the sidecar records the last applied seq.
//
// A new device must start from a restored backup v2 snapshot; its first
// cycle records the current rows as the baseline and emits nothing.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	changesFormat      = "wick-control-plane-changes-v1"
	syncModeTwoWay     = "two-way"
	syncModeBackupOnly = "backup-only"
	syncModeSkip       = "skip"
	changesMaxBatch    = 5000 // rows per object
	changesSideFile    = "two-way-sync.db"
)

// Node-local or version tables never leave the device as row changes; they
// are still in the snapshot backup.
var syncBackupOnlyDefaults = []string{"schema_migrations", "migrations", "goose_db_version", "*_sessions", "*_session", "*_cache", "*_locks", "*_leases", "*_queue", "*_heartbeats"}

// parseSyncModes reads "table=mode,pattern=mode"; unknown modes are dropped.
func parseSyncModes(raw string) map[string]string {
	out := map[string]string{}
	for _, f := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == ';' }) {
		k, v, ok := strings.Cut(strings.TrimSpace(f), "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if ok && k != "" && (v == syncModeTwoWay || v == syncModeBackupOnly || v == syncModeSkip) {
			out[k] = v
		}
	}
	return out
}

// syncTableMode: explicit override (exact name beats pattern), then the
// backup v2 exclude list (skip), then backup-only defaults, else two-way.
func syncTableMode(name string, overrides map[string]string, exclude []string) string {
	if m, ok := overrides[name]; ok {
		return m
	}
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if ok, _ := path.Match(k, name); ok {
			return overrides[k]
		}
	}
	if strings.HasPrefix(name, "sqlite_") || backupV2Excluded(name, exclude) {
		return syncModeSkip
	}
	if backupV2Excluded(name, syncBackupOnlyDefaults) {
		return syncModeBackupOnly
	}
	return syncModeTwoWay
}

// ---- hybrid logical clock ----

type hlcClock struct {
	mu      sync.Mutex
	wall    int64
	counter uint32
	device  string
	now     func() time.Time
}

func formatHLC(wall int64, counter uint32, device string) string {
	return fmt.Sprintf("%013x.%06x.%s", wall, counter, device)
}

func parseHLC(s string) (int64, uint32, bool) {
	parts := strings.SplitN(s, ".", 3)
	if len(parts) != 3 || len(parts[0]) != 13 || len(parts[1]) != 6 {
		return 0, 0, false
	}
	w, e1 := strconv.ParseInt(parts[0], 16, 64)
	c, e2 := strconv.ParseUint(parts[1], 16, 32)
	return w, uint32(c), e1 == nil && e2 == nil
}

func (c *hlcClock) next() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ms := c.now().UnixMilli(); ms > c.wall {
		c.wall, c.counter = ms, 0
	} else {
		c.counter++
	}
	return formatHLC(c.wall, c.counter, c.device)
}

// observe moves the clock past a received timestamp (never backwards).
func (c *hlcClock) observe(h string) {
	w, n, ok := parseHLC(h)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if w > c.wall || w == c.wall && n > c.counter {
		c.wall, c.counter = w, n
	}
}

// ---- rows ----

// cell is [storage class, text]: integer/real/text as exact text, blob as hex.
type cell [2]string

type rowChange struct {
	Table  string          `json:"t"`
	PK     string          `json:"k"` // JSON array of pk cells (or the rowid)
	Op     string          `json:"o"` // "u" upsert, "d" tombstone
	Row    map[string]cell `json:"r,omitempty"`
	HLC    string          `json:"h"`
	Device string          `json:"d"`
}

type changeBatch struct {
	Format  string      `json:"format"`
	Device  string      `json:"device"`
	Changes []rowChange `json:"changes"`
}

type tableShape struct {
	name   string
	cols   []string // insertable columns
	pk     []string // empty = rowid table
	rowid  bool
	exists bool
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}
type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func readTableShape(ctx context.Context, q queryer, table string) (tableShape, error) {
	s := tableShape{name: table}
	rows, e := q.QueryContext(ctx, `SELECT name, hidden, pk FROM pragma_table_xinfo(?, 'main') ORDER BY cid`, table)
	if e != nil {
		return s, e
	}
	defer rows.Close()
	type pkc struct {
		name string
		n    int
	}
	var pks []pkc
	for rows.Next() {
		var n string
		var hidden, pk int
		if e := rows.Scan(&n, &hidden, &pk); e != nil {
			return s, e
		}
		if hidden != 0 {
			continue
		}
		s.cols = append(s.cols, n)
		if pk > 0 {
			pks = append(pks, pkc{n, pk})
		}
	}
	if e := rows.Err(); e != nil {
		return s, e
	}
	sort.Slice(pks, func(i, j int) bool { return pks[i].n < pks[j].n })
	for _, p := range pks {
		s.pk = append(s.pk, p.name)
	}
	s.exists = len(s.cols) > 0
	s.rowid = len(s.pk) == 0
	return s, nil
}

func cellExpr(col string) string {
	q := quoteIdent(col)
	return `typeof(` + q + `), CASE typeof(` + q + `) WHEN 'blob' THEN hex(` + q + `) WHEN 'real' THEN printf('%!.17g', ` + q + `) WHEN 'null' THEN '' ELSE CAST(` + q + ` AS TEXT) END`
}

type liveRow struct {
	pk   string
	row  map[string]cell
	hash string
}

// readRows returns rows of s (optionally filtered) with exact cell encodings.
func readRows(ctx context.Context, q queryer, s tableShape, where string, args ...any) ([]liveRow, error) {
	exprs := []string{}
	if s.rowid {
		exprs = append(exprs, `'integer', CAST(rowid AS TEXT)`)
	}
	for _, c := range s.cols {
		exprs = append(exprs, cellExpr(c))
	}
	rows, e := q.QueryContext(ctx, `SELECT `+strings.Join(exprs, ", ")+` FROM main.`+quoteIdent(s.name)+where, args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []liveRow
	n := len(exprs) * 2
	for rows.Next() {
		raw := make([]string, n)
		ptrs := make([]any, n)
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if e := rows.Scan(ptrs...); e != nil {
			return nil, e
		}
		r := liveRow{row: map[string]cell{}}
		off := 0
		var pk []cell
		if s.rowid {
			pk = append(pk, cell{raw[0], raw[1]})
			off = 2
		}
		for i, c := range s.cols {
			r.row[c] = cell{raw[off+2*i], raw[off+2*i+1]}
		}
		for _, c := range s.pk {
			pk = append(pk, r.row[c])
		}
		b, _ := json.Marshal(pk)
		r.pk = string(b)
		h, _ := json.Marshal(r.row)
		sum := sha256.Sum256(h)
		r.hash = hex.EncodeToString(sum[:])
		out = append(out, r)
	}
	return out, rows.Err()
}

func decodeCell(c cell) (any, error) {
	switch c[0] {
	case "null":
		return nil, nil
	case "integer":
		return strconv.ParseInt(c[1], 10, 64)
	case "real":
		return strconv.ParseFloat(c[1], 64)
	case "text":
		return c[1], nil
	case "blob":
		b, e := hex.DecodeString(c[1])
		if b == nil {
			b = []byte{}
		}
		return b, e
	}
	return nil, errors.New("changes_v2_invalid_cell")
}

// ---- sidecar state ----

func openSyncSide(file string) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: file, RawQuery: "mode=rwc&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=busy_timeout(10000)"}
	db, e := sql.Open("sqlite", u.String())
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS rows(tbl TEXT NOT NULL, pk TEXT NOT NULL, hash TEXT NOT NULL, hlc TEXT NOT NULL, deleted INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(tbl, pk)) WITHOUT ROWID`,
		`CREATE TABLE IF NOT EXISTS meta(k TEXT PRIMARY KEY, v TEXT NOT NULL) WITHOUT ROWID`,
		`CREATE TABLE IF NOT EXISTS outbox(id INTEGER PRIMARY KEY AUTOINCREMENT, batch BLOB NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS usage(day TEXT PRIMARY KEY, up INTEGER NOT NULL DEFAULT 0, down INTEGER NOT NULL DEFAULT 0) WITHOUT ROWID`,
	} {
		if _, e := db.Exec(q); e != nil {
			db.Close()
			return nil, e
		}
	}
	return db, nil
}

func sideMeta(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, k string) string {
	var v string
	_ = q.QueryRowContext(ctx, `SELECT v FROM meta WHERE k=?`, k).Scan(&v)
	return v
}

type sideRow struct {
	hash, hlc string
	deleted   bool
}

func loadSideRows(ctx context.Context, q queryer, table string) (map[string]sideRow, error) {
	rows, e := q.QueryContext(ctx, `SELECT pk, hash, hlc, deleted FROM rows WHERE tbl=?`, table)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := map[string]sideRow{}
	for rows.Next() {
		var pk string
		var r sideRow
		if e := rows.Scan(&pk, &r.hash, &r.hlc, &r.deleted); e != nil {
			return nil, e
		}
		out[pk] = r
	}
	return out, rows.Err()
}

// ---- engine ----

// A change file is an immutable commit object (git-like): its name is the
// sha256 of the encrypted object, it names the device's previous commit as
// parent and carries the HLC range of its rows. It is uploaded to
// pending/<device>/<sha>.wbk; Gate then verifies it and moves the device
// head from parent to sha (compare-and-swap). Only referenced commits are
// visible to peers.
type commitObject struct {
	Format  string      `json:"format"`
	Device  string      `json:"device"`
	Parent  string      `json:"parent"` // "" for the first commit
	HLCFrom string      `json:"hlcFrom"`
	HLCTo   string      `json:"hlcTo"`
	Changes []rowChange `json:"changes"`
}

type changesTransport interface {
	// Commit uploads obj (If-None-Match) and asks Gate to move this device's
	// head from parent to sha. A *nonFastForward error carries Gate's head.
	Commit(ctx context.Context, c commitRequest) error
	// Pull returns referenced commits of other devices after the cursors
	// (commit sha per device), in chain order per device.
	Pull(ctx context.Context, cursors map[string]string) ([]pulledCommit, error)
}

type commitRequest struct {
	Object             []byte
	SHA256, Parent     string
	HLCFrom, HLCTo     string
	UsageDay           string
	UsageUp, UsageDown int64
}

type pulledCommit struct {
	Device, SHA256 string
	Object         []byte
}

// nonFastForward: parent is not the device head on Gate.
type nonFastForward struct{ Head string }

func (e *nonFastForward) Error() string { return "changes_v2_non_fast_forward" }

// netPolicy is checked before any upload or download.
type netPolicy struct {
	WifiOnly bool
	Metered  bool  // best effort flag set by the host
	DailyCap int64 // bytes up+down per UTC day; 0 = unlimited
	Coalesce time.Duration
	Clock    func() time.Time
}

type twoWaySync struct {
	device    string
	dbPath    string // optional: skip the scan when the DB fingerprint is unchanged
	live      *sql.DB
	side      *sql.DB
	keyring   backupV2Keyring
	transport changesTransport
	clock     *hlcClock
	modes     map[string]string
	exclude   []string
	net       netPolicy
}

type twoWayResult struct {
	Captured, Pushed, Applied, Skipped int
	Baseline, Scanned, Pending         bool
	Paused                             string
	Head                               string
	Cursors                            map[string]string
	BytesUp, BytesDown                 int64
}

func (t *twoWaySync) twoWayTables(ctx context.Context) ([]tableShape, error) {
	rows, e := t.live.QueryContext(ctx, `SELECT name, COALESCE(sql,'') FROM main.sqlite_master WHERE type='table' ORDER BY name`)
	if e != nil {
		return nil, e
	}
	var names []string
	for rows.Next() {
		var n, s string
		if e := rows.Scan(&n, &s); e != nil {
			rows.Close()
			return nil, e
		}
		if !isVirtualTableSQL(s) && syncTableMode(n, t.modes, t.exclude) == syncModeTwoWay {
			names = append(names, n)
		}
	}
	rows.Close()
	var out []tableShape
	for _, n := range names {
		s, e := readTableShape(ctx, t.live, n)
		if e != nil {
			return nil, e
		}
		if s.exists {
			out = append(out, s)
		}
	}
	return out, nil
}

// capture diffs live rows against the sidecar. On the first cycle it only
// records the baseline. Returned changes are already queued in the outbox.
func (t *twoWaySync) capture(ctx context.Context) (int, bool, error) {
	if c := sideMeta(ctx, t.side, "clock"); c != "" {
		t.clock.observe(c)
	}
	baseline := sideMeta(ctx, t.side, "baseline") == ""
	tables, e := t.twoWayTables(ctx)
	if e != nil {
		return 0, false, fmt.Errorf("changes_v2_schema: %w", e)
	}
	conn, e := t.live.Conn(ctx)
	if e != nil {
		return 0, false, e
	}
	defer conn.Close()
	if _, e := conn.ExecContext(ctx, `BEGIN`); e != nil {
		return 0, false, e
	}
	defer conn.ExecContext(context.Background(), `ROLLBACK`)
	tx, e := t.side.BeginTx(ctx, nil)
	if e != nil {
		return 0, false, e
	}
	defer tx.Rollback()
	var changes []rowChange
	zero := formatHLC(0, 0, "")
	for _, s := range tables {
		live, e := readRows(ctx, conn, s, "")
		if e != nil {
			return 0, false, fmt.Errorf("changes_v2_read %s: %w", s.name, e)
		}
		known, e := loadSideRows(ctx, tx, s.name)
		if e != nil {
			return 0, false, e
		}
		seen := map[string]bool{}
		for _, r := range live {
			seen[r.pk] = true
			k, ok := known[r.pk]
			if ok && !k.deleted && k.hash == r.hash {
				continue
			}
			h := zero
			if !baseline {
				h = t.clock.next()
				changes = append(changes, rowChange{Table: s.name, PK: r.pk, Op: "u", Row: r.row, HLC: h, Device: t.device})
			}
			if _, e := tx.ExecContext(ctx, `INSERT INTO rows(tbl,pk,hash,hlc,deleted) VALUES(?,?,?,?,0) ON CONFLICT(tbl,pk) DO UPDATE SET hash=excluded.hash, hlc=excluded.hlc, deleted=0`, s.name, r.pk, r.hash, h); e != nil {
				return 0, false, e
			}
		}
		for pk, k := range known {
			if seen[pk] || k.deleted {
				continue
			}
			h := t.clock.next()
			changes = append(changes, rowChange{Table: s.name, PK: pk, Op: "d", HLC: h, Device: t.device})
			if _, e := tx.ExecContext(ctx, `UPDATE rows SET hash='', hlc=?, deleted=1 WHERE tbl=? AND pk=?`, h, s.name, pk); e != nil {
				return 0, false, e
			}
		}
	}
	for i := 0; i < len(changes); i += changesMaxBatch {
		b, e := json.Marshal(changeBatch{Format: changesFormat, Device: t.device, Changes: changes[i:min(i+changesMaxBatch, len(changes))]})
		if e != nil {
			return 0, false, e
		}
		if _, e := tx.ExecContext(ctx, `INSERT INTO outbox(batch) VALUES(?)`, b); e != nil {
			return 0, false, e
		}
	}
	if baseline {
		if _, e := tx.ExecContext(ctx, `INSERT OR REPLACE INTO meta(k,v) VALUES('baseline', ?)`, time.Now().UTC().Format(time.RFC3339)); e != nil {
			return 0, false, e
		}
	}
	if err := t.saveClock(ctx, tx); err != nil {
		return 0, false, err
	}
	return len(changes), baseline, tx.Commit()
}

func (t *twoWaySync) saveClock(ctx context.Context, x execer) error {
	t.clock.mu.Lock()
	h := formatHLC(t.clock.wall, t.clock.counter, t.device)
	t.clock.mu.Unlock()
	_, e := x.ExecContext(ctx, `INSERT OR REPLACE INTO meta(k,v) VALUES('clock', ?)`, h)
	return e
}

func (t *twoWaySync) now() time.Time {
	if t.net.Clock != nil {
		return t.net.Clock().UTC()
	}
	return time.Now().UTC()
}

func (t *twoWaySync) setMeta(ctx context.Context, x execer, k, v string) error {
	_, e := x.ExecContext(ctx, `INSERT OR REPLACE INTO meta(k,v) VALUES(?,?)`, k, v)
	return e
}

// usage returns today's bytes up/down (UTC day).
func (t *twoWaySync) usage(ctx context.Context) (string, int64, int64) {
	day := t.now().Format("2006-01-02")
	var up, down int64
	_ = t.side.QueryRowContext(ctx, `SELECT up, down FROM usage WHERE day=?`, day).Scan(&up, &down)
	return day, up, down
}

func (t *twoWaySync) addUsage(ctx context.Context, up, down int64) {
	day := t.now().Format("2006-01-02")
	_, _ = t.side.ExecContext(ctx, `INSERT INTO usage(day,up,down) VALUES(?,?,?) ON CONFLICT(day) DO UPDATE SET up=up+excluded.up, down=down+excluded.down`, day, up, down)
	_, _ = t.side.ExecContext(ctx, `DELETE FROM usage WHERE day < ?`, t.now().AddDate(0, 0, -30).Format("2006-01-02"))
}

// networkPaused returns a reason when uploads/downloads must wait.
func (t *twoWaySync) networkPaused(ctx context.Context, next int64) string {
	if t.net.WifiOnly && t.net.Metered {
		return "changes_v2_paused_metered_network"
	}
	if t.net.DailyCap > 0 {
		if _, up, down := t.usage(ctx); up+down >= t.net.DailyCap || up+down+next > t.net.DailyCap {
			return "changes_v2_paused_daily_byte_cap"
		}
	}
	return ""
}

// pendingCommit merges every queued batch into one commit (coalescing): per
// row only the newest change is kept.
func (t *twoWaySync) pendingCommit(ctx context.Context) ([]int64, []rowChange, error) {
	rows, e := t.side.QueryContext(ctx, `SELECT id, batch FROM outbox ORDER BY id`)
	if e != nil {
		return nil, nil, e
	}
	defer rows.Close()
	var ids []int64
	latest := map[string]rowChange{}
	for rows.Next() {
		var id int64
		var raw []byte
		if e := rows.Scan(&id, &raw); e != nil {
			return nil, nil, e
		}
		var b changeBatch
		if e := json.Unmarshal(raw, &b); e != nil {
			return nil, nil, e
		}
		ids = append(ids, id)
		for _, c := range b.Changes {
			k := c.Table + "\x00" + c.PK
			if old, ok := latest[k]; !ok || c.HLC > old.HLC {
				latest[k] = c
			}
		}
		if len(latest) >= changesMaxBatch {
			break
		}
	}
	out := make([]rowChange, 0, len(latest))
	for _, c := range latest {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].HLC < out[j].HLC })
	return ids, out, rows.Err()
}

// push commits the coalesced outbox once no new rows changed for the
// coalesce window. A non-fast-forward adopts Gate's head and retries once.
func (t *twoWaySync) push(ctx context.Context, r *twoWayResult) error {
	ids, changes, e := t.pendingCommit(ctx)
	if e != nil || len(ids) == 0 {
		return e
	}
	r.Pending = true
	if last, _ := time.Parse(time.RFC3339Nano, sideMeta(ctx, t.side, "last_change_at")); t.net.Coalesce > 0 && t.now().Sub(last) < t.net.Coalesce {
		return nil // still inside the coalesce window
	}
	for attempt := 0; attempt < 2; attempt++ {
		parent := sideMeta(ctx, t.side, "head")
		raw, e := json.Marshal(commitObject{Format: changesFormat, Device: t.device, Parent: parent,
			HLCFrom: changes[0].HLC, HLCTo: changes[len(changes)-1].HLC, Changes: changes})
		if e != nil {
			return e
		}
		obj, e := packBackupV2(raw, t.keyring)
		if e != nil {
			return e
		}
		if reason := t.networkPaused(ctx, int64(len(obj))); reason != "" {
			r.Paused = reason
			return nil
		}
		sum := sha256.Sum256(obj)
		sha := hex.EncodeToString(sum[:])
		day, up, down := t.usage(ctx)
		err := t.transport.Commit(ctx, commitRequest{Object: obj, SHA256: sha, Parent: parent, HLCFrom: changes[0].HLC,
			HLCTo: changes[len(changes)-1].HLC, UsageDay: day, UsageUp: up + int64(len(obj)), UsageDown: down})
		var nff *nonFastForward
		if errors.As(err, &nff) && attempt == 0 {
			if e := t.setMeta(ctx, t.side, "head", nff.Head); e != nil {
				return e
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("changes_v2_push_failed: %w", err)
		}
		t.addUsage(ctx, int64(len(obj)), 0)
		r.BytesUp += int64(len(obj))
		tx, e := t.side.BeginTx(ctx, nil)
		if e != nil {
			return e
		}
		defer tx.Rollback()
		for _, id := range ids {
			if _, e := tx.ExecContext(ctx, `DELETE FROM outbox WHERE id=?`, id); e != nil {
				return e
			}
		}
		if e := t.setMeta(ctx, tx, "head", sha); e != nil {
			return e
		}
		r.Pushed, r.Head, r.Pending = len(changes), sha, false
		return tx.Commit()
	}
	return errors.New("changes_v2_non_fast_forward")
}

func (t *twoWaySync) cursors(ctx context.Context) (map[string]string, error) {
	rows, e := t.side.QueryContext(ctx, `SELECT k, v FROM meta WHERE k LIKE 'cursor:%'`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if e := rows.Scan(&k, &v); e != nil {
			return nil, e
		}
		out[strings.TrimPrefix(k, "cursor:")] = v
	}
	return out, rows.Err()
}

// pull applies peer commits in chain order and advances each peer cursor.
// Each commit must name the previous applied commit of that peer as parent.
func (t *twoWaySync) pull(ctx context.Context, r *twoWayResult) error {
	cur, e := t.cursors(ctx)
	if e != nil {
		return e
	}
	r.Cursors = cur
	if reason := t.networkPaused(ctx, 0); reason != "" {
		r.Paused = reason
		return nil
	}
	commits, e := t.transport.Pull(ctx, cur)
	for _, c := range commits {
		t.addUsage(ctx, 0, int64(len(c.Object)))
		r.BytesDown += int64(len(c.Object))
	}
	if e != nil {
		return fmt.Errorf("changes_v2_pull_failed: %w", e)
	}
	for _, c := range commits {
		if c.Device == t.device {
			continue
		}
		sum := sha256.Sum256(c.Object)
		if hex.EncodeToString(sum[:]) != c.SHA256 {
			return errors.New("changes_v2_sha256_mismatch")
		}
		plain, e := unpackBackupV2(c.Object, t.keyring, 256<<20)
		if e != nil {
			return e
		}
		var obj commitObject
		if e := json.Unmarshal(plain, &obj); e != nil || obj.Format != changesFormat || obj.Device != c.Device {
			return errors.New("changes_v2_commit_invalid")
		}
		if obj.Parent != cur[c.Device] {
			return errors.New("changes_v2_chain_broken: commit parent is not the last applied commit of " + c.Device)
		}
		a, s, e := t.apply(ctx, obj.Changes, c.Device, c.SHA256)
		if e != nil {
			return e
		}
		r.Applied, r.Skipped = r.Applied+a, r.Skipped+s
		cur[c.Device] = c.SHA256
	}
	return nil
}

// apply merges one batch with last-writer-wins and records the cursor in
// the same sidecar transaction.
func (t *twoWaySync) apply(ctx context.Context, changes []rowChange, peer string, cursor string) (int, int, error) {
	shapes := map[string]tableShape{}
	tables, e := t.twoWayTables(ctx)
	if e != nil {
		return 0, 0, e
	}
	for _, s := range tables {
		shapes[s.name] = s
	}
	conn, e := t.live.Conn(ctx)
	if e != nil {
		return 0, 0, e
	}
	defer conn.Close()
	if _, e := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); e != nil {
		return 0, 0, fmt.Errorf("changes_v2_live_busy: %w", e)
	}
	done := false
	defer func() {
		if !done {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()
	_, _ = conn.ExecContext(ctx, `PRAGMA defer_foreign_keys=ON`)
	tx, e := t.side.BeginTx(ctx, nil)
	if e != nil {
		return 0, 0, e
	}
	defer tx.Rollback()
	applied, skipped := 0, 0
	for _, c := range changes {
		s, ok := shapes[c.Table]
		if !ok || c.Device != peer || (c.Op != "u" && c.Op != "d") {
			skipped++ // not two-way here (skip/backup-only/missing table) or malformed
			continue
		}
		if _, _, ok := parseHLC(c.HLC); !ok {
			skipped++
			continue
		}
		t.clock.observe(c.HLC)
		var localHLC string
		_ = tx.QueryRowContext(ctx, `SELECT hlc FROM rows WHERE tbl=? AND pk=?`, c.Table, c.PK).Scan(&localHLC)
		if localHLC >= c.HLC {
			skipped++ // local version is newer (or the same change)
			continue
		}
		var pk []cell
		if e := json.Unmarshal([]byte(c.PK), &pk); e != nil || (s.rowid && len(pk) != 1) || (!s.rowid && len(pk) != len(s.pk)) {
			skipped++
			continue
		}
		where, args, e := pkWhere(s, pk)
		if e != nil {
			skipped++
			continue
		}
		hash := ""
		if c.Op == "d" {
			if _, e := conn.ExecContext(ctx, `DELETE FROM main.`+quoteIdent(s.name)+where, args...); e != nil {
				return 0, 0, fmt.Errorf("changes_v2_apply_delete %s: %w", s.name, e)
			}
		} else {
			if e := upsertRow(ctx, conn, s, pk, c.Row); e != nil {
				return 0, 0, fmt.Errorf("changes_v2_apply_upsert %s: %w", s.name, e)
			}
			got, e := readRows(ctx, conn, s, where, args...)
			if e != nil || len(got) != 1 {
				return 0, 0, fmt.Errorf("changes_v2_apply_readback %s", s.name)
			}
			hash = got[0].hash
		}
		if _, e := tx.ExecContext(ctx, `INSERT INTO rows(tbl,pk,hash,hlc,deleted) VALUES(?,?,?,?,?) ON CONFLICT(tbl,pk) DO UPDATE SET hash=excluded.hash, hlc=excluded.hlc, deleted=excluded.deleted`,
			s.name, c.PK, hash, c.HLC, c.Op == "d"); e != nil {
			return 0, 0, e
		}
		applied++
	}
	if _, e := tx.ExecContext(ctx, `INSERT OR REPLACE INTO meta(k,v) VALUES(?,?)`, "cursor:"+peer, cursor); e != nil {
		return 0, 0, e
	}
	if e := t.saveClock(ctx, tx); e != nil {
		return 0, 0, e
	}
	// Live first: if the sidecar commit then fails, the next capture sees the
	// merged rows as local edits with a newer HLC, which re-converges.
	if _, e := conn.ExecContext(ctx, `COMMIT`); e != nil {
		return 0, 0, fmt.Errorf("changes_v2_live_commit: %w", e)
	}
	done = true
	return applied, skipped, tx.Commit()
}

func pkWhere(s tableShape, pk []cell) (string, []any, error) {
	var parts []string
	var args []any
	cols := s.pk
	if s.rowid {
		cols = []string{"rowid"}
	}
	for i, c := range cols {
		v, e := decodeCell(pk[i])
		if e != nil {
			return "", nil, e
		}
		name := quoteIdent(c)
		if c == "rowid" && s.rowid {
			name = "rowid"
		}
		if v == nil {
			parts = append(parts, name+" IS NULL")
			continue
		}
		parts = append(parts, name+"=?")
		args = append(args, v)
	}
	return " WHERE " + strings.Join(parts, " AND "), args, nil
}

// upsertRow writes only columns present on both sides. Tables with a primary
// key use ON CONFLICT DO UPDATE (no delete, so no FK cascade); rowid tables
// use INSERT OR REPLACE on the rowid.
func upsertRow(ctx context.Context, conn *sql.Conn, s tableShape, pk []cell, row map[string]cell) error {
	var cols, marks, sets []string
	var args []any
	isPK := map[string]bool{}
	for _, c := range s.pk {
		isPK[c] = true
	}
	if s.rowid {
		v, e := decodeCell(pk[0])
		if e != nil {
			return e
		}
		cols, marks, args = append(cols, "rowid"), append(marks, "?"), append(args, v)
	}
	for _, c := range s.cols {
		cv, ok := row[c]
		if !ok {
			continue
		}
		v, e := decodeCell(cv)
		if e != nil {
			return e
		}
		cols, marks, args = append(cols, quoteIdent(c)), append(marks, "?"), append(args, v)
		if !isPK[c] {
			sets = append(sets, quoteIdent(c)+"=excluded."+quoteIdent(c))
		}
	}
	q := `INSERT INTO main.` + quoteIdent(s.name) + `(` + strings.Join(cols, ",") + `) VALUES(` + strings.Join(marks, ",") + `)`
	switch {
	case s.rowid:
		q = `INSERT OR REPLACE` + strings.TrimPrefix(q, `INSERT`)
	case len(sets) == 0:
		q += ` ON CONFLICT DO NOTHING`
	default:
		target := make([]string, len(s.pk))
		for i, c := range s.pk {
			target[i] = quoteIdent(c)
		}
		q += ` ON CONFLICT(` + strings.Join(target, ",") + `) DO UPDATE SET ` + strings.Join(sets, ",")
	}
	_, e := conn.ExecContext(ctx, q, args...)
	return e
}

// once runs capture → push → pull. The scan is skipped while the DB
// fingerprint is unchanged; the network is used only to commit a coalesced
// outbox or when pull is requested (Gate wake or the slow fallback).
func (t *twoWaySync) once(ctx context.Context, pull bool) (twoWayResult, error) {
	var r twoWayResult
	if e := t.importTwoWayAnchor(ctx); e != nil {
		return r, e
	}
	fp := ""
	if t.dbPath != "" {
		fp, _ = backupV2Fingerprint(t.dbPath)
	}
	if fp == "" || fp != sideMeta(ctx, t.side, "fingerprint") {
		r.Scanned = true
		var e error
		if r.Captured, r.Baseline, e = t.capture(ctx); e != nil {
			return r, e
		}
		if r.Captured > 0 {
			_ = t.setMeta(ctx, t.side, "last_change_at", t.now().Format(time.RFC3339Nano))
		}
	}
	if e := t.push(ctx, &r); e != nil {
		return r, e
	}
	if pull {
		if e := t.pull(ctx, &r); e != nil {
			return r, e
		}
	}
	switch {
	case r.Applied > 0:
		_ = t.setMeta(ctx, t.side, "fingerprint", "") // merges changed the file: rescan once next cycle
	case r.Scanned && fp != "":
		_ = t.setMeta(ctx, t.side, "fingerprint", fp) // the value read before the scan
	}
	r.Head = sideMeta(ctx, t.side, "head")
	return r, nil
}

// openLiveForSync opens the running wick DB for merge writes; wick keeps
// WAL mode, busy_timeout waits for its writers.
func openLiveForSync(p string) *sql.DB {
	u := url.URL{Scheme: "file", Path: p, RawQuery: "mode=rw&_pragma=busy_timeout(15000)&_pragma=trusted_schema(0)"}
	db, e := sql.Open("sqlite", u.String())
	if e != nil {
		return nil
	}
	db.SetMaxOpenConns(1)
	return db
}

const twoWayAnchorSuffix = ".two-way-heads.json"

// twoWayHeads returns this device's head and its peer cursors from the
// sidecar (nil when two-way sync never ran): the commits a snapshot covers.
func twoWayHeads(ctx context.Context, stateDir, device string) map[string]string {
	file := filepath.Join(stateDir, changesSideFile)
	if _, e := os.Stat(file); e != nil {
		return nil
	}
	side, e := openSyncSide(file)
	if e != nil {
		return nil
	}
	defer side.Close()
	t := &twoWaySync{side: side}
	heads, e := t.cursors(ctx)
	if e != nil {
		return nil
	}
	if h := sideMeta(ctx, side, "head"); h != "" {
		heads[device] = h
	}
	for k, v := range heads {
		if v == "" {
			delete(heads, k)
		}
	}
	if len(heads) == 0 {
		return nil
	}
	return heads
}

// importTwoWayAnchor: a device restored from a snapshot starts each peer
// cursor at the commit the snapshot already contains.
func (t *twoWaySync) importTwoWayAnchor(ctx context.Context) error {
	if t.dbPath == "" || sideMeta(ctx, t.side, "baseline") != "" {
		return nil
	}
	raw, e := os.ReadFile(t.dbPath + twoWayAnchorSuffix)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	var heads map[string]string
	if e != nil || json.Unmarshal(raw, &heads) != nil {
		return errors.New("changes_v2_anchor_invalid")
	}
	for dev, sha := range heads {
		if dev == t.device || len(sha) != 64 {
			continue
		}
		if e := t.setMeta(ctx, t.side, "cursor:"+dev, sha); e != nil {
			return e
		}
	}
	return nil
}
