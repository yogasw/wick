package logicalmerge

import (
	"context"
	"database/sql"
	"github.com/yogasw/wick/pkg/replica"
)

type Metadata = replica.Metadata

const ConfigGroupsCollapsed = replica.ConfigGroupsCollapsed

type ConnectorMapping struct {
	StableID string
	LocalID  string
	Kind     string
}

type MetadataProjection struct {
	Key      Key
	Metadata Metadata
}

func metadataKey(k Key) bool                             { return replica.MetadataKey(k) }
func validMetadata(k Key, m Metadata) bool               { return replica.ValidMetadata(k, m) }
func DecodeMetadata(k Key, raw []byte) (Metadata, error) { return replica.DecodeMetadata(k, raw) }

var ErrMetadataScope = replica.ErrMetadataScope

// ProjectMetadata reads exact explicitly mapped Wick connector rows and the
// single allowlisted app config using a trusted read-only snapshot transaction.
// A mapping is supplied by the independently authorized stable-ID resolver;
// it is never inferred from a matching local ID, name or connector kind.
// No credentials, descriptions, permissions, local settings, or runtime state
// are selected. This helper never modifies Wick databases.
func ProjectMetadata(ctx context.Context, tx *sql.Tx, mappings []ConnectorMapping, includeUICollapse bool) ([]MetadataProjection, error) {
	if tx == nil || len(mappings) > maxEvents {
		return nil, ErrMetadataScope
	}
	out := make([]MetadataProjection, 0, len(mappings)+1)
	stable, local := make(map[string]bool), make(map[string]bool)
	for _, mapping := range mappings {
		if !validID(mapping.StableID) || !validID(mapping.LocalID) || len(mapping.LocalID) > 36 ||
			!validID(mapping.Kind) || len(mapping.Kind) > 100 || stable[mapping.StableID] || local[mapping.LocalID] {
			return nil, ErrMetadataScope
		}
		stable[mapping.StableID] = true
		local[mapping.LocalID] = true
		var kind, label string
		err := tx.QueryRowContext(ctx, `SELECT key,label FROM main.connectors WHERE id COLLATE BINARY=?`, mapping.LocalID).Scan(&kind, &label)
		if err != nil || kind != mapping.Kind {
			return nil, ErrMetadataScope
		}
		key := Key{Dataset: "connector", ID: mapping.StableID}
		m := Metadata{Kind: kind, Label: label}
		if !validMetadata(key, m) {
			return nil, ErrMetadataScope
		}
		out = append(out, MetadataProjection{key, m})
	}
	if includeUICollapse {
		var value string
		// Predicate matches the actual Wick config descriptor (bool), refuses
		// secret/unknown/locked/regenerable/required rows before selecting value.
		err := tx.QueryRowContext(ctx, `SELECT value FROM main.configs
WHERE owner COLLATE BINARY='' AND key COLLATE BINARY=? AND type COLLATE BINARY='bool'
AND is_secret=0 AND locked=0 AND can_regenerate=0 AND required=0`, ConfigGroupsCollapsed).Scan(&value)
		if err != nil || (value != "true" && value != "false") {
			return nil, ErrMetadataScope
		}
		v := value == "true"
		out = append(out, MetadataProjection{Key{Dataset: "shared-setting", ID: ConfigGroupsCollapsed}, Metadata{ConfigGroupsCollapsed: &v}})
	}
	return out, nil
}
