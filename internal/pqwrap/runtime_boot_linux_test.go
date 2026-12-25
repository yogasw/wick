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
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/pkg/safeexec"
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
	runner := func(mutate func(*bootRelease), tamper bool) bootRunner {
		return func(_ context.Context, c bootConfig, store string, public []byte) ([]byte, error) {
			p, e := hpke.MLKEM768X25519().NewPublicKey(public)
			if e != nil {
				return nil, e
			}
			r := bootRelease{Status: "released", ID: "request-one", Scope: store, KeyID: c.KeyID, KeyEpoch: c.KeyEpoch, Workspace: c.Workspace, Node: c.Node, Recipient: c.Recipient, Session: bootDigest(public), Bundle: c.Bundles[store], ExpiresAt: time.Now().Add(10 * time.Second).UnixMilli()}
			if mutate != nil {
				mutate(&r)
			}
			info, _ := json.Marshal([]any{"wick/kms/workspace-release/v1", r.Workspace, r.Node, r.Scope, r.KeyID, r.KeyEpoch, r.ID, r.Bundle, r.Recipient, r.Session})
			sealed, e := hpke.Seal(p, hpke.HKDFSHA256(), hpke.AES256GCM(), info, material)
			if e != nil {
				return nil, e
			}
			r.Ciphertext = base64.RawURLEncoding.EncodeToString(sealed)
			receipt, _ := json.Marshal([]any{"wick/kms/release-receipt/v1", r.Workspace, r.Node, r.Scope, r.KeyID, r.KeyEpoch, r.ID, r.Bundle, r.Recipient, r.Session, bootDigest(sealed), r.ExpiresAt})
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
	if e = bootstrapRemote(CoreStore, c, runner(nil, true)); e == nil {
		t.Fatal("tampered ciphertext accepted")
	}
	for _, bad := range []struct {
		name   string
		mutate func(*bootRelease)
	}{
		{"expired receipt", func(r *bootRelease) { r.ExpiresAt = time.Now().Add(-time.Minute).UnixMilli() }},
		{"wrong session", func(r *bootRelease) { r.Session = strings.Repeat("e", 64) }},
		{"wrong bundle", func(r *bootRelease) { r.Bundle = strings.Repeat("f", 64) }},
		{"wrong scope", func(r *bootRelease) { r.Scope = ExchangeStore }},
	} {
		t.Run(bad.name, func(t *testing.T) {
			if err := bootstrapRemote(CoreStore, c, runner(bad.mutate, false)); err == nil {
				t.Fatal("signed release with wrong binding was accepted")
			}
		})
	}
	if _, _, e = RemoteMaterial(CoreStore); e == nil {
		t.Fatal("failed release installed material")
	}
	if e = bootstrapRemote(CoreStore, c, runner(nil, false)); e != nil {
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

func TestBootProviderProtocol(t *testing.T) {
	c := bootConfig{Plugin: "/fixture/provider", State: "/fixture/state", Credential: "/fixture/credential", KeyID: strings.Repeat("1", 64), KeyEpoch: 2, Bundles: map[string]string{CoreStore: strings.Repeat("2", 64)}}
	legacy := bootProviderArgs(c, CoreStore, []byte("public-fixture"))
	if !reflect.DeepEqual(legacy[:2], []string{"node", "kms-unlock"}) {
		t.Fatal("legacy provider invocation changed")
	}
	c.ProviderProtocol = NativeReleaseCLI
	modern := bootProviderArgs(c, CoreStore, []byte("public-fixture"))
	if modern[0] != NativeReleaseCommand || !reflect.DeepEqual(legacy[2:], modern[1:]) {
		t.Fatal("versioned provider lost legacy receipt binding arguments")
	}
	c.ProviderProtocol = "not-approved"
	if args := bootProviderArgs(c, CoreStore, nil); args != nil {
		t.Fatal("unknown provider protocol produced a command")
	}
	if _, err := runBootPlugin(context.Background(), c, CoreStore, nil); err != ErrRemoteLocked {
		t.Fatal("unknown provider protocol did not fail closed")
	}
}

func TestRemoteConsumerLaunchRetainsVerifiedExecutable(t *testing.T) {
	t.Setenv(ModeEnv, ModeRemote)
	dir := t.TempDir()
	binary := filepath.Join(dir, "fixture-echo")
	raw, err := os.ReadFile("/bin/echo")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, raw, 0700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "owner-bootstrap.json")
	t.Setenv(BootstrapEnv, config)
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&signer.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	c := bootConfig{
		Format: "wick-workspace-rkms-bootstrap-v1", Workspace: "fixture", Node: "paired",
		Recipient: strings.Repeat("a", 64), KeyID: strings.Repeat("b", 64), KeyEpoch: 1,
		Plugin: binary, PluginSHA256: bootDigest(raw), SignerPublicDER: base64.RawURLEncoding.EncodeToString(der),
		State: filepath.Join(dir, "state"), Credential: filepath.Join(dir, "credential"),
		Bundles:              map[string]string{ExchangeStore: strings.Repeat("c", 64)},
		ExchangeBinarySHA256: bootDigest(raw),
	}
	writeConfig := func(t *testing.T, cfg bootConfig) {
		t.Helper()
		enc, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(config, enc, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig(t, c)
	unrelated := safeexec.Command(binary)
	if pin, err := PinRemoteConnectorCommand("arbitrary-fixture", unrelated); pin != nil || err != nil || unrelated.Path != binary || len(unrelated.ExtraFiles) != 0 {
		t.Fatal("unrelated connector received RKMS executable binding")
	}
	for _, fail := range []struct {
		name   string
		change func(*bootConfig)
	}{
		{"wrong-executable-pin", func(cfg *bootConfig) { cfg.ExchangeBinarySHA256 = strings.Repeat("d", 64) }},
		{"missing-consumer-scope", func(cfg *bootConfig) { cfg.Bundles = map[string]string{CoreStore: strings.Repeat("c", 64)} }},
		{"unknown-provider-protocol", func(cfg *bootConfig) { cfg.ProviderProtocol = "not-approved" }},
	} {
		t.Run(fail.name, func(t *testing.T) {
			cfg := c
			fail.change(&cfg)
			writeConfig(t, cfg)
			cmd := safeexec.Command(binary)
			if pin, err := PinRemoteConnectorCommand(ExchangeStore, cmd); pin != nil || err != ErrRemoteLocked || cmd.Path != binary || len(cmd.ExtraFiles) != 0 {
				t.Fatal("wrong RKMS binding did not fail closed")
			}
		})
	}
	writeConfig(t, c) // Existing file format with no protocol field.
	cmd := safeexec.Command(binary, "verified fixture")
	pin, err := PinRemoteConnectorCommand(ExchangeStore, cmd)
	if err != nil || pin == nil {
		t.Fatal("legacy consumer pin was rejected", err)
	}
	defer pin.Close()
	if err := os.Rename(binary, binary+".moved"); err != nil {
		t.Fatal(err)
	}
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != "verified fixture" {
		t.Fatal("pinned command did not execute the verified descriptor", err)
	}
}

func TestRemoteConnectorDisabledAllowsLocalBinary(t *testing.T) {
	t.Setenv(ModeEnv, "local")
	t.Setenv(BootstrapEnv, "")
	cmd := safeexec.Command("/not/installed")
	if pin, err := PinRemoteConnectorCommand(ExchangeStore, cmd); err != nil || pin != nil || len(cmd.ExtraFiles) != 0 {
		t.Fatal("local startup unexpectedly requires remote configuration")
	}
}
