//go:build linux && !android

package main

// Backup v2: a logical, per-table export of the wick SQLite database,
// compressed, encrypted and uploaded straight to R2 through a Gate presigned
// URL. See artifacts/control-plane-backup-v2-design.md (steps 1 and 2).
//
// Object layout (".wbk"):
//
//	magic "WBK2\x00" | version 1 | codec | key epoch u32 | workspace key fingerprint (32)
//	| wrapped DEK length u16 | wrapped DEK | nonce (24) | XChaCha20-Poly1305 ciphertext
//
// The DEK is random per backup and sealed (HPKE, ML-KEM-768+X25519) to the
// shared workspace recovery key, the same key RKMS holds for every approved
// device, so a new server that obtains that key can open the backup without
// the old node. Everything before the ciphertext is authenticated as AAD.

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "github.com/glebarez/go-sqlite"
	"golang.org/x/crypto/chacha20poly1305"
)

const (
	backupV2Magic       = "WBK2\x00"
	backupV2VersionV1   = 1 // single slot (earlier builds), open only
	backupV2Version     = 2 // multi-slot DEK
	backupV2MaxSlots    = 4
	backupV2CodecFlate  = 1 // stdlib DEFLATE; zstd is not a module dependency yet (codec byte reserved)
	backupV2DEKInfo     = "wick/control-plane/backup-v2/dek/v1\x00"
	backupV2MinInterval = 15 * time.Minute
	backupV2ForcedEvery = 24 * time.Hour
	backupV2PartSize    = 64 << 20
	backupV2MaxObject   = 2 << 30
	backupV2StatusFile  = "backup-v2-status.json"
)

// Default exclude list: log tables plus name patterns. New tables are
// included unless they match, so nothing is lost silently.
var backupV2DefaultExclude = []string{"plugin_host_calls", "connector_runs", "job_runs", "code_mode_runs", "*_runs", "*_calls", "*_logs"}

// parseBackupV2Exclude reads the comma/newline separated setting; empty keeps the defaults.
func parseBackupV2Exclude(raw string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == ' ' || r == '\t' }) {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return append([]string(nil), backupV2DefaultExclude...)
	}
	return out
}

func backupV2Excluded(name string, exclude []string) bool {
	for _, p := range exclude {
		if p == name {
			return true
		}
		if ok, e := path.Match(p, name); e == nil && ok {
			return true
		}
	}
	return false
}

type backupV2Table struct {
	Name     string `json:"name"`
	Rows     int64  `json:"rows"`  // -1 = not counted (excluded)
	Bytes    int64  `json:"bytes"` // table + its indexes; -1 when dbstat is unavailable
	Included bool   `json:"included"`
	Reason   string `json:"reason,omitempty"`
}

