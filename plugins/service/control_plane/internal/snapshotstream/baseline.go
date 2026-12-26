package snapshotstream

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

const baselineHeaderBytes = 4096

// BaselineIntent must be supplied by current authenticated local policy,
// independently of the spool. The first baseline has Generation 1.
type BaselineIntent struct {
	Scope       Scope
	Generation  uint64
	KeyEpoch    uint32
	GraphID     string `json:"GraphID,omitempty"`
	PolicyEpoch uint64 `json:"PolicyEpoch,omitempty"`
}

type baselineHeader struct {
	Intent   BaselineIntent
	Manifest ObjectManifest
}

// BaselineTransport sends exact ciphertext through a private authorized
// transport. It returns the authority's signed immutable publication grant;
// a staging attempt reference alone is not an acknowledgement. Implementations
// must reconcile retries by the same canonical immutable identity, not reseal.
type BaselineTransport func(context.Context, BaselineIntent, ObjectManifest, io.Reader) (StreamGrant, []byte, error)

// PrepareBaseline seals a consistent plaintext stream into a ciphertext-only
// spool. It atomically installs the finished file without replacing any prior
// candidate. Keep the file and original intent when a send outcome is uncertain.
// The service provisions a private durable directory, quota and orphan cleanup.
func (c *Codec) PrepareBaseline(ctx context.Context, path string, plaintext io.Reader, intent BaselineIntent) error {
	if plaintext == nil || !validBaseline(intent) {
		return errors.New("invalid streaming baseline input")
	}
	if _, err := c.aad(intent.Scope); err != nil {
		return err
	}
	dir, err := baselineDir(path)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return errors.New("baseline spool path is already used or unavailable")
	}
	tmp, err := os.CreateTemp(dir, ".baseline-sealing-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err := tmp.Seek(baselineHeaderBytes, io.SeekStart); err != nil {
		return err
	}
	meter := &byteMeter{remain: ciphertextBudget(intent.Scope.PlainBytes), digest: sha256.New(), dst: tmp}
	if err := c.Seal(ctx, meter, plaintext, intent.Scope); err != nil {
		return err
	}
	h := baselineHeader{Intent: intent, Manifest: ObjectManifest{Format: Format, Scope: intent.Scope,
		CipherBytes: meter.count, Digest: hex.EncodeToString(meter.digest.Sum(nil))}}
	header, err := json.Marshal(h)
	if err != nil {
		return err
	}
	if len(header) >= baselineHeaderBytes {
		return errors.New("streaming baseline header is too large")
	}
	header = append(header, make([]byte, baselineHeaderBytes-len(header))...)
	if _, err := tmp.WriteAt(header, 0); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		return err
	}
	// If syncing the parent fails, do not remove or overwrite a candidate
	// that may already exist durably. The caller can inspect and retry it.
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func validBaseline(i BaselineIntent) bool {
	graphOK := (i.GraphID == "" && i.PolicyEpoch == 0) || (validChunkDigest(i.GraphID) && i.PolicyEpoch > 0 && i.PolicyEpoch <= (1<<53)-1)
	return graphOK && i.Generation != 0 && i.Generation <= (1<<53)-1 && i.KeyEpoch != 0 &&
		i.Scope.PlainBytes > 0 && i.Scope.PlainBytes <= MaxSnapshotBytes
}

func baselineDir(path string) (string, error) {
	dir := filepath.Dir(path)
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == dir {
		return "", errors.New("baseline spool requires an absolute clean path")
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || dir != resolved {
		return "", errors.New("baseline spool directory must not use a symlink")
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return "", errors.New("baseline spool requires a private 0700 directory")
	}
	return dir, nil
}

// SendBaseline reopens the durable spool after a failure or restart. It checks
// the hash and exact length before transmitting (bounded I/O, not a complete
// buffer), then validates the authority-signed receipt against the same scope,
// ciphertext and epoch and rechecks live policy. It never deletes the spool
// or advances a local cursor. Callers must serialize the scope and atomically
// checkpoint the acknowledgement before their independently controlled cleanup.
func SendBaseline(ctx context.Context, path string, intent BaselineIntent, authorize func(context.Context, BaselineIntent) error,
	transport BaselineTransport, authority *ecdsa.PublicKey, now func() time.Time) (StreamGrant, error) {
	deny := StreamGrant{}
	if !validBaseline(intent) || authorize == nil || transport == nil || authority == nil || now == nil {
		return deny, errors.New("invalid streaming baseline dependencies")
	}
	if _, err := baselineDir(path); err != nil {
		return deny, err
	}
	if err := ctx.Err(); err != nil {
		return deny, err
	}
	if err := authorize(ctx, intent); err != nil {
		return deny, err
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
		return deny, errors.New("baseline spool is not a private regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return deny, err
	}
	defer f.Close()
	fst, err := f.Stat()
	if err != nil || !os.SameFile(st, fst) {
		return deny, errors.New("baseline spool changed during open")
	}
	header := make([]byte, baselineHeaderBytes)
	if _, err := io.ReadFull(f, header); err != nil {
		return deny, err
	}
	var saved baselineHeader
	if err := json.Unmarshal(bytes.TrimRight(header, "\x00"), &saved); err != nil {
		return deny, err
	}
	m := saved.Manifest
	if saved.Intent != intent || m.Scope != intent.Scope || m.Format != Format || m.StorageRef != "" ||
		m.CipherBytes <= intent.Scope.PlainBytes || m.CipherBytes > ciphertextBudget(intent.Scope.PlainBytes) ||
		fst.Size() != baselineHeaderBytes+m.CipherBytes {
		return deny, errors.New("baseline spool outside authorized manifest")
	}
	src := io.NewSectionReader(f, baselineHeaderBytes, m.CipherBytes)
	h := sha256.New()
	n, err := io.Copy(h, cancelReader{ctx, src})
	if err != nil {
		return deny, err
	}
	if n != m.CipherBytes || hex.EncodeToString(h.Sum(nil)) != m.Digest {
		return deny, errors.New("baseline spool digest mismatch")
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return deny, err
	}
	if err := authorize(ctx, intent); err != nil {
		return deny, err
	}
	rd := &io.LimitedReader{R: cancelReader{ctx, src}, N: m.CipherBytes}
	gr, sig, err := transport(ctx, intent, m, rd)
	if err != nil {
		return deny, err
	}
	// A fully verified existing immutable receipt can acknowledge this exact
	// spool without reupload. Partial uploads never qualify.
	if (rd.N != 0 && rd.N != m.CipherBytes) || gr.Scope != intent.Scope || gr.Generation != intent.Generation ||
		gr.KeyEpoch != intent.KeyEpoch || gr.CipherBytes != m.CipherBytes || gr.CipherSHA256 != m.Digest {
		return deny, errors.New("baseline acknowledgement does not match uploaded stream")
	}
	policy := DecodePolicy{Workspace: intent.Scope.Workspace, Dataset: intent.Scope.Dataset, Sender: intent.Scope.Sender,
		Receiver: intent.Scope.Receiver, KeyID: intent.Scope.KeyID, MinGeneration: intent.Generation, MinKeyEpoch: intent.KeyEpoch}
	if err := verifyGrant(now(), authority, policy, gr, sig); err != nil {
		return deny, err
	}
	if err := ctx.Err(); err != nil {
		return deny, err
	}
	if err := authorize(ctx, intent); err != nil {
		return deny, err
	}
	return gr, nil
}
