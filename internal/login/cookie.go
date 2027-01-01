package login

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/yogasw/wick/internal/pqwrap"
)

type sessionPayload struct {
	UID  string      `json:"uid"`
	Tags []string    `json:"tags"`
	Exp  int64       `json:"exp"`
	Auth sessionAuth `json:"auth,omitempty"`
}

type sessionAuth struct {
	Method          string `json:"method,omitempty"`
	AssertionHash   string `json:"assertion_hash,omitempty"`
	AssertionExpiry int64  `json:"assertion_expiry,omitempty"`
	Email           string `json:"email,omitempty"`
	Issuer          string `json:"issuer,omitempty"`
	Audience        string `json:"audience,omitempty"`
	// PasskeyAt is when this browser session last proved a passkey (unix
	// seconds). Checked against passkey_reverify_hours on every request.
	PasskeyAt int64 `json:"passkey_at,omitempty"`
	// LoginAt is when this browser session was created by a sign-in. Enrolling
	// the first passkey needs a recent one.
	LoginAt int64 `json:"login_at,omitempty"`
	// SID names the UserSession row this cookie belongs to. A cookie whose
	// row is gone or revoked no longer authenticates (Devices › Sign out).
	SID string `json:"sid,omitempty"`
	// ViewAs marks an admin's "view as" session: it is exempt from the
	// "passkey required" enrolment gate, since it cannot enrol anything.
	ViewAs bool `json:"view_as,omitempty"`
}

const sessionTTL = 7 * 24 * time.Hour

func deriveKey(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// encryptSession returns a base64url AES-256-GCM ciphertext embedding
// the userID, filter tag IDs, and an expiry timestamp.
func encryptSession(secret, userID string, tagIDs []string, ttl time.Duration, auth ...sessionAuth) (string, error) {
	return encryptSessionUntil(secret, userID, tagIDs, time.Now().Add(ttl), auth...)
}

// encryptSessionUntil is encryptSession with an absolute expiry, so a session
// rewritten mid-life (passkey re-verification) keeps its original end.
func encryptSessionUntil(secret, userID string, tagIDs []string, exp time.Time, auth ...sessionAuth) (string, error) {
	pq, err := pqwrap.Load()
	if err != nil {
		return "", err
	}
	return encryptSessionUntilWith(pq, secret, userID, tagIDs, exp, auth...)
}

// encryptSessionWith seals with an explicit protector (tests, key checks).
func encryptSessionWith(pq pqwrap.Protector, secret, userID string, tagIDs []string, ttl time.Duration, auth ...sessionAuth) (string, error) {
	return encryptSessionUntilWith(pq, secret, userID, tagIDs, time.Now().Add(ttl), auth...)
}

func encryptSessionUntilWith(pq pqwrap.Protector, secret, userID string, tagIDs []string, exp time.Time, auth ...sessionAuth) (string, error) {
	if secret == "" {
		return "", errors.New("empty session secret")
	}
	if tagIDs == nil {
		tagIDs = []string{}
	}
	payload := sessionPayload{
		UID:  userID,
		Tags: tagIDs,
		Exp:  exp.Unix(),
	}
	if len(auth) > 0 {
		payload.Auth = auth[0]
	}
	plaintext, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(deriveKey(secret))
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	data := pq.Seal("session", gcm.Seal(nonce, nonce, plaintext, nil))
	encoded := base64.RawURLEncoding.EncodeToString(data)
	if pq.Enabled() && len(encoded) > 4000 {
		return "", errors.New("session exceeds cookie size budget")
	}
	return encoded, nil
}

// decryptSession authenticates and decrypts an encrypted session cookie.
// Returns an error if the secret is wrong, the value was tampered with,
// or the embedded expiry has passed.
func decryptSession(secret, encoded string) (userID string, tagIDs []string, err error) {
	p, err := decryptSessionPayload(secret, encoded)
	return p.UID, p.Tags, err
}

// decryptSessionWith opens with an explicit protector (tests, key checks).
func decryptSessionWith(pq pqwrap.Protector, secret, encoded string) (userID string, tagIDs []string, err error) {
	p, err := decryptSessionPayloadWith(pq, secret, encoded)
	return p.UID, p.Tags, err
}

func decryptSessionPayload(secret, encoded string) (sessionPayload, error) {
	pq, err := pqwrap.Load()
	if err != nil {
		return sessionPayload{}, err
	}
	return decryptSessionPayloadWith(pq, secret, encoded)
}

func decryptSessionPayloadWith(pq pqwrap.Protector, secret, encoded string) (sessionPayload, error) {
	if secret == "" {
		return sessionPayload{}, errors.New("empty session secret")
	}
	data, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return sessionPayload{}, err
	}
	block, err := aes.NewCipher(deriveKey(secret))
	if err != nil {
		return sessionPayload{}, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return sessionPayload{}, err
	}
	// Require reauthentication on enablement to prevent legacy cookie forgery.
	data, err = pq.Open("session", data, false)
	if err != nil {
		return sessionPayload{}, errors.New("invalid session")
	}
	ns := gcm.NonceSize()
	if len(data) < ns {
		return sessionPayload{}, errors.New("invalid session")
	}
	plaintext, err := gcm.Open(nil, data[:ns], data[ns:], nil)
	if err != nil {
		return sessionPayload{}, errors.New("invalid session")
	}
	var p sessionPayload
	if err := json.Unmarshal(plaintext, &p); err != nil {
		return sessionPayload{}, err
	}
	if time.Now().Unix() > p.Exp {
		return sessionPayload{}, errors.New("session expired")
	}
	return p, nil
}