type backupV2SchemaRow struct{ Type, Name, Table, SQL string }

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func readBackupV2Schema(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]backupV2SchemaRow, error) {
	rows, e := q.QueryContext(ctx, `SELECT type, name, tbl_name, COALESCE(sql,'') FROM main.sqlite_master WHERE name NOT LIKE 'sqlite_%' ORDER BY type, name`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []backupV2SchemaRow
	for rows.Next() {
		var r backupV2SchemaRow
		if e := rows.Scan(&r.Type, &r.Name, &r.Table, &r.SQL); e != nil {
			return nil, e
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func isVirtualTableSQL(s string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.Join(strings.Fields(s), " ")), "CREATE VIRTUAL TABLE")
}

// exportBackupV2 copies the schema and rows of every included table (plus
// their indexes and triggers, and views) from src into a new SQLite file at
// dst. src is opened read-only and all rows come from one read transaction.
func exportBackupV2(ctx context.Context, src, dst string, exclude []string) ([]backupV2Table, error) {
	if !filepath.IsAbs(src) || !filepath.IsAbs(dst) || src == dst {
		return nil, errors.New("backup_v2_invalid_paths")
	}
	if _, e := os.Lstat(dst); e == nil {
		return nil, errors.New("backup_v2_export_target_exists")
	}
	su := url.URL{Scheme: "file", Path: src, RawQuery: "mode=ro&_pragma=busy_timeout(10000)&_pragma=trusted_schema(0)"}
	sdb, e := sql.Open("sqlite", su.String())
	if e != nil {
		return nil, fmt.Errorf("backup_v2_source_open: %w", e)
	}
	defer sdb.Close()
	sdb.SetMaxOpenConns(1)
	conn, e := sdb.Conn(ctx)
	if e != nil {
		return nil, fmt.Errorf("backup_v2_source_open: %w", e)
	}
	defer conn.Close()
	before, e := readBackupV2Schema(ctx, conn)
	if e != nil {
		return nil, fmt.Errorf("backup_v2_source_schema: %w", e)
	}
	var userVersion, appID int64
	_ = conn.QueryRowContext(ctx, `PRAGMA main.user_version`).Scan(&userVersion)
	_ = conn.QueryRowContext(ctx, `PRAGMA main.application_id`).Scan(&appID)

	// Classify tables; shadow tables of virtual tables are recreated by the
	// virtual table itself and never copied.
	virtual := map[string]bool{}
	for _, r := range before {
		if r.Type == "table" && isVirtualTableSQL(r.SQL) {
			virtual[r.Name] = true
		}
	}
	shadowOf := func(name string) bool {
		for v := range virtual {
			if name != v && strings.HasPrefix(name, v+"_") {
				return true
			}
		}
		return false
	}
	sizes := map[string]int64{}
	if rows, err := conn.QueryContext(ctx, `SELECT name, SUM(pgsize) FROM dbstat GROUP BY name`); err == nil {
		for rows.Next() {
			var n string
			var b int64
			if rows.Scan(&n, &b) == nil {
				sizes[n] = b
			}
		}
		rows.Close()
	}
	haveSizes := len(sizes) > 0
	var tables []backupV2Table
	included := map[string]bool{}
	for _, r := range before {
		if r.Type != "table" || shadowOf(r.Name) {
			continue
		}
		t := backupV2Table{Name: r.Name, Rows: -1, Bytes: -1}
		if haveSizes {
			t.Bytes = sizes[r.Name]
			for _, ix := range before {
				if ix.Type == "index" && ix.Table == r.Name {
					t.Bytes += sizes[ix.Name]
				}
			}
		}
		if backupV2Excluded(r.Name, exclude) {
			t.Reason = "excluded"
		} else {
			t.Included = true
			included[r.Name] = true
		}
		tables = append(tables, t)
	}

	// Create included tables in the new file from their original SQL.
	du := url.URL{Scheme: "file", Path: dst, RawQuery: "mode=rwc&_pragma=journal_mode(DELETE)&_pragma=trusted_schema(0)"}
	ddb, e := sql.Open("sqlite", du.String())
	if e != nil {
		return nil, fmt.Errorf("backup_v2_target_open: %w", e)
	}
	ddb.SetMaxOpenConns(1)
	for _, r := range before {
		if r.Type == "table" && included[r.Name] {
			if _, e := ddb.ExecContext(ctx, r.SQL); e != nil {
				ddb.Close()
				return nil, fmt.Errorf("backup_v2_create_table %s: %w", r.Name, e)
			}
		}
	}
	_, _ = ddb.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version=%d`, userVersion))
	_, _ = ddb.ExecContext(ctx, fmt.Sprintf(`PRAGMA application_id=%d`, appID))
	if e := ddb.Close(); e != nil {
		return nil, fmt.Errorf("backup_v2_target_open: %w", e)
	}

	// One read transaction on the source; rows are copied in-engine so
	// values keep their exact storage class.
	if _, e := conn.ExecContext(ctx, `ATTACH DATABASE ? AS bk`, du.String()); e != nil {
		return nil, fmt.Errorf("backup_v2_attach: %w", e)
	}
	defer conn.ExecContext(context.Background(), `DETACH DATABASE bk`)
	if _, e := conn.ExecContext(ctx, `BEGIN`); e != nil {
		return nil, fmt.Errorf("backup_v2_begin: %w", e)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()
	during, e := readBackupV2Schema(ctx, conn)
	if e != nil {
		return nil, fmt.Errorf("backup_v2_source_schema: %w", e)
	}
	if fmt.Sprint(during) != fmt.Sprint(before) {
		return nil, errors.New("backup_v2_schema_changed_during_export")
	}
	for i := range tables {
		t := &tables[i]
		if !t.Included {
			continue
		}
		cols, e := backupV2Columns(ctx, conn, t.Name)
		if e != nil {
			return nil, fmt.Errorf("backup_v2_columns %s: %w", t.Name, e)
		}
		list := strings.Join(cols, ",")
		if _, e := conn.ExecContext(ctx, `INSERT INTO bk.`+quoteIdent(t.Name)+`(`+list+`) SELECT `+list+` FROM main.`+quoteIdent(t.Name)); e != nil {
			return nil, fmt.Errorf("backup_v2_copy %s: %w", t.Name, e)
		}
		if e := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM main.`+quoteIdent(t.Name)).Scan(&t.Rows); e != nil {
			return nil, fmt.Errorf("backup_v2_count %s: %w", t.Name, e)
		}
	}
	var seq int
	if conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM main.sqlite_master WHERE name='sqlite_sequence'`).Scan(&seq) == nil && seq == 1 {
		var bkSeq int
		if conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM bk.sqlite_master WHERE name='sqlite_sequence'`).Scan(&bkSeq) == nil && bkSeq == 1 {
			for name := range included {
				// The copy above already advanced bk.sqlite_sequence; replace it with the source value.
				if _, e := conn.ExecContext(ctx, `DELETE FROM bk.sqlite_sequence WHERE name=?`, name); e != nil {
					return nil, fmt.Errorf("backup_v2_sequence: %w", e)
				}
				if _, e := conn.ExecContext(ctx, `INSERT INTO bk.sqlite_sequence(name,seq) SELECT name,seq FROM main.sqlite_sequence WHERE name=?`, name); e != nil {
					return nil, fmt.Errorf("backup_v2_sequence: %w", e)
				}
			}
		}
	}
	if _, e := conn.ExecContext(ctx, `COMMIT`); e != nil {
		return nil, fmt.Errorf("backup_v2_commit: %w", e)
	}
	committed = true
	if _, e := conn.ExecContext(ctx, `DETACH DATABASE bk`); e != nil {
		return nil, fmt.Errorf("backup_v2_detach: %w", e)
	}

	// Indexes and triggers of included tables, then views, after the data.
	ddb, e = sql.Open("sqlite", du.String())
	if e != nil {
		return nil, fmt.Errorf("backup_v2_target_open: %w", e)
	}
	defer ddb.Close()
	ddb.SetMaxOpenConns(1)
	for _, kind := range []string{"index", "trigger", "view"} {
		for _, r := range before {
			if r.Type != kind || r.SQL == "" || kind != "view" && !included[r.Table] {
				continue
			}
			if _, e := ddb.ExecContext(ctx, r.SQL); e != nil && kind != "view" {
				return nil, fmt.Errorf("backup_v2_create_%s %s: %w", kind, r.Name, e)
			}
		}
	}
	var ok string
	if e := ddb.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&ok); e != nil || ok != "ok" {
		return nil, errors.New("backup_v2_export_check_failed")
	}
	sort.Slice(tables, func(i, j int) bool { return tables[i].Name < tables[j].Name })
	return tables, nil
}

