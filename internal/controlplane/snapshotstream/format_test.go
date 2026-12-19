package snapshotstream

import (
	"bytes"
	"testing"

	"github.com/tink-crypto/tink-go/v2/keyset"
	"github.com/tink-crypto/tink-go/v2/streamingaead"
)

func TestFormatRejectsAES128AndLegacyDomain(t *testing.T) {
	old, err := keyset.NewHandle(streamingaead.AES128GCMHKDF4KBKeyTemplate())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(old, 4096); err == nil {
		t.Fatal("accepted AES-128 keyset")
	}
	key, err := NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	codec, err := New(key, 4096)
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Workspace: "test", Sender: "source", Receiver: "target", SnapshotID: "v2", Dataset: "all", KeyID: "key", PlainBytes: 4}
	aad, err := codec.aad(scope)
	if err != nil {
		t.Fatal(err)
	}
	legacy := append([]byte("wick/snapshot-stream/v1\x00"), aad[len(Format)+1:]...)
	p, err := streamingaead.New(key)
	if err != nil {
		t.Fatal(err)
	}
	var buffer bytes.Buffer
	w, err := p.NewEncryptingWriter(&buffer, legacy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("data")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if path, err := codec.DecodeToStaging(t.Context(), t.TempDir(), &buffer, scope); err == nil || path != "" {
		t.Fatal("accepted ciphertext from legacy AAD domain")
	}
}

func TestFormatRejectsMixedEnabledKeyset(t *testing.T) {
	key, err := NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	m := keyset.NewManagerFromHandle(key)
	legacyID, err := m.Add(streamingaead.AES128GCMHKDF4KBKeyTemplate())
	if err != nil {
		t.Fatal(err)
	}
	mixed, err := m.Handle()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(mixed, 4096); err == nil {
		t.Fatal("accepted enabled legacy decryption key")
	}
	if err := m.Disable(legacyID); err != nil {
		t.Fatal(err)
	}
	isolated, err := m.Handle()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(isolated, 4096); err != nil {
		t.Fatal(err)
	}
}
