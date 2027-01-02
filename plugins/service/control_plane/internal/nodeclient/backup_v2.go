package nodeclient

import (
	"context"
	"errors"
	"regexp"
)

// Backup v2 Gate calls. Each reuses the device-proof, durable-sequence node
// transport (POST /v1/nodes/<id>/backup-v2/<action>). Gate returns presigned
// R2 URLs; the object bytes never pass through Gate.

var backupSHA256 = regexp.MustCompile(`^[a-f0-9]{64}$`)

type BackupV2Part struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256,omitempty"`
	ETag   string `json:"etag,omitempty"`
}

type BackupV2PresignPutRequest struct {
	SHA256     string   `json:"sha256"`
	Size       int64    `json:"size"`
	CreatedAt  int64    `json:"createdAt"` // unix ms, fixes the object key date/time
	PartSHA256 []string `json:"partSha256,omitempty"`
}

type BackupV2PresignPut struct {
	Key       string            `json:"key"`
	URL       string            `json:"url,omitempty"` // single PUT
	Headers   map[string]string `json:"headers,omitempty"`
	UploadID  string            `json:"uploadId,omitempty"` // multipart
	Parts     []BackupV2Part    `json:"parts,omitempty"`
	ExpiresAt int64             `json:"expiresAt"`
}

type BackupV2Summary struct {
	PlainSize   int64  `json:"plainSize"`
	Tables      any    `json:"tables"`
	NextRunAt   int64  `json:"nextRunAt,omitempty"`
	RestoreTest string `json:"restoreTest,omitempty"`
}

type BackupV2CompleteRequest struct {
	Key      string          `json:"key"`
	SHA256   string          `json:"sha256"`
	Size     int64           `json:"size"`
	UploadID string          `json:"uploadId,omitempty"`
	Parts    []BackupV2Part  `json:"parts,omitempty"`
	Summary  BackupV2Summary `json:"summary"`
}

type BackupV2Record struct {
	Key        string `json:"key"`
	SHA256     string `json:"sha256"`
	Size       int64  `json:"size"`
	VerifiedAt int64  `json:"verifiedAt"`
	Verified   bool   `json:"verified"`
}

type BackupV2Get struct {
	BackupV2Record
	URL       string `json:"url"`
	ExpiresAt int64  `json:"expiresAt"`
}

func (s *Session) BackupV2PresignPut(ctx context.Context, in BackupV2PresignPutRequest) (BackupV2PresignPut, error) {
	var out BackupV2PresignPut
	if !backupSHA256.MatchString(in.SHA256) || in.Size <= 0 {
		return out, errors.New("invalid backup v2 presign request")
	}
	if err := s.nodePost(ctx, "backup-v2/presign-put", in, &out); err != nil {
		return out, err
	}
	if out.Key == "" || (out.URL == "") == (len(out.Parts) == 0) {
		return out, errors.New("invalid backup v2 presign response")
	}
	return out, nil
}

func (s *Session) BackupV2Complete(ctx context.Context, in BackupV2CompleteRequest) (BackupV2Record, error) {
	var out struct {
		Backup BackupV2Record `json:"backup"`
	}
	if err := s.nodePost(ctx, "backup-v2/complete", in, &out); err != nil {
		return BackupV2Record{}, err
	}
	if out.Backup.Key != in.Key || out.Backup.SHA256 != in.SHA256 || out.Backup.Size != in.Size || !out.Backup.Verified {
		return BackupV2Record{}, errors.New("backup v2 completion was not verified by Gate")
	}
	return out.Backup, nil
}

// BackupV2PresignGet returns a presigned GET for the latest verified backup
// of this device (key empty) or for the named key.
func (s *Session) BackupV2PresignGet(ctx context.Context, key string) (BackupV2Get, error) {
	var out BackupV2Get
	if err := s.nodePost(ctx, "backup-v2/presign-get", struct {
		Key string `json:"key,omitempty"`
	}{key}, &out); err != nil {
		return out, err
	}
	if out.URL == "" || !backupSHA256.MatchString(out.SHA256) || out.Size <= 0 {
		return out, errors.New("invalid backup v2 download response")
	}
	return out, nil
}

// Two-way sync change batches (changes/<device>/<seq>.wbk).

type ChangesPresignPut struct {
	Seq       uint64            `json:"seq"`
	Key       string            `json:"key"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt int64             `json:"expiresAt"`
}

type ChangesItem struct {
	Device string `json:"device"`
	Seq    uint64 `json:"seq"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	URL    string `json:"url"`
}

type ChangesList struct {
	Items  []ChangesItem `json:"items"`
	Resync []string      `json:"resync"`
	More   bool          `json:"more"`
}

func (s *Session) ChangesPresignPut(ctx context.Context, sha256 string, size int64) (ChangesPresignPut, error) {
	var out ChangesPresignPut
	if !backupSHA256.MatchString(sha256) || size <= 0 {
		return out, errors.New("invalid changes presign request")
	}
	if err := s.nodePost(ctx, "changes/presign-put", struct {
		SHA256 string `json:"sha256"`
		Size   int64  `json:"size"`
	}{sha256, size}, &out); err != nil {
		return out, err
	}
	if out.Seq == 0 || out.URL == "" || out.Key == "" {
		return out, errors.New("invalid changes presign response")
	}
	return out, nil
}

func (s *Session) ChangesComplete(ctx context.Context, seq uint64, key, sha256 string, size int64) error {
	var out struct {
		Seq       uint64 `json:"seq"`
		Committed bool   `json:"committed"`
	}
	if err := s.nodePost(ctx, "changes/complete", struct {
		Seq    uint64 `json:"seq"`
		Key    string `json:"key"`
		SHA256 string `json:"sha256"`
		Size   int64  `json:"size"`
	}{seq, key, sha256, size}, &out); err != nil {
		return err
	}
	if out.Seq != seq || !out.Committed {
		return errors.New("changes batch was not committed by Gate")
	}
	return nil
}

func (s *Session) ChangesList(ctx context.Context, cursors map[string]uint64) (ChangesList, error) {
	var out ChangesList
	err := s.nodePost(ctx, "changes/list", struct {
		Cursors map[string]uint64 `json:"cursors"`
	}{cursors}, &out)
	return out, err
}
