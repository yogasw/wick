package chunkwire

import "regexp"

var identity = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
var digest = regexp.MustCompile(`^[a-f0-9]{64}$`)

// Intent has a distinct compact proof contract from bounded
// snapshots. Index must be present for every per-chunk operation, even zero.
type Intent struct {
	Action         string `json:"action"`
	Workspace      string `json:"workspace"`
	ActorNode      string `json:"actor_node"`
	ManifestSHA256 string `json:"manifestSHA256"`
	Index          *int   `json:"index,omitempty"`
	ChunkSHA256    string `json:"chunkSHA256,omitempty"`
	Count          int    `json:"count,omitempty"`
}

func (i Intent) Valid() bool {
	if !identity.MatchString(i.Workspace) || !identity.MatchString(i.ActorNode) || !digest.MatchString(i.ManifestSHA256) {
		return false
	}
	switch i.Action {
	case "receipt", "begin", "commit", "renew_receipt":
		return i.Index == nil && i.ChunkSHA256 == "" && i.Count == 0
	case "status", "stage", "promote", "verify", "ensure", "read_chunk":
		return i.Index != nil && *i.Index >= 0 && *i.Index < 10000 && digest.MatchString(i.ChunkSHA256) && i.Count == 0
	case "ensure_range":
		return i.Index != nil && *i.Index >= 0 && *i.Index < 512 && i.Count >= 2 && i.Count <= 4 && *i.Index+i.Count <= 512 && digest.MatchString(i.ChunkSHA256)
	default:
		return false
	}
}
