package commandintent

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"io"
	"unicode/utf8"
)

const (
	maxClientData = 2048
	authDataSize  = 37
	// Narrow hardware credential profile: UP and UV are required. Backup
	// eligible/synced credentials, AT/ED, and reserved flag bits are refused.
	requiredFlags byte = 0x01 | 0x04
)

// verify implements the assertion subset of the WebAuthn Level 3
// "Verifying an Authentication Assertion" algorithm after an independent
// service has provisioned a registered ES256 credential. No attestation,
// COSE registration, extension data, embedded/cross-origin RP, or session
// verification is provided here.
func (a *Authority) verify(in Assertion) ([32]byte, uint32, error) {
	if len(in.CredentialID) != len(a.cfg.CredentialID) ||
		len(in.UserHandle) != len(a.cfg.UserHandle) ||
		len(in.ClientData) == 0 || len(in.ClientData) > maxClientData ||
		len(in.AuthenticatorData) != authDataSize ||
		len(in.Signature) < 8 || len(in.Signature) > 72 {
		return [32]byte{}, 0, ErrDenied
	}
	if subtle.ConstantTimeCompare(in.CredentialID, a.cfg.CredentialID) != 1 ||
		subtle.ConstantTimeCompare(in.UserHandle, a.cfg.UserHandle) != 1 {
		return [32]byte{}, 0, ErrDenied
	}
	challenge, err := parseClientData(in.ClientData, a.cfg.Origin)
	if err != nil {
		return [32]byte{}, 0, err
	}
	rpHash := sha256.Sum256([]byte(a.cfg.RPID))
	if subtle.ConstantTimeCompare(in.AuthenticatorData[:32], rpHash[:]) != 1 ||
		in.AuthenticatorData[32] != requiredFlags {
		return [32]byte{}, 0, ErrDenied
	}
	clientHash := sha256.Sum256(in.ClientData)
	var signed [authDataSize + 32]byte
	copy(signed[:authDataSize], in.AuthenticatorData)
	copy(signed[authDataSize:], clientHash[:])
	digest := sha256.Sum256(signed[:])
	if !ecdsa.VerifyASN1(a.cfg.PublicKey, digest[:], in.Signature) {
		return [32]byte{}, 0, ErrDenied
	}
	return sha256.Sum256(challenge), binary.BigEndian.Uint32(in.AuthenticatorData[33:37]), nil
}

func parseClientData(raw []byte, origin string) ([]byte, error) {
	if !utf8.Valid(raw) {
		return nil, ErrDenied
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	fail := func() ([]byte, error) { return nil, ErrDenied }
	tk, err := d.Token()
	if err != nil || tk != json.Delim('{') {
		return fail()
	}
	var typ, candidate, challenge string
	seen := make(map[string]bool, 4)
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[name] {
			return fail()
		}
		seen[name] = true
		tk, err := d.Token()
		if err != nil {
			return fail()
		}
		switch name {
		case "type", "origin", "challenge":
			value, ok := tk.(string)
			if !ok {
				return fail()
			}
			switch name {
			case "type":
				typ = value
			case "origin":
				candidate = value
			case "challenge":
				challenge = value
			}
		case "crossOrigin":
			if tk != false {
				return fail()
			}
		default:
			return fail()
		}
	}
	if tk, err := d.Token(); err != nil || tk != json.Delim('}') {
		return fail()
	}
	if _, err = d.Token(); err != io.EOF || typ != "webauthn.get" || candidate != origin || !canonicalLength(challenge, 32) {
		return fail()
	}
	return rawURL.DecodeString(challenge)
}
