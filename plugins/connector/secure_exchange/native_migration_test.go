package main

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"github.com/yogasw/wick/internal/pqwrap"
)

// Separate processes emulate actual restarts. Explicit environment variables
// are only accepted by this synthetic fixture test, never production paths.
func TestDetachedNativeMigrationFixture(t *testing.T) {
	mode := os.Getenv("WICK_INTEROP_EXCHANGE_MODE")
	dir := os.Getenv("WICK_INTEROP_EXCHANGE_DIR")
	if mode == "" {
		t.Skip("detached interoperability runner only")
	}
	if dir == "" {
		t.Fatal("fixture path required")
	}
	s, err := openStore(dir)
	if mode == "locked" {
		if !errors.Is(err, pqwrap.ErrRemoteLocked) {
			t.Fatalf("revoked vault did not lock: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	sql, err := s.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sql.Close()
	const fixture = "detached synthetic vault transfer"
	payload := []byte{1, 2, 3, 4}
	if mode == "seed" {
		envelope, err := s.crypt.EncryptMaster(fixture)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.db.Create(&Exchange{ID: "migration-fixture", Envelope: envelope, Payload: payload}).Error; err != nil {
			t.Fatal(err)
		}
		return
	}
	var row Exchange
	if err = s.db.Where("id = ?", "migration-fixture").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	got, err := s.crypt.DecryptMaster(row.Envelope)
	if err != nil || got != fixture || !bytes.Equal(row.Payload, payload) {
		t.Fatal("existing vault record did not survive restart")
	}
}
