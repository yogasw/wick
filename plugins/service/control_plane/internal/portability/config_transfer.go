package portability

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"
)

const (
	configMasterPrefix = "wick_cenc_"
	maxConfigFields    = 64
	maxConfigToken     = 64 * 1024
)

var (
	ErrConfigTransferDenied = errors.New("connector configuration transfer denied")
	ErrConfigTransferRead   = errors.New("approved connector configuration is unavailable")
	ErrConfigTransferWrap   = errors.New("connector configuration could not be rewrapped")
)

// ConfigInstance is the authority-verified identity for a shared ordinary
// connector instance. It does not identify a per-user OAuth account.
type ConfigInstance struct {
	NodeID      string
	OwnerID     string
	ConnectorID string
}

type ConfigTransferBinding struct {
	WorkspaceID   string
	ConnectorKind string
	Source        ConfigInstance
	Target        ConfigInstance
}

type ConfigTransferRequest struct {
	Binding ConfigTransferBinding
	Epoch   uint64
	Fields  []string
}

// ConfigTransferGrant is supplied only by the trusted authorizer after
// verifying the authenticated actor's current source export and destination
// import ACLs, plus an explicit owner data-transfer grant for exact fields.
type ConfigTransferGrant struct {
	Binding   ConfigTransferBinding
	Epoch     uint64
	ExpiresAt time.Time
	Revoked   bool
	Fields    []string
}

type ConfigTransferAuthorizer func(context.Context, ConfigTransferRequest) (ConfigTransferGrant, error)

// ConfigMasterVault is implemented by Wick's enabled enc.Service. The trusted
// caller must supply separate vaults resolved for the verified source and
// destination; never construct them from caller-supplied material.
type ConfigMasterVault interface {
	Disabled() bool
	DecryptMaster(string) (string, error)
	EncryptMaster(string) (string, error)
}

type RewrappedConfigField struct {
	Key        string
	Ciphertext string
}

// ConfigTransferPlan carries ciphertext produced by the supplied target
// vault. These master-vault tokens do not authenticate the destination ID,
// owner, field or epoch. Do not log them or accept this result as import
// authorization. Enforce the verified vault mapping and authenticate those
// fields in a transfer envelope before any destination write.
type ConfigTransferPlan struct {
	Binding ConfigTransferBinding
	Epoch   uint64
	Fields  []RewrappedConfigField
}

// ProjectAndRewrapConfig projects only explicit, encrypted master-vault fields
// from an ordinary connector in tx. It never queries an OAuth account, never
// writes either database, and returns no partial result on error.
//
// This boundary can be exercised with two in-process fixture vaults. Delegated
// remote recipient approval, a destination transaction and transport binding
// are intentionally outside this function. A different token alone is not
// evidence that source and destination vaults are distinct.
func ProjectAndRewrapConfig(ctx context.Context, tx *sql.Tx, now time.Time, request ConfigTransferRequest, authorize ConfigTransferAuthorizer, source, target ConfigMasterVault) (ConfigTransferPlan, error) {
	if tx == nil || now.IsZero() || authorize == nil || !validConfigTransfer(request) {
		return ConfigTransferPlan{}, ErrConfigTransferDenied
	}
	// Own the field list so a collaborator cannot widen the request after
	// authorization. The authorizer gets its own read-only-by-contract copy.
	fields := append([]string(nil), request.Fields...)
	request.Fields = append([]string(nil), fields...)
	grant, err := authorize(ctx, request)
	if err != nil || grant.Revoked || !now.Before(grant.ExpiresAt) ||
		grant.Binding != request.Binding || grant.Epoch != request.Epoch ||
		!allowsConfigFields(grant.Fields, fields) {
		return ConfigTransferPlan{}, ErrConfigTransferDenied
	}
	if source == nil || target == nil || source.Disabled() || target.Disabled() {
		return ConfigTransferPlan{}, ErrConfigTransferWrap
	}
	if err := confirmConfigSource(ctx, tx, request.Binding); err != nil {
		return ConfigTransferPlan{}, err
	}
	out := ConfigTransferPlan{
		Binding: request.Binding, Epoch: request.Epoch,
		Fields: make([]RewrappedConfigField, 0, len(fields)),
	}
	for _, key := range fields {
		field, err := rewrapConfigField(ctx, tx, request.Binding.Source.ConnectorID, key, source, target)
		if err != nil {
			return ConfigTransferPlan{}, err
		}
		out.Fields = append(out.Fields, field)
	}
	return out, nil
}

