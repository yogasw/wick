package portability

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
)

func TestConfigQuarantineReplayAndRevocation(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "quarantine.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := InitConfigQuarantine(ctx, db, false); !errors.Is(err, ErrConfigQuarantineDisabled) {
		t.Fatal("disabled init accepted")
	}
	if err := InitConfigQuarantine(ctx, db, true); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE acl(actor TEXT PRIMARY KEY, allowed INTEGER);
 INSERT INTO acl VALUES ('approved',1);
 CREATE TABLE configs(value TEXT);
 INSERT INTO configs VALUES ('untouched');`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	req := configFixtureRequest()
	scope := ConfigEnvelopeScope{ActorID: "approved", Binding: req.Binding, Epoch: req.Epoch, Fields: []string{"token"}}
	key := bytes.Repeat([]byte{3}, 32)
	token := configMasterPrefix + base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32))
	p := ConfigTransferPlan{Binding: scope.Binding, Epoch: scope.Epoch, Fields: []RewrappedConfigField{{Key: "token", Ciphertext: token}}}
	blob, err := SealConfigEnvelope(key, scope, p)
	if err != nil {
		t.Fatal(err)
	}
	acl := func(ctx context.Context, tx *sql.Tx, actor string, r ConfigTransferRequest) (ConfigTransferGrant, error) {
		var allowed bool
		if err := tx.QueryRowContext(ctx, "SELECT allowed FROM acl WHERE actor=?", actor).Scan(&allowed); err != nil || !allowed {
			return ConfigTransferGrant{}, ErrConfigTransferDenied
		}
		return ConfigTransferGrant{Binding: r.Binding, Epoch: r.Epoch, Fields: r.Fields, ExpiresAt: now.Add(time.Minute)}, nil
	}
	stage := func(enabled bool, body []byte) (ConfigQuarantineResult, error) {
		return StageConfigQuarantine(ctx, db, enabled, key, now, scope, body, acl)
	}
	if _, err = stage(false, blob); !errors.Is(err, ErrConfigQuarantineDisabled) {
		t.Fatal("disabled staging accepted")
	}
	if r, err := stage(true, blob); err != nil || !r.Staged {
		t.Fatalf("first stage: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	if r, err := stage(true, blob); err != nil || !r.AlreadyStaged || r.Staged {
		t.Fatalf("idempotent retry: %v", err)
	}
	other, err := SealConfigEnvelope(key, scope, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = stage(true, other); !errors.Is(err, ErrConfigQuarantineReplay) {
		t.Fatalf("second envelope for epoch: %v", err)
	}
	if _, err = db.Exec("UPDATE acl SET allowed=0"); err != nil {
		t.Fatal(err)
	}
	if _, err = stage(true, blob); !errors.Is(err, ErrConfigTransferDenied) {
		t.Fatalf("revoked retry accepted: %v", err)
	}
	var count int
	if err = db.QueryRow("SELECT count(*) FROM controlplane_config_quarantine WHERE state='quarantined'").Scan(&count); err != nil || count != 1 {
		t.Fatal("quarantine state changed")
	}
	var stored []byte
	if err = db.QueryRow("SELECT payload FROM controlplane_config_quarantine").Scan(&stored); err != nil || !bytes.Equal(stored, blob) {
		t.Fatal("original authenticated ciphertext not retained")
	}
	var active string
	if err = db.QueryRow("SELECT value FROM configs").Scan(&active); err != nil || active != "untouched" {
		t.Fatal("active config changed")
	}
}
