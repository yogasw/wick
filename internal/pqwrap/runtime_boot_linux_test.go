//go:build linux

package pqwrap

import (
	"bytes"
	"context"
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
)

func TestBootstrapRemoteRequiresSignedExactRelease(t *testing.T) {
	t.Setenv(ModeEnv, ModeRemote)
	for _, k := range []string{"WICK_ENC_KEY", "WICK_ENC_DISABLE", "WICK_PQ_PRIVATE_FILE", "WICK_PQ_BUNDLE_FILE"} {
		t.Setenv(k, "")
	}
	remoteRuntime.Lock()
	old := remoteRuntime.stores
	remoteRuntime.stores = map[string]runtimeMaterial{}
	remoteRuntime.Unlock()
	t.Cleanup(func() { remoteRuntime.Lock(); remoteRuntime.stores = old; remoteRuntime.Unlock() })
	signer, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	der, e := x509.MarshalPKIXPublicKey(&signer.PublicKey)
	if e != nil {
		t.Fatal(e)
	}
	c := bootConfig{Workspace: "lab", Node: "kilo", Recipient: strings.Repeat("a", 64), KeyID: strings.Repeat("b", 64), KeyEpoch: 5, SignerPublicDER: base64.RawURLEncoding.EncodeToString(der), Bundles: map[string]string{CoreStore: strings.Repeat("c", 64)}}
	material := append(bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)...)
	defer clear(material)
	runner := func(tamper bool) bootRunner {
		return func(_ context.Context, c bootConfig, store string, public []byte) ([]byte, error) {
			p, e := hpke.MLKEM768X25519().NewPublicKey(public)
			if e != nil {
				return nil, e
			}
			r := bootRelease{Status: "released", ID: "request-one", Scope: store, KeyID: c.KeyID, KeyEpoch: c.KeyEpoch, Workspace: c.Workspace, Node: c.Node, Recipient: c.Recipient, Session: bootDigest(public), Bundle: c.Bundles[store], ExpiresAt: time.Now().Add(10 * time.Second).UnixMilli()}
			info, _ := json.Marshal([]any{"wick/kms/workspace-release/v1", c.Workspace, c.Node, store, c.KeyID, c.KeyEpoch, r.ID, r.Bundle, c.Recipient, r.Session})
			sealed, e := hpke.Seal(p, hpke.HKDFSHA256(), hpke.AES256GCM(), info, material)
			if e != nil {
				return nil, e
			}
			r.Ciphertext = base64.RawURLEncoding.EncodeToString(sealed)
			receipt, _ := json.Marshal([]any{"wick/kms/release-receipt/v1", c.Workspace, c.Node, store, c.KeyID, c.KeyEpoch, r.ID, r.Bundle, c.Recipient, r.Session, bootDigest(sealed), r.ExpiresAt})
			h := sha256.Sum256(receipt)
			a, b, e := ecdsa.Sign(rand.Reader, signer, h[:])
			if e != nil {
				return nil, e
			}
			sig := make([]byte, 64)
			a.FillBytes(sig[:32])
			b.FillBytes(sig[32:])
			r.ReceiptSignature = base64.RawURLEncoding.EncodeToString(sig)
			if tamper {
				r.Ciphertext = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{9}, 1200))
			}
			return json.Marshal(r)
		}
	}
	if e = bootstrapRemote(CoreStore, c, runner(true)); e == nil {
		t.Fatal("tampered ciphertext accepted")
	}
	if _, _, e = RemoteMaterial(CoreStore); e == nil {
		t.Fatal("failed release installed material")
	}
	if e = bootstrapRemote(CoreStore, c, runner(false)); e != nil {
		t.Fatal(e)
	}
	m, p, e := RemoteMaterial(CoreStore)
	if e != nil || !bytes.Equal(m, material[:32]) || !p.Enabled() {
		t.Fatal("exact verified release did not unlock core")
	}
	clear(m)
	if _, _, e = RemoteMaterial(ExchangeStore); e == nil {
		t.Fatal("core unlocked separate exchange")
	}
}
func TestBootstrapConfigRejectsSymlinkAndOtherWrite(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "config")
	if e := os.WriteFile(f, []byte("{}"), 0644); e != nil {
		t.Fatal(e)
	}
	if a, e := bootOpen(f, true); e == nil {
		a.Close()
		t.Fatal("world-readable bootstrap accepted")
	}
	link := filepath.Join(dir, "link")
	if e := os.Symlink(f, link); e != nil {
		t.Fatal(e)
	}
	if a, e := bootOpen(link, true); e == nil {
		a.Close()
		t.Fatal("symlink bootstrap accepted")
	}
}
