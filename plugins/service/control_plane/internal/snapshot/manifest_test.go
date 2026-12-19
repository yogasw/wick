package snapshot

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"testing"
	"time"
)

func TestStageRequiresSignedReceiverAndFreshGeneration(t *testing.T) {
	authority, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{7}, 32)
	plain := append(append([]byte{}, sqliteHeader...), make([]byte, 128)...)
	scope := Scope{Workspace: "lab", Dataset: "all", SourceNode: "node-a", Generation: 7, KeyVersion: 2}
	policy := ReceiverPolicy{Workspace: "lab", Dataset: "all", SourceNode: "node-a", Receiver: "node-b", MinGeneration: 7, MinKeyVersion: 2}
	now := time.Unix(1797500000, 0)
	ct, err := Seal(key, scope, plain)
	if err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{Scope: scope, Receiver: "node-b", Digest: Digest(ct), IssuedAt: now.Unix(), ExpiresAt: now.Unix() + 60}
	sig, err := SignManifest(authority, manifest)
	if err != nil {
		t.Fatal(err)
	}
	got, cursor, err := StageApproved(now, &authority.PublicKey, policy, key, manifest, sig, nil, ct)
	if err != nil || !bytes.Equal(plain, got) || cursor.Scope.Generation != 7 {
		t.Fatalf("stage signed manifest: %v", err)
	}
	if _, _, err := StageApproved(now, &authority.PublicKey, policy, key, manifest, sig, &cursor, ct); err == nil {
		t.Fatal("same manifest accepted twice")
	}
	if _, _, err := StageApproved(now.Add(time.Minute), &authority.PublicKey, policy, key, manifest, sig, nil, ct); err == nil {
		t.Fatal("expired manifest accepted")
	}
	altered := manifest
	altered.ExpiresAt += 1
	if _, _, err := StageApproved(now, &authority.PublicKey, policy, key, altered, sig, nil, ct); err == nil {
		t.Fatal("signature did not bind the expiry")
	}
	wrongReceiver := policy
	wrongReceiver.Receiver = "node-c"
	if _, _, err := StageApproved(now, &authority.PublicKey, wrongReceiver, key, manifest, sig, nil, ct); err == nil {
		t.Fatal("grant opened by wrong receiver")
	}
	policy.MinGeneration = 8
	if _, _, err := StageApproved(now, &authority.PublicKey, policy, key, manifest, sig, nil, ct); err == nil {
		t.Fatal("stale generation passed bootstrap floor")
	}
}
