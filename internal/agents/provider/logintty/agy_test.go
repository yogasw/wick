package logintty

import (
	"os"
	"path/filepath"
	"testing"
)

func writeAgyLog(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "log"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "log", name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadAgyAccountNoLogIsNotConnected(t *testing.T) {
	if acc := readAgyAccount(t.TempDir()); acc.Connected || acc.Unknown {
		t.Fatalf("acc = %+v, want signed out", acc)
	}
}

func TestReadAgyAccountNewestLogDecides(t *testing.T) {
	dir := t.TempDir()
	writeAgyLog(t, dir, "cli-20260101_100000.log", "ok run\n")
	writeAgyLog(t, dir, "cli-20260102_100000.log", "W cache: "+agyNotLoggedIn+".\n")
	if acc := readAgyAccount(dir); acc.Connected {
		t.Fatalf("newest log says signed out, got %+v", acc)
	}
	writeAgyLog(t, dir, "cli-20260103_100000.log", "I turn done\n")
	if acc := readAgyAccount(dir); !acc.Connected {
		t.Fatalf("newest log is a signed-in run, got %+v", acc)
	}
}

// A signed-in run logs the "not logged in" warning while its token loads,
// then the authenticated line: that run is connected, with its email.
func TestReadAgyAccountAuthedRunWinsOverStartupWarning(t *testing.T) {
	dir := t.TempDir()
	writeAgyLog(t, dir, "cli-20260104_100000.log",
		"W cache: error getting token source: "+agyNotLoggedIn+".\n"+
			"I server_oauth.go:327] OAuth: "+agyAuthedAs+"dev@example.com\n")
	acc := readAgyAccount(dir)
	if !acc.Connected || acc.Email != "dev@example.com" {
		t.Fatalf("acc = %+v, want connected as dev@example.com", acc)
	}
}
