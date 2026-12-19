package portability

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

var (
	ErrConfigQuarantineDisabled = errors.New("connector quarantine import is disabled")
	ErrConfigQuarantineReplay   = errors.New("connector configuration grant already staged different ciphertext")
	ErrConfigQuarantineStore    = errors.New("connector quarantine transaction failed")
)

type ConfigQuarantineResult struct {
	Staged        bool
	AlreadyStaged bool
}

// ConfigQuarantineAuthorizer must consult an authoritative ACL/grant in the
// same transaction, for the exact authenticated actor and expected scope. An
// independent remote lookup cannot guarantee transactional revocation.
type ConfigQuarantineAuthorizer func(context.Context, *sql.Tx, string, ConfigTransferRequest) (ConfigTransferGrant, error)

// InitConfigQuarantine is explicit setup on an isolated destination. The
// quarantine is not part of Wick's active configs and has no activation API.
func InitConfigQuarantine(ctx context.Context, db *sql.DB, enabled bool) error {
	if !enabled || db == nil {
		return ErrConfigQuarantineDisabled
	}
	_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS main.controlplane_config_quarantine (
		grant_fence BLOB PRIMARY KEY NOT NULL CHECK(length(grant_fence)=32),
		envelope_digest BLOB NOT NULL CHECK(length(envelope_digest)=32),
		payload BLOB NOT NULL,
		state TEXT NOT NULL DEFAULT 'quarantined' CHECK(state='quarantined')
	)`)
	if err != nil {
		return ErrConfigQuarantineStore
	}
	return nil
}

// StageConfigQuarantine checks current authority, verifies the envelope and
// atomically stages destination-encrypted fields without enabling a connector.
// Reusing one binding+epoch can only repeat the original envelope, independently
// of actor and field order. To stage a new envelope, issue a fresh grant epoch.
func StageConfigQuarantine(ctx context.Context, db *sql.DB, enabled bool, key []byte, now time.Time, scope ConfigEnvelopeScope, ciphertext []byte, authorize ConfigQuarantineAuthorizer) (ConfigQuarantineResult, error) {
	if !enabled || db == nil {
		return ConfigQuarantineResult{}, ErrConfigQuarantineDisabled
	}
	if authorize == nil || len(ciphertext) > transferEnvelopeMax {
		return ConfigQuarantineResult{}, ErrConfigTransferDenied
	}
	// Both digest and authorization/AEAD consume our stable copy.
	ciphertext = append([]byte(nil), ciphertext...)
	blobDigest := sha256.Sum256(ciphertext)
	fenceBody, err := json.Marshal(struct {
		Binding ConfigTransferBinding
		Epoch   uint64
	}{scope.Binding, scope.Epoch})
	if err != nil {
		return ConfigQuarantineResult{}, ErrConfigEnvelope
	}
	fence := sha256.Sum256(fenceBody)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ConfigQuarantineResult{}, ErrConfigQuarantineStore
	}
	defer tx.Rollback()
	_, err = OpenConfigEnvelope(ctx, key, now, scope, ciphertext, func(ctx context.Context, actor string, req ConfigTransferRequest) (ConfigTransferGrant, error) {
		return authorize(ctx, tx, actor, req)
	})
	if err != nil {
		return ConfigQuarantineResult{}, err
	}
	write, err := tx.ExecContext(ctx, `INSERT INTO main.controlplane_config_quarantine
		(grant_fence,envelope_digest,payload,state) VALUES (?,?,?,'quarantined')
		ON CONFLICT(grant_fence) DO NOTHING`, fence[:], blobDigest[:], ciphertext)
	if err != nil {
		return ConfigQuarantineResult{}, ErrConfigQuarantineStore
	}
	n, err := write.RowsAffected()
	if err != nil {
		return ConfigQuarantineResult{}, ErrConfigQuarantineStore
	}
	if n == 0 {
		var matching bool
		err = tx.QueryRowContext(ctx, `SELECT envelope_digest = ? FROM main.controlplane_config_quarantine
			WHERE grant_fence = ? AND state='quarantined'`, blobDigest[:], fence[:]).Scan(&matching)
		if err != nil {
			return ConfigQuarantineResult{}, ErrConfigQuarantineStore
		}
		if !matching {
			return ConfigQuarantineResult{}, ErrConfigQuarantineReplay
		}
	}
	if tx.Commit() != nil {
		return ConfigQuarantineResult{}, ErrConfigQuarantineStore
	}
	return ConfigQuarantineResult{Staged: n == 1, AlreadyStaged: n == 0}, nil
}
