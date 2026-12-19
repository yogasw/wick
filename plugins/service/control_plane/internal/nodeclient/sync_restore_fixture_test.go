package nodeclient

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/coordinator"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
)

const fixtureKnownRow = "scope-bound committed WAL fixture"
const fixtureUncommittedRow = "fixture row that has not committed"
const fixtureActiveRow = "already active fixture DB"
const fixtureReceipt = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
const fixtureCreateSQL = "CREATE TABLE fixture (value TEXT NOT NULL)"

func fixtureDatasetKey() []byte {
	// An explicitly public synthetic key for only this local fixture.
	return bytes.Repeat([]byte{15}, 32)
}

func openFixtureSQLite(t *testing.T, path, mode string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=" + mode}).String())
	if err != nil {
		t.Fatal("cannot open fixture SQLite")
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func fixtureScratch(t *testing.T) string {
	t.Helper()
	scratch, err := os.MkdirTemp("/dev/shm", "wick-enrolled-sqlite-")
	if err != nil {
		t.Fatal("isolated memory-backed fixture scratch is required")
	}
	t.Cleanup(func() { _ = os.RemoveAll(scratch) })
	return scratch
}

func TestWorkerdPrepareSQLiteFixture(t *testing.T) {
	root := os.Getenv("WICK_ENROLLED_SQLITE_DIR")
	if root == "" {
		t.Skip("run sync/enrolled-proof-smoke.mjs for Workerd SQLite transfer")
	}
	if !filepath.IsAbs(root) {
		t.Fatal("expected a trusted private absolute fixture directory")
	}
	w, n := os.Getenv("WICK_ENROLLED_SQLITE_WORKSPACE"), os.Getenv("WICK_ENROLLED_SQLITE_SOURCE")
	if !idPattern.MatchString(w) || !idPattern.MatchString(n) {
		t.Fatal("invalid fixture scope")
	}
	ctx := t.Context()
	path := filepath.Join(root, "source.sqlite")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil || f.Close() != nil {
		t.Fatal("cannot reserve a new source fixture")
	}
	db := openFixtureSQLite(t, path, "rw")
	for _, statement := range []string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0", fixtureCreateSQL} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal("SQLite fixture setup failed")
		}
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO fixture VALUES (?)", fixtureKnownRow); err != nil {
		t.Fatal("cannot commit synthetic row")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("cannot start fixture WAL writer")
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "INSERT INTO fixture VALUES (?)", fixtureUncommittedRow); err != nil {
		t.Fatal("cannot add uncommitted test row")
	}
	if st, err := os.Stat(path + "-wal"); err != nil || st.Size() == 0 {
		t.Fatal("source fixture must have a nonempty WAL before capture")
	}
	scope := snapshot.Scope{Workspace: w, Dataset: "all", SourceNode: n, Generation: 1, KeyVersion: 1}
	image, err := snapshot.CaptureSealed(ctx, snapshot.CaptureOptions{Source: path, Scratch: fixtureScratch(t)}, fixtureDatasetKey(), scope)
	if err != nil {
		t.Fatalf("cannot capture SQLite fixture: %v", err)
	}
	defer clear(image)
	if bytes.Contains(image, []byte(fixtureKnownRow)) {
		t.Fatal("committed row leaked in ciphertext")
	}
	wire, err := os.OpenFile(filepath.Join(root, "snapshot.bin"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal("cannot reserve new fixture ciphertext file")
	}
	nBytes, writeErr := wire.Write(image)
	if closeErr := wire.Close(); writeErr != nil || closeErr != nil || nBytes != len(image) {
		t.Fatal("cannot pass fixture ciphertext to harness")
	}
}

type proofReceiverFixture struct {
	want    coordinator.Intent
	fetch   func(context.Context, int) ([]byte, error)
	allowed func(context.Context) bool
	read    int
}

func (b *proofReceiverFixture) GrantGet(_ context.Context, i coordinator.Intent) (string, error) {
	// This placeholder connects the local coordinator API to one private
	// operation. It is NOT a storage grant: the Workerd Coordinator obtains
	// and revokes the actual scoped grant inside its private service bindings.
	if i != b.want {
		return "", errors.New("wrong fixture intent")
	}
	return fixtureReceipt, nil
}

func (b *proofReceiverFixture) Get(ctx context.Context, tag, digest string, limit int) ([]byte, error) {
	if tag != fixtureReceipt || digest != b.want.Digest {
		return nil, errors.New("wrong fixture reference")
	}
	b.read++
	return b.fetch(ctx, limit)
}

func (b *proofReceiverFixture) StillAllowed(ctx context.Context, i coordinator.Intent) error {
	if i != b.want || !b.allowed(ctx) {
		return errors.New("fixture access denied")
	}
	return nil
}

func restoreWorkerdSQLiteFixture(t *testing.T, root string, i SyncIntent, fetch func(context.Context, int) ([]byte, error), live func(context.Context) bool) {
	t.Helper()
	ctx := t.Context()
	scope := snapshot.Scope{Workspace: i.Workspace, Dataset: i.Dataset, SourceNode: i.SourceNode, Generation: i.Generation, KeyVersion: i.KeyVersion}
	authority := newKey(t) // A distinct, fixture-only receiving-manifest authority.
	now := time.Now()
	manifest := snapshot.Manifest{Scope: scope, Receiver: i.ActorNode, Digest: i.Digest, IssuedAt: now.Unix(),
		ExpiresAt: now.Add(time.Minute).Unix()}
	signature, err := snapshot.SignManifest(authority, manifest)
	if err != nil {
		t.Fatal("cannot sign receiver fixture manifest")
	}
	policy := snapshot.ReceiverPolicy{Workspace: i.Workspace, Dataset: "all", SourceNode: i.SourceNode, Receiver: i.ActorNode,
		MinGeneration: 1, MinKeyVersion: 1}
	scratch := fixtureScratch(t)
	input := coordinator.RestoreInput{Authority: &authority.PublicKey, Policy: policy, Key: fixtureDatasetKey(),
		Manifest: manifest, Signature: signature, Scratch: scratch}
	rootReceiver := t.TempDir()
	archiveDB := openFixtureSQLite(t, filepath.Join(rootReceiver, "quarantine.sqlite"), "rwc")
	archive, err := coordinator.OpenArchive(ctx, archiveDB)
	if err != nil {
		t.Fatal("cannot open receiver quarantine")
	}
	scopeIntent := coordinator.Intent{Scope: scope, Actor: i.ActorNode, Digest: i.Digest}
	backend := &proofReceiverFixture{want: scopeIntent, fetch: fetch, allowed: live}
	activePath := filepath.Join(rootReceiver, "active.sqlite")
	active := openFixtureSQLite(t, activePath, "rwc")
	if _, err := active.ExecContext(ctx, fixtureCreateSQL); err != nil {
		t.Fatal("cannot initialize active sentinel")
	}
	if _, err := active.ExecContext(ctx, "INSERT INTO fixture VALUES (?)", fixtureActiveRow); err != nil {
		t.Fatal("cannot populate active sentinel")
	}
	before, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatal("cannot read active sentinel")
	}
	wrong := input
	wrong.Policy.Receiver = "another-fixture-device"
	if _, err := coordinator.StageRestore(ctx, backend, archive, wrong); err == nil || backend.read != 0 {
		t.Fatal("wrong signed recipient reached the Workerd transport")
	}
	if c, err := coordinator.StageRestore(ctx, backend, archive, input); err != nil || c.Scope != scope ||
		c.Digest != i.Digest || backend.read != 1 {
		t.Fatalf("verified archive failed: %v", err)
	}
	source := openFixtureSQLite(t, filepath.Join(root, "source.sqlite"), "ro")
	schema, err := snapshot.OfflineSchemaDigest(ctx, source)
	if err != nil {
		t.Fatal("cannot resolve trusted fixture schema")
	}
	destination := filepath.Join(rootReceiver, "offline-only", "restored.sqlite")
	approved := false
	authorizeInstall := func(ctx context.Context, in coordinator.Intent, path, digest string) error {
		if !approved || in != scopeIntent || path != destination || digest != schema || !live(ctx) {
			return errors.New("no isolated installation approval")
		}
		return nil
	}
	if err := archive.InstallQuarantined(ctx, input, schema, destination, authorizeInstall); !errors.Is(err, snapshot.ErrOfflineRestoreDenied) {
		t.Fatal("transport approval was enough to install")
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatal("denied install left a destination")
	}
	approved = true
	if err := archive.InstallQuarantined(ctx, input, schema, destination, authorizeInstall); err != nil {
		t.Fatalf("isolated installation failed: %v", err)
	}
	rows, err := openFixtureSQLite(t, destination, "ro").QueryContext(ctx, "SELECT value FROM fixture ORDER BY value")
	if err != nil {
		t.Fatal("cannot read restored rows")
	}
	defer rows.Close()
	var row string
	if !rows.Next() || rows.Scan(&row) != nil || row != fixtureKnownRow || rows.Next() || rows.Err() != nil {
		t.Fatal("offline image lost its committed row or contained an uncommitted row")
	}
	after, err := os.ReadFile(activePath)
	if err != nil || !bytes.Equal(before, after) || !strings.Contains(string(after), fixtureActiveRow) {
		t.Fatal("receiver active SQLite was altered")
	}
	if files, err := os.ReadDir(scratch); err != nil || len(files) != 0 {
		t.Fatal("restore left plaintext staging files")
	}
}
