//go:build linux && !android

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/pkg/replica"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

func TestBaselineOwnerDelegationExactAndSourceRecoveryNotCopied(t *testing.T) {
	now := time.Now()
	owner, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pin := func() string {
		p, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		raw, _ := x509.MarshalPKIXPublicKey(&p.PublicKey)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	join, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	joinDER, _ := x509.MarshalPKIXPublicKey(&join.PublicKey)
	pins := nodeclient.JoinBootstrapPins{JoinPublicDER: base64.RawURLEncoding.EncodeToString(joinDER), OwnerPublicDER: pin(), ReceiptPublicDER: pin(), RemotePublicDER: pin()}
	recovery, _ := hpke.MLKEM768X25519().GenerateKey()
	fingerprint := replica.Fingerprint(recovery.PublicKey().Bytes())
	home := t.TempDir()
	if e := os.Chmod(home, 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("HOME", home)
	recoveryDir := filepath.Join(home, "baseline-recovery")
	if e := os.Mkdir(recoveryDir, 0700); e != nil {
		t.Fatal(e)
	}
	rp := filepath.Join(recoveryDir, "original-key.bin")
	raw, _ := recovery.Bytes()
	defer clear(raw)
	if e := os.WriteFile(rp, raw, 0600); e != nil {
		t.Fatal(e)
	}
	a := baselineRootAnchor{Workspace: "lab", NodeID: "kilo", GraphID: strings.Repeat("a", 64), MachineOrigin: "https://device.example.test", State: filepath.Join(home, "state"), Credential: filepath.Join(home, "device.key")}
	v := verifiedBaselineProvisioning{owner: &owner.PublicKey, trust: baselineProductionTrust{RecoveryFingerprint: fingerprint, RecoveryPrivatePath: rp}, policy: nodeBaselinePolicy{RecoveryFingerprint: fingerprint}}
	d := nodeclient.JoinDecision{Workspace: a.Workspace, SourceNode: a.NodeID, GraphID: a.GraphID, Dataset: "all", Strategy: "logical-merge", ManifestDigest: strings.Repeat("b", 64), ReceiptDigest: strings.Repeat("c", 64), TicketHash: base64.RawURLEncoding.EncodeToString(make([]byte, 32)), Generation: 1, KeyEpoch: 1, ExpiresAt: now.Add(time.Minute).UnixMilli(), Signature: "fixture"}
	q := nodeclient.SourceJoinTrustClaims{Decision: d, Pins: pins, SourceRecoveryFingerprint: fingerprint, Origin: a.MachineOrigin, IssuedAt: now.Add(-time.Second).UnixMilli(), ExpiresAt: d.ExpiresAt + 300000}
	sign := func(c nodeclient.SourceJoinTrustClaims) nodeclient.SignedSourceJoinTrust {
		b, _ := json.Marshal(c)
		digest := sha256.Sum256(append([]byte(sourceJoinTrustDomain), b...))
		s, _ := ecdsa.SignASN1(rand.Reader, owner, digest[:])
		return nodeclient.SignedSourceJoinTrust{Claims: c, Signature: s}
	}
	signed := sign(q)
	got, e := verifySourceJoinTrust(&signed, d, a, v, now)
	if e != nil || !got.Equal(&join.PublicKey) {
		t.Fatal("valid source delegation denied")
	}
	tampered := signed
	tampered.Claims.Pins.OwnerPublicDER = pin()
	if _, e = verifySourceJoinTrust(&tampered, d, a, v, now); e == nil {
		t.Fatal("tampered pin accepted")
	}
	wrong := d
	wrong.ReceiptDigest = strings.Repeat("d", 64)
	if _, e = verifySourceJoinTrust(&signed, wrong, a, v, now); e == nil {
		t.Fatal("wrong receipt accepted")
	}
	wrongRecovery := q
	wrongRecovery.SourceRecoveryFingerprint = strings.Repeat("d", 64)
	sr := sign(wrongRecovery)
	if _, e = verifySourceJoinTrust(&sr, d, a, v, now); e == nil {
		t.Fatal("wrong recovery key accepted")
	}
	if _, e = verifySourceJoinTrust(&signed, d, a, v, now.Add(10*time.Minute)); e == nil {
		t.Fatal("expired delegation accepted")
	}
	// The existing recovery key stays at its original protected path.
	if e = installSourceJoinTrust(a, v, q); e != nil {
		t.Fatal(e)
	}
	if e = installSourceJoinTrust(a, v, q); e != nil {
		t.Fatal("exact retry denied", e)
	}
	path := filepath.Join(home, ".config", "wick-control-plane", "replica-trust.json")
	body, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	var trust struct {
		RecoveryPrivatePath string `json:"recoveryPrivatePath"`
		RecoveryFingerprint string `json:"recoveryFingerprint"`
		PermitDirectory     string `json:"permitDirectory"`
	}
	if json.Unmarshal(body, &trust) != nil || trust.RecoveryPrivatePath != rp || trust.RecoveryFingerprint != fingerprint {
		t.Fatal("source trust wrong")
	}
	if _, e = os.Stat(filepath.Join(trust.PermitDirectory, "recovery-private.bin")); !os.IsNotExist(e) {
		t.Fatal("source key copied")
	}
	bad := q
	bad.Pins.OwnerPublicDER = pin()
	if e = installSourceJoinTrust(a, v, bad); e == nil {
		t.Fatal("existing trust pin replaced")
	}
}

// Optional vector emitted by the actual local Workerd named signer.
// It contains only public pins and a signed synthetic delegation.
func TestWorkerdSourceTrustInterop(t *testing.T) {
	path := os.Getenv("WICK_SOURCE_TRUST_VECTOR")
	if path == "" {
		t.Skip("no synthetic Workerd vector")
	}
	raw, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	var vector struct {
		OwnerDER   []byte                           `json:"ownerDER"`
		Delegation nodeclient.SignedSourceJoinTrust `json:"delegation"`
	}
	if json.Unmarshal(raw, &vector) != nil {
		t.Fatal("invalid source trust vector")
	}
	k, e := x509.ParsePKIXPublicKey(vector.OwnerDER)
	if e != nil {
		t.Fatal(e)
	}
	owner, ok := k.(*ecdsa.PublicKey)
	if !ok {
		t.Fatal("invalid signer")
	}
	c := vector.Delegation.Claims
	a := baselineRootAnchor{Workspace: c.Decision.Workspace, NodeID: c.Decision.SourceNode, GraphID: c.Decision.GraphID, MachineOrigin: c.Origin}
	v := verifiedBaselineProvisioning{owner: owner, trust: baselineProductionTrust{RecoveryFingerprint: c.SourceRecoveryFingerprint}, policy: nodeBaselinePolicy{RecoveryFingerprint: c.SourceRecoveryFingerprint}}
	if _, e = verifySourceJoinTrust(&vector.Delegation, c.Decision, a, v, time.UnixMilli(c.IssuedAt+1)); e != nil {
		t.Fatal("Workerd source trust signature not verified by Go", e)
	}
}
