package chunkwire

import "regexp"

const (
	KeyEnvelopeSnapshot  = "snapshot"
	KeyEnvelopeDelta     = "delta"
	KeyEnvelopeWorkspace = "workspace-recovery"
	// KeyEnvelopeWorkspaceDelta is the source delta key wrapped to the shared
	// workspace key, readable only by an approved read-only mirror.
	KeyEnvelopeWorkspaceDelta = "workspace-delta"
	StoreKeyEnvelope          = "store_key_envelope"
	ReadKeyEnvelope           = "read_key_envelope"
)

var keyComponent = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// KeyEnvelopeIntent is the exact canonical proof body shared with the
// private recovery-envelope machine ingress and registry.
type KeyEnvelopeIntent struct {
	Action              string `json:"action"`
	Workspace           string `json:"workspace"`
	ActorNode           string `json:"actor_node"`
	Purpose             string `json:"purpose"`
	Dataset             string `json:"dataset"`
	Sender              string `json:"sender"`
	Receiver            string `json:"receiver"`
	KeyID               string `json:"keyId"`
	KeyEpoch            uint32 `json:"keyEpoch"`
	RecoveryFingerprint string `json:"recoveryFingerprint"`
	EnvelopeSHA256      string `json:"envelopeSHA256"`
}

func (i KeyEnvelopeIntent) Valid() bool {
	if !identity.MatchString(i.Workspace) || !identity.MatchString(i.ActorNode) ||
		(i.Purpose != KeyEnvelopeSnapshot && i.Purpose != KeyEnvelopeDelta && i.Purpose != KeyEnvelopeWorkspace && i.Purpose != KeyEnvelopeWorkspaceDelta) || i.KeyEpoch == 0 ||
		!digest.MatchString(i.RecoveryFingerprint) || !digest.MatchString(i.EnvelopeSHA256) {
		return false
	}
	for _, v := range []string{i.Dataset, i.Sender, i.Receiver, i.KeyID} {
		if !keyComponent.MatchString(v) {
			return false
		}
	}
	if i.Sender == KeyEnvelopeWorkspace {
		return false
	}
	if i.Purpose == KeyEnvelopeWorkspaceDelta {
		return i.Receiver == KeyEnvelopeWorkspace && ((i.Action == StoreKeyEnvelope && i.ActorNode == i.Sender) ||
			(i.Action == ReadKeyEnvelope && i.ActorNode != i.Sender && i.ActorNode != KeyEnvelopeWorkspace))
	}
	if i.Purpose == KeyEnvelopeWorkspace {
		return i.Receiver == KeyEnvelopeWorkspace && i.Action == StoreKeyEnvelope && i.ActorNode == i.Sender
	}
	if i.Receiver == KeyEnvelopeWorkspace {
		return false
	}
	return (i.Action == StoreKeyEnvelope && i.ActorNode == i.Sender) || (i.Action == ReadKeyEnvelope && i.ActorNode == i.Receiver)
}
