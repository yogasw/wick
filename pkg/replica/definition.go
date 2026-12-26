package replica

import (
	"bytes"
	"context"
	"crypto/hpke"
	"encoding/json"
)

const MaxDefinitionCipher = 32768

// An HTTP-only custom definition, transported encrypted and imported as a
// disabled definition. No local IDs, ACLs, MCP server auth or runtime flags.
type ConnectorDefinition struct {
	Key         string          `json:"key"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Source      string          `json:"source"`
	Configs     json.RawMessage `json:"configs"`
	Ops         json.RawMessage `json:"ops"`
	SourceMeta  json.RawMessage `json:"sourceMeta"`
}

func ConnectorDefinitionKey(k Key) bool { return k.Dataset == "connector-definition" && Digest(k.ID) }
func OpaqueLogicalKey(k Key) bool       { return ConnectorSettingKey(k) || ConnectorDefinitionKey(k) }
func LogicalCipherLimit(k Key) int {
	if ConnectorDefinitionKey(k) {
		return MaxDefinitionCipher
	}
	return maxMetadataCipher
}
func DefinitionDigest(d ConnectorDefinition) string {
	var c, o, m bytes.Buffer
	if json.Compact(&c, d.Configs) != nil || json.Compact(&o, d.Ops) != nil || json.Compact(&m, d.SourceMeta) != nil {
		return ""
	}
	b, e := json.Marshal([]string{"wick/custom-portability/v1", d.Key, d.Source, d.Name, d.Description, c.String(), o.String(), m.String()})
	if e != nil {
		return ""
	}
	defer clear(b)
	return Fingerprint(b)
}
func ValidConnectorDefinition(k Key, d ConnectorDefinition) bool {
	if !ConnectorDefinitionKey(k) || !ValidID(d.Key) || len(d.Key) > 100 || d.Name == "" || len(d.Name) > 255 || len(d.Description) > 2048 || (d.Source != "curl" && d.Source != "manual") || !Digest(DefinitionDigest(d)) {
		return false
	}
	b, e := json.Marshal(d)
	defer clear(b)
	return e == nil && len(b) <= MaxDefinitionCipher-28
}
func SealConnectorDefinition(ctx context.Context, draft Revision, p ConnectorDefinition, recipients []RecipientPublic, authorize AuthorizeEnvelope) (ProtectedMetadata, error) {
	if !ValidConnectorDefinition(draft.Key, p) {
		return ProtectedMetadata{}, ErrEnvelope
	}
	b, e := json.Marshal(p)
	if e != nil {
		return ProtectedMetadata{}, ErrEnvelope
	}
	defer clear(b)
	return sealLogicalPayload(ctx, draft, b, recipients, authorize)
}
func OpenConnectorDefinition(ctx context.Context, event Event, blob []byte, envelope RecipientEnvelope, expected Recipient, private hpke.PrivateKey, authorize AuthorizeEnvelope) (ConnectorDefinition, error) {
	var d ConnectorDefinition
	if !ConnectorDefinitionKey(event.Revision.Key) {
		return d, ErrEnvelope
	}
	b, e := openLogicalPayload(ctx, event, blob, envelope, expected, private, authorize)
	if e != nil {
		return d, e
	}
	defer clear(b)
	if json.Unmarshal(b, &d) != nil || !ValidConnectorDefinition(event.Revision.Key, d) {
		return ConnectorDefinition{}, ErrEnvelope
	}
	c, e := json.Marshal(d)
	defer clear(c)
	if e != nil || !bytes.Equal(c, b) {
		return ConnectorDefinition{}, ErrEnvelope
	}
	return d, nil
}
