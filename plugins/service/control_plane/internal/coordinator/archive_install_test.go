//go:build linux

package coordinator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
)

func TestInstallQuarantinedVerifiedArchive(t *testing.T) {
	ctx := context.Background()
	scratch := memoryScratch(t)
	p, source := prepareFixture(t, scratch)
	backend := &fixtureBackend{}
	if err := Publish(ctx, backend, p, 0); err != nil {
		t.Fatal(err)
	}
	archive, _ := fixtureArchive(t)
	input := signedInput(t, fixtureScope, p.intent.Digest, scratch)
	// Catalog identity is independently derived from the trusted source.
	schema, err := snapshot.OfflineSchemaDigest(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "new", "offline.sqlite")
	approved := true
	auth := func(_ context.Context, intent Intent, path, fingerprint string) error {
		if !approved || intent.Scope != fixtureScope || intent.Actor != input.Policy.Receiver ||
			intent.Digest != p.intent.Digest || path != destination || fingerprint != schema {
			return errors.New("not approved")
		}
		return nil
	}
	if err := archive.InstallQuarantined(ctx, input, schema, destination, auth); !errors.Is(err, snapshot.ErrOfflineRestoreDenied) {
		t.Fatalf("unverified archive was not rejected: %v", err)
	}
	if _, err := StageRestore(ctx, backend, archive, input); err != nil {
		t.Fatal(err)
	}
	approved = false
	if err := archive.InstallQuarantined(ctx, input, schema, destination, auth); !errors.Is(err, snapshot.ErrOfflineRestoreDenied) {
		t.Fatalf("missing install approval not rejected: %v", err)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatal("missing approval created a file")
	}
	approved = true
	if err := archive.InstallQuarantined(ctx, input, schema, destination, auth); err != nil {
		t.Fatal(err)
	}
	target := mustSQLite(t, destination)
	var got string
	if err := target.QueryRow("SELECT value FROM fixture").Scan(&got); err != nil || got != "local-synthetic-WAL-commit" {
		t.Fatal("verified archive did not restore committed fixture")
	}
}