func backupV2Columns(ctx context.Context, conn *sql.Conn, table string) ([]string, error) {
	rows, e := conn.QueryContext(ctx, `SELECT name, hidden FROM pragma_table_xinfo(?, 'main')`, table)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var n string
		var hidden int
		if e := rows.Scan(&n, &hidden); e != nil {
			return nil, e
		}
		if hidden == 0 { // 1 = virtual-table hidden, 2/3 = generated: never inserted
			cols = append(cols, quoteIdent(n))
		}
	}
	if len(cols) == 0 && rows.Err() == nil {
		return nil, errors.New("no columns")
	}
	return cols, rows.Err()
}

// backupV2Slot is one recipient of the per-object DEK: an HPKE key pair
// (private nil when this node can only seal to it).
type backupV2Slot struct {
	public      hpke.PublicKey
	private     hpke.PrivateKey
	epoch       uint32
	fingerprint [32]byte
}

// backupV2Keyring lists every recipient the DEK is sealed to. Slot 0 is the
// node's own opening slot (local-custody subkey or in-memory workspace key);
// a workspace slot lets any device holding the KMS-released workspace key
// open the object on a new server.
type backupV2Keyring struct {
	slots  []backupV2Slot
	source string // human-readable key path, reported in the status file
}

var errBackupV2Key = errors.New("backup_v2_key_unavailable: shared workspace key is not in memory (KMS release needed)")

