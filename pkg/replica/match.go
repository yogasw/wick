package replica

import "encoding/json"

// Match heads disclose only authority revision IDs, not plaintext digests or
// settings. The core signs only heads it independently verifies against its
// actual current approved local record and durable applied state.
const MatchDomain = "wick/replica-match/v1\x00"

type MatchHead struct {
	Key        Key    `json:"key"`
	Revision   string `json:"revision"`
	Deleted    bool   `json:"deleted"`
	Commitment string `json:"commitment"`
}
type MatchClaims struct {
	Workspace     string      `json:"workspace"`
	GraphID       string      `json:"graphId"`
	Epoch         uint64      `json:"epoch"`
	MappingDigest string      `json:"mappingDigest"`
	Node          string      `json:"node"`
	At            int64       `json:"at"`
	Heads         []MatchHead `json:"heads"`
}
type MatchEvidence struct {
	MatchClaims
	Signature string `json:"signature"`
}

func MatchScopeDigest(c CohortClaims) string {
	if len(c.Members) != 2 || len(c.Records) == 0 || len(c.Records) > 1024 {
		return ""
	}
	b, e := json.Marshal([]any{"wick-replica-match-scope-v1", c.Workspace, c.Graph, c.Epoch, []string{c.Members[0].Node, c.Members[1].Node}, c.Records})
	if e != nil {
		return ""
	}
	return Fingerprint(b)
}
func MatchRevisionCommitment(revision string) string {
	if !Digest(revision) {
		return ""
	}
	return Fingerprint([]byte("wick/verified-record-revision/v1\x00" + revision))
}
