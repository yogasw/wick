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
	"strconv"
	"strings"
	"time"
)

const streamGrantLifetime = 15 * time.Minute

// StreamGrant signs the exact ciphertext and version of the streaming format.
// It is intentionally incompatible with the bounded snapshot manifest.
type StreamGrant struct {
	Format             string `json:"format"`
	StorageRef         string `json:"storage_ref"`
	ExpectedGeneration uint64 `json:"expected_generation"`
	Scope              Scope  `json:"scope"`
	Generation         uint64 `json:"generation"`
	KeyEpoch           uint32 `json:"key_epoch"`
	CipherBytes        int64  `json:"cipher_bytes"`
	CipherSHA256       string `json:"cipher_sha256"`
	IssuedAt           int64  `json:"issued_at_unix"`
	ExpiresAt          int64  `json:"expires_at_unix"`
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

// ImmutableStorageRef is the canonical committed namespace, separate
// from all multipart attempt keys. The trusted publisher must promote to
// verified immutable storage; deriving a name does not promote an object.
func ImmutableStorageRef(grant StreamGrant) string {
	s := grant.Scope
	return strings.Join([]string{"wick-snapshot-stream-immutable", "v2", s.Workspace, s.Dataset, s.Sender, s.Receiver,
		strconv.FormatUint(grant.Generation, 10), strconv.FormatUint(uint64(grant.KeyEpoch), 10), grant.CipherSHA256}, "/")
}

func digestGrant(grant StreamGrant) ([32]byte, error) {
	s := grant.Scope
	for _, field := range []string{s.Workspace, s.Sender, s.Receiver, s.SnapshotID, s.Dataset, s.KeyID} {
		if !component.MatchString(field) {
			return [32]byte{}, errors.New("invalid streaming grant scope")
		}
	}
	if grant.Format != Format || grant.StorageRef != ImmutableStorageRef(grant) || grant.Generation == 0 ||
		grant.ExpectedGeneration != grant.Generation-1 || grant.Generation > (1<<53)-1 || grant.KeyEpoch == 0 || s.PlainBytes <= 0 ||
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
	return sha256.Sum256(append([]byte("wick/snapshot-stream-grant/v3\x00"), b...)), nil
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
	if authority == nil || authority.Curve != elliptic.P256() || authority.X == nil || authority.Y == nil ||
		!elliptic.P256().IsOnCurve(authority.X, authority.Y) || len(signature) == 0 || len(signature) > 80 ||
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
	m := ObjectManifest{StorageRef: grant.StorageRef, Format: grant.Format, Scope: grant.Scope, CipherBytes: grant.CipherBytes, Digest: grant.CipherSHA256}
	return c.RetrieveObject(ctx, stagingDir, src, grant.Scope, m)
}