func validConfigTransfer(r ConfigTransferRequest) bool {
	s, t := r.Binding.Source, r.Binding.Target
	return r.Epoch != 0 && r.Binding.WorkspaceID != "" && r.Binding.ConnectorKind != "" &&
		s.NodeID != "" && t.NodeID != "" && s.NodeID != t.NodeID &&
		s.OwnerID != "" && t.OwnerID != "" &&
		validProjectionID(s.ConnectorID) && validProjectionID(t.ConnectorID) &&
		len(r.Fields) > 0 && len(r.Fields) <= maxConfigFields && uniqueConfigFields(r.Fields)
}

func uniqueConfigFields(fields []string) bool {
	seen := make(map[string]bool, len(fields))
	for _, key := range fields {
		if key == "" || len(key) > 64 || strings.ContainsRune(key, 0) || seen[key] {
			return false
		}
		seen[key] = true
	}
	return true
}

func allowsConfigFields(allowed, requested []string) bool {
	if len(allowed) > maxConfigFields || !uniqueConfigFields(allowed) {
		return false
	}
	auth := make(map[string]bool, len(allowed))
	for _, key := range allowed {
		auth[key] = true
	}
	for _, key := range requested {
		if !auth[key] {
			return false
		}
	}
	return true
}

func confirmConfigSource(ctx context.Context, tx *sql.Tx, b ConfigTransferBinding) error {
	// SQLite is the authoritative source for this row identity, not the
	// synthetic authorizer's payload. A definition in custom_connectors is
	// not covered by the ordinary connector transfer policy.
	var found string
	err := tx.QueryRowContext(ctx, `
		SELECT c.id FROM main.connectors AS c
		WHERE c.id COLLATE BINARY = ? AND c.key COLLATE BINARY = ? AND c.created_by COLLATE BINARY = ?
		  AND NOT EXISTS (
			SELECT 1 FROM main.custom_connectors AS d WHERE d.key COLLATE BINARY = c.key
		  )`, b.Source.ConnectorID, b.ConnectorKind, b.Source.OwnerID).Scan(&found)
	if err != nil || found != b.Source.ConnectorID {
		return ErrConfigTransferRead
	}
	return nil
}

func rewrapConfigField(ctx context.Context, tx *sql.Tx, connectorID, key string, source, target ConfigMasterVault) (RewrappedConfigField, error) {
	// No global, similarly named, other connector, or non-secret settings
	// can be selected. Match stored plaintext flags cautiously: the actual
	// vault token format and authentication are checked independently.
	var token string
	err := tx.QueryRowContext(ctx, `
		SELECT value FROM main.configs
		WHERE owner COLLATE BINARY = ? AND key COLLATE BINARY = ? AND is_secret IS 1
		  AND typeof(value) = 'text' AND length(CAST(value AS BLOB)) <= ?`,
		"connector:"+connectorID, key, maxConfigToken).Scan(&token)
	if err != nil || !validConfigMasterToken(token) {
		return RewrappedConfigField{}, ErrConfigTransferRead
	}
	plain, err := source.DecryptMaster(token)
	if err != nil {
		return RewrappedConfigField{}, ErrConfigTransferWrap
	}
	wrapped, err := target.EncryptMaster(plain)
	if err != nil || !validConfigMasterToken(wrapped) || wrapped == token {
		return RewrappedConfigField{}, ErrConfigTransferWrap
	}
	return RewrappedConfigField{Key: key, Ciphertext: wrapped}, nil
}

func validConfigMasterToken(token string) bool {
	if len(token) > maxConfigToken || !strings.HasPrefix(token, configMasterPrefix) {
		return false
	}
	raw := token[len(configMasterPrefix):]
	if strings.ContainsAny(raw, "\r\n") {
		return false
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	return err == nil && len(decoded) >= 12+16
}