func newBackupV2Slot(private hpke.PrivateKey, public hpke.PublicKey, epoch uint32) (backupV2Slot, error) {
	if private != nil {
		public = private.PublicKey()
	}
	if public == nil || epoch == 0 {
		return backupV2Slot{}, errBackupV2Key
	}
	return backupV2Slot{public: public, private: private, epoch: epoch, fingerprint: sha256.Sum256(public.Bytes())}, nil
}

func newBackupV2Keyring(private hpke.PrivateKey, epoch uint32) (backupV2Keyring, error) {
	if private == nil {
		return backupV2Keyring{}, errBackupV2Key
	}
	s, e := newBackupV2Slot(private, nil, epoch)
	if e != nil {
		return backupV2Keyring{}, e
	}
	return backupV2Keyring{slots: []backupV2Slot{s}, source: "workspace_memory"}, nil
}

// canOpen reports whether at least one slot holds a private key.
func (k backupV2Keyring) canOpen() bool {
	for _, s := range k.slots {
		if s.private != nil {
			return true
		}
	}
	return false
}

func (s backupV2Slot) info() []byte {
	return append([]byte(backupV2DEKInfo), hex.EncodeToString(s.fingerprint[:])...)
}

// packBackupV2 compresses and encrypts plain into one object. Format v2:
// magic|2|codec|n|n×(epoch u32|fp 32|len u16|wrapped)|nonce|ciphertext, the
// whole header is AEAD associated data.
func packBackupV2(plain []byte, k backupV2Keyring) ([]byte, error) {
	if len(k.slots) == 0 || len(k.slots) > backupV2MaxSlots {
		return nil, errBackupV2Key
	}
	var z bytes.Buffer
	w, e := flate.NewWriter(&z, flate.BestCompression)
	if e != nil {
		return nil, e
	}
	if _, e = w.Write(plain); e != nil {
		return nil, e
	}
	if e = w.Close(); e != nil {
		return nil, e
	}
	dek := make([]byte, chacha20poly1305.KeySize)
	defer clear(dek)
	if _, e = rand.Read(dek); e != nil {
		return nil, e
	}
	head := make([]byte, 0, 1024)
	head = append(head, backupV2Magic...)
	head = append(head, backupV2Version, backupV2CodecFlate, byte(len(k.slots)))
	for _, s := range k.slots {
		if s.public == nil || s.epoch == 0 {
			return nil, errBackupV2Key
		}
		wrapped, e := hpke.Seal(s.public, hpke.HKDFSHA256(), hpke.AES256GCM(), s.info(), dek)
		if e != nil || len(wrapped) > 0xffff {
			return nil, errors.New("backup_v2_wrap_failed")
		}
		head = binary.BigEndian.AppendUint32(head, s.epoch)
		head = append(head, s.fingerprint[:]...)
		head = binary.BigEndian.AppendUint16(head, uint16(len(wrapped)))
		head = append(head, wrapped...)
	}
	aead, e := chacha20poly1305.NewX(dek)
	if e != nil {
		return nil, e
	}
	nonce := make([]byte, chacha20poly1305.NonceSizeX)
	if _, e = rand.Read(nonce); e != nil {
		return nil, e
	}
	head = append(head, nonce...)
	return aead.Seal(head, nonce, z.Bytes(), head), nil
}

type backupV2WrappedSlot struct {
	epoch   uint32
	fp      []byte
	wrapped []byte
}

