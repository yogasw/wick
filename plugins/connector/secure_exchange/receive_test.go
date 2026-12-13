package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUploadWakeAndReceiveFile(t *testing.T) {
	s, h := setup(t)
	ctx := t.Context()
	root := t.TempDir()
	events := make(chan string, 2)
	s.notifyReady = func(id string) { events <- id }
	row, err := s.create(ctx, "owner", "to_shell", "", false)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte("test payload\x00")
	_, keys, ok := s.find(ctx, row.ID, "owner", "")
	if !ok {
		t.Fatal("owner cannot find exchange")
	}
	if ready, err := s.waitReady(ctx, "owner", row.ID, time.Millisecond); err != nil || ready {
		t.Fatalf("unexpected pending result: %v %v", ready, err)
	}
	if _, err := s.waitReady(ctx, "another", row.ID, time.Second); err == nil {
		t.Fatal("foreign account could wait")
	}
	upload := make(chan int, 1)
	go func() {
		upload <- call(h, "browser", "send", row.ID, keys.Write, "", "owner", want).Code
	}()
	if ready, err := s.waitReady(ctx, "owner", row.ID, 3*time.Second); err != nil || !ready {
		t.Fatalf("failed to wait for upload: %v %v", ready, err)
	}
	if code := <-upload; code != 204 {
		t.Fatalf("upload failed: HTTP %d", code)
	}
	select {
	case id := <-events:
		if id != row.ID {
			t.Fatal("wrong event")
		}
	default:
		t.Fatal("missing ready event")
	}
	if call(h, "browser", "send", row.ID, keys.Write, "", "owner", want).Code != 403 || len(events) != 0 {
		t.Fatal("replay notified watchers")
	}
	if _, err := s.receiveFile(ctx, "another", row.ID, root); err == nil {
		t.Fatal("foreign account claimed file")
	}
	if _, err := s.receiveFile(ctx, "owner", row.ID, filepath.Join(root, "missing")); err == nil {
		t.Fatal("unexpected write to missing path")
	}
	result, err := s.receiveFile(ctx, "owner", row.ID, root)
	if err != nil {
		t.Fatal(err)
	}
	if result.Name != "test.txt" || result.Size != len(want) || filepath.Dir(filepath.Dir(result.Path)) != root {
		t.Fatalf("wrong file metadata: %+v", result)
	}
	got, err := os.ReadFile(result.Path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("incorrect saved payload", err)
	}
	if fi, err := os.Stat(result.Path); err != nil || fi.Mode().Perm() != 0600 {
		t.Fatal("file permissions not private", err)
	}
	if _, err := s.receiveFile(ctx, "owner", row.ID, root); err == nil {
		t.Fatal("one-time receive replayed")
	}
}
