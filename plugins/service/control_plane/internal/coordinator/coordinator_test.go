//go:build linux

package coordinator

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/syncplan"
)

const fixtureRef = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

var testKey = bytes.Repeat([]byte{19}, 32)
var fixtureScope = snapshot.Scope{Workspace: "fixture", Dataset: "all", SourceNode: "node-a", Generation: 1, KeyVersion: 1}

type fixtureBackend struct {
	mu           sync.Mutex
	grant        Intent
	objects      map[string][]byte
	head         Intent
	puts         int
	gets         int
	publications int
	badReceipt   bool
	lostCommit   bool
	allow        func() error
}

func (f *fixtureBackend) GrantPut(_ context.Context, in Intent) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if in.Actor != in.Scope.SourceNode || in.ByteLength < 1 {
		return "", ErrUnavailable
	}
	f.grant = in
	return fixtureRef, nil
}

func (f *fixtureBackend) Put(_ context.Context, ref, digest string, data []byte) (Receipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ref != fixtureRef || digest != f.grant.Digest ||
		len(data) != f.grant.ByteLength || snapshot.Digest(data) != digest {
		return Receipt{}, ErrUnavailable
	}
	f.puts++
	if f.objects == nil {
		f.objects = make(map[string][]byte)
	}
	if _, present := f.objects[digest]; !present {
		f.objects[digest] = bytes.Clone(data)
	}
	if f.badReceipt {
		return Receipt{Digest: digest, Size: len(data) - 1}, nil
	}
	return Receipt{Digest: digest, Size: len(data)}, nil
}

func (f *fixtureBackend) Commit(_ context.Context, p Publication) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.grant != p.Intent || len(f.objects[p.Receipt.Digest]) != p.Receipt.Size {
		return ErrInvalidReceipt
	}
	if f.head == p.Intent {
		return nil
	}
	if f.head.Scope.Generation != p.ExpectedGeneration {
		return ErrStale
	}
	f.head = p.Intent
	f.publications++
	if f.lostCommit {
		f.lostCommit = false
		return errors.New("synthetic lost reply")
	}
	return nil
}

func (f *fixtureBackend) GrantGet(_ context.Context, in Intent) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.head.Digest != in.Digest || f.head.Scope != in.Scope || in.Actor != "node-b" || in.ByteLength != 0 {
		return "", ErrUnavailable
	}
	f.grant = in
	return fixtureRef, nil
}

func (f *fixtureBackend) Get(_ context.Context, ref, digest string, ceiling int) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	data := f.objects[digest]
	if ref != fixtureRef || digest != f.grant.Digest || len(data) > ceiling {
		return nil, ErrUnavailable
	}
	return bytes.Clone(data), nil
}

func (f *fixtureBackend) StillAllowed(_ context.Context, _ Intent) error {
	if f.allow != nil {
		return f.allow()
	}
	return nil
}

func mustSQLite(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	return db
}

func memoryScratch(t *testing.T) string {
	t.Helper()
	path, err := os.MkdirTemp("/dev/shm", "wick-coordinator-fixture-")
	if err != nil {
		t.Skip("memory-backed scratch unavailable")
	}
	t.Cleanup(func() { _ = os.RemoveAll(path) })
	return path
}

func signedInput(t *testing.T, scope snapshot.Scope, digest, scratch string) RestoreInput {
	t.Helper()
	authority, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	manifest := snapshot.Manifest{
		Scope: scope, Receiver: "node-b", Digest: digest,
		IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Minute).Unix(),
	}
	signature, err := snapshot.SignManifest(authority, manifest)
	if err != nil {
		t.Fatal(err)
	}
	return RestoreInput{
		Authority: &authority.PublicKey, Key: testKey, Manifest: manifest, Signature: signature, Scratch: scratch,
		Policy: snapshot.ReceiverPolicy{
			Workspace: scope.Workspace, Dataset: scope.Dataset, SourceNode: scope.SourceNode,
			Receiver: "node-b", MinGeneration: 1, MinKeyVersion: 1,
		},
	}
}

func fixtureArchive(t *testing.T) (*Archive, *sql.DB) {
	t.Helper()
	db := mustSQLite(t, filepath.Join(t.TempDir(), "quarantine.sqlite"))
	archive, err := OpenArchive(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	return archive, db
}

func prepareFixture(t *testing.T, scratch string) (*Prepared, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.sqlite")
	db := mustSQLite(t, path)
	if _, err := db.Exec(`
		PRAGMA journal_mode=WAL;
		PRAGMA wal_autocheckpoint=0;
		CREATE TABLE fixture (value TEXT);
		INSERT INTO fixture VALUES ('local-synthetic-WAL-commit');`); err != nil {
		t.Fatal(err)
	}
	p, err := Prepare(context.Background(), syncplan.Selection{Mode: syncplan.All}, snapshot.CaptureOptions{Source: path, Scratch: scratch}, testKey, fixtureScope)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Release)
	return p, db
}

