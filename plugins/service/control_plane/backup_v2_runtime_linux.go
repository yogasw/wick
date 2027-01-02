//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

// backupV2Gate is the subset of *nodeclient.Session used here (fake in tests).
type backupV2Gate interface {
	BackupV2PresignPut(context.Context, nodeclient.BackupV2PresignPutRequest) (nodeclient.BackupV2PresignPut, error)
	BackupV2Complete(context.Context, nodeclient.BackupV2CompleteRequest) (nodeclient.BackupV2Record, error)
	BackupV2PresignGet(context.Context, string) (nodeclient.BackupV2Get, error)
}

type backupV2Run struct {
	gate     backupV2Gate
	http     *http.Client
	keyring  backupV2Keyring
	device   string
	db       string // live wick DB, opened read-only
	stateDir string // status file + transient work dir
	exclude  []string
	now      func() time.Time
	force    bool
}

// backupV2Once runs one scheduled cycle. An unchanged DB inside the daily
// window returns before any network call.
func (r backupV2Run) once(ctx context.Context) (backupV2Status, error) {
	now := r.now().UTC()
	s := readBackupV2Status(r.stateDir)
	s.LastCheckAt = now
	fp, e := backupV2Fingerprint(r.db)
	if e != nil {
		s.State, s.Reason, s.Detail = "failed", "backup_v2_db_unreadable", "fingerprint "+r.db+": "+e.Error()
		_ = writeBackupV2Status(r.stateDir, s)
		return s, errors.New(s.Reason)
	}
	if run, why := backupV2Decide(now, s, fp); !run && !r.force {
		s.Reason = why
		if s.State != "failed" && s.State != "verified" { // skipped/disabled/running/empty
			s.State, s.Detail = "idle", ""
		}
		s.NextRunAt = backupV2NextRun(s)
		_ = writeBackupV2Status(r.stateDir, s)
		return s, nil
	}
	s.LastAttemptAt, s.State, s.Reason, s.Detail = now, "running", "", ""
	s.KeySource, s.Database = r.keyring.source, r.db
	_ = writeBackupV2Status(r.stateDir, s)
	rec, tables, plainSize, test, err := r.upload(ctx, now, s)
	if err != nil {
		s.State, s.Reason, s.Verified, s.Detail = "failed", backupV2Reason(err), false, err.Error()
		s.ConsecutiveErr++
	} else {
		s.State, s.Reason, s.Verified, s.ConsecutiveErr = "verified", "", true, 0
		s.LastSuccessAt, s.Fingerprint = now, fp
		s.Key, s.SHA256, s.Size, s.PlainSize, s.Tables = rec.Key, rec.SHA256, rec.Size, plainSize, tables
		s.RestoreTest, s.RestoreTestAt = test, now
	}
	s.NextRunAt = backupV2NextRun(s)
	_ = writeBackupV2Status(r.stateDir, s)
	return s, err
}

func backupV2Reason(e error) string {
	msg := e.Error()
	if i := strings.IndexAny(msg, ": "); i > 0 {
		msg = msg[:i]
	}
	if !strings.HasPrefix(msg, "backup_v2_") {
		return "backup_v2_failed"
	}
	return msg
}

