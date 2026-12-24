package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/yogasw/wick/internal/pqwrap"
)

func TestRKMSExchangeScope(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "exchange")
	for _, name := range []string{"WICK_ENC_KEY", "WICK_ENC_DISABLE", "WICK_PQ_PRIVATE_FILE", "WICK_PQ_BUNDLE_FILE"} {
		t.Setenv(name, "")
	}
	t.Setenv(pqwrap.ModeEnv, pqwrap.ModeRemote)
	if _, err := openStore(dir); !errors.Is(err, pqwrap.ErrRemoteLocked) {
		t.Fatalf("exchange should remain locked: %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("locked boot created exchange directory")
	}
	master, key := bytes.Repeat([]byte{7}, 32), bytes.Repeat([]byte{8}, 32)
	if err := pqwrap.InstallRemoteMaterial(pqwrap.CoreStore, master, key); err != nil {
		t.Fatal(err)
	}
	if _, err := openStore(dir); !errors.Is(err, pqwrap.ErrRemoteLocked) {
		t.Fatal("core release unlocked vault")
	}
	if err := pqwrap.InstallRemoteMaterial(pqwrap.ExchangeStore, master, key); err != nil {
		t.Fatal(err)
	}
	s, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	db, _ := s.db.DB()
	t.Cleanup(func() { db.Close() })
	token, err := s.crypt.EncryptMaster("vault record")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.crypt.DecryptMaster(token)
	if err != nil || got != "vault record" {
		t.Fatal("vault cipher failed")
	}
	for _, name := range []string{"master.key", "pq/private.key"} {
		if _, err := os.Stat(filepath.Join(dir, "vault", name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("remote vault persisted a key")
		}
	}
}
