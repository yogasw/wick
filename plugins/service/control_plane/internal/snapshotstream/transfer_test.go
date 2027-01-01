package snapshotstream

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"database/sql"
	"errors"
	_ "github.com/glebarez/go-sqlite"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type fileStage struct {
	*os.File
	committed bool
}

func (s *fileStage) Commit(_ context.Context, _ ObjectManifest) error {
	s.committed = true
	return s.File.Close()
}
func (s *fileStage) Abort() error { _ = s.File.Close(); return os.Remove(s.File.Name()) }

func TestIsolatedStreamingTransferAboveAdapterLimit(t *testing.T) {
	ctx := t.Context()
	key, err := NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(key, 135<<20)
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Workspace: "lab", Sender: "source", Receiver: "target", SnapshotID: "snapshot", Dataset: "all", KeyID: "key", PlainBytes: 134 << 20}
	if err := checkTransferScratch("/dev/shm"); err != nil {
		t.Skip("verified synthetic tmpfs unavailable")
	}
	dir, err := os.MkdirTemp("/dev/shm", "wick-stream-transfer-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	var stage *fileStage
	begin := func(_ context.Context, got Scope, limit int64) (StagedObject, error) {
		if got != scope || limit <= scope.PlainBytes {
			t.Fatal("invalid staging scope or capacity")
		}
		f, err := os.CreateTemp(dir, "cipher-*")
		if err != nil {
			return nil, err
		}
		stage = &fileStage{File: f}
		return stage, nil
	}
	manifest, err := c.StageObject(ctx, begin, io.LimitReader(zeroReader{}, scope.PlainBytes), scope)
	if err != nil || !stage.committed || manifest.CipherBytes <= 130<<20 {
		t.Fatalf("large transfer failed: %v", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "pub.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	index, err := OpenPublicationIndex(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	signing, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	grant := StreamGrant{Format: manifest.Format, Scope: scope, Generation: 1, KeyEpoch: 2, CipherBytes: manifest.CipherBytes,
		CipherSHA256: manifest.Digest, IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Minute).Unix()}
	grant.StorageRef = ImmutableStorageRef(grant)
	policy := DecodePolicy{Workspace: scope.Workspace, Dataset: scope.Dataset, Sender: scope.Sender, Receiver: scope.Receiver, KeyID: scope.KeyID, MinGeneration: 1, MinKeyEpoch: 1}
	open := func(_ context.Context, got ObjectManifest) (io.ReadCloser, error) {
		if got.StorageRef != grant.StorageRef {
			return nil, errors.New("untrusted immutable reference")
		}
		return os.Open(stage.Name())
	}
	authorize := func(context.Context, StreamGrant) error { return nil }
	signature, err := SignGrant(signing, grant)
	if err != nil {
		t.Fatal(err)
	}
	stagedGrant := grant
	stagedGrant.StorageRef = "wick-snapshot-stream-stage/v2/lab/source/target/attempt"
	if _, err := SignGrant(signing, stagedGrant); err == nil {
		t.Fatal("attempt reference accepted for signing")
	}
	mustNotOpen := func(context.Context, ObjectManifest) (io.ReadCloser, error) {
		t.Fatal("unsafe grant reached object storage")
		return nil, nil
	}
	if _, err := index.Publish(ctx, &signing.PublicKey, policy, stagedGrant, signature, 0, authorize, mustNotOpen); err == nil {
		t.Fatal("ephemeral attempt referenced by publication")
	}
	wrongGeneration := grant
	wrongGeneration.ExpectedGeneration = 2
	if _, err := index.Publish(ctx, &signing.PublicKey, policy, wrongGeneration, signature, 2, authorize, mustNotOpen); err == nil {
		t.Fatal("mismatched signed generation reached publication")
	}
	differentImmutable := grant
	differentImmutable.CipherSHA256 = strings.Repeat("f", 64)
	differentImmutable.StorageRef = ImmutableStorageRef(differentImmutable)
	if _, err := index.Publish(ctx, &signing.PublicKey, policy, differentImmutable, signature, 0, authorize, mustNotOpen); err == nil {
		t.Fatal("substituted immutable reference reached publication")
	}

	wrongPolicy := policy
	wrongPolicy.Receiver = "not-target"
	if _, err := index.Publish(ctx, &signing.PublicKey, wrongPolicy, grant, signature, 0, authorize, open); err == nil {
		t.Fatal("published to unapproved receiver")
	}
	wrongFormat := grant
	wrongFormat.Format = "legacy"
	if _, err := index.Publish(ctx, &signing.PublicKey, policy, wrongFormat, signature, 0, authorize, open); err == nil {
		t.Fatal("accepted alternate format")
	}
	if changed, err := index.Publish(ctx, &signing.PublicKey, policy, grant, signature, 0, authorize, open); err != nil || !changed {
		t.Fatalf("publication failed: %v", err)
	}
	if changed, err := index.Publish(ctx, &signing.PublicKey, policy, grant, signature, 0, authorize, open); err != nil || changed {
		t.Fatalf("exact retry advanced: %v", err)
	}
	downgrade := grant
	downgrade.ExpectedGeneration = downgrade.Generation
	downgrade.Generation++
	downgrade.KeyEpoch--
	downgrade.StorageRef = ImmutableStorageRef(downgrade)
	lowSig, err := SignGrant(signing, downgrade)
	if err != nil {
		t.Fatal(err)
	}
	openDowngrade := func(_ context.Context, got ObjectManifest) (io.ReadCloser, error) {
		if got.StorageRef != downgrade.StorageRef {
			return nil, errors.New("unexpected downgrade reference")
		}
		return os.Open(stage.Name())
	}
	if _, err := index.Publish(ctx, &signing.PublicKey, policy, downgrade, lowSig, 1, authorize, openDowngrade); !errors.Is(err, ErrPublicationConflict) {
		t.Fatalf("epoch rollback not fenced: %v", err)
	}

	retrieve := func(expected Scope, m ObjectManifest) (string, error) {
		f, err := os.Open(stage.Name())
		if err != nil {
			return "", err
		}
		defer f.Close()
		return c.RetrieveObject(ctx, dir, f, expected, m)
	}
	path, err := retrieve(scope, manifest)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() != scope.PlainBytes {
		t.Fatal("restored length invalid")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	wrong := scope
	wrong.Receiver = "not-target"
	if _, err := retrieve(wrong, manifest); err == nil {
		t.Fatal("cross-receiver manifest accepted")
	}
	digestMismatch := manifest
	digestMismatch.Digest = strings.Repeat("0", 64)
	if _, err := retrieve(scope, digestMismatch); err == nil {
		t.Fatal("incorrect ciphertext digest accepted")
	}
	file, err := os.OpenFile(stage.Name(), os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.WriteAt([]byte{1}, 0); err != nil {
		t.Fatal(err)
	}
	file.Close()
	if _, err := retrieve(scope, manifest); err == nil {
		t.Fatal("corrupted object accepted")
	}
	var stagingFiles int
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".wick-snapshot-") {
			stagingFiles++
		}
	}
	if stagingFiles != 0 {
		t.Fatal("rejected bytes left plaintext staging")
	}

	interruption := errors.New("fixture read interrupted")
	_, err = c.StageObject(ctx, begin, io.MultiReader(io.LimitReader(zeroReader{}, 4096), errInput{interruption}), scope)
	if !errors.Is(err, interruption) || stage.committed {
		t.Fatalf("partial transfer unexpectedly published: %v", err)
	}
	if _, err = os.Stat(filepath.Clean(stage.Name())); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("partial ciphertext was not cleaned")
	}
}

type errInput struct{ err error }

func (r errInput) Read([]byte) (int, error) { return 0, r.err }
