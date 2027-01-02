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
	"path"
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

type changesTransport interface {
	// Push stores one encrypted batch as changes/<device>/<seq>.wbk and returns seq.
	Push(ctx context.Context, device string, object []byte) (uint64, error)
	// Pull returns batches of other devices after the cursors, ascending per device.
	Pull(ctx context.Context, device string, cursors map[string]uint64) ([]pulledBatch, error)
}

type pulledBatch struct {
	Device string
	Seq    uint64
	Object []byte
}

type twoWaySync struct {
	device    string
	live      *sql.DB // wick DB (read-write: merge writes rows)
	side      *sql.DB
	keyring   backupV2Keyring
	transport changesTransport
	clock     *hlcClock
	modes     map[string]string
	exclude   []string
}

type twoWayResult struct {
	Captured, Pushed, Applied, Skipped int
	Baseline                           bool
	Cursors                            map[string]uint64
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

// push sends queued batches oldest first; a failure keeps the rest queued.
func (t *twoWaySync) push(ctx context.Context) (int, error) {
	n := 0
	for {
		var id int64
		var batch []byte
		e := t.side.QueryRowContext(ctx, `SELECT id, batch FROM outbox ORDER BY id LIMIT 1`).Scan(&id, &batch)
		if errors.Is(e, sql.ErrNoRows) {
			return n, nil
		}
		if e != nil {
			return n, e
		}
		obj, e := packBackupV2(batch, t.keyring)
		if e != nil {
			return n, e
		}
		if _, e := t.transport.Push(ctx, t.device, obj); e != nil {
			return n, fmt.Errorf("changes_v2_push_failed: %w", e)
		}
		if _, e := t.side.ExecContext(ctx, `DELETE FROM outbox WHERE id=?`, id); e != nil {
			return n, e
		}
		n++
	}
}

func (t *twoWaySync) cursors(ctx context.Context) (map[string]uint64, error) {
	rows, e := t.side.QueryContext(ctx, `SELECT k, v FROM meta WHERE k LIKE 'cursor:%'`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := map[string]uint64{}
	for rows.Next() {
		var k, v string
		if e := rows.Scan(&k, &v); e != nil {
			return nil, e
		}
		n, _ := strconv.ParseUint(v, 10, 64)
		out[strings.TrimPrefix(k, "cursor:")] = n
	}
	return out, rows.Err()
}

// pull applies peer batches in order and advances each peer cursor.
func (t *twoWaySync) pull(ctx context.Context) (int, int, map[string]uint64, error) {
	cur, e := t.cursors(ctx)
	if e != nil {
		return 0, 0, nil, e
	}
	batches, e := t.transport.Pull(ctx, t.device, cur)
	if e != nil {
		return 0, 0, cur, fmt.Errorf("changes_v2_pull_failed: %w", e)
	}
	applied, skipped := 0, 0
	for _, b := range batches {
		if b.Device == t.device || b.Seq <= cur[b.Device] {
			continue
		}
		plain, e := unpackBackupV2(b.Object, t.keyring, 256<<20)
		if e != nil {
			return applied, skipped, cur, e
		}
		var batch changeBatch
		if e := json.Unmarshal(plain, &batch); e != nil || batch.Format != changesFormat || batch.Device != b.Device {
			return applied, skipped, cur, errors.New("changes_v2_batch_invalid")
		}
		a, s, e := t.apply(ctx, batch.Changes, b.Device, b.Seq)
		if e != nil {
			return applied, skipped, cur, e
		}
		applied, skipped = applied+a, skipped+s
		cur[b.Device] = b.Seq
	}
	return applied, skipped, cur, nil
}

// apply merges one batch with last-writer-wins and records the cursor in
// the same sidecar transaction.
func (t *twoWaySync) apply(ctx context.Context, changes []rowChange, peer string, seq uint64) (int, int, error) {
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
	if _, e := tx.ExecContext(ctx, `INSERT OR REPLACE INTO meta(k,v) VALUES(?,?)`, "cursor:"+peer, strconv.FormatUint(seq, 10)); e != nil {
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

// once runs capture → push → pull. Capture is local only; the network is
// used only when the outbox has batches or for the pull.
func (t *twoWaySync) once(ctx context.Context, pull bool) (twoWayResult, error) {
	var r twoWayResult
	var e error
	if r.Captured, r.Baseline, e = t.capture(ctx); e != nil {
		return r, e
	}
	if r.Pushed, e = t.push(ctx); e != nil {
		return r, e
	}
	if pull {
		r.Applied, r.Skipped, r.Cursors, e = t.pull(ctx)
	}
	return r, e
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
