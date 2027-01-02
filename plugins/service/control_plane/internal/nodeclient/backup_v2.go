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
	// Heads anchors two-way sync: device → last commit included in the snapshot.
	Heads map[string]string `json:"heads,omitempty"`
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
	Heads     map[string]string `json:"heads,omitempty"`
	URL       string            `json:"url"`
	ExpiresAt int64             `json:"expiresAt"`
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

// Two-way sync commits: pending/<device>/<sha>.wbk, then a Gate commit that
// moves the device head from parent to sha (compare-and-swap).

type ChangesPresignPut struct {
	Key       string            `json:"key"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt int64             `json:"expiresAt"`
}

type ChangesCommitRequest struct {
	SHA256  string        `json:"sha256"`
	Parent  string        `json:"parent"`
	Size    int64         `json:"size"`
	HLCFrom string        `json:"hlcFrom"`
	HLCTo   string        `json:"hlcTo"`
	Usage   *ChangesUsage `json:"usage,omitempty"`
}

type ChangesUsage struct {
	Day  string `json:"day"`
	Up   int64  `json:"up"`
	Down int64  `json:"down"`
}

// ChangesCommitResult: Head is the device head after the call. Rejected is
// true for a non-fast-forward (parent was not the head).
type ChangesCommitResult struct {
	Head     string `json:"head"`
	Rejected bool   `json:"-"`
}

type ChangesItem struct {
	Device string `json:"device"`
	SHA256 string `json:"sha256"`
	Parent string `json:"parent"`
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
	if out.URL == "" || out.Key == "" {
		return out, errors.New("invalid changes presign response")
	}
	return out, nil
}

// ChangesCommit returns Rejected with Gate's head on HTTP 409 non-fast-forward.
func (s *Session) ChangesCommit(ctx context.Context, in ChangesCommitRequest) (ChangesCommitResult, error) {
	var out struct {
		Head      string `json:"head"`
		Committed bool   `json:"committed"`
		Error     string `json:"error"`
	}
	if err := s.nodePost(ctx, "changes/commit", in, &out); err != nil {
		return ChangesCommitResult{}, err
	}
	if out.Error == "changes_non_fast_forward" {
		return ChangesCommitResult{Head: out.Head, Rejected: true}, nil
	}
	if !out.Committed || out.Head != in.SHA256 {
		return ChangesCommitResult{}, errors.New("changes commit was not accepted by Gate")
	}
	return ChangesCommitResult{Head: out.Head}, nil
}

func (s *Session) ChangesList(ctx context.Context, cursors map[string]string, usage *ChangesUsage) (ChangesList, error) {
	var out ChangesList
	err := s.nodePost(ctx, "changes/list", struct {
		Cursors map[string]string `json:"cursors"`
		Usage   *ChangesUsage     `json:"usage,omitempty"`
	}{cursors, usage}, &out)
	return out, err
}

// BackupV2Intent is one owner request (Backup now / Check status) delivered
// once after a Gate wake.
type BackupV2Intent struct {
	ID     string `json:"id"`
	Intent string `json:"intent"` // backup_v2_run | backup_v2_status | repair
	Force  bool   `json:"force"`
}

// BackupV2Report is the outcome shown on the owner's Backup v2 card.
type BackupV2Report struct {
	RequestID     string `json:"requestId,omitempty"`
	Intent        string `json:"intent,omitempty"`
	State         string `json:"state"`
	Reason        string `json:"reason,omitempty"`
	Detail        string `json:"detail,omitempty"`
	Verified      bool   `json:"verified"`
	Size          int64  `json:"size,omitempty"`
	LastSuccessAt int64  `json:"lastSuccessAt,omitempty"` // unix ms
	LastCheckAt   int64  `json:"lastCheckAt,omitempty"`   // unix ms
}

// BackupV2Intent returns the pending owner request, or nil when none.
func (s *Session) BackupV2Intent(ctx context.Context) (*BackupV2Intent, error) {
	var out struct {
		Request *BackupV2Intent `json:"request"`
	}
	if err := s.nodePost(ctx, "backup-v2/intent", struct{}{}, &out); err != nil {
		return nil, err
	}
	if out.Request != nil && (out.Request.ID == "" || (out.Request.Intent != "backup_v2_run" && out.Request.Intent != "backup_v2_status" && out.Request.Intent != "repair")) {
		return nil, errors.New("backup_v2_intent_invalid")
	}
	return out.Request, nil
}

// BackupV2Report sends the outcome of an owner request.
func (s *Session) BackupV2Report(ctx context.Context, r BackupV2Report) error {
	var out struct {
		OK bool `json:"ok"`
	}
	if err := s.nodePost(ctx, "backup-v2/report", r, &out); err != nil {
		return err
	}
	if !out.OK {
		return errors.New("backup_v2_report_not_accepted")
	}
	return nil
}
