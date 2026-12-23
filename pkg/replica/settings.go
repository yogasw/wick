package replica

import (
	"bytes"
	"context"
	"crypto/hpke"
	"encoding/json"
	"unicode/utf8"
)

// ConnectorSettings is a core-only payload. Never return it from a Host
// API, persist it in a plugin ledger, or send it as JSON to Gate.
type ConnectorSettingField struct {
	Key    string `json:"key"`
	Secret bool   `json:"secret"`
	Value  string `json:"value"`
}
type ConnectorSettings struct {
	Kind             string                  `json:"kind"`
	DefinitionSHA256 string                  `json:"definitionSHA256,omitempty"`
	Endpoint         string                  `json:"endpoint,omitempty"`
	Fields           []ConnectorSettingField `json:"fields"`
}

func ConnectorSettingKey(k Key) bool { return k.Dataset == "connector-setting" && Digest(k.ID) }
func LogicalMetadataKey(k Key) bool  { return MetadataKey(k) || OpaqueLogicalKey(k) }
func ValidConnectorSettings(k Key, p ConnectorSettings) bool {
	if !ConnectorSettingKey(k) || !ValidID(p.Kind) || len(p.Kind) > 100 || len(p.Fields) == 0 || len(p.Fields) > 32 || ((p.DefinitionSHA256 != "") != (p.Endpoint != "")) || (p.DefinitionSHA256 != "" && (!Digest(p.DefinitionSHA256) || len(p.Endpoint) > 512 || !utf8.ValidString(p.Endpoint))) {
		return false
	}
	for i, f := range p.Fields {
		if !ValidID(f.Key) || len(f.Key) > 64 || !utf8.ValidString(f.Value) || len(f.Value) > 2048 || (i > 0 && p.Fields[i-1].Key >= f.Key) {
			return false
		}
	}
	return true
}
func SealConnectorSettings(ctx context.Context, draft Revision, p ConnectorSettings, recipients []RecipientPublic, authorize AuthorizeEnvelope) (ProtectedMetadata, error) {
	if !ValidConnectorSettings(draft.Key, p) {
		return ProtectedMetadata{}, ErrEnvelope
	}
	raw, e := json.Marshal(p)
	if e != nil {
		return ProtectedMetadata{}, ErrEnvelope
	}
	defer clear(raw)
	return sealLogicalPayload(ctx, draft, raw, recipients, authorize)
}
func OpenConnectorSettings(ctx context.Context, event Event, blob []byte, envelope RecipientEnvelope, expected Recipient, private hpke.PrivateKey, authorize AuthorizeEnvelope) (ConnectorSettings, error) {
	var p ConnectorSettings
	if !ConnectorSettingKey(event.Revision.Key) {
		return p, ErrEnvelope
	}
	raw, e := openLogicalPayload(ctx, event, blob, envelope, expected, private, authorize)
	if e != nil {
		return p, e
	}
	defer clear(raw)
	if len(raw) > 4096 || json.Unmarshal(raw, &p) != nil || !ValidConnectorSettings(event.Revision.Key, p) {
		return ConnectorSettings{}, ErrEnvelope
	}
	canon, e := json.Marshal(p)
	defer clear(canon)
	if e != nil || !bytes.Equal(canon, raw) {
		return ConnectorSettings{}, ErrEnvelope
	}
	return p, nil
}
