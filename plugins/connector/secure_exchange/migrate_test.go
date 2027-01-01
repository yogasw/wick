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

// A record that cannot be authenticated must not keep the vault from opening.
func TestVaultBootSkipsUnverifiableEnvelope(t *testing.T) {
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
	good, err := legacy.EncryptMaster("transfer keys")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []Exchange{
		{ID: "a-broken", Envelope: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", Payload: []byte{1}},
		{ID: "b-not-base64", Envelope: "%%%", Payload: []byte{2}},
		{ID: "c-good", Envelope: good, Payload: []byte{3}},
	} {
		if err := s.db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = openStore(dir)
	if err != nil {
		t.Fatalf("vault must open despite unverifiable rows: %v", err)
	}
	defer func() {
		if pool, err := s.db.DB(); err == nil {
			pool.Close()
		}
	}()
	var rows []Exchange
	if err := s.db.Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].Envelope != "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" || rows[1].Envelope != "%%%" {
		t.Fatal("unverifiable envelopes must stay untouched")
	}
	if rows[2].Envelope == good {
		t.Fatal("verifiable envelope was not migrated")
	}
	if got, err := s.crypt.DecryptMaster(rows[2].Envelope); err != nil || got != "transfer keys" {
		t.Fatal("cannot reopen migrated transfer", err)
	}
}
