package snapshotstream

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"time"
)

var ErrPublicationConflict = errors.New("streaming publication checkpoint conflict")

// PublicationAuthority rechecks live authorization. The supplied checks are
// not distributed atomic authorization: an eventual activation must recheck.
type PublicationAuthority func(context.Context, StreamGrant) error

// OpenImmutable resolves the exact signed StorageRef and digest in trusted immutable storage.
// It must honor cancellation and enforce transport time/size limits.
type OpenImmutable func(context.Context, ObjectManifest) (io.ReadCloser, error)

type PublicationIndex struct{ db *sql.DB }

func OpenPublicationIndex(ctx context.Context, db *sql.DB) (*PublicationIndex, error) {
	if db == nil {
		return nil, errors.New("stream publication index unavailable")
	}
	_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS main.wick_cp_stream_pub (
  workspace TEXT NOT NULL, dataset TEXT NOT NULL, sender TEXT NOT NULL, receiver TEXT NOT NULL,
  generation INTEGER NOT NULL, epoch INTEGER NOT NULL, proof_digest TEXT NOT NULL,
  PRIMARY KEY(workspace,dataset,sender,receiver)) WITHOUT ROWID`)
	if err != nil {
		return nil, err
	}
	return &PublicationIndex{db}, nil
}

// Publish verifies the signed receiver-specific manifest and hashes the entire
// immutable object before a monotonic local CAS. Exact repeats do not advance.
func (p *PublicationIndex) Publish(ctx context.Context, signingKey *ecdsa.PublicKey, policy DecodePolicy,
	grant StreamGrant, signature []byte, expected uint64, authorize PublicationAuthority, open OpenImmutable) (bool, error) {
	if p == nil || p.db == nil || authorize == nil || open == nil ||
		grant.Generation == 0 || expected != grant.ExpectedGeneration {
		return false, ErrPublicationConflict
	}
	if err := verifyGrant(time.Now(), signingKey, policy, grant, signature); err != nil {
		return false, err
	}
	if err := authorize(ctx, grant); err != nil {
		return false, err
	}
	manifest := ObjectManifest{StorageRef: grant.StorageRef, Format: grant.Format, Scope: grant.Scope, CipherBytes: grant.CipherBytes, Digest: grant.CipherSHA256}
	reader, err := open(ctx, manifest)
	if err != nil {
		return false, err
	}
	if reader == nil {
		return false, errors.New("immutable streaming object unavailable")
	}
	h := sha256.New()
	n, copyErr := io.Copy(h, io.LimitReader(cancelReader{ctx, reader}, grant.CipherBytes+1))
	closeErr := reader.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return false, err
	}
	if n != grant.CipherBytes || hex.EncodeToString(h.Sum(nil)) != grant.CipherSHA256 {
		return false, errors.New("immutable streaming object differs from signed metadata")
	}
	if err := authorize(ctx, grant); err != nil {
		return false, err
	}
	if err := verifyGrant(time.Now(), signingKey, policy, grant, signature); err != nil {
		return false, err
	}
	proof, err := digestGrant(grant)
	if err != nil {
		return false, err
	}
	stamp := hex.EncodeToString(proof[:])
	s := grant.Scope
	var updated uint64
	// Existing stream checkpoint is keyed by receiver; neither an old manifest
	// nor a higher epoch can reset ordering. Absent streams start at one.
	err = p.db.QueryRowContext(ctx, `INSERT INTO main.wick_cp_stream_pub(workspace,dataset,sender,receiver,generation,epoch,proof_digest)
 SELECT ?,?,?,?,?,?,? WHERE ?=0 OR EXISTS(SELECT 1 FROM main.wick_cp_stream_pub WHERE workspace=? AND dataset=? AND sender=? AND receiver=?)
 ON CONFLICT(workspace,dataset,sender,receiver) DO UPDATE SET generation=excluded.generation, epoch=excluded.epoch, proof_digest=excluded.proof_digest
 WHERE generation=? AND epoch<=excluded.epoch AND excluded.generation=generation+1
 RETURNING generation`, s.Workspace, s.Dataset, s.Sender, s.Receiver, grant.Generation, grant.KeyEpoch, stamp, expected, s.Workspace, s.Dataset, s.Sender, s.Receiver, expected).Scan(&updated)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	var last uint64
	var prior string
	err = p.db.QueryRowContext(ctx, `SELECT generation,proof_digest FROM main.wick_cp_stream_pub WHERE workspace=? AND dataset=? AND sender=? AND receiver=?`, s.Workspace, s.Dataset, s.Sender, s.Receiver).Scan(&last, &prior)
	if err == nil && last == grant.Generation && prior == stamp {
		return false, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	return false, ErrPublicationConflict
}