func (r backupV2Run) upload(ctx context.Context, now time.Time, s backupV2Status) (nodeclient.BackupV2Record, []backupV2Table, int64, string, error) {
	var zero nodeclient.BackupV2Record
	work := filepath.Join(r.stateDir, "backup-v2-work")
	_ = os.RemoveAll(work)
	if e := os.Mkdir(work, 0o700); e != nil {
		return zero, nil, 0, "", fmt.Errorf("backup_v2_workdir: %w", e)
	}
	defer os.RemoveAll(work)
	out := filepath.Join(work, "export.db")
	heads := twoWayHeads(ctx, r.stateDir, r.device) // before the export: nothing after it is skipped
	tables, e := exportBackupV2(ctx, r.db, out, r.exclude)
	if e != nil {
		return zero, nil, 0, "", e
	}
	plain, e := os.ReadFile(out)
	if e != nil {
		return zero, nil, 0, "", fmt.Errorf("backup_v2_export_read: %w", e)
	}
	obj, e := packBackupV2(plain, r.keyring)
	plainSize := int64(len(plain))
	clear(plain)
	if e != nil {
		return zero, nil, 0, "", e
	}
	if len(obj) > backupV2MaxObject {
		return zero, nil, 0, "", errors.New("backup_v2_object_too_large")
	}
	// Local restore test: the object opens with the workspace key and is a valid DB.
	test := "local_ok"
	if e := backupV2CheckObject(obj, r.keyring, work); e != nil {
		return zero, nil, 0, "", e
	}
	sum := sha256.Sum256(obj)
	hexSum := hex.EncodeToString(sum[:])
	req := nodeclient.BackupV2PresignPutRequest{SHA256: hexSum, Size: int64(len(obj)), CreatedAt: now.UnixMilli()}
	if backupV2Parts(req.Size) > 1 {
		for off := 0; off < len(obj); off += backupV2PartSize {
			p := sha256.Sum256(obj[off:min(off+backupV2PartSize, len(obj))])
			req.PartSHA256 = append(req.PartSHA256, hex.EncodeToString(p[:]))
		}
	}
	put, e := r.gate.BackupV2PresignPut(ctx, req)
	if e != nil {
		return zero, nil, 0, "", fmt.Errorf("backup_v2_presign_failed: %w", e)
	}
	done := nodeclient.BackupV2CompleteRequest{Key: put.Key, SHA256: hexSum, Size: req.Size, UploadID: put.UploadID,
		Summary: nodeclient.BackupV2Summary{PlainSize: plainSize, Tables: tables, NextRunAt: now.Add(backupV2MinInterval).UnixMilli(), RestoreTest: test, Heads: heads}}
	if put.URL != "" {
		if _, e := r.put(ctx, put.URL, put.Headers, obj); e != nil {
			return zero, nil, 0, "", e
		}
	} else {
		if len(put.Parts) != len(req.PartSHA256) {
			return zero, nil, 0, "", errors.New("backup_v2_presign_parts_mismatch")
		}
		for i, p := range put.Parts {
			off := i * backupV2PartSize
			chunk := obj[off:min(off+backupV2PartSize, len(obj))]
			ps := sha256.Sum256(chunk)
			etag, e := r.put(ctx, p.URL, map[string]string{"x-amz-checksum-sha256": base64.StdEncoding.EncodeToString(ps[:])}, chunk)
			if e != nil {
				return zero, nil, 0, "", e
			}
			done.Parts = append(done.Parts, nodeclient.BackupV2Part{Number: p.Number, ETag: etag, SHA256: req.PartSHA256[i]})
		}
	}
	rec, e := r.gate.BackupV2Complete(ctx, done)
	if e != nil {
		return zero, nil, 0, "", fmt.Errorf("backup_v2_verify_failed: %w", e)
	}
	return rec, tables, plainSize, test, nil
}

