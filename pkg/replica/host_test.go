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

func TestConfiguredTrustFile(t *testing.T) {
	home := t.TempDir()
	custom := filepath.Join(home, "custom", "trust.json")
	for _, tc := range []struct{ name, override, home, want string }{
		{"legacy", "", home, DefaultTrustFile(home)},
		{"explicit", custom, home, custom},
		{"explicit-without-home", custom, "", custom},
		{"unusable-home", "", "", ""},
		{"relative", "trust.json", home, ""},
		{"unclean", home + "/custom/../trust.json", home, ""},
		{"root", filepath.VolumeName(home) + string(filepath.Separator), home, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WICK_REPLICA_TRUST_FILE", tc.override)
			if got := ConfiguredTrustFile(tc.home); got != tc.want {
				t.Fatalf("resolved %q; want %q", got, tc.want)
			}
		})
	}
	if _, err := os.Lstat(custom); !os.IsNotExist(err) {
		t.Fatal("resolving an override must not create a file")
	}
}
