package replication

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/google/uuid"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/pkg/replica"
)

// ConnectorCatalog has only opaque workload keys. The private snapshot never
// leaves core; neither UUIDs, owner IDs, labels nor module names are wire data.
type ConnectorCatalog = replica.ConnectorCatalog
type privateConnectorCatalog struct {
	Public      ConnectorCatalog
	Owner       string
	Rows        []connectors.JoinCatalogRow
	SettingPins map[replica.Key]struct{ Definition, Endpoint string }
}

func (s *MetadataService) privateCatalog(ctx context.Context, f TrustFile, authorize func(context.Context) error) (privateConnectorCatalog, error) {
	if s == nil || s.Connectors == nil || authorize == nil || authorize(ctx) != nil || !replica.ValidID(f.Workspace) || !replica.Digest(f.Graph) || !replica.ValidID(f.Node) || f.Epoch == 0 {
		return privateConnectorCatalog{}, ErrDenied
	}
	owner, rows, err := s.Connectors.JoinCatalog(ctx, f.Workspace, authorize)
	if err != nil {
		return privateConnectorCatalog{}, ErrDenied
	}
	c := privateConnectorCatalog{Owner: owner, Rows: rows, SettingPins: map[replica.Key]struct{ Definition, Endpoint string }{}, Public: ConnectorCatalog{Workspace: f.Workspace, Graph: f.Graph, Node: f.Node, Epoch: f.Epoch, Keys: []replica.Key{}}}
	if len(c.Rows) > 256 {
		return privateConnectorCatalog{}, ErrDenied
	}
	seen := map[replica.Key]bool{}
	for i := range c.Rows {
		r := &c.Rows[i]
		if r.Identity.StableID == "" {
			// Installation + workspace domain separates independently created
			// rows even if both installations happen to contain the same UUID.
			r.Identity.StableID = replica.Fingerprint([]byte("wick/connector-origin/v1\x00" + f.Workspace + "\x00" + f.Node + "\x00" + r.Identity.LocalID))
		}
		k := replica.Key{Dataset: "connector", ID: r.Identity.StableID}
		if seen[k] || !replica.MetadataKey(k) {
			return privateConnectorCatalog{}, ErrDenied
		}
		seen[k] = true
		c.Public.Keys = append(c.Public.Keys, k)
		var defDigest string
		if s.Custom != nil {
			if def, err := s.Custom.CaptureReplicaDefinition(ctx, r.Identity.Kind, r.Identity.LocalID, r.Identity.Owner); err == nil {
				defDigest = replica.DefinitionDigest(def)
				key := replica.Key{Dataset: "connector-definition", ID: k.ID}
				c.Public.Keys = append(c.Public.Keys, key)
				c.SettingPins[key] = struct{ Definition, Endpoint string }{defDigest, ""}
			}
		}
		if s.Configs != nil {
			if v, err := s.Configs.CaptureReplicaConnector(ctx, coreConfigIdentity(r.Identity), authorize); err == nil && (v.DefinitionSHA256 == "" || v.DefinitionSHA256 == defDigest) {
				key := replica.Key{Dataset: "connector-setting", ID: k.ID}
				c.Public.Keys = append(c.Public.Keys, key)
				c.SettingPins[key] = struct{ Definition, Endpoint string }{v.DefinitionSHA256, v.Endpoint}
			}
		}
	}
	if len(c.Public.Keys) > 256 {
		return privateConnectorCatalog{}, ErrDenied
	}
	sort.Slice(c.Public.Keys, func(i, j int) bool {
		a, b := c.Public.Keys[i], c.Public.Keys[j]
		return a.Dataset < b.Dataset || a.Dataset == b.Dataset && a.ID < b.ID
	})
	return c, nil
}

// BuildConnectorDraft validates a remotely derived union against the exact
// local catalog, then assigns private local identities. The returned policy
// is not active: PrepareCoreProposal and the owner's signed approval are
// still necessary. Foreign IDs are fresh, deterministic local UUIDs; first
// authenticated delivery binds the encrypted connector kind.
func (s *MetadataService) buildConnectorDraft(ctx context.Context, f TrustFile, union []replica.Key, catalog ConnectorCatalog, authorize func(context.Context) error) (LocalPolicy, error) {
	c, err := s.privateCatalog(ctx, f, authorize)
	if err != nil || hashJSON(c.Public) != hashJSON(catalog) || len(union) == 0 || len(union) > 256 {
		return LocalPolicy{}, ErrDenied
	}
	local := map[replica.Key]connectors.JoinCatalogRow{}
	for _, r := range c.Rows {
		local[replica.Key{Dataset: "connector", ID: r.Identity.StableID}] = r
	}
	seen := map[replica.Key]bool{}
	p := LocalPolicy{Workspace: f.Workspace, Graph: f.Graph, Node: f.Node, RecoveryFingerprint: f.RecoveryFingerprint, Epoch: f.Epoch}
	for i, k := range union {
		if !replica.LogicalMetadataKey(k) || (k.Dataset != "connector" && !replica.OpaqueLogicalKey(k)) || seen[k] || (i > 0 && (union[i-1].Dataset > k.Dataset || union[i-1].Dataset == k.Dataset && union[i-1].ID >= k.ID)) {
			return LocalPolicy{}, ErrDenied
		}
		seen[k] = true
		if replica.OpaqueLogicalKey(k) {
			if !seen[replica.Key{Dataset: "connector", ID: k.ID}] {
				return LocalPolicy{}, ErrDenied
			}
			pin := c.SettingPins[k]
			p.Records = append(p.Records, LocalRecordPolicy{Key: k, Capture: true, Apply: true, PortableDefinitionSHA256: pin.Definition, PortableEndpoint: pin.Endpoint})
			continue
		}
		if r, ok := local[k]; ok {
			label := r.Label
			p.Records = append(p.Records, LocalRecordPolicy{Key: k, Local: r.Identity, InitialLabel: &label, Capture: true, Apply: true})
			delete(local, k)
		} else {
			raw, _ := json.Marshal([]string{"wick/connector-local/v1", f.Workspace, f.Graph, f.Node, k.ID})
			id := uuid.NewSHA1(uuid.NameSpaceOID, raw).String()
			p.Records = append(p.Records, LocalRecordPolicy{Key: k, Local: connectors.JoinConnectorIdentity{Workspace: f.Workspace, StableID: k.ID, LocalID: id, Owner: c.Owner}, Capture: true, Apply: true})
		}
	}
	for _, k := range catalog.Keys {
		if !seen[k] {
			return LocalPolicy{}, ErrDenied
		}
	}
	if len(local) != 0 || authorize(ctx) != nil {
		return LocalPolicy{}, ErrDenied
	}
	return p, nil
}
