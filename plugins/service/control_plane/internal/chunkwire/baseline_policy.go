package chunkwire

const VerifyBaselinePolicy = "verify_policy"

// BaselinePolicyIntent checks only remote authorization for an exact
// independently owner-approved cloud scope. Local paths and policy
// revision remain bound by the separate local owner signature.
type BaselinePolicyIntent struct {
	Action              string `json:"action"`
	Workspace           string `json:"workspace"`
	ActorNode           string `json:"actor_node"`
	Dataset             string `json:"dataset"`
	Sender              string `json:"sender"`
	Receiver            string `json:"receiver"`
	KeyID               string `json:"keyId"`
	KeyEpoch            uint32 `json:"keyEpoch"`
	Generation          uint64 `json:"generation"`
	RecoveryFingerprint string `json:"recoveryFingerprint"`
	EnvelopeSHA256      string `json:"envelopeSHA256"`
	Mode                string `json:"mode"`
	GraphID             string `json:"graphId"`
	PolicyEpoch         uint64 `json:"policyEpoch"`
}

func (i BaselinePolicyIntent) Valid() bool {
	if i.Action != VerifyBaselinePolicy || i.PolicyEpoch == 0 || i.PolicyEpoch > (1<<53)-1 || !identity.MatchString(i.Workspace) || !identity.MatchString(i.ActorNode) || i.KeyEpoch == 0 || i.Generation == 0 || i.Generation > (1<<53)-1 || !digest.MatchString(i.RecoveryFingerprint) || !digest.MatchString(i.EnvelopeSHA256) || !digest.MatchString(i.GraphID) {
		return false
	}
	for _, v := range []string{i.Dataset, i.Sender, i.Receiver, i.KeyID} {
		if !keyComponent.MatchString(v) {
			return false
		}
	}
	return (i.Mode == "backup" && i.ActorNode == i.Sender) || (i.Mode == "restore" && i.ActorNode == i.Receiver)
}

type BaselinePolicyResponse struct {
	Current             bool   `json:"current"`
	Workspace           string `json:"workspace"`
	Dataset             string `json:"dataset"`
	Sender              string `json:"sender"`
	Receiver            string `json:"receiver"`
	KeyID               string `json:"keyId"`
	KeyEpoch            uint32 `json:"keyEpoch"`
	Generation          uint64 `json:"generation"`
	RecoveryFingerprint string `json:"recoveryFingerprint"`
	EnvelopeSHA256      string `json:"envelopeSHA256"`
	Mode                string `json:"mode"`
	GraphID             string `json:"graphId"`
	HeadGeneration      uint64 `json:"headGeneration"`
	PolicyEpoch         uint64 `json:"policyEpoch"`
}

func (r BaselinePolicyResponse) Matches(i BaselinePolicyIntent) bool {
	if !i.Valid() || !r.Current || r.PolicyEpoch != i.PolicyEpoch || r.Workspace != i.Workspace || r.Dataset != i.Dataset || r.Sender != i.Sender || r.Receiver != i.Receiver || r.KeyID != i.KeyID || r.KeyEpoch != i.KeyEpoch || r.Generation != i.Generation || r.RecoveryFingerprint != i.RecoveryFingerprint || r.EnvelopeSHA256 != i.EnvelopeSHA256 || r.Mode != i.Mode || r.GraphID != i.GraphID || r.PolicyEpoch == 0 || r.PolicyEpoch > (1<<53)-1 {
		return false
	}
	return r.HeadGeneration == i.Generation || (i.Mode == "backup" && r.HeadGeneration == i.Generation-1)
}