// unpackBackupV2 authenticates, decrypts and decompresses one object (v1
// single-slot objects from earlier builds still open).
func unpackBackupV2(obj []byte, k backupV2Keyring, limit int64) ([]byte, error) {
	bad := errors.New("backup_v2_object_invalid")
	m := len(backupV2Magic)
	if len(obj) < m+2 || string(obj[:m]) != backupV2Magic || obj[m+1] != backupV2CodecFlate {
		return nil, bad
	}
	var slots []backupV2WrappedSlot
	off := m + 2
	n := 1
	switch obj[m] {
	case backupV2VersionV1:
	case backupV2Version:
		if len(obj) <= off {
			return nil, bad
		}
		n = int(obj[off])
		off++
		if n == 0 || n > backupV2MaxSlots {
			return nil, bad
		}
	default:
		return nil, bad
	}
	for range n {
		if len(obj) < off+4+32+2 {
			return nil, bad
		}
		l := int(binary.BigEndian.Uint16(obj[off+36 : off+38]))
		if len(obj) < off+38+l {
			return nil, bad
		}
		slots = append(slots, backupV2WrappedSlot{binary.BigEndian.Uint32(obj[off : off+4]), obj[off+4 : off+36], obj[off+38 : off+38+l]})
		off += 38 + l
	}
	if len(obj) < off+chacha20poly1305.NonceSizeX+chacha20poly1305.Overhead {
		return nil, bad
	}
	nonce := obj[off : off+chacha20poly1305.NonceSizeX]
	head := obj[:off+chacha20poly1305.NonceSizeX]
	var dek []byte
	matched := false
	for _, w := range slots {
		for _, s := range k.slots {
			if s.private == nil || !bytes.Equal(w.fp, s.fingerprint[:]) { // fingerprint pins the key; epoch is informational
				continue
			}
			matched = true
			d, e := hpke.Open(s.private, hpke.HKDFSHA256(), hpke.AES256GCM(), s.info(), w.wrapped)
			if e == nil && len(d) == chacha20poly1305.KeySize {
				dek = d
			}
		}
		if dek != nil {
			break
		}
	}
	if !matched {
		return nil, errors.New("backup_v2_key_mismatch")
	}
	if dek == nil {
		return nil, errors.New("backup_v2_unwrap_failed")
	}
	defer clear(dek)
	aead, e := chacha20poly1305.NewX(dek)
	if e != nil {
		return nil, bad
	}
	z, e := aead.Open(nil, nonce, obj[len(head):], head)
	if e != nil {
		return nil, errors.New("backup_v2_decrypt_failed")
	}
	r := flate.NewReader(bytes.NewReader(z))
	defer r.Close()
	plain, e := io.ReadAll(io.LimitReader(r, limit+1))
	if e != nil || int64(len(plain)) > limit {
		return nil, bad
	}
	return plain, nil
}

// backupV2Fingerprint is the cheap change detector: the SQLite header file
// change counter and size of the DB, plus size and salt of the WAL. Readers
// never change these (unlike mtimes), every commit does. No network call.
func backupV2Fingerprint(db string) (string, error) {
	head := func(p string, n int) ([]byte, int64, error) {
		f, e := os.Open(p)
		if e != nil {
			return nil, 0, e
		}
		defer f.Close()
		st, e := f.Stat()
		if e != nil {
			return nil, 0, e
		}
		buf := make([]byte, n)
		k, _ := io.ReadFull(f, buf)
		return buf[:k], st.Size(), nil
	}
	h, size, e := head(db, 100)
	if e != nil {
		return "", e
	}
	if len(h) < 100 {
		return fmt.Sprintf("short:%d", size), nil
	}
	fp := fmt.Sprintf("%x:%d", h[24:28], size) // file change counter
	w, wsize, e := head(db+"-wal", 32)
	switch {
	case errors.Is(e, os.ErrNotExist) || e == nil && wsize == 0:
		return fp + "|-", nil
	case e != nil:
		return "", e
	case len(w) < 32:
		return fmt.Sprintf("%s|short:%d", fp, wsize), nil
	}
	return fmt.Sprintf("%s|%x:%x:%d", fp, w[12:16], w[16:24], wsize), nil // checkpoint seq, salts, size
}

