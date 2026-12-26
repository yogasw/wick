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
	"fmt"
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
	t.Setenv("WICK_REPLICA_TRUST_FILE", "")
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
	// Renew the exact previously claimed decision, not its expired ticket.
	after := now.Add(10 * time.Minute)
	resumed := q
	resumed.IssuedAt = after.UnixMilli()
	resumed.ExpiresAt = after.Add(30 * time.Minute).UnixMilli()
	resumed.Resume = &nodeclient.SourceJoinResume{RecipientNode: "light-node", RecipientFingerprint: base64.RawURLEncoding.EncodeToString(make([]byte, 32)), RecoveryFingerprint: strings.Repeat("c", 64)}
	scope := nodeclient.JoinChallengeScope{TicketHash: d.TicketHash, SourceNode: d.SourceNode, RecipientNode: resumed.Resume.RecipientNode, RecoveryFingerprint: resumed.Resume.RecoveryFingerprint, ReceiptDigest: d.ReceiptDigest}
	resumeSign := func(c nodeclient.SourceJoinTrustClaims, domain string) nodeclient.SignedSourceJoinTrust {
		b, _ := json.Marshal(c)
		h := sha256.Sum256(append([]byte(domain), b...))
		sig, _ := ecdsa.SignASN1(rand.Reader, owner, h[:])
		return nodeclient.SignedSourceJoinTrust{Claims: c, Signature: sig}
	}
	resume := resumeSign(resumed, sourceJoinResumeTrustDomain)
	if p, e := verifySourceJoinTrust(&resume, d, a, v, after, scope); e != nil || !p.Equal(&join.PublicKey) {
		t.Fatal("exact resumed grant denied", e)
	}
	wrongScope := scope
	wrongScope.RecipientNode = "other"
	if _, e := verifySourceJoinTrust(&resume, d, a, v, after, wrongScope); e == nil {
		t.Fatal("substituted recipient accepted")
	}
	wrongScope = scope
	wrongScope.RecoveryFingerprint = strings.Repeat("d", 64)
	if _, e := verifySourceJoinTrust(&resume, d, a, v, after, wrongScope); e == nil {
		t.Fatal("substituted recovery key accepted")
	}
	if _, e := verifySourceJoinTrust(&resume, d, a, v, after); e == nil {
		t.Fatal("resume without scope accepted")
	}
	badResume := resumeSign(resumed, sourceJoinTrustDomain)
	if _, e := verifySourceJoinTrust(&badResume, d, a, v, after, scope); e == nil {
		t.Fatal("wrong signature domain accepted")
	}
	if _, e := verifySourceJoinTrust(&resume, d, a, v, after.Add(31*time.Minute), scope); e == nil {
		t.Fatal("expired resume accepted")
	}
	// The existing recovery key stays at its original protected path.
	if e = installSourceJoinTrust(a, v, q); e != nil {
		t.Fatal(e)
	}
	if e = installSourceJoinTrust(a, v, q); e != nil {
		t.Fatal("exact retry denied", e)
	}
	path := replica.DefaultTrustFile(home)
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
	custom := filepath.Join(home, "operator-replica", "trust.json")
	t.Setenv("WICK_REPLICA_TRUST_FILE", custom)
	if automaticProfile() != "" {
		t.Fatal("missing configured trust must not fall back to legacy")
	}
	if e = installSourceJoinTrust(a, v, q); e != nil {
		t.Fatal("approved provisioning at the custom path failed", e)
	}
	if got := automaticProfile(); got != automaticMappingProfile {
		t.Fatal("automatic mapping ignored the custom path")
	}
	profile, e := readMappingSetup(automaticMappingProfile)
	if e != nil || profile.Trust != custom || filepath.Dir(profile.Draft) != trust.PermitDirectory {
		t.Fatal("mapping setup selected the wrong trust or custody", e)
	}
	if _, _, e = readR2JoinTrust(); e != nil {
		t.Fatal("R2 restore ignored the selected protected trust", e)
	}
	if actual, e := os.ReadFile(path); e != nil || string(actual) != string(body) {
		t.Fatal("custom provisioning touched the legacy trust")
	}
	if e := os.Chmod(custom, 0644); e != nil {
		t.Fatal(e)
	}
	if _, _, e := readR2JoinTrust(); e == nil {
		t.Fatal("R2 read accepted nonprivate trust")
	}
	if _, e := readMappingSetup(automaticMappingProfile); e == nil {
		t.Fatal("mapping accepted nonprivate trust")
	}
	link := filepath.Join(home, "linked-trust.json")
	if e := os.Symlink(path, link); e != nil {
		t.Fatal(e)
	}
	t.Setenv("WICK_REPLICA_TRUST_FILE", link)
	if automaticProfile() != "" {
		t.Fatal("symlink selected for automatic mapping")
	}
	if _, _, e := readR2JoinTrust(); e == nil {
		t.Fatal("R2 read accepted trust symlink")
	}
	t.Setenv("WICK_REPLICA_TRUST_FILE", "relative.json")
	if e := installSourceJoinTrust(a, v, q); e == nil {
		t.Fatal("invalid override silently fell back to legacy trust")
	}

}

// Optional vector emitted by the actual local Workerd named signer.
// It contains only public pins and a signed synthetic delegation.
func TestWorkerdSourceTrustInterop(t *testing.T) {
	path := os.Getenv("WICK_SOURCE_TRUST_VECTOR")
	if path == "" {
		path = os.Getenv("WICK_RESUME_SOURCE_VECTOR")
	}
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
	var scope []nodeclient.JoinChallengeScope
	if c.Resume != nil {
		scope = append(scope, nodeclient.JoinChallengeScope{TicketHash: c.Decision.TicketHash, SourceNode: c.Decision.SourceNode, RecipientNode: c.Resume.RecipientNode, RecoveryFingerprint: c.Resume.RecoveryFingerprint, ReceiptDigest: c.Decision.ReceiptDigest})
	}
	if _, e = verifySourceJoinTrust(&vector.Delegation, c.Decision, a, v, time.UnixMilli(c.IssuedAt+1), scope...); e != nil {
		t.Fatal("Workerd source trust signature not verified by Go", e)
	}
}

// The authority hashes the exact signed receipt object, whose DER signature
// is encoded with standard padded Base64 by the TypeScript receipt signer.
func TestJoinSourceReceiptDigestMatchesProviderWire(t *testing.T) {
	claims := []json.RawMessage{json.RawMessage(`"wick-chunk-receipt-v1"`), json.RawMessage(`7`)}
	signature := []byte{0xfb, 0xff, 0x00, 0x01}
	want := sha256.Sum256([]byte(`{"claims":["wick-chunk-receipt-v1",7],"signature":"+/8AAQ=="}`))
	got, err := sourceJoinReceiptDigest(claims, signature)
	if err != nil || got != fmt.Sprintf("%x", want) {
		t.Fatalf("provider receipt digest mismatch: %v", err)
	}
	wrong := sha256.Sum256([]byte(`{"claims":["wick-chunk-receipt-v1",7],"signature":"-_8AAQ"}`))
	if got == fmt.Sprintf("%x", wrong) {
		t.Fatal("URL-safe unpadded signature accepted as provider representation")
	}
}
