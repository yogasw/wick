package snapshotstream

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/glebarez/go-sqlite"
)

func fixtureScope(size int64) Scope {
	return Scope{Workspace: "fixture", Sender: "first", Receiver: "second", SnapshotID: "snapshot1", Dataset: "all", KeyID: "k1", PlainBytes: size}
}

func codecFixture(t *testing.T, max int64) *Codec {
	t.Helper()
	handle, err := NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	codec, err := New(handle, max)
	if err != nil {
		t.Fatal(err)
	}
	return codec
}

func privateStaging(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "stage")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLargeSQLiteRoundTrip(t *testing.T) {
	data := t.TempDir()
	original := filepath.Join(data, "original.sqlite")
	db, err := sql.Open("sqlite", original)
	if err != nil {
		t.Fatal(err)
	}
	const fixtureBytes = 34 << 20
	_, createErr := db.Exec("CREATE TABLE fixture (payload BLOB NOT NULL);")
	_, insertErr := db.Exec("INSERT INTO fixture VALUES (zeroblob(?))", fixtureBytes)
	if closeErr := db.Close(); createErr != nil || insertErr != nil || closeErr != nil {
		t.Fatalf("could not create fixture: create=%v insert=%v close=%v", createErr, insertErr, closeErr)
	}

	input, err := os.Open(original)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil || info.Size() <= 32<<20 {
		t.Fatalf("expected a SQLite fixture over 32 MiB: %v", err)
	}
	ciphertext, err := os.Create(filepath.Join(data, "sealed"))
	if err != nil {
		t.Fatal(err)
	}
	defer ciphertext.Close()
	scope := fixtureScope(info.Size())
	codec := codecFixture(t, 40<<20)
	if err := codec.Seal(t.Context(), ciphertext, input, scope); err != nil {
		t.Fatal(err)
	}
	if _, err := ciphertext.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	stage := privateStaging(t)
	got, err := codec.DecodeToStaging(t.Context(), stage, ciphertext, scope)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(got) != stage || got == original {
		t.Fatalf("unexpected staging output %q", got)
	}
	restored, err := sql.Open("sqlite", got)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var integrity string
	if err := restored.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("staged SQLite integrity: %q, %v", integrity, err)
	}
	var bytes int64
	if err := restored.QueryRow("SELECT length(payload) FROM fixture").Scan(&bytes); err != nil || bytes != fixtureBytes {
		t.Fatalf("staged payload length: %d, %v", bytes, err)
	}
}

func TestTamperTruncatedTrailingWrongScope(t *testing.T) {
	plain := bytes.Repeat([]byte("fixture"), 3000)
	scope := fixtureScope(int64(len(plain)))
	codec := codecFixture(t, 40<<20)
	var ciphertext bytes.Buffer
	if err := codec.Seal(t.Context(), &ciphertext, bytes.NewReader(plain), scope); err != nil {
		t.Fatal(err)
	}
	cipher := ciphertext.Bytes()
	tampered := bytes.Clone(cipher)
	tampered[len(tampered)/2] ^= 1
	wrong := scope
	wrong.Receiver = "third"
	wrongDataset := scope
	wrongDataset.Dataset = "connector"
	variants := []struct {
		name  string
		data  []byte
		scope Scope
	}{
		{"tamper", tampered, scope},
		{"truncated", cipher[:len(cipher)-1], scope},
		{"extra-byte", append(bytes.Clone(cipher), 0), scope},
		{"wrong-receiver", cipher, wrong},
		{"wrong-dataset", cipher, wrongDataset},
	}
	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			stage := privateStaging(t)
			p, err := codec.DecodeToStaging(t.Context(), stage, bytes.NewReader(tc.data), tc.scope)
			if p != "" || err == nil {
				t.Fatalf("untrusted stream returned path %q: %v", p, err)
			}
			if files, err := os.ReadDir(stage); err != nil || len(files) != 0 {
				t.Fatalf("partial staging leaked: %v, %v", files, err)
			}
		})
	}
}

func TestLimitsAndCancellation(t *testing.T) {
	codec := codecFixture(t, 200)
	if codec.MaxPlainBytes() != 200 {
		t.Fatal("configured plaintext budget was not preserved")
	}
	scope := fixtureScope(3)
	for _, src := range []string{"ab", "abcd"} {
		if err := codec.Seal(t.Context(), io.Discard, bytes.NewBufferString(src), scope); err == nil {
			t.Fatal("accepted source with unexpected length")
		}
	}
	tooLarge := scope
	tooLarge.PlainBytes = 201
	if err := codec.Seal(t.Context(), io.Discard, bytes.NewBufferString("abc"), tooLarge); err == nil {
		t.Fatal("accepted scope outside configured limit")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := codec.DecodeToStaging(ctx, t.TempDir(), bytes.NewBufferString("bad plaintext"), scope); err != context.Canceled {
		t.Fatalf("canceled staged read error = %v", err)
	}
}
