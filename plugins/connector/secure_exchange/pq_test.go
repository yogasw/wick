package main

import (
	"os"
	"path/filepath"
	"testing"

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
