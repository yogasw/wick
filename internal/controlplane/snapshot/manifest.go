package snapshot

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

const maxGrantValidity = 15 * time.Minute

// Manifest is permission to stage an exact immutable snapshot for one receiver.
// It carries no encryption key. It must be signed by the trusted data-sharing
// authority (not by any node merely because that node holds a dataset key).
type Manifest struct {
	Scope     Scope  `json:"scope"`
	Receiver  string `json:"receiver"`
	Digest    string `json:"digest"`
	IssuedAt  int64  `json:"issued_at_unix"`
	ExpiresAt int64  `json:"expires_at_unix"`
}

// ReceiverPolicy is obtained out of band from the receiver's verified
// enrollment and grant state. It must never be derived from untrusted manifest
// fields. The caller is responsible for checking current revocation.
type ReceiverPolicy struct {
	Workspace     string
	Dataset       string
	SourceNode    string
	Receiver      string
	MinGeneration uint64
	MinKeyVersion uint32
}

func manifestDigest(manifest Manifest) ([32]byte, error) {
	if _, err := associatedData(manifest.Scope); err != nil {
		return [32]byte{}, err
	}
	if !validIdentifier(manifest.Receiver) || len(manifest.Digest) != sha256.Size*2 {
		return [32]byte{}, errors.New("invalid snapshot manifest metadata")
	}
	digest, err := hex.DecodeString(manifest.Digest)
	if err != nil || hex.EncodeToString(digest) != manifest.Digest {
		return [32]byte{}, errors.New("invalid snapshot digest")
	}
	if manifest.IssuedAt <= 0 || manifest.ExpiresAt <= manifest.IssuedAt ||
		manifest.ExpiresAt-manifest.IssuedAt > int64(maxGrantValidity/time.Second) {
		return [32]byte{}, errors.New("invalid snapshot manifest lifetime")
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(append([]byte("wick-snapshot-grant-v1\x00"), encoded...)), nil
}

func SignManifest(authority *ecdsa.PrivateKey, manifest Manifest) ([]byte, error) {
	if authority == nil || authority.Curve != elliptic.P256() {
		return nil, errors.New("snapshot authority requires a P-256 key")
	}
	digest, err := manifestDigest(manifest)
	if err != nil {
		return nil, err
	}
	return ecdsa.SignASN1(rand.Reader, authority, digest[:])
}

// ValidateApprovedManifest checks the signature, validity window and receiver
// policy without fetching or decrypting a snapshot. It does not check live
// revocation; the trusted caller still owns that decision.
func ValidateApprovedManifest(
	now time.Time,
	authority *ecdsa.PublicKey,
	policy ReceiverPolicy,
	manifest Manifest,
	signature []byte,
) error {
	if authority == nil || authority.Curve != elliptic.P256() || authority.X == nil || authority.Y == nil ||
		!elliptic.P256().IsOnCurve(authority.X, authority.Y) {
		return errors.New("snapshot verification requires a trusted P-256 key")
	}
	if policy.MinGeneration == 0 || policy.MinKeyVersion == 0 ||
		manifest.Scope.Workspace != policy.Workspace ||
		manifest.Scope.Dataset != policy.Dataset ||
		manifest.Scope.SourceNode != policy.SourceNode ||
		manifest.Receiver != policy.Receiver ||
		manifest.Scope.Generation < policy.MinGeneration ||
		manifest.Scope.KeyVersion < policy.MinKeyVersion {
		return errors.New("snapshot grant is outside the approved receiver scope")
	}
	digest, err := manifestDigest(manifest)
	if err != nil {
		return err
	}
	if now.Unix() < manifest.IssuedAt || now.Unix() >= manifest.ExpiresAt ||
		!ecdsa.VerifyASN1(authority, digest[:], signature) {
		return errors.New("snapshot manifest signature or validity check failed")
	}
	return nil
}

// StageApproved verifies the grant and authenticates ciphertext without
// changing application state or a receiver checkpoint.
func StageApproved(
	now time.Time,
	authority *ecdsa.PublicKey,
	policy ReceiverPolicy,
	key []byte,
	manifest Manifest,
	signature []byte,
	previous *Cursor,
	ciphertext []byte,
) ([]byte, Cursor, error) {
	if err := ValidateApprovedManifest(now, authority, policy, manifest, signature); err != nil {
		return nil, Cursor{}, err
	}
	return Stage(key, manifest.Scope, manifest.Digest, previous, ciphertext)
}
