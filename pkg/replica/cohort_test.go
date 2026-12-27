package replica

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestVerifySignedExactCohort(t *testing.T) {
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	members := make([]CohortMember, 2)
	for i, node := range []string{"kilo", "termux"} {
		k, e := hpke.MLKEM768X25519().GenerateKey()
		if e != nil {
			t.Fatal(e)
		}
		pub := k.PublicKey().Bytes()
		members[i] = CohortMember{Node: node, RecoveryFingerprint: Fingerprint(pub), GrantEpoch: 1, RecoveryPublic: base64.RawURLEncoding.EncodeToString(pub), PolicySHA256: strings.Repeat("a", 64)}
	}
	der, e := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if e != nil {
		t.Fatal(e)
	}
	record := Key{Dataset: "connector", ID: "stable"}
	p := MappingOwnerProposal{Approval: MappingOwnerApproval{Workspace: "lab", Graph: strings.Repeat("b", 64), Node: "kilo", Epoch: 1, RecordKeys: []Key{record}, RecoveryFingerprint: members[0].RecoveryFingerprint, PolicySHA256: members[0].PolicySHA256, RemoteFingerprint: Fingerprint(der)}, RecoveryPublic: members[0].RecoveryPublic}
	now := time.Now()
	c := CohortClaims{Workspace: p.Approval.Workspace, Graph: p.Approval.Graph, Node: "kilo", Epoch: 1, Records: []Key{record}, Members: members, IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(time.Minute).UnixMilli()}
	sign := func(c CohortClaims) SignedCohort {
		raw, _ := json.Marshal(c)
		h := sha256.Sum256(append([]byte(CohortDomain), raw...))
		r, s, e := ecdsa.Sign(rand.Reader, key, h[:])
		if e != nil {
			t.Fatal(e)
		}
		b := make([]byte, 64)
		r.FillBytes(b[:32])
		s.FillBytes(b[32:])
		return SignedCohort{c, base64.RawURLEncoding.EncodeToString(b)}
	}
	v := sign(c)
	if m, e := VerifyCohort(v, p, &key.PublicKey, now); e != nil || len(m) != 2 {
		t.Fatal("valid cohort denied", e)
	}
	bad := c
	bad.Records = []Key{{Dataset: "connector", ID: "other"}}
	if _, e := VerifyCohort(sign(bad), p, &key.PublicKey, now); e == nil {
		t.Fatal("scope expansion accepted")
	}
	bad = c
	bad.Members = append([]CohortMember(nil), members...)
	bad.Members[1].RecoveryPublic = members[0].RecoveryPublic
	if _, e := VerifyCohort(sign(bad), p, &key.PublicKey, now); e == nil {
		t.Fatal("substituted peer key accepted")
	}
	if _, e := VerifyCohort(v, p, &key.PublicKey, now.Add(2*time.Minute)); e == nil {
		t.Fatal("expired cohort accepted")
	}

	// The first lineage successor needs a new local approved epoch. A valid
	// remote signature cannot retarget the old local policy or invent epoch 3.
	successor := c
	successor.Epoch = 2
	successor.Members = append([]CohortMember(nil), members...)
	for i := range successor.Members {
		successor.Members[i].GrantEpoch = 2
	}
	approved := p
	approved.Approval.Epoch = 2
	if m, e := VerifyCohort(sign(successor), approved, &key.PublicKey, now); e != nil || len(m) != 2 || m[0].Grant.GrantEpoch != 2 {
		t.Fatal("exact successor denied", e)
	}
	if _, e := VerifyCohort(sign(successor), p, &key.PublicKey, now); e == nil {
		t.Fatal("successor accepted under old local proposal")
	}
	if _, e := VerifyCohort(v, approved, &key.PublicKey, now); e == nil {
		t.Fatal("old signed cohort accepted under successor proposal")
	}
	mixed := successor
	mixed.Members = append([]CohortMember(nil), successor.Members...)
	mixed.Members[0].GrantEpoch = 1
	if _, e := VerifyCohort(sign(mixed), approved, &key.PublicKey, now); e == nil {
		t.Fatal("mixed successor member epochs accepted")
	}
	future := successor
	future.Epoch = 3
	future.Members = append([]CohortMember(nil), successor.Members...)
	for i := range future.Members {
		future.Members[i].GrantEpoch = 3
	}
	unreviewed := approved
	unreviewed.Approval.Epoch = 3
	if _, e := VerifyCohort(sign(future), unreviewed, &key.PublicKey, now); e == nil {
		t.Fatal("unsupported future epoch accepted")
	}
}
