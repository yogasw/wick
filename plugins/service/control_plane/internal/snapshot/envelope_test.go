package snapshot

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/glebarez/go-sqlite"
)

func TestRoundTripWithSQLiteFixture(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE connector_accounts (credential TEXT NOT NULL); INSERT INTO connector_accounts VALUES ('synthetic-credential')"); err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	scope := Scope{Workspace: "lab", Dataset: "all", SourceNode: "source", Generation: 1, KeyVersion: 1}
	ciphertext, err := Seal(key, scope, image)
	if err != nil {
		t.Fatal(err)
	}
	repeat, err := Seal(key, scope, image)
	if err != nil || Digest(ciphertext) == Digest(repeat) || bytes.Contains(ciphertext, []byte("synthetic-credential")) {
		t.Fatal("ciphertext must use a fresh random nonce and omit plaintext")
	}
	unsealed, err := Open(key, scope, ciphertext)
	if err != nil || !bytes.Equal(image, unsealed) {
		t.Fatalf("open did not reproduce consistent image: %v", err)
	}
	target := filepath.Join(dir, "isolated.db")
	if err := os.WriteFile(target, unsealed, 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := sql.Open("sqlite", target)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var value string
	if err := reopened.QueryRow("SELECT credential FROM connector_accounts").Scan(&value); err != nil || value != "synthetic-credential" {
		t.Fatal("isolated fixture did not reopen")
	}
	for _, different := range []Scope{
		{Workspace: "other", Dataset: "all", SourceNode: "source", Generation: 1, KeyVersion: 1},
		{Workspace: "lab", Dataset: "all", SourceNode: "source", Generation: 2, KeyVersion: 1},
		{Workspace: "lab", Dataset: "all", SourceNode: "source", Generation: 1, KeyVersion: 2},
	} {
		if _, err := Open(key, different, ciphertext); err == nil {
			t.Fatal("mismatched scope was accepted")
		}
	}
	if _, err := Open(make([]byte, 32), scope, ciphertext); err == nil {
		t.Fatal("wrong dataset key was accepted")
	}
	if _, err := Open(key, scope, ciphertext[:len(ciphertext)-1]); err == nil {
		t.Fatal("truncation was accepted")
	}
	ciphertext[len(ciphertext)-1] ^= 1
	if _, err := Open(key, scope, ciphertext); err == nil {
		t.Fatal("tampering was accepted")
	}
}

func TestRejectInvalidInput(t *testing.T) {
	scope := Scope{Workspace: "lab", Dataset: "all", SourceNode: "source", Generation: 1, KeyVersion: 1}
	if _, err := Seal(make([]byte, 32), scope, []byte("not-sqlite")); err == nil {
		t.Fatal("invalid image accepted")
	}
	if _, err := Open(make([]byte, 32), scope, []byte("legacy")); err == nil {
		t.Fatal("unsupported format accepted")
	}
}

func TestStageChecksManifestAndReplay(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	image := append(append([]byte(nil), sqliteHeader...), make([]byte, 100)...)
	scope := Scope{Workspace: "lab", Dataset: "all", SourceNode: "source", Generation: 4, KeyVersion: 2}
	ciphertext, err := Seal(key, scope, image)
	if err != nil {
		t.Fatal(err)
	}
	digest := Digest(ciphertext)
	last := Cursor{Scope: Scope{Workspace: "lab", Dataset: "all", SourceNode: "source", Generation: 3, KeyVersion: 1}}
	staged, cursor, err := Stage(key, scope, digest, &last, ciphertext)
	if err != nil || cursor.Scope != scope || !bytes.Equal(image, staged) || last.Scope.Generation != 3 {
		t.Fatalf("unexpected stage result: %+v %v", cursor, err)
	}
	if _, _, err := Stage(key, scope, digest, &cursor, ciphertext); err == nil {
		t.Fatal("accepted replay")
	}
	last.Scope.Generation = 1
	if _, _, err := Stage(key, scope, digest, &last, ciphertext); err != nil {
		t.Fatalf("complete image cannot catch up: %v", err)
	}
	last.Scope.KeyVersion = 3
	if _, _, err := Stage(key, scope, digest, &last, ciphertext); err == nil {
		t.Fatal("accepted key version rollback")
	}
	last.Scope.KeyVersion = 1
	last.Scope.SourceNode = "wrong-source"
	if _, _, err := Stage(key, scope, digest, &last, ciphertext); err == nil {
		t.Fatal("accepted checkpoint from another stream")
	}
	if _, _, err := Stage(key, scope, "wrong digest", nil, ciphertext); err == nil {
		t.Fatal("accepted changed manifest digest")
	}
}

func TestScopeRejectsDotSegments(t *testing.T) {
	scope := Scope{Workspace: "..", Dataset: "all", SourceNode: "source", Generation: 1, KeyVersion: 1}
	if _, err := associatedData(scope); err == nil {
		t.Fatal("dot segments are not valid scope identifiers")
	}
}
