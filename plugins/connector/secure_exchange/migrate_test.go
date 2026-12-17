package main

import (
	"bytes"
	"path/filepath"
	"testing"
)

func TestVaultBootUpgrade(t *testing.T) {
	dir := t.TempDir()
	s, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := s.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	master, err := masterKey(filepath.Join(dir, "vault"))
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := newCipher(master)
	if err != nil {
		t.Fatal(err)
	}
	old, err := legacy.EncryptMaster("transfer keys")
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte{1, 2, 3, 4}
	if err := s.db.Create(&Exchange{ID: "transfer", Envelope: old, Payload: payload}).Error; err != nil {
		t.Fatal(err)
	}
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
	var previous string
	for range 2 {
		s, err = openStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		var record Exchange
		if err := s.db.First(&record).Error; err != nil {
			t.Fatal(err)
		}
		if record.Envelope == old || !bytes.Equal(payload, record.Payload) {
			t.Fatal("unexpected vault migration")
		}
		if got, err := s.crypt.DecryptMaster(record.Envelope); err != nil || got != "transfer keys" {
			t.Fatal("cannot reopen transfer", err)
		}
		if previous != "" && previous != record.Envelope {
			t.Fatal("second boot rewrapped envelope")
		}
		previous = record.Envelope
		pool, err := s.db.DB()
		if err != nil {
			t.Fatal(err)
		}
		if err := pool.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
