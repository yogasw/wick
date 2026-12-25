package configs

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/yogasw/wick/internal/appname"
	"github.com/yogasw/wick/internal/enc"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/pqwrap"
	"gorm.io/gorm"
)

func TestWorkspaceRKMSConfig(t *testing.T) {
	ctx := context.Background()
	legacy := newTestSvc(t)
	if err := legacy.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	old := legacy.EncryptionKey()
	fresh := newTestSvc(t)
	t.Setenv(appname.DataDirEnv, t.TempDir())
	appname.ResetDataDirForTest()
	t.Cleanup(appname.ResetDataDirForTest)
	for _, name := range []string{"WICK_ENC_KEY", "WICK_ENC_DISABLE", "WICK_PQ_PRIVATE_FILE", "WICK_PQ_BUNDLE_FILE"} {
		t.Setenv(name, "")
	}
	t.Setenv(pqwrap.ModeEnv, pqwrap.ModeRemote)
	if err := fresh.Bootstrap(ctx); !errors.Is(err, pqwrap.ErrRemoteLocked) {
		t.Fatalf("unapproved boot: %v", err)
	}
	if err := pqwrap.InstallRemoteMaterial(pqwrap.CoreStore, bytes.Repeat([]byte{5}, 32), bytes.Repeat([]byte{6}, 32)); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Bootstrap(ctx); err == nil {
		t.Fatal("accepted DB local key")
	}
	row, err := legacy.repo.FindByOwnerKey(ctx, "", KeyEncryptionKey)
	if err != nil || row.Value != old {
		t.Fatal("old key lost")
	}
	if err := fresh.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.repo.FindByOwnerKey(ctx, "", KeyEncryptionKey); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("remote boot seeded DB key: %v", err)
	}
	if fresh.EncryptionKey() != "" || fresh.Get(KeyEncryptionKey) != "" {
		t.Fatal("remote master exposed as config")
	}
	if err := fresh.EnsureOwned(ctx, "", entity.Config{Key: KeyEncryptionKey, Value: "override"}); err == nil {
		t.Fatal("remote master config writable")
	}
	if _, err := enc.New(old); err == nil {
		t.Fatal("local master argument accepted")
	}
	e, err := enc.New(fresh.EncryptionKey())
	if err != nil || e.Disabled() {
		t.Fatalf("remote cipher unavailable: %v", err)
	}
	token, err := e.EncryptMaster("existing credential")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.DecryptMaster(token); err != nil || got != "existing credential" {
		t.Fatal("remote encrypt/decrypt failed")
	}
}
