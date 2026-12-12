package agy

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionDataDirCopiesOnlyTheLogin(t *testing.T) {
	home, sess := t.TempDir(), t.TempDir()
	shared := filepath.Join(home, ".gemini", agyAppDir)
	if err := os.MkdirAll(filepath.Join(shared, "conversations"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, agyTokenFile), []byte("tok-1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "conversations", "other.pb"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := sessionDataDir(sess, home)
	if err != nil || dir != filepath.Join(sess, "agy") {
		t.Fatalf("dir %q err %v", dir, err)
	}
	tok := filepath.Join(dir, agyAppDir, agyTokenFile)
	if b, _ := os.ReadFile(tok); string(b) != "tok-1" {
		t.Fatalf("token %q", b)
	}
	if st, _ := os.Stat(tok); st.Mode().Perm() != 0o600 {
		t.Fatalf("token mode %v", st.Mode())
	}
	if _, err := os.Stat(filepath.Join(dir, agyAppDir, "conversations")); !os.IsNotExist(err) {
		t.Fatal("nothing but the login may be copied")
	}

	// The session's own (refreshed) copy is kept until the shared login is newer.
	if err := os.WriteFile(tok, []byte("tok-session"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := sessionDataDir(sess, home); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(tok); string(b) != "tok-session" {
		t.Fatalf("a newer session copy was overwritten: %q", b)
	}
	later := time.Now().Add(time.Hour)
	if err := os.WriteFile(filepath.Join(shared, agyTokenFile), []byte("tok-2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(shared, agyTokenFile), later, later); err != nil {
		t.Fatal(err)
	}
	if _, err := sessionDataDir(sess, home); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(tok); string(b) != "tok-2" {
		t.Fatalf("a new login did not reach the session: %q", b)
	}
}

func TestSessionDataDirWithoutSessionOrLogin(t *testing.T) {
	if dir, err := sessionDataDir("", t.TempDir()); dir != "" || err != nil {
		t.Fatalf("no session folder: %q %v", dir, err)
	}
	sess := t.TempDir()
	dir, err := sessionDataDir(sess, t.TempDir())
	if err != nil || dir == "" {
		t.Fatalf("no login yet: %q %v", dir, err)
	}
}