func (r backupV2Run) put(ctx context.Context, target string, headers map[string]string, body []byte) (string, error) {
	u, e := url.Parse(target)
	if e != nil || u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost")) {
		return "", errors.New("backup_v2_presigned_url_invalid")
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPut, target, bytes.NewReader(body))
	if e != nil {
		return "", errors.New("backup_v2_presigned_url_invalid")
	}
	req.ContentLength = int64(len(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, e := r.http.Do(req)
	if e != nil {
		return "", errors.New("backup_v2_upload_transport")
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if res.StatusCode/100 != 2 {
		return "", fmt.Errorf("backup_v2_upload_status_%d", res.StatusCode)
	}
	return res.Header.Get("ETag"), nil
}

// backupV2CheckObject decrypts obj and runs quick_check on the result.
func backupV2CheckObject(obj []byte, k backupV2Keyring, work string) error {
	plain, e := unpackBackupV2(obj, k, backupV2MaxObject*8)
	if e != nil {
		return e
	}
	defer clear(plain)
	p := filepath.Join(work, "check.db")
	defer os.Remove(p)
	if e := os.WriteFile(p, plain, 0o600); e != nil {
		return errors.New("backup_v2_restore_test_write")
	}
	return sqliteQuickCheck(p)
}

func sqliteQuickCheck(p string) error {
	u := url.URL{Scheme: "file", Path: p, RawQuery: "mode=ro&_pragma=trusted_schema(0)"}
	db, e := sql.Open("sqlite", u.String())
	if e != nil {
		return errors.New("backup_v2_restore_test_open")
	}
	defer db.Close()
	var ok string
	if e := db.QueryRow(`PRAGMA quick_check`).Scan(&ok); e != nil || ok != "ok" {
		return errors.New("backup_v2_restore_test_failed")
	}
	return nil
}

// backupV2Restore downloads the latest verified backup (presigned GET),
// verifies its sha256 against the Gate record, decrypts it and writes the DB
// to target. target must not exist (never overwrites a DB, live or not).
func backupV2Restore(ctx context.Context, gate backupV2Gate, client *http.Client, k backupV2Keyring, key, target string) (nodeclient.BackupV2Get, error) {
	var got nodeclient.BackupV2Get
	if !filepath.IsAbs(target) {
		return got, errors.New("backup_v2_restore_target_required: pass an absolute --target path")
	}
	for _, p := range []string{target, target + "-wal", target + "-shm", target + "-journal"} {
		if _, e := os.Lstat(p); e == nil {
			return got, errors.New("backup_v2_restore_target_exists: refusing to overwrite " + p)
		}
	}
	got, e := gate.BackupV2PresignGet(ctx, key)
	if e != nil {
		return got, fmt.Errorf("backup_v2_presign_get_failed: %w", e)
	}
	if got.Size > backupV2MaxObject {
		return got, errors.New("backup_v2_object_too_large")
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, got.URL, nil)
	if e != nil {
		return got, errors.New("backup_v2_presigned_url_invalid")
	}
	res, e := client.Do(req)
	if e != nil {
		return got, errors.New("backup_v2_download_transport")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return got, fmt.Errorf("backup_v2_download_status_%d", res.StatusCode)
	}
	obj, e := io.ReadAll(io.LimitReader(res.Body, got.Size+1))
	if e != nil {
		return got, errors.New("backup_v2_download_transport")
	}
	sum := sha256.Sum256(obj)
	if int64(len(obj)) != got.Size || hex.EncodeToString(sum[:]) != got.SHA256 {
		return got, errors.New("backup_v2_sha256_mismatch: downloaded object does not match the verified record")
	}
	plain, e := unpackBackupV2(obj, k, backupV2MaxObject*8)
	if e != nil {
		return got, e
	}
	defer clear(plain)
	dir := filepath.Dir(target)
	tmp, e := os.CreateTemp(dir, ".restore-*.db")
	if e != nil {
		return got, errors.New("backup_v2_restore_write")
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	_, e = tmp.Write(plain)
	if e2 := tmp.Chmod(0o600); e == nil {
		e = e2
	}
	if e2 := tmp.Sync(); e == nil {
		e = e2
	}
	if e2 := tmp.Close(); e == nil {
		e = e2
	}
	if e != nil {
		return got, errors.New("backup_v2_restore_write")
	}
	if e := sqliteQuickCheck(tmpName); e != nil {
		return got, e
	}
	// Link fails if target appeared meanwhile: never replaces an existing file.
	if e := os.Link(tmpName, target); e != nil {
		return got, errors.New("backup_v2_restore_target_exists")
	}
	if len(got.Heads) > 0 {
		// Two-way anchor for the clone's first sync (see importTwoWayAnchor).
		if raw, e := json.Marshal(got.Heads); e == nil {
			_ = os.WriteFile(target+twoWayAnchorSuffix, raw, 0o600)
		}
	}
	return got, nil
}

// Defaults when no explicit value is stored: backup v2 on, legacy loop off.
func (c *pairingController) backupV2Enabled() bool { return backupV2On(c.cfg(cfgBackupV2)) }
func (c *pairingController) legacySyncOff() bool   { return legacySyncOffValue(c.cfg(cfgLegacySyncLoop)) }

const backupV2NotEnrolledGrace = 5 * time.Minute

func backupV2HTTPClient() *http.Client                 { return &http.Client{Timeout: 10 * time.Minute} }
func (c *pairingController) backupV2StatusDir() string { return strings.TrimSpace(c.cfg(cfgPairState)) }

// superviseBackupV2 checks once a minute. The decision reads only local file
// metadata; a network call happens only when a backup is due. Every skip and
// failure is written to the status file (never skipped silently).
func (c *pairingController) superviseBackupV2() {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			c.backupV2Tick()
		case <-c.backupV2WakeC():
			c.backupV2Intent()
		}
	}
}

// backupV2WakeC is signalled (coalesced) by a Gate wake; the supervisor then
// fetches one owner request (Backup now / Check status).
func (c *pairingController) backupV2WakeC() chan struct{} {
	c.backupV2WakeOnce.Do(func() { c.backupV2Wake = make(chan struct{}, 1) })
	return c.backupV2Wake
}

func (c *pairingController) signalBackupV2Wake() {
	select {
	case c.backupV2WakeC() <- struct{}{}:
	default:
	}
}

// backupV2Intent runs "node backup-v2 -intent": fetch the pending owner
// request, run once (force) or refresh the status, report to Gate.
func (c *pairingController) backupV2Intent() {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	c.mu.Lock()
	s := c.inspect(ctx)
	c.mu.Unlock()
	cancel()
	if !s.Enrolled || s.State == "" || s.Credential == "" {
		return // no device session: Gate keeps the request until the next wake
	}
	db, why := resolveBackupV2DB(c.cfg(cfgSQLitePath))
	args := []string{"backup-v2", "-intent", "-state", s.State, "-credential", s.Credential, "-db", db, "-exclude", c.cfg(cfgBackupV2Exclude)}
	if !c.backupV2Enabled() {
		noteBackupV2(s.State, "disabled", "backup_v2_disabled", cfgBackupV2+" is off")
		args = append(args, "-status-only")
	} else if why != "" {
		noteBackupV2(s.State, "skipped", why, "set "+cfgSQLitePath+" to the absolute path of the Wick SQLite database")
		args = append(args, "-status-only")
	}
	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	out := &tailBuffer{max: 4096}
	if err := runNode(ctx, args, out, nil, c.roots); err != nil {
		st := readBackupV2Status(s.State)
		st.LastCheckAt = time.Now().UTC()
		if st.State != "failed" {
			st.State, st.Reason = "failed", backupV2Reason(err)
		}
		st.Detail = strings.TrimSpace(err.Error() + " " + out.String())
		_ = writeBackupV2Status(s.State, st)
	}
}

// runBackupV2Intent is "node backup-v2 -intent".
func runBackupV2Intent(ctx context.Context, o nodeOptions, workspace, node string, session *nodeclient.Session, out io.Writer) error {
	req, e := session.BackupV2Intent(ctx)
	if e != nil {
		return fmt.Errorf("backup_v2_intent_fetch_failed: %w", e)
	}
	if req == nil {
		fmt.Fprintln(out, "Backup v2: no pending owner request")
		return nil
	}
	var runErr error
	if req.Intent == "backup_v2_run" && !o.backupStatusOnly {
		run := o
		run.backupIntent, run.backupForce = false, true
		runErr = runBackupV2Node(ctx, run, workspace, node, session, io.Discard)
	}
	if e := session.BackupV2Report(ctx, backupV2ReportFrom(*req, readBackupV2Status(o.state), runErr)); e != nil {
		return fmt.Errorf("backup_v2_report_failed: %w", e)
	}
	fmt.Fprintf(out, "Backup v2 request %s (%s) reported\n", req.ID, req.Intent)
	return runErr
}

// backupV2ReportFrom builds the owner report from the local status file.
func backupV2ReportFrom(req nodeclient.BackupV2Intent, st backupV2Status, runErr error) nodeclient.BackupV2Report {
	r := nodeclient.BackupV2Report{RequestID: req.ID, Intent: req.Intent, State: st.State, Reason: st.Reason, Detail: st.Detail, Verified: st.Verified, Size: st.Size}
	if !st.LastSuccessAt.IsZero() {
		r.LastSuccessAt = st.LastSuccessAt.UnixMilli()
	}
	if !st.LastCheckAt.IsZero() {
		r.LastCheckAt = st.LastCheckAt.UnixMilli()
	}
	if runErr != nil && r.State != "failed" {
		r.State, r.Reason, r.Verified = "failed", backupV2Reason(runErr), false
	}
	if runErr != nil && r.Detail == "" {
		r.Detail = runErr.Error()
	}
	if r.State == "" {
		r.State, r.Reason = "unknown", "backup_v2_status_missing"
	}
	if len(r.Detail) > 2000 {
		r.Detail = r.Detail[:2000]
	}
	return r
}

func (c *pairingController) backupV2Tick() {
	fallback := c.backupV2StatusDir()
	if fallback == "" {
		fallback, _, _ = c.pairPaths()
	}
	if !c.backupV2Enabled() {
		noteBackupV2(fallback, "disabled", "backup_v2_disabled", cfgBackupV2+" is off")
		return
	}
	db, why := resolveBackupV2DB(c.cfg(cfgSQLitePath))
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	c.mu.Lock()
	s := c.inspect(ctx)
	c.mu.Unlock()
	cancel()
	dir := s.State
	if dir == "" {
		dir = fallback
	}
	if s.Enrolled {
		c.backupV2NotEnrolledSince = time.Time{}
	}
	switch {
	case !s.Enrolled:
		// Transient right after a process start while pairing state loads:
		// retry next tick; report only when it persists past the grace.
		now := time.Now()
		if c.backupV2NotEnrolledSince.IsZero() {
			c.backupV2NotEnrolledSince = now
		}
		if now.Sub(c.backupV2NotEnrolledSince) < backupV2NotEnrolledGrace {
			return
		}
		noteBackupV2(dir, "skipped", "backup_v2_not_enrolled", "device is not enrolled with Gate")
		return
	case s.State == "":
		noteBackupV2(dir, "skipped", "backup_v2_state_missing", "device state directory is empty")
		return
	case why != "":
		noteBackupV2(dir, "skipped", why, "set "+cfgSQLitePath+" to the absolute path of the Wick SQLite database")
		return
	}
	fp, e := backupV2Fingerprint(db)
	if e != nil {
		noteBackupV2(dir, "failed", "backup_v2_db_unreadable", "fingerprint "+db+": "+e.Error())
		return
	}
	st := readBackupV2Status(s.State)
	if run, why := backupV2Decide(time.Now().UTC(), st, fp); !run {
		if st.State == "skipped" || st.State == "disabled" {
			noteBackupV2(s.State, "idle", why, "") // the earlier skip no longer applies
		}
		return
	}
	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Minute)
	out := &tailBuffer{max: 4096}
	err := runNode(ctx, []string{"backup-v2", "-state", s.State, "-credential", s.Credential, "-db", db,
		"-exclude", c.cfg(cfgBackupV2Exclude)}, out, nil, c.roots)
	cancel()
	if err != nil {
		st := readBackupV2Status(s.State)
		if st.State != "failed" {
			st.State, st.Reason = "failed", backupV2Reason(err)
		}
		st.LastCheckAt, st.Detail = time.Now().UTC(), strings.TrimSpace(err.Error()+" "+out.String())
		_ = writeBackupV2Status(s.State, st)
	}
}

