package portability

import (
	"context"
	"crypto/hpke"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"
)

// RemoteConfigScope is an independently verified exact connector-field grant
// and destination recovery public key for a single logical revision. The
// source and target use their own vaults; neither receives the other's key.
// This handles approved shared secret config fields, NOT OAuth refresh tokens
// or arbitrary configs. Actual portability is an authority/adapter decision.
type RemoteConfigScope struct {
	ConfigEnvelopeScope
	RevisionID          string
	RecoveryFingerprint string
}
type RemoteSecretField struct {
	Key        string
	Ciphertext []byte
}
type RemoteConfigEnvelope struct{ Fields []RemoteSecretField }

// RemoteConfigAuthorizer independently verifies source/target instance mapping,
// enrolled recipient public key, current authorization and exact portable
// fields/version. A valid sealed envelope does not itself authorize opening.
type RemoteConfigAuthorizer func(context.Context, RemoteConfigScope) (ConfigTransferGrant, error)

const remoteConfigDomain = "wick/remote-config-field/v1\x00"

func remoteFingerprint(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func validRemoteDigest(v string) bool {
	b, e := hex.DecodeString(v)
	return e == nil && len(b) == 32 && hex.EncodeToString(b) == v
}
func remoteAAD(s RemoteConfigScope, field string) ([]byte, error) {
	if !validRemoteDigest(s.RevisionID) || !validRemoteDigest(s.RecoveryFingerprint) || !slices.Contains(s.Fields, field) {
		return nil, ErrConfigEnvelope
	}
	base, err := configEnvelopeAAD(s.ConfigEnvelopeScope)
	if err != nil {
		return nil, ErrConfigEnvelope
	}
	data, err := json.Marshal([]any{string(base), s.RevisionID, s.RecoveryFingerprint, field})
	if err != nil {
		return nil, ErrConfigEnvelope
	}
	return append([]byte(remoteConfigDomain), data...), nil
}
func remoteAllowed(ctx context.Context, now time.Time, s RemoteConfigScope, approve RemoteConfigAuthorizer) bool {
	if ctx.Err() != nil || now.IsZero() || approve == nil || len(s.Fields) == 0 {
		return false
	}
	if _, err := remoteAAD(s, s.Fields[0]); err != nil {
		return false
	}
	query := s
	query.Fields = slices.Clone(s.Fields)
	grant, err := approve(ctx, query)
	return err == nil && !grant.Revoked && now.Before(grant.ExpiresAt) && grant.Binding == s.Binding && grant.Epoch == s.Epoch && allowsConfigFields(grant.Fields, s.Fields)
}

// SealRemoteConfig reads only explicitly authorized encrypted source fields,
// verifies source vault binding and seals each plaintext in memory directly
// to the approved X-Wing public key. Output contains only ciphertext. The
// sender does not need or obtain the target vault. Caller must sign/publish
// exact envelope and stable revision, retain no plaintext and secure any spool.
func SealRemoteConfig(ctx context.Context, tx *sql.Tx, now time.Time, s RemoteConfigScope, approve RemoteConfigAuthorizer, source ConfigMasterVault, approvedPublic []byte) (RemoteConfigEnvelope, error) {
	s.Fields = slices.Clone(s.Fields)
	approvedPublic = slices.Clone(approvedPublic)
	if tx == nil || source == nil || source.Disabled() || len(approvedPublic) != 1216 || remoteFingerprint(approvedPublic) != s.RecoveryFingerprint || !remoteAllowed(ctx, now, s, approve) {
		return RemoteConfigEnvelope{}, ErrConfigTransferDenied
	}
	if err := confirmConfigSource(ctx, tx, s.Binding); err != nil {
		return RemoteConfigEnvelope{}, err
	}
	pub, err := hpke.MLKEM768X25519().NewPublicKey(approvedPublic)
	if err != nil {
		return RemoteConfigEnvelope{}, ErrConfigEnvelope
	}
	out := RemoteConfigEnvelope{Fields: make([]RemoteSecretField, 0, len(s.Fields))}
	for _, field := range s.Fields {
		if !remoteAllowed(ctx, now, s, approve) {
			return RemoteConfigEnvelope{}, ErrConfigTransferDenied
		}
		var token string
		err := tx.QueryRowContext(ctx, `SELECT value FROM main.configs WHERE owner COLLATE BINARY=? AND key COLLATE BINARY=? AND is_secret IS 1 AND typeof(value)='text' AND length(CAST(value AS BLOB))<=?`, "connector:"+s.Binding.Source.ConnectorID, field, maxConfigToken).Scan(&token)
		if err != nil || !validConfigMasterToken(token) {
			return RemoteConfigEnvelope{}, ErrConfigTransferRead
		}
		plain, err := source.DecryptMaster(token)
		if err != nil || len(plain) > maxConfigToken {
			return RemoteConfigEnvelope{}, ErrConfigTransferWrap
		}
		raw := []byte(plain)
		aad, err := remoteAAD(s, field)
		if err != nil {
			clear(raw)
			return RemoteConfigEnvelope{}, err
		}
		sealed, err := hpke.Seal(pub, hpke.HKDFSHA256(), hpke.AES256GCM(), aad, raw)
		clear(raw)
		if err != nil || len(sealed) > maxConfigToken+4096 {
			return RemoteConfigEnvelope{}, ErrConfigEnvelope
		}
		out.Fields = append(out.Fields, RemoteSecretField{field, sealed})
	}
	if !remoteAllowed(ctx, now, s, approve) {
		return RemoteConfigEnvelope{}, ErrConfigTransferDenied
	}
	return out, nil
}

// OpenRemoteConfig opens the exact independently authorized recipient envelope
// and rewraps plaintext immediately under the target's own existing vault.
// It returns destination-vault ciphertext and performs no live install. The
// caller must still use a durable replay/ACL transaction and conflict checks.
func OpenRemoteConfig(ctx context.Context, now time.Time, s RemoteConfigScope, approve RemoteConfigAuthorizer, private hpke.PrivateKey, target ConfigMasterVault, env RemoteConfigEnvelope) (ConfigTransferPlan, error) {
	s.Fields = slices.Clone(s.Fields)
	if target == nil || target.Disabled() || private == nil || private.KEM().ID() != hpke.MLKEM768X25519().ID() || remoteFingerprint(private.PublicKey().Bytes()) != s.RecoveryFingerprint || len(env.Fields) != len(s.Fields) || !remoteAllowed(ctx, now, s, approve) {
		return ConfigTransferPlan{}, ErrConfigTransferDenied
	}
	fields := make([]RemoteSecretField, len(env.Fields))
	for i, f := range env.Fields {
		if f.Key != s.Fields[i] || len(f.Ciphertext) < 1 || len(f.Ciphertext) > maxConfigToken+4096 {
			return ConfigTransferPlan{}, ErrConfigEnvelope
		}
		fields[i] = RemoteSecretField{f.Key, slices.Clone(f.Ciphertext)}
	}
	plan := ConfigTransferPlan{Binding: s.Binding, Epoch: s.Epoch, Fields: make([]RewrappedConfigField, 0, len(fields))}
	for _, f := range fields {
		if !remoteAllowed(ctx, now, s, approve) {
			return ConfigTransferPlan{}, ErrConfigTransferDenied
		}
		aad, err := remoteAAD(s, f.Key)
		if err != nil {
			return ConfigTransferPlan{}, err
		}
		raw, err := hpke.Open(private, hpke.HKDFSHA256(), hpke.AES256GCM(), aad, f.Ciphertext)
		if err != nil || len(raw) > maxConfigToken {
			clear(raw)
			return ConfigTransferPlan{}, ErrConfigEnvelope
		}
		token, err := target.EncryptMaster(string(raw))
		clear(raw)
		if err != nil || !validConfigMasterToken(token) {
			return ConfigTransferPlan{}, ErrConfigTransferWrap
		}
		plan.Fields = append(plan.Fields, RewrappedConfigField{f.Key, token})
	}
	if !remoteAllowed(ctx, now, s, approve) {
		return ConfigTransferPlan{}, ErrConfigTransferDenied
	}
	return plan, nil
}
