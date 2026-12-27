package nodeclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"
)

func TestRebaselineValidationPermitAndDetachedProof(t *testing.T) {
	key := func() *ecdsa.PrivateKey {
		k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if e != nil {
			t.Fatal(e)
		}
		return k
	}
	pin, validator, source := key(), key(), key()
	fp, e := Fingerprint(&validator.PublicKey)
	if e != nil {
		t.Fatal(e)
	}
	clk := time.Now()
	h := func(c string) string { return strings.Repeat(c, 64) }
	body := RebaselineValidationBody{Version: 1, Audience: rebaselineValidationAudience, OperationID: h("1"), ProposalSHA256: h("2"), Workspace: "lab", SourceNode: "source",
		Validator: RebaselineValidator{NodeID: "validator", ProofFingerprint: fp, RecoveryFingerprint: h("3"), Mode: "detached-r2-restore-v1"}, GraphID: h("4"), ManifestSHA256: h("5"), ReceiptSHA256: h("6"),
		SnapshotID: "rb-" + h("1"), KeyID: "rb-data-" + h("1"), KeyEpoch: 3, PolicyEpoch: 3, Generation: 1, SchemaSHA256: h("7"), RecipientEnvelopeSHA256: h("8"), ExpiresAt: clk.Add(time.Minute).Unix()}
	sign := func(b RebaselineValidationBody) SignedRebaselineValidationPermit {
		raw, e := json.Marshal(b)
		if e != nil {
			t.Fatal(e)
		}
		sum := sha256.Sum256(append([]byte(rebaselineValidationDomain), raw...))
		r, s, e := ecdsa.Sign(rand.Reader, pin, sum[:])
		if e != nil {
			t.Fatal(e)
		}
		wire := make([]byte, 64)
		r.FillBytes(wire[:32])
		s.FillBytes(wire[32:])
		return SignedRebaselineValidationPermit{Body: b, Signature: base64.RawURLEncoding.EncodeToString(wire)}
	}
	raw := sign(body)
	wire, e := json.Marshal(raw)
	if e != nil {
		t.Fatal(e)
	}
	if decoded, e := DecodeRebaselineValidationPermit(wire); e != nil || decoded != raw {
		t.Fatalf("canonical decode: %v", e)
	}
	if _, e = DecodeRebaselineValidationPermit(append(wire, '\n')); e == nil {
		t.Fatal("noncanonical accepted")
	}
	v, e := VerifyRebaselineValidationPermit(raw, &pin.PublicKey, "lab", body.GraphID, "validator", fp, body.Validator.RecoveryFingerprint, clk)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = VerifyRebaselineValidationPermit(raw, &pin.PublicKey, "lab", body.GraphID, "source", fp, body.Validator.RecoveryFingerprint, clk); e == nil {
		t.Fatal("source accepted as validator")
	}
	if _, e = VerifyRebaselineValidationPermit(raw, &pin.PublicKey, "lab", body.GraphID, "validator", fp, h("f"), clk); e == nil {
		t.Fatal("wrong recovery accepted")
	}
	if _, e = VerifyRebaselineValidationPermit(raw, &pin.PublicKey, "lab", body.GraphID, "validator", fp, body.Validator.RecoveryFingerprint, clk.Add(time.Minute)); e == nil {
		t.Fatal("expired permitted")
	}
	long := body
	long.ExpiresAt = clk.Add(6 * time.Hour).Unix()
	if _, e = VerifyRebaselineValidationPermit(sign(long), &pin.PublicKey, "lab", body.GraphID, "validator", fp, body.Validator.RecoveryFingerprint, clk); e != nil {
		t.Fatal("exact six-hour grant denied", e)
	}
	long.ExpiresAt++
	if _, e = VerifyRebaselineValidationPermit(sign(long), &pin.PublicKey, "lab", body.GraphID, "validator", fp, body.Validator.RecoveryFingerprint, clk); e == nil {
		t.Fatal("overlong grant accepted")
	}
	wrong := raw
	wrong.Body.ManifestSHA256 = h("f")
	if _, e = VerifyRebaselineValidationPermit(wrong, &pin.PublicKey, "lab", body.GraphID, "validator", fp, body.Validator.RecoveryFingerprint, clk); e == nil {
		t.Fatal("tampered manifest accepted")
	}
	device, e := newDeviceSigner(validator)
	if e != nil {
		t.Fatal(e)
	}
	session := &Session{client: &Client{workspace: "lab", device: device}, nodeID: "validator", fingerprint: fp}
	result, e := session.SignRebaselineDetachedValidation(v, clk)
	if e != nil {
		t.Fatal(e)
	}
	data, e := json.Marshal(result.Body)
	if e != nil {
		t.Fatal(e)
	}
	sig, e := base64.RawURLEncoding.Strict().DecodeString(result.Signature)
	if e != nil {
		t.Fatal(e)
	}
	if len(sig) != 64 || !result.Body.ScratchCleaned || result.Body.LiveInstall || result.Body.PermitSHA256 != v.Digest() {
		t.Fatal("wrong detached proof")
	}
	sum := sha256.Sum256(append([]byte(rebaselineDetachedDomain), data...))
	if !ecdsa.Verify(&validator.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("bad proof signature")
	}
	sourceDevice, e := newDeviceSigner(source)
	if e != nil {
		t.Fatal(e)
	}
	session.nodeID = "source"
	session.client.device = sourceDevice
	session.fingerprint = sourceDevice.fingerprint
	if _, e = session.SignRebaselineDetachedValidation(v, clk); e == nil {
		t.Fatal("source signed detached result")
	}
}
