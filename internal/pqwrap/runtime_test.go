package pqwrap

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/yogasw/wick/internal/appname"
)

func TestRemoteRuntimeFailClosed(t *testing.T) {
	root := t.TempDir()
	t.Setenv(appname.DataDirEnv, root)
	appname.ResetDataDirForTest()
	t.Cleanup(appname.ResetDataDirForTest)
	for _, name := range []string{"WICK_ENC_KEY", "WICK_ENC_DISABLE", "WICK_PQ_PRIVATE_FILE", "WICK_PQ_BUNDLE_FILE"} {
		t.Setenv(name, "")
	}
	t.Setenv(ModeEnv, ModeRemote)
	if _, err := Load(); !errors.Is(err, ErrRemoteLocked) {
		t.Fatalf("expected locked, got %v", err)
	}
	if _, err := Ensure(filepath.Join(root, "pq")); !errors.Is(err, ErrRemoteLocked) {
		t.Fatalf("generation not blocked: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "pq")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("locked mode created local files")
	}
	master, key := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	legacy, err := protectorFromSecret(key)
	if err != nil {
		t.Fatal(err)
	}
	old := legacy.Seal("core-record", []byte("existing value"))
	if err := InstallRemoteMaterial(CoreStore, master, key); err != nil {
		t.Fatal(err)
	}
	clear(master)
	clear(key)
	p, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := p.Open("core-record", old, false); err != nil || string(got) != "existing value" {
		t.Fatal("remote material cannot read compatible ciphertext")
	}
	a, _, err := RemoteMaterial(CoreStore)
	if err != nil || !bytes.Equal(a, bytes.Repeat([]byte{1}, 32)) {
		t.Fatal("inner master not preserved")
	}
	clear(a)
	if _, _, err := RemoteMaterial(ExchangeStore); !errors.Is(err, ErrRemoteLocked) {
		t.Fatal("core release unlocked exchange")
	}
	if err := InstallRemoteMaterial(CoreStore, bytes.Repeat([]byte{3}, 32), bytes.Repeat([]byte{4}, 32)); !errors.Is(err, ErrRemoteLocked) {
		t.Fatal("runtime material replaced")
	}
	t.Setenv("WICK_ENC_DISABLE", "1")
	if _, err := Load(); err == nil {
		t.Fatal("disable bypassed remote")
	}
	t.Setenv("WICK_ENC_DISABLE", "")
	if err := os.MkdirAll(filepath.Join(root, "pq"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pq", "private.key"), []byte("old key"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil {
		t.Fatal("active managed local private key accepted")
	}
	b, err := os.ReadFile(filepath.Join(root, "pq", "private.key"))
	if err != nil || string(b) != "old key" {
		t.Fatal("rollback key modified")
	}
}
