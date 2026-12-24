package pqwrap

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"regexp"
)

// RegistrationProposal describes only public identity and encrypted bundle hashes.
type RegistrationProposal struct {
	Workspace          string            `json:"workspace"`
	Node               string            `json:"node"`
	Recipient          string            `json:"recipient"`
	KeyID              string            `json:"keyId"`
	KeyEpoch           uint32            `json:"keyEpoch"`
	ExpectedGeneration uint32            `json:"expectedGeneration"`
	Bundles            map[string]string `json:"bundles"`
}

// RegistrationIntent is the canonical proof-v1 input shared by core and plugin.
type RegistrationIntent struct {
	Action    string               `json:"action"`
	Workspace string               `json:"workspace"`
	ActorNode string               `json:"actor_node"`
	Proposal  RegistrationProposal `json:"proposal"`
}

// RegistrationPackage contains only scoped hybrid ciphertext and public metadata.
type RegistrationPackage struct {
	Intent           RegistrationIntent `json:"intent"`
	EncryptedBundles map[string]string  `json:"encryptedBundles"`
}

var registrationID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
var registrationHash = regexp.MustCompile(`^[a-f0-9]{64}$`)

// Validate checks the canonical scope and every encrypted bundle hash without
// opening any private key. The Security worker independently repeats this check.
func (p RegistrationPackage) Validate() error {
	i, proposal := p.Intent, p.Intent.Proposal
	if i.Action != "stage_kms_registration" || i.Workspace != proposal.Workspace || i.ActorNode != proposal.Node ||
		!registrationID.MatchString(proposal.Workspace) || !registrationID.MatchString(proposal.Node) ||
		!registrationHash.MatchString(proposal.Recipient) || !registrationHash.MatchString(proposal.KeyID) ||
		proposal.KeyEpoch == 0 || proposal.ExpectedGeneration == ^uint32(0) ||
		len(proposal.Bundles) == 0 || len(proposal.Bundles) > 2 || len(proposal.Bundles) != len(p.EncryptedBundles) {
		return errors.New("invalid workspace KMS registration")
	}
	for scope, digest := range proposal.Bundles {
		if scope != CoreStore && scope != ExchangeStore || !registrationHash.MatchString(digest) {
			return errors.New("invalid workspace KMS bundle scope")
		}
		encoded := p.EncryptedBundles[scope]
		raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
		actual := sha256.Sum256(raw)
		if err != nil || len(raw) != 1200 || base64.RawURLEncoding.EncodeToString(raw) != encoded || hex.EncodeToString(actual[:]) != digest {
			return errors.New("invalid workspace KMS encrypted bundle")
		}
	}
	return nil
}
