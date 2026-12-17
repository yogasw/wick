package snapshotstream

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"
)

const streamGrantLifetime = 15 * time.Minute

// StreamGrant signs the exact ciphertext and version of the streaming format.
// It is intentionally incompatible with the bounded snapshot manifest.
type StreamGrant struct {
	Scope        Scope  `json:"scope"`
	Generation   uint64 `json:"generation"`
	KeyEpoch     uint32 `json:"key_epoch"`
	CipherBytes  int64  `json:"cipher_bytes"`
	CipherSHA256 string `json:"cipher_sha256"`
	IssuedAt     int64  `json:"issued_at_unix"`
	ExpiresAt    int64  `json:"expires_at_unix"`
}

// DecodePolicy must be obtained from trusted current authorization state, not
// from the incoming grant. It includes a checkpoint-derived minimum.
type DecodePolicy struct {
	Workspace     string
	Dataset       string
	Sender        string
	Receiver      string
	KeyID         string
	MinGeneration uint64
	MinKeyEpoch   uint32
}

func digestGrant(grant StreamGrant) ([32]byte, error) {
	s := grant.Scope
	for _, field := range []string{s.Workspace, s.Sender, s.Receiver, s.SnapshotID, s.Dataset, s.KeyID} {
		if !component.MatchString(field) {
			return [32]byte{}, errors.New("invalid streaming grant scope")
		}
	}
	if grant.Generation == 0 || grant.KeyEpoch == 0 || s.PlainBytes <= 0 ||
		s.PlainBytes > MaxSnapshotBytes || grant.CipherBytes <= s.PlainBytes ||
		grant.CipherBytes > s.PlainBytes+s.PlainBytes/50+1024 ||
		grant.IssuedAt <= 0 || grant.ExpiresAt <= grant.IssuedAt ||
		grant.ExpiresAt-grant.IssuedAt > int64(streamGrantLifetime/time.Second) {
		return [32]byte{}, errors.New("invalid streaming grant limits")
	}
	sum, err := hex.DecodeString(grant.CipherSHA256)
	if err != nil || len(sum) != sha256.Size || hex.EncodeToString(sum) != grant.CipherSHA256 {
		return [32]byte{}, errors.New("invalid streaming digest")
	}
	b, err := json.Marshal(grant)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(append([]byte("wick/snapshot-stream-grant/v1\x00"), b...)), nil
}

func SignGrant(authority *ecdsa.PrivateKey, grant StreamGrant) ([]byte, error) {
	if authority == nil || authority.Curve != elliptic.P256() {
		return nil, errors.New("streaming grants require a P-256 authority key")
	}
	digest, err := digestGrant(grant)
	if err != nil {
		return nil, err
	}
	return ecdsa.SignASN1(rand.Reader, authority, digest[:])
}

func verifyGrant(now time.Time, authority *ecdsa.PublicKey, policy DecodePolicy, grant StreamGrant, signature []byte) error {
	s := grant.Scope
	if authority == nil || authority.Curve != elliptic.P256() ||
		s.Workspace != policy.Workspace || s.Dataset != policy.Dataset || s.Sender != policy.Sender ||
		s.Receiver != policy.Receiver || s.KeyID != policy.KeyID ||
		policy.MinGeneration == 0 || policy.MinKeyEpoch == 0 ||
		grant.Generation < policy.MinGeneration || grant.KeyEpoch < policy.MinKeyEpoch {
		return errors.New("streaming grant is outside authorized receiver scope")
	}
	digest, err := digestGrant(grant)
	if err != nil {
		return err
	}
	if now.Unix() < grant.IssuedAt || now.Unix() >= grant.ExpiresAt ||
		!ecdsa.VerifyASN1(authority, digest[:], signature) {
		return errors.New("invalid or expired streaming grant signature")
	}
	return nil
}

type byteCounter struct{ total int64 }

func (b *byteCounter) Write(p []byte) (int, error) {
	b.total += int64(len(p))
	return len(p), nil
}

// DecodeApprovedToStaging verifies an exact immutable ciphertext before
// returning the staging path. It does not advance the durable checkpoint or
// publish a database; the restore runner must do that atomically after schema
// and integrity checks.
func (c *Codec) DecodeApprovedToStaging(
	ctx context.Context, now time.Time, stagingDir string, authority *ecdsa.PublicKey,
	policy DecodePolicy, src io.Reader, grant StreamGrant, signature []byte,
) (string, error) {
	if err := verifyGrant(now, authority, policy, grant, signature); err != nil {
		return "", err
	}
	digest := sha256.New()
	var counter byteCounter
	limited := io.LimitReader(src, grant.CipherBytes+1)
	input := io.TeeReader(limited, io.MultiWriter(digest, &counter))
	path, err := c.DecodeToStaging(ctx, stagingDir, input, grant.Scope)
	if err != nil {
		return "", err
	}
	if counter.total != grant.CipherBytes || hex.EncodeToString(digest.Sum(nil)) != grant.CipherSHA256 {
		return "", errors.Join(errors.New("staged stream does not match the signed ciphertext"), os.Remove(path))
	}
	return path, nil
}
