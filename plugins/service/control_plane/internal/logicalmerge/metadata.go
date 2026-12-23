package logicalmerge

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Metadata is the deliberately narrow first detached adapter. Connector
// kind/label are descriptive only, never executable definitions. The sole
// permitted setting is the non-security UI config card collapse preference.
type Metadata struct {
	Kind                  string `json:"kind,omitempty"`
	Label                 string `json:"label,omitempty"`
	ConfigGroupsCollapsed *bool  `json:"config_groups_collapsed,omitempty"`
}

const ConfigGroupsCollapsed = "config_groups_collapsed"

type ConnectorMapping struct {
	StableID string
	LocalID  string
	Kind     string
}

type MetadataProjection struct {
	Key      Key
	Metadata Metadata
}

func safeLabel(v string) bool {
	if v == "" || len(v) > 255 || !utf8.ValidString(v) || strings.TrimSpace(v) != v {
		return false
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func metadataKey(key Key) bool {
	return (key.Dataset == "connector" && validID(key.ID)) || (key.Dataset == "shared-setting" && key.ID == ConfigGroupsCollapsed)
}
func validMetadata(key Key, m Metadata) bool {
	switch key.Dataset {
	case "connector":
		return validID(m.Kind) && len(m.Kind) <= 100 && safeLabel(m.Label) && m.ConfigGroupsCollapsed == nil
	case "shared-setting":
		return key.ID == ConfigGroupsCollapsed && m.Kind == "" && m.Label == "" && m.ConfigGroupsCollapsed != nil
	default:
		return false
	}
}

// DecodeMetadata validates the exact canonical, narrowly typed plaintext
// opened from an authorized encrypted common blob. Unknown fields, duplicate
// keys, alternate encodings and extra credential material are rejected.
func DecodeMetadata(key Key, raw []byte) (Metadata, error) {
	var m Metadata
	if len(raw) > 4096 {
		return m, ErrMetadataScope
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&m) != nil || !validMetadata(key, m) {
		return Metadata{}, ErrMetadataScope
	}
	canonical, err := json.Marshal(m)
	if err != nil || !bytes.Equal(canonical, raw) {
		return Metadata{}, ErrMetadataScope
	}
	return m, nil
}

var ErrMetadataScope = errors.New("detached metadata projection denied")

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
