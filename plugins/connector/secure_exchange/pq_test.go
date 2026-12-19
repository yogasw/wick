package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/yogasw/wick/internal/pqwrap"
	"github.com/yogasw/wick/internal/pqwrap/pqtest"
)

func TestPQVault(t *testing.T) {
	folder := t.TempDir()
	dir := filepath.Join(folder, "pq")
	c, err := newCipher(random())
	if err != nil {
		t.Fatal(err)
	}
	old, err := c.EncryptMaster("keys")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// An empty directory is provisioned in place (pqwrap.Ensure); one that
	// already holds something but no complete key set is never repaired.
	if err := os.WriteFile(filepath.Join(dir, "public.key.old"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := vaultProtector(folder); err == nil {
		t.Fatal("accepted incomplete PQ directory")
	}
	pqtest.Provision(t, dir)
	c.pq, err = vaultProtector(folder)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.DecryptMaster(old); err != nil || got != "keys" {
		t.Fatal("legacy transfer failed", err)
	}
	token, err := c.EncryptMaster("keys")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.DecryptMaster(token); err != nil || got != "keys" {
		t.Fatal("transfer failed", err)
	}
	c.pq = pqtest.Provision(t, t.TempDir())
	if _, err := c.DecryptMaster(token); err == nil {
		t.Fatal("accepted another vault key")
	}
}

func TestSharedVaultRecipient(t *testing.T) {
	root := t.TempDir()
	core := filepath.Join(root, "pq")
	folder := filepath.Join(root, "plugins", "secure_exchange", "vault")
	dir := filepath.Join(folder, "pq")
	host, err := pqwrap.Ensure(core)
	if err != nil {
		t.Fatal(err)
	}
	old, err := vaultProtector(folder)
	if err != nil {
		t.Fatal(err)
	}
	token := old.Seal("secure_exchange", []byte("transfer"))
	if err := pqwrap.ShareExchange(core, dir); err != nil {
		t.Fatal(err)
	}
	if err := pqwrap.ShareExchange(core, dir); err == nil {
		t.Fatal("overwrote existing bundle")
	}
	if _, err := host.Open("secure_exchange", token, false); err == nil {
		t.Fatal("shared data key")
	}
	if _, err := pqwrap.FromExchangeBundle(filepath.Join(core, "private.key"), filepath.Join(core, "bundle")); err == nil {
		t.Fatal("accepted core context")
	}
	for _, name := range []string{"private.key", "public.key", "bundle"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		p, err := vaultProtector(folder)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := p.Open("secure_exchange", token, false); err != nil || string(got) != "transfer" {
			t.Fatal("lost existing data", err)
		}
	}
	if err := os.Rename(core, core+".old"); err != nil {
		t.Fatal(err)
	}
	if _, err := vaultProtector(folder); err == nil {
		t.Fatal("missing core key accepted")
	}
	if _, err := pqwrap.Ensure(core); err != nil {
		t.Fatal(err)
	}
	if _, err := vaultProtector(folder); err == nil {
		t.Fatal("wrong core key accepted")
	}
}