func TestScopedBackupRetryAndQuarantineRestore(t *testing.T) {
	ctx := context.Background()
	scratch := memoryScratch(t)
	p, source := prepareFixture(t, scratch)
	f := &fixtureBackend{badReceipt: true}
	if err := Publish(ctx, f, p, 0); !errors.Is(err, ErrInvalidReceipt) || f.publications != 0 {
		t.Fatalf("unverified receipt must not publish: %v", err)
	}
	f.badReceipt = false
	f.lostCommit = true
	if err := Publish(ctx, f, p, 0); !errors.Is(err, ErrUnavailable) || f.publications != 1 {
		t.Fatalf("expected publication to commit before synthetic lost reply: %v", err)
	}
	if err := Publish(ctx, f, p, 0); err != nil || len(f.objects) != 1 || f.puts != 3 || f.publications != 1 {
		t.Fatalf("exact retry must preserve immutable object and publication: %v", err)
	}
	if bytes.Contains(f.objects[p.intent.Digest], []byte("local-synthetic-WAL-commit")) {
		t.Fatal("PUT contains plaintext source image")
	}
	archive, target := fixtureArchive(t)
	input := signedInput(t, fixtureScope, p.intent.Digest, scratch)
	wrong := input
	wrong.Policy.Receiver = "node-c"
	if _, err := StageRestore(ctx, f, archive, wrong); err == nil || f.gets != 0 {
		t.Fatal("wrong signed destination made a storage read")
	}
	f.allow = func() error { return errors.New("synthetic revoked") }
	if _, err := StageRestore(ctx, f, archive, input); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("policy revoked during restore must prevent commit: %v", err)
	}
	var rows int
	if err := target.QueryRow("SELECT count(*) FROM wick_cp_restore_archive").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("revoked stage published a quarantine row: %d %v", rows, err)
	}
	f.allow = nil
	cursor, err := StageRestore(ctx, f, archive, input)
	if err != nil || cursor.Digest != p.intent.Digest {
		t.Fatalf("restore coordinator did not accept verified staged image: %v", err)
	}
	var data []byte
	if err := target.QueryRow("SELECT ciphertext FROM wick_cp_restore_archive").Scan(&data); err != nil ||
		!bytes.Equal(data, p.body) {
		t.Fatalf("quarantine did not preserve only the encrypted object: %v", err)
	}
	image, err := snapshot.Open(testKey, fixtureScope, data)
	if err != nil || !bytes.Contains(image, []byte("local-synthetic-WAL-commit")) {
		t.Fatalf("archived ciphertext did not preserve the committed WAL fixture: %v", err)
	}
	clear(image)
	var original string
	if err := source.QueryRow("SELECT value FROM fixture").Scan(&original); err != nil || original != "local-synthetic-WAL-commit" {
		t.Fatalf("source modified during coordinator test: %v", err)
	}
	if _, err := StageRestore(ctx, f, archive, input); !errors.Is(err, ErrStale) || f.gets != 2 {
		t.Fatal("already accepted generation fetched again")
	}
	if entries, err := os.ReadDir(scratch); err != nil || len(entries) != 0 {
		t.Fatalf("staging leaked: %d %v", len(entries), err)
	}
}

func TestConcurrentRestoreOnlyOneCASCommits(t *testing.T) {
	ctx := context.Background()
	scratch := memoryScratch(t)
	p, _ := prepareFixture(t, scratch)
	f := &fixtureBackend{}
	if err := Publish(ctx, f, p, 0); err != nil {
		t.Fatal(err)
	}
	in := signedInput(t, fixtureScope, p.intent.Digest, scratch)
	a, _ := fixtureArchive(t)
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	f.allow = func() error {
		arrived <- struct{}{}
		<-release
		return nil
	}
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := StageRestore(ctx, f, a, in)
			errs <- err
		}()
	}
	timeout := time.After(10 * time.Second)
	for range 2 {
		select {
		case <-arrived:
		case <-timeout:
			close(release)
			t.Fatalf("both restores did not reach CAS: early errors %d", len(errs))
		}
	}
	close(release)
	first, second := <-errs, <-errs
	if !((first == nil && errors.Is(second, ErrStale)) || (second == nil && errors.Is(first, ErrStale))) {
		t.Fatalf("expected one CAS winner, got %v and %v", first, second)
	}
}

