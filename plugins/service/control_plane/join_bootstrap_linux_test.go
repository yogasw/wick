//go:build linux && !android

package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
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

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

func TestJoinTokenExactSignedDecisionAndRecoveryCustody(t *testing.T) {
	now := time.Now()
	ticket := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	th := sha256.Sum256([]byte(ticket))
	d := nodeclient.JoinDecision{Workspace: "lab", SourceNode: "kilo", Dataset: "all", Strategy: "logical-merge", ManifestDigest: strings.Repeat("a", 64), ReceiptDigest: strings.Repeat("b", 64), Generation: 1, KeyEpoch: 1, GraphID: strings.Repeat("c", 64), TicketHash: base64.RawURLEncoding.EncodeToString(th[:]), ExpiresAt: now.Add(4 * time.Minute).UnixMilli()}
	pin := func() (*ecdsa.PrivateKey, string) {
		k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if e != nil {
			t.Fatal(e)
		}
		raw, e := x509.MarshalPKIXPublicKey(&k.PublicKey)
		if e != nil {
			t.Fatal(e)
		}
		return k, base64.RawURLEncoding.EncodeToString(raw)
	}
	signer, j := pin()
	_, o := pin()
	_, r := pin()
	_, remote := pin()
	raw, _ := json.Marshal([]any{"wick-database-join-v1", d.Workspace, d.SourceNode, d.Dataset, d.Strategy, d.GraphID, d.TicketHash, d.ExpiresAt, d.ManifestDigest, d.ReceiptDigest, d.Generation, d.KeyEpoch})
	h := sha256.Sum256(raw)
	a, b, e := ecdsa.Sign(rand.Reader, signer, h[:])
	if e != nil {
		t.Fatal(e)
	}
	sig := make([]byte, 64)
	a.FillBytes(sig[:32])
	b.FillBytes(sig[32:])
	d.Signature = base64.RawURLEncoding.EncodeToString(sig)
	token := gatePairingToken{Origin: "https://devices.example.test", Workspace: "lab", Ticket: ticket, ExpiresAt: d.ExpiresAt, Join: &joinBootstrapToken{Decision: d, Pins: joinBootstrapPins{JoinPublicDER: j, OwnerPublicDER: o, ReceiptPublicDER: r, RemotePublicDER: remote}}}
	raw, _ = json.Marshal(token)
	value := pairingJoinTokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	parsed, e := parseGatePairingToken(value, now)
	if e != nil || parsed.Join == nil {
		t.Fatal("valid exact join invite denied", e)
	}
	token.Ticket = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32))
	raw, _ = json.Marshal(token)
	if _, e = parseGatePairingToken(pairingJoinTokenPrefix+base64.RawURLEncoding.EncodeToString(raw), now); e == nil {
		t.Fatal("wrong inner ticket accepted")
	}
	token.Ticket = ticket
	token.Join.Pins.RemotePublicDER = j
	raw, _ = json.Marshal(token)
	if _, e = parseGatePairingToken(pairingJoinTokenPrefix+base64.RawURLEncoding.EncodeToString(raw), now); e == nil {
		t.Fatal("reused authority pin accepted")
	}
	home := t.TempDir()
	if e = os.Chmod(home, 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("HOME", home)
	state := filepath.Join(home, "state")
	if e = os.Mkdir(state, 0700); e != nil {
		t.Fatal(e)
	}
	cred := filepath.Join(home, "credential")
	c := newPairingController(func(k string) string {
		if k == cfgPairState {
			return state
		}
		if k == cfgPairCredential {
			return cred
		}
		return ""
	}, nil)
	s := pairingStatus{State: state, Credential: cred, Origin: parsed.Origin, Workspace: parsed.Workspace}
	if e = c.prepareJoinBootstrap(t.Context(), s, parsed); e != nil {
		t.Fatal(e)
	}
	var local localJoinBootstrap
	if e = nodeReadJSON(filepath.Join(state, joinBootstrapFile), &local); e != nil { // bootstrap may exceed nodeReadJSON's old 4KiB bound
		data, er := nodeRead(filepath.Join(state, joinBootstrapFile), 8192)
		if er != nil || json.Unmarshal(data, &local) != nil {
			t.Fatal(e)
		}
	}
	before, e := nodeRead(local.RecoveryPrivatePath, 4096)
	if e != nil {
		t.Fatal(e)
	}
	defer clear(before)
	if e = c.prepareJoinBootstrap(t.Context(), s, parsed); e != nil {
		t.Fatal(e)
	}
	after, e := nodeRead(local.RecoveryPrivatePath, 4096)
	if e != nil || !bytes.Equal(before, after) {
		t.Fatal("exact retry changed recovery key", e)
	}
	clear(after)
	stored, e := nodeRead(filepath.Join(state, joinBootstrapFile), 8192)
	if e != nil || bytes.Contains(stored, []byte(ticket)) {
		t.Fatal("inner ticket persisted")
	}
}
