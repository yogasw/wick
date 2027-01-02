//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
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
		s.State, s.Reason = "failed", "backup_v2_db_unreadable"
		_ = writeBackupV2Status(r.stateDir, s)
		return s, errors.New(s.Reason)
	}
	if run, why := backupV2Decide(now, s, fp); !run && !r.force {
		s.Reason = why
		if s.State == "" || s.State == "running" {
			s.State = "idle"
		}
		s.NextRunAt = backupV2NextRun(s)
		_ = writeBackupV2Status(r.stateDir, s)
		return s, nil
	}
	s.LastAttemptAt, s.State, s.Reason = now, "running", ""
	_ = writeBackupV2Status(r.stateDir, s)
	rec, tables, plainSize, test, err := r.upload(ctx, now, s)
	if err != nil {
		s.State, s.Reason, s.Verified = "failed", backupV2Reason(err), false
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
		Summary: nodeclient.BackupV2Summary{PlainSize: plainSize, Tables: tables, NextRunAt: now.Add(backupV2MinInterval).UnixMilli(), RestoreTest: test}}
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
	return got, nil
}

func (c *pairingController) backupV2Enabled() bool     { return c.cfg(cfgBackupV2) == "true" }
func (c *pairingController) legacySyncOff() bool       { return c.cfg(cfgLegacySyncLoop) == "false" }
func backupV2HTTPClient() *http.Client                 { return &http.Client{Timeout: 10 * time.Minute} }
func (c *pairingController) backupV2StatusDir() string { return strings.TrimSpace(c.cfg(cfgPairState)) }

// superviseBackupV2 checks once a minute. The decision reads only local file
// metadata; a network call happens only when a backup is due.
func (c *pairingController) superviseBackupV2() {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	lastPull := time.Time{}
	for range t.C {
		c.twoWayTick(&lastPull)
		if !c.backupV2Enabled() {
			continue
		}
		db := strings.TrimSpace(c.cfg(cfgSQLitePath))
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		c.mu.Lock()
		s := c.inspect(ctx)
		c.mu.Unlock()
		cancel()
		if !s.Enrolled || s.State == "" || !filepath.IsAbs(db) {
			continue
		}
		fp, e := backupV2Fingerprint(db)
		if e != nil {
			continue
		}
		if run, _ := backupV2Decide(time.Now().UTC(), readBackupV2Status(s.State), fp); !run {
			continue
		}
		ctx, cancel = context.WithTimeout(context.Background(), 20*time.Minute)
		_ = runNode(ctx, []string{"backup-v2", "-state", s.State, "-credential", s.Credential, "-db", db,
			"-exclude", c.cfg(cfgBackupV2Exclude)}, io.Discard, nil, c.roots)
		cancel()
	}
}

// runBackupV2Node is the "node backup-v2" / "restore" entry after the device
// session is resumed (node_linux.go).
func runBackupV2Node(ctx context.Context, o nodeOptions, node string, session *nodeclient.Session, out io.Writer) error {
	k, e := workspaceBackupKeyring()
	if e != nil {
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
		fmt.Fprintf(out, "Restored %s (%d bytes, sha256 %s) to %s\n", got.Key, got.Size, got.SHA256, o.backupTarget)
		return nil
	}
	r := backupV2Run{gate: session, http: backupV2HTTPClient(), keyring: k, device: node, db: o.backupDB, stateDir: o.state,
		exclude: parseBackupV2Exclude(o.backupExclude), now: time.Now, force: o.backupForce}
	s, e := r.once(ctx)
	if e != nil {
		return e
	}
	fmt.Fprintf(out, "Backup v2 %s %s\n", s.State, s.Reason)
	return nil
}

// twoWayTick runs one capture (+ pull every 5 minutes) when two_way_sync is on.
func (c *pairingController) twoWayTick(lastPull *time.Time) {
	if c.cfg(cfgTwoWaySync) != "true" {
		return
	}
	db := strings.TrimSpace(c.cfg(cfgSQLitePath))
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	c.mu.Lock()
	s := c.inspect(ctx)
	c.mu.Unlock()
	cancel()
	if !s.Enrolled || s.State == "" || !filepath.IsAbs(db) {
		return
	}
	pull := time.Since(*lastPull) >= 5*time.Minute
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if runNode(ctx, []string{"changes-sync", "-state", s.State, "-credential", s.Credential, "-db", db,
		"-exclude", c.cfg(cfgBackupV2Exclude), "-modes", c.cfg(cfgTwoWayModes), fmt.Sprintf("-pull=%v", pull)}, io.Discard, nil, c.roots) == nil && pull {
		*lastPull = time.Now()
	}
}