// backupV2Status is written next to the device state for the local page and
// summarised to Gate with each verified backup. No keys, URLs or credentials.
type backupV2Status struct {
	State          string          `json:"state"` // idle|running|verified|failed|disabled|skipped|busy
	Reason         string          `json:"reason,omitempty"`
	Fingerprint    string          `json:"fingerprint,omitempty"`
	LastAttemptAt  time.Time       `json:"lastAttemptAt,omitzero"`
	LastSuccessAt  time.Time       `json:"lastSuccessAt,omitzero"`
	LastCheckAt    time.Time       `json:"lastCheckAt,omitzero"`
	NextRunAt      time.Time       `json:"nextRunAt,omitzero"`
	Key            string          `json:"key,omitempty"` // object key, not a URL
	SHA256         string          `json:"sha256,omitempty"`
	Size           int64           `json:"size,omitempty"`
	PlainSize      int64           `json:"plainSize,omitempty"`
	Verified       bool            `json:"verified"`
	Tables         []backupV2Table `json:"tables,omitempty"`
	RestoreTest    string          `json:"restoreTest,omitempty"`
	RestoreTestAt  time.Time       `json:"restoreTestAt,omitzero"`
	ConsecutiveErr int             `json:"consecutiveErrors,omitempty"`
	Detail         string          `json:"detail,omitempty"`    // full text of the last skip/failure
	KeySource      string          `json:"keySource,omitempty"` // which key path sealed the last object
	Database       string          `json:"database,omitempty"`  // sqlite path used (resolved default included)
}

// backupV2Decide returns whether to run now and why. Unchanged data inside
// the daily window never runs (zero network calls while idle).
func backupV2Decide(now time.Time, s backupV2Status, fingerprint string) (bool, string) {
	if s.LastSuccessAt.IsZero() {
		if !s.LastAttemptAt.IsZero() && now.Sub(s.LastAttemptAt) < backupV2MinInterval {
			return false, "retry_wait"
		}
		return true, "first_backup"
	}
	if now.Sub(s.LastAttemptAt) < backupV2MinInterval {
		return false, "min_interval"
	}
	if now.Sub(s.LastSuccessAt) >= backupV2ForcedEvery {
		return true, "forced_daily"
	}
	if fingerprint == s.Fingerprint {
		return false, "unchanged"
	}
	return true, "changed"
}

// backupV2NextRun is the earliest time a change can be picked up; unchanged
// data runs at the latest LastSuccessAt+24h.
func backupV2NextRun(s backupV2Status) time.Time {
	next := s.LastAttemptAt.Add(backupV2MinInterval)
	if !s.LastSuccessAt.IsZero() {
		if daily := s.LastSuccessAt.Add(backupV2ForcedEvery); daily.Before(next) {
			return daily
		}
	}
	return next
}

func readBackupV2Status(dir string) backupV2Status {
	var s backupV2Status
	if raw, e := os.ReadFile(filepath.Join(dir, backupV2StatusFile)); e == nil {
		_ = json.Unmarshal(raw, &s)
	}
	return s
}

func writeBackupV2Status(dir string, s backupV2Status) error {
	raw, e := json.MarshalIndent(s, "", "  ")
	if e != nil {
		return e
	}
	tmp := filepath.Join(dir, "."+backupV2StatusFile+".tmp")
	if e := os.WriteFile(tmp, raw, 0o600); e != nil {
		return e
	}
	return os.Rename(tmp, filepath.Join(dir, backupV2StatusFile))
}

// backupV2ObjectKey mirrors the Gate layout check.
func backupV2ObjectKey(device string, at time.Time, sum string) string {
	at = at.UTC()
	return "backups/" + device + "/" + at.Format("2006-01-02") + "/" + at.Format("150405") + "-" + sum + ".wbk"
}

func backupV2Parts(size int64) int {
	if size <= backupV2PartSize {
		return 1
	}
	return int((size + backupV2PartSize - 1) / backupV2PartSize)
}
