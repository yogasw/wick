package pqwrap

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProvisionAndOpen(t *testing.T) {
	dir := t.TempDir()
	private := filepath.Join(dir, "private")
	public := filepath.Join(dir, "public")
	bundle := filepath.Join(dir, "bundle")
	other := filepath.Join(dir, "other")
	run := func(args ...string) error {
		cmd := Command()
		cmd.SetArgs(args)
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		return cmd.Execute()
	}
	for _, args := range [][]string{
		{"keygen", private}, {"public", private, public},
		{"bundle", public, bundle}, {"keygen", other},
	} {
		if err := run(args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := run("keygen", private); err == nil {
		t.Fatal("overwrote private key")
	}
	for _, pair := range [][2]string{{private, ""}, {"", bundle}, {other, bundle}, {private, public}} {
		if _, err := FromFiles(pair[0], pair[1]); err == nil {
			t.Fatal("accepted incomplete or mismatched key files")
		}
	}
	p, err := FromFiles(private, bundle)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("inner ciphertext")
	legacy := Protector{}
	if !bytes.Equal(legacy.Seal("session", data), data) {
		t.Fatal("changed default format")
	}
	if _, err := p.Open("session", data, false); err == nil {
		t.Fatal("accepted legacy session")
	}
	if got, err := p.Open("field", data, true); err != nil || !bytes.Equal(got, data) {
		t.Fatal("legacy read failed", err)
	}
	sealed := p.Seal("field", data)
	if _, err := legacy.Open("field", sealed, true); err == nil {
		t.Fatal("accepted wrapped data without a key")
	}
	if _, err := p.Open("session", sealed, false); err == nil {
		t.Fatal("accepted wrong domain")
	}
	reloaded, err := FromFiles(private, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := reloaded.Open("field", sealed, true); err != nil || !bytes.Equal(got, data) {
		t.Fatal("restart round trip failed", err)
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := p.Open("field", sealed, true); err == nil {
		t.Fatal("tampering accepted")
	}
}

func TestLoadInTestsAvoidsRealDataDir(t *testing.T) {
	if os.Getenv("WICK_DATA_DIR") != "" {
		t.Skip("explicit data dir in use")
	}
	if got := dataDir(); !strings.HasPrefix(got, os.TempDir()) {
		t.Fatalf("test data dir %q is outside the temp dir", got)
	}
}
