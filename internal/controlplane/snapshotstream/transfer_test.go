package snapshotstream

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	if err != nil || !stage.committed || manifest.CipherBytes <= 33<<20 {
		t.Fatalf("large transfer failed: %v", err)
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