func TestSignedButMalformedSQLiteDoesNotCommit(t *testing.T) {
	ctx := context.Background()
	scratch := memoryScratch(t)
	image := make([]byte, 2048)
	copy(image, []byte("SQLite format 3\x00"))
	ciphertext, err := snapshot.Seal(testKey, fixtureScope, image)
	if err != nil {
		t.Fatal(err)
	}
	digest := snapshot.Digest(ciphertext)
	f := &fixtureBackend{
		head:    Intent{Scope: fixtureScope, Digest: digest},
		objects: map[string][]byte{digest: ciphertext},
	}
	a, db := fixtureArchive(t)
	if _, err := StageRestore(ctx, f, a, signedInput(t, fixtureScope, digest, scratch)); err == nil {
		t.Fatal("signed malformed SQLite image must fail validation")
	}
	var rows int
	if err := db.QueryRow("SELECT count(*) FROM wick_cp_restore_archive").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("invalid SQLite was quarantined as accepted: %d %v", rows, err)
	}
}

func TestFullRestoreCatchesUpAfterMissingGeneration(t *testing.T) {
	ctx := context.Background()
	scratch := memoryScratch(t)
	p, source := prepareFixture(t, scratch)
	f := &fixtureBackend{}
	if err := Publish(ctx, f, p, 0); err != nil {
		t.Fatal(err)
	}
	a, db := fixtureArchive(t)
	var sequence int
	var dbName, path string
	if err := source.QueryRow("PRAGMA database_list").Scan(&sequence, &dbName, &path); err != nil || dbName != "main" {
		t.Fatalf("fixture source location: %v", err)
	}
	var gen3 RestoreInput
	for gen := uint64(2); gen <= 5; gen++ {
		scope := fixtureScope
		scope.Generation = gen
		if gen >= 4 {
			scope.KeyVersion = 2
		}
		if _, err := source.Exec("UPDATE fixture SET value=?", gen); err != nil {
			t.Fatal(err)
		}
		img, err := Prepare(ctx, syncplan.Selection{Mode: syncplan.All}, snapshot.CaptureOptions{Source: path, Scratch: scratch}, testKey, scope)
		if err != nil {
			t.Fatal(err)
		}
		err = Publish(ctx, f, img, gen-1)
		digest := img.intent.Digest
		img.Release()
		if err != nil {
			t.Fatal(err)
		}
		if gen == 3 || gen == 5 {
			in := signedInput(t, scope, digest, scratch)
			got, err := StageRestore(ctx, f, a, in)
			if err != nil || got.Scope != scope {
				t.Fatalf("full restore generation %d: %+v %v", gen, got, err)
			}
			if gen == 3 {
				gen3 = in
				// The receiver retains only the persisted archive while offline.
				a, err = OpenArchive(ctx, db)
				if err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	reads := f.gets
	if _, err := StageRestore(ctx, f, a, gen3); !errors.Is(err, ErrStale) {
		t.Fatalf("accepted older image: %v", err)
	}
	rollback := fixtureScope
	rollback.Generation = 6
	if _, err := StageRestore(ctx, f, a, signedInput(t, rollback, gen3.Manifest.Digest, scratch)); !errors.Is(err, ErrStale) {
		t.Fatalf("accepted lower key version: %v", err)
	}
	if f.gets != reads {
		t.Fatal("replay or key rollback reached storage")
	}
	var generation, keyVersion int
	if err := db.QueryRow("SELECT generation,key_version FROM wick_cp_restore_archive").Scan(&generation, &keyVersion); err != nil || generation != 5 || keyVersion != 2 {
		t.Fatalf("wrong persisted cursor: %d/%d %v", generation, keyVersion, err)
	}
}

func TestPrepareDoesNotTurnFilteredRequestIntoFullCapture(t *testing.T) {
	for _, selection := range []syncplan.Selection{
		{}, {Mode: syncplan.Exclude}, {Mode: syncplan.Connector}, {Mode: syncplan.Custom},
		{Mode: syncplan.All, Exclude: []string{"table:job_runs"}},
	} {
		got, err := Prepare(context.Background(), selection, snapshot.CaptureOptions{}, testKey, fixtureScope)
		if got != nil || !errors.Is(err, syncplan.ErrFilteredCaptureUnsupported) {
			t.Fatalf("unsupported capture reached SQLite: %v", err)
		}
	}
}
