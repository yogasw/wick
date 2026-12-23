package replica

import (
	"bytes"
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

func ValidMetadata(k Key, m Metadata) bool { return validMetadata(k, m) }
func MetadataKey(k Key) bool               { return metadataKey(k) }