// noteBackupV2 records a skip/failure reason. An unchanged reason is
// rewritten at most every 10 minutes (timestamp refresh) to keep writes low.
func noteBackupV2(dir, state, reason, detail string) {
	if dir == "" || !filepath.IsAbs(dir) {
		return
	}
	st := readBackupV2Status(dir)
	now := time.Now().UTC()
	if st.State == state && st.Reason == reason && st.Detail == detail && now.Sub(st.LastCheckAt) < 10*time.Minute {
		return
	}
	st.State, st.Reason, st.Detail, st.LastCheckAt = state, reason, detail, now
	_ = writeBackupV2Status(dir, st)
}

// tailBuffer keeps the last max bytes written (runNode output).
type tailBuffer struct {
	max int
	b   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = append([]byte(nil), t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}
func (t *tailBuffer) String() string { return strings.TrimSpace(string(t.b)) }

// resolveBackupV2DB returns the database path or a reason code. An empty
// sqlite_path falls back to the host Wick SQLite DB only when it is known
// for certain (DATABASE_URL or WICK_DATA_DIR pointing at a SQLite file).
func resolveBackupV2DB(configured string) (string, string) {
	if p := strings.TrimSpace(configured); p != "" {
		if !filepath.IsAbs(p) {
			return "", "sqlite_path_not_absolute"
		}
		return p, ""
	}
	if p := hostWickDBPath(); p != "" {
		return p, ""
	}
	return "", "sqlite_path_missing"
}

func hostWickDBPath() string {
	if u := strings.TrimSpace(os.Getenv("DATABASE_URL")); u != "" {
		u = strings.TrimPrefix(u, "file:")
		if i := strings.IndexByte(u, '?'); i >= 0 {
			u = u[:i]
		}
		if isSQLiteFile(u) {
			return u
		}
		return "" // PostgreSQL or unknown: not a reliable SQLite path
	}
	if d := strings.TrimSpace(os.Getenv("WICK_DATA_DIR")); filepath.IsAbs(d) {
		if p := filepath.Join(d, "wick.db"); isSQLiteFile(p) {
			return p
		}
	}
	return ""
}

func isSQLiteFile(p string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	f, e := os.Open(p)
	if e != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 16)
	n, _ := io.ReadFull(f, head)
	return n == 16 && string(head) == "SQLite format 3\x00"
}

