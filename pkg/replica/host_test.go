package replica

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultTrustFilePreservesInstalledLayout(t *testing.T) {
	home := t.TempDir()
	want := filepath.Join(home, ".config", "wick-control-plane", "replica-trust.json")
	if got := DefaultTrustFile(home); got != want {
		t.Fatalf("default trust path = %q; want %q", got, want)
	}
	if _, err := os.Lstat(want); !os.IsNotExist(err) {
		t.Fatalf("locating the path must not create a file: %v", err)
	}
	for _, home := range []string{"", "relative"} {
		if got := DefaultTrustFile(home); got != "" {
			t.Fatalf("unusable home %q resolved to %q", home, got)
		}
	}
}
