// Package replica is the shared cryptographic wire contract for the Wick
// core and its service plugin. It neither grants permissions nor opens DBs.
package replica

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

var ErrInvalid = errors.New("invalid logical revision")

const maxParents = 64

// Key is a stable workspace-scoped ID assigned by a reviewed dataset adapter.
// IDs must not be inferred from local SQL primary keys or display names.
type Key struct {
	Dataset string `json:"dataset"`
	ID      string `json:"id"`
}

// Revision is an immutable signed-message body. BlobSHA identifies one
// canonical encrypted content object shared by authorized replicas. A delete
// has no blob. Each recipient gets a separately authorized key envelope;
// recipient-specific ciphertext must not change the common revision ID.
// An import adapter must verify this exact blob, grant and recipient envelope.
// Actor is an enrolled device identity; Seq is per (record, actor), persisted
// with the local change. Parents are exact earlier revision IDs, sorted.
type Revision struct {
	Workspace string   `json:"workspace"`
	Key       Key      `json:"key"`
	Actor     string   `json:"actor"`
	Seq       uint64   `json:"seq"`
	Epoch     uint64   `json:"epoch"`
	Parents   []string `json:"parents"`
	Deleted   bool     `json:"deleted"`
	BlobSHA   string   `json:"blob_sha"`
}

type Event struct {
	ID       string
	Revision Revision
}

func validID(s string) bool {
	if len(s) < 1 || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}
func digest(s string) bool {
	if len(s) != 64 || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
func keyValid(k Key) bool {
	switch k.Dataset {
	case "connector", "connector-account", "connector-setting", "connector-definition", "shared-setting":
		return validID(k.ID)
	default:
		return false
	}
}
func RevisionID(r Revision) (string, error) {
	if !validID(r.Workspace) || !keyValid(r.Key) || !validID(r.Actor) || r.Seq == 0 || r.Epoch == 0 || len(r.Parents) > maxParents || (r.Deleted && r.BlobSHA != "") || (!r.Deleted && !digest(r.BlobSHA)) {
		return "", ErrInvalid
	}
	for i, p := range r.Parents {
		if !digest(p) || (i > 0 && r.Parents[i-1] >= p) {
			return "", ErrInvalid
		}
	}
	// Normalize empty parent lists to prevent multiple IDs for the same event.
	if len(r.Parents) == 0 {
		r.Parents = nil
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return "", ErrInvalid
	}
	d := sha256.Sum256(append([]byte("wick/logical-revision/v1\x00"), raw...))
	return hex.EncodeToString(d[:]), nil
}
func copyEvent(e Event) Event {
	e.Revision.Parents = append([]string(nil), e.Revision.Parents...)
	return e
}
func ValidID(v string) bool { return validID(v) }
func Digest(v string) bool  { return digest(v) }
func ValidKey(k Key) bool   { return keyValid(k) }
