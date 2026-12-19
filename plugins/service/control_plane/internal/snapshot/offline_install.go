package snapshot

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"

	_ "github.com/glebarez/go-sqlite"
)

var (
	ErrOfflineRestoreDenied      = errors.New("offline snapshot restore not authorized")
	ErrOfflineRestoreStructure   = errors.New("offline snapshot structure verification failed")
	ErrOfflineRestoreDestination = errors.New("offline snapshot destination unavailable")
)

// OfflineRestoreRequest is trusted destination context. ExpectedSchema comes
// from a separately approved schema, never from the quarantined artifact.
type OfflineRestoreRequest struct {
	Scope          Scope
	EnvelopeDigest string
	ExpectedSchema string
	Destination    string
	Scratch        string
}

// OfflineRestoreAuthorizer must check a verified quarantined manifest, the
// exact scope/digest and the isolated destination, against current policy.
type OfflineRestoreAuthorizer func(context.Context, OfflineRestoreRequest) error

// InstallOfflineSnapshot authenticates and verifies an approved quarantined
// envelope and publishes the file without replacing any existing path.
// The destination's parent must not exist and is created exclusively. Its
// parent must be a trusted operator directory.
// This function does not start a service or change existing settings.
func InstallOfflineSnapshot(ctx context.Context, key, envelope []byte, req OfflineRestoreRequest, authorize OfflineRestoreAuthorizer) (retErr error) {
	if authorize == nil || !filepath.IsAbs(req.Destination) || filepath.Clean(req.Destination) != req.Destination ||
		!offlineDigestValid(req.EnvelopeDigest) || !offlineDigestValid(req.ExpectedSchema) || len(envelope) > maxEnvelope {
		return ErrOfflineRestoreDenied
	}
	envelope = append([]byte(nil), envelope...)
	if Digest(envelope) != req.EnvelopeDigest || authorize(ctx, req) != nil {
		return ErrOfflineRestoreDenied
	}
	if !offlineDestinationClear(req.Destination) || !filepath.IsAbs(req.Scratch) {
		return ErrOfflineRestoreDestination
	}
	parent := filepath.Dir(req.Destination)
	outer := filepath.Dir(parent)
	actual, err := filepath.EvalSymlinks(outer)
	if err != nil || actual != outer || parent == outer {
		return ErrOfflineRestoreDestination
	}

	image, err := Open(key, req.Scope, envelope)
	if err != nil {
		return ErrOfflineRestoreStructure
	}
	defer clear(image)
	scratch, err := os.MkdirTemp(req.Scratch, "wick-offline-verify-")
	if err != nil {
		return ErrOfflineRestoreDestination
	}
	defer func() {
		if os.RemoveAll(scratch) != nil {
			retErr = errors.Join(retErr, ErrOfflineRestoreDestination)
		}
	}()
	if verifyMemoryScratch(scratch) != nil {
		return ErrOfflineRestoreDestination
	}
	verification := filepath.Join(scratch, "verify.sqlite")
	if os.WriteFile(verification, image, 0600) != nil {
		return ErrOfflineRestoreDestination
	}
	if err := verifyOfflineSQLite(ctx, verification, req.ExpectedSchema); err != nil {
		return err
	}
	if os.RemoveAll(scratch) != nil {
		return ErrOfflineRestoreDestination
	}
	if ctx.Err() != nil || authorize(ctx, req) != nil {
		return ErrOfflineRestoreDenied
	}
	outerDir, err := os.Open(outer)
	if err != nil {
		return ErrOfflineRestoreDestination
	}
	defer outerDir.Close()
	if os.Mkdir(parent, 0700) != nil {
		return ErrOfflineRestoreDestination
	}
	defer func() {
		if retErr != nil {
			if os.Remove(parent) != nil || outerDir.Sync() != nil {
				retErr = errors.Join(retErr, ErrOfflineRestoreDestination)
			}
		}
	}()

	dir, err := os.Open(parent)
	if err != nil {
		return ErrOfflineRestoreDestination
	}
	defer dir.Close()
	temp, err := os.CreateTemp(parent, ".wick-offline-restore-*")
	if err != nil {
		return ErrOfflineRestoreDestination
	}
	defer func() {
		if err := os.Remove(temp.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
			retErr = errors.Join(retErr, ErrOfflineRestoreDestination)
		}
	}()
	_, writeErr := temp.Write(image)
	syncErr := temp.Sync()
	closeErr := temp.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		return ErrOfflineRestoreDestination
	}
	if ctx.Err() != nil || authorize(ctx, req) != nil {
		return ErrOfflineRestoreDenied
	}
	// Link is atomic and fails if a file or symlink appeared concurrently.
	if !offlineDestinationClear(req.Destination) || os.Link(temp.Name(), req.Destination) != nil {
		return ErrOfflineRestoreDestination
	}
	if os.Remove(temp.Name()) != nil || dir.Sync() != nil || outerDir.Sync() != nil {
		// Do not claim installation succeeded if publication was not durable.
		_ = os.Remove(req.Destination)
		_ = dir.Sync()
		return ErrOfflineRestoreDestination
	}
	return nil
}

func offlineDestinationClear(path string) bool {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

func offlineDigestValid(d string) bool {
	b, err := hex.DecodeString(d)
	return err == nil && len(b) == 32 && hex.EncodeToString(b) == d
}

func verifyOfflineSQLite(ctx context.Context, path, wantSchema string) error {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path),
		RawQuery: "mode=ro&immutable=1&_pragma=trusted_schema(0)&_pragma=query_only(1)&_pragma=temp_store(2)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return ErrOfflineRestoreStructure
	}
	defer db.Close()
	got, err := OfflineSchemaDigest(ctx, db)
	if err != nil || got != wantSchema {
		return ErrOfflineRestoreStructure
	}
	rows, err := db.QueryContext(ctx, "PRAGMA main.integrity_check")
	if err != nil {
		return ErrOfflineRestoreStructure
	}
	defer rows.Close()
	var result string
	if !rows.Next() || rows.Scan(&result) != nil || result != "ok" || rows.Next() || rows.Err() != nil {
		return ErrOfflineRestoreStructure
	}
	rows.Close()
	fk, err := db.QueryContext(ctx, "PRAGMA main.foreign_key_check")
	if err != nil {
		return ErrOfflineRestoreStructure
	}
	defer fk.Close()
	if fk.Next() || fk.Err() != nil {
		return ErrOfflineRestoreStructure
	}
	return nil
}

// OfflineSchemaDigest fingerprints the complete persistent SQLite catalog.
// Compute the expected digest separately on the trusted clean schema.
func OfflineSchemaDigest(ctx context.Context, db *sql.DB) (string, error) {
	rows, err := db.QueryContext(ctx, `SELECT type,name,tbl_name,coalesce(sql,'') FROM main.sqlite_schema
  ORDER BY type COLLATE BINARY,name COLLATE BINARY,tbl_name COLLATE BINARY`)
	if err != nil {
		return "", ErrOfflineRestoreStructure
	}
	defer rows.Close()
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	for rows.Next() {
		var record [4]string
		if err := rows.Scan(&record[0], &record[1], &record[2], &record[3]); err != nil || enc.Encode(record) != nil {
			return "", ErrOfflineRestoreStructure
		}
	}
	if rows.Err() != nil {
		return "", ErrOfflineRestoreStructure
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
