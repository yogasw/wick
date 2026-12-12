package provider

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureAgyHomeKeepsLoginInPlace(t *testing.T) {
	real := t.TempDir()
	t.Setenv("HOME", real)
	tok := filepath.Join(real, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	if err := os.MkdirAll(filepath.Dir(tok), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tok, []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}

	a, err := EnsureAgyHome(Instance{Type: TypeAgy, Name: "agy-a"})
	if err != nil || a != real {
		t.Fatalf("default instance home %q err %v, want the user's home", a, err)
	}
	if b, _ := os.ReadFile(tok); string(b) != "tok" {
		t.Fatalf("login touched: %q", b)
	}

	own := t.TempDir()
	h, err := EnsureAgyHome(Instance{Type: TypeAgy, Name: "agy-c", Env: []string{"HOME=" + own}})
	if err != nil || h != own {
		t.Fatalf("an instance HOME wins: %q %v", h, err)
	}
	if _, err := os.Stat(filepath.Join(AgyGeminiDir(own), "antigravity-cli", "antigravity-oauth-token")); !os.IsNotExist(err) {
		t.Fatal("nothing may be copied into an instance home")
	}
	if env := OwnAccountEnv(Instance{Type: TypeAgy, Name: "agy-a"}); !containsKV(env, AgyHomeEnvKey+"="+real) {
		t.Fatalf("account env lacks the agy home: %v", env)
	}
}

func containsKV(env []string, kv string) bool {
	for _, e := range env {
		if e == kv {
			return true
		}
	}
	return false
}
