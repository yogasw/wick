package portability

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"slices"
	"time"
	"unicode/utf8"
)

const transferEnvelopeMax = 5 * 1024 * 1024

var ErrConfigEnvelope = errors.New("invalid connector configuration transfer envelope")

// ConfigEnvelopeScope must be reconstructed from authenticated transport
// metadata and the expected destination grant, never from unverified ciphertext.
type ConfigEnvelopeScope struct {
	ActorID string
	Binding ConfigTransferBinding
	Epoch   uint64
	Fields  []string
}

// ConfigEnvelopeAuthorizer checks the current ACL and revocation state for
// the authenticated actor, both endpoints, and every requested field.
type ConfigEnvelopeAuthorizer func(context.Context, string, ConfigTransferRequest) (ConfigTransferGrant, error)

// SealConfigEnvelope authenticates the exact scope and encrypts the already
// rewrapped destination vault tokens under a dedicated transfer key.
func SealConfigEnvelope(key []byte, scope ConfigEnvelopeScope, plan ConfigTransferPlan) ([]byte, error) {
	aad, err := configEnvelopeAAD(scope)
	if err != nil || !matchesConfigEnvelope(scope, plan) {
		return nil, ErrConfigEnvelope
	}
	aead, err := configEnvelopeCipher(key)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(plan)
	if err != nil {
		return nil, ErrConfigEnvelope
	}
	defer clear(body)
	if len(body) > transferEnvelopeMax-aead.Overhead() {
		return nil, ErrConfigEnvelope
	}
	return aead.Seal(nil, nil, body, aad), nil
}

// OpenConfigEnvelope authenticates the envelope against the expected scope
// and rechecks authorization. It never installs the values. The importer
// must repeat authorization at its destination transaction/replay boundary.
func OpenConfigEnvelope(ctx context.Context, key []byte, now time.Time, scope ConfigEnvelopeScope, ciphertext []byte, authorize ConfigEnvelopeAuthorizer) (ConfigTransferPlan, error) {
	aad, err := configEnvelopeAAD(scope)
	if err != nil || len(ciphertext) > transferEnvelopeMax {
		return ConfigTransferPlan{}, ErrConfigEnvelope
	}
	if authorize == nil || now.IsZero() {
		return ConfigTransferPlan{}, ErrConfigTransferDenied
	}
	fields := slices.Clone(scope.Fields)
	req := ConfigTransferRequest{Binding: scope.Binding, Epoch: scope.Epoch, Fields: slices.Clone(fields)}
	grant, err := authorize(ctx, scope.ActorID, req)
	if err != nil || grant.Revoked || !now.Before(grant.ExpiresAt) ||
		grant.Binding != scope.Binding || grant.Epoch != scope.Epoch ||
		!allowsConfigFields(grant.Fields, fields) {
		return ConfigTransferPlan{}, ErrConfigTransferDenied
	}
	aead, err := configEnvelopeCipher(key)
	if err != nil {
		return ConfigTransferPlan{}, err
	}
	body, err := aead.Open(nil, nil, ciphertext, aad)
	if err != nil {
		return ConfigTransferPlan{}, ErrConfigEnvelope
	}
	defer clear(body)
	var plan ConfigTransferPlan
	if json.Unmarshal(body, &plan) != nil || !matchesConfigEnvelope(scope, plan) {
		return ConfigTransferPlan{}, ErrConfigEnvelope
	}
	return plan, nil
}

func configEnvelopeAAD(scope ConfigEnvelopeScope) ([]byte, error) {
	if scope.ActorID == "" || len(scope.ActorID) > 255 ||
		!validConfigTransfer(ConfigTransferRequest{Binding: scope.Binding, Epoch: scope.Epoch, Fields: scope.Fields}) {
		return nil, ErrConfigEnvelope
	}
	b := scope.Binding
	ids := []string{scope.ActorID, b.WorkspaceID, b.ConnectorKind,
		b.Source.NodeID, b.Source.OwnerID, b.Source.ConnectorID,
		b.Target.NodeID, b.Target.OwnerID, b.Target.ConnectorID}
	for _, value := range append(ids, scope.Fields...) {
		if len(value) > 255 || !utf8.ValidString(value) {
			return nil, ErrConfigEnvelope
		}
	}
	// Sort a copy so identical field sets produce the same AAD regardless
	// of selection order. The exact spelling stays case-sensitive.
	scope.Fields = slices.Clone(scope.Fields)
	slices.Sort(scope.Fields)
	body, err := json.Marshal(scope)
	if err != nil {
		return nil, ErrConfigEnvelope
	}
	return append([]byte("wick-config-transfer-v1\x00"), body...), nil
}

func configEnvelopeCipher(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, ErrConfigEnvelope
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrConfigEnvelope
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func matchesConfigEnvelope(scope ConfigEnvelopeScope, plan ConfigTransferPlan) bool {
	if scope.Binding != plan.Binding || scope.Epoch != plan.Epoch ||
		len(scope.Fields) != len(plan.Fields) {
		return false
	}
	fields := make([]string, 0, len(plan.Fields))
	for _, field := range plan.Fields {
		if !validConfigMasterToken(field.Ciphertext) {
			return false
		}
		fields = append(fields, field.Key)
	}
	return allowsConfigFields(fields, scope.Fields)
}
