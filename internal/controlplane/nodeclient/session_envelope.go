package nodeclient

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"errors"
)

const sessionContext = "wick-control-plane:node-session:v1"
const sessionEnvelopeSize = 32 + 12 + 16

var errSessionEnvelope = errors.New("invalid protected node session")

// SessionIdentity is trusted local provisioning metadata; never derive it
// from an untrusted saved envelope. The device key stays with its owner.
type SessionIdentity struct {
	NodeID   string
	Platform string
	Device   *ecdsa.PublicKey
}

func sessionAAD(c *Client, nodeID, platform, fingerprint string) []byte {
	scope := []string{sessionContext, c.origin, c.workspace, nodeID, platform, fingerprint}
	if c.device != nil {
		// A proof-protected session must not reopen using a bearer-only
		// client, even though the persisted ciphertext format is shared.
		scope = append(scope, deviceProofDomain)
	}
	b, _ := json.Marshal(scope)
	return b
}

func sessionCipher(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, errSessionEnvelope
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errSessionEnvelope
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// SealSession encrypts the bearer for persistence by the caller. The key
// must be a dedicated 256-bit key from protected local key storage, never
// the backup dataset key, pairing ticket or a plaintext file next to the
// envelope. No private key or sequence is exported.
func (s *Session) SealSession(key []byte) ([]byte, error) {
	if s == nil || s.client == nil || !validToken(s.token) {
		return nil, errSessionEnvelope
	}
	aead, err := sessionCipher(key)
	if err != nil {
		return nil, err
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(s.token)
	if err != nil {
		return nil, errSessionEnvelope
	}
	defer clear(raw)
	return aead.Seal(nil, nil, raw, sessionAAD(s.client, s.nodeID, s.platform, s.fingerprint)), nil
}

// ResumeSession verifies the encrypted snapshot against a pinned origin,
// workspace, device fingerprint and node identity. The sequence store must
// be the original persistent store; missing state must fail allocation, not
// recreate it. Resuming does not approve offline use or establish liveness:
// the first heartbeat still requires online server authorization.
func (c *Client) ResumeSession(key, envelope []byte, identity SessionIdentity, seq SequenceAllocator) (*Session, error) {
	if c == nil || c.http == nil || seq == nil || len(envelope) != sessionEnvelopeSize ||
		!idPattern.MatchString(identity.NodeID) || !validPlatform(identity.Platform) {
		return nil, errSessionEnvelope
	}
	fp, err := Fingerprint(identity.Device)
	if err != nil || c.device != nil && c.device.fingerprint != fp {
		return nil, errSessionEnvelope
	}
	aead, err := sessionCipher(key)
	if err != nil {
		return nil, err
	}
	raw, err := aead.Open(nil, nil, envelope, sessionAAD(c, identity.NodeID, identity.Platform, fp))
	defer clear(raw)
	if err != nil || len(raw) != 32 {
		return nil, errSessionEnvelope
	}
	return &Session{
		client: c, nodeID: identity.NodeID, fingerprint: fp, platform: identity.Platform,
		token: base64.RawURLEncoding.EncodeToString(raw), seq: seq, gate: make(chan struct{}, 1),
	}, nil
}