// runBackupV2Node is the "node backup-v2" / "restore" entry after the device
// session is resumed (node_linux.go). The key comes from nodeBackupV2Keyring
// (backup_v2_key_linux.go), so a fresh process works.
func runBackupV2Node(ctx context.Context, o nodeOptions, workspace, node string, session *nodeclient.Session, out io.Writer) error {
	if o.backupIntent {
		return runBackupV2Intent(ctx, o, workspace, node, session, out)
	}
	k, e := nodeBackupV2Keyring(o, workspace, node)
	if e != nil {
		if !o.backupRestore && filepath.IsAbs(o.state) {
			st := readBackupV2Status(o.state)
			now := time.Now().UTC()
			st.State, st.Reason, st.Detail, st.Verified = "failed", backupV2Reason(e), e.Error(), false
			st.LastCheckAt, st.LastAttemptAt = now, now // retry_wait, not a retry every minute
			st.ConsecutiveErr++
			st.NextRunAt = backupV2NextRun(st)
			_ = writeBackupV2Status(o.state, st)
		}
		return e
	}
	if o.backupRestore {
		if !o.backupLatest && o.backupKey == "" {
			return errors.New("backup_v2_restore_usage: pass --latest or --key")
		}
		got, e := backupV2Restore(ctx, session, backupV2HTTPClient(), k, o.backupKey, o.backupTarget)
		if e != nil {
			return e
		}
		fmt.Fprintf(out, "Restored %s (%d bytes, sha256 %s) to %s with %s\n", got.Key, got.Size, got.SHA256, o.backupTarget, k.source)
		return nil
	}
	r := backupV2Run{gate: session, http: backupV2HTTPClient(), keyring: k, device: node, db: o.backupDB, stateDir: o.state,
		exclude: parseBackupV2Exclude(o.backupExclude), now: time.Now, force: o.backupForce}
	s, e := r.once(ctx)
	if e != nil {
		return e
	}
	fmt.Fprintf(out, "Backup v2 %s %s (key %s)\n", s.State, s.Reason, k.source)
	return nil
}
