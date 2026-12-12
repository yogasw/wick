package provider

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureAgyHomePerInstanceAndOneMigration(t *testing.T) {
	real, cfg := t.TempDir(), t.TempDir()
	t.Setenv("HOME", real)
	t.Setenv("XDG_CONFIG_HOME", cfg)
	shared := filepath.Join(real, ".gemini")
	if err := os.MkdirAll(filepath.Join(shared, "antigravity-cli", "conversations"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"antigravity-cli/antigravity-oauth-token": "tok",
		"antigravity-cli/conversations/c1.pb":     "c1",
		"settings.json":                           "gemini-cli",
	} {
		if err := os.WriteFile(filepath.Join(shared, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	a, err := EnsureAgyHome(Instance{Type: TypeAgy, Name: "agy-a"})
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := DefaultAgyHome("agy-a"); a != want {
		t.Fatalf("home %q want %q", a, want)
	}
	gd := AgyGeminiDir(a)
	if b, _ := os.ReadFile(filepath.Join(gd, "antigravity-cli", "antigravity-oauth-token")); string(b) != "tok" {
		t.Fatalf("login not moved: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(gd, "antigravity-cli", "conversations", "c1.pb")); string(b) != "c1" {
		t.Fatalf("history not moved: %q", b)
	}
	if _, err := os.Stat(filepath.Join(gd, "settings.json")); !os.IsNotExist(err) {
		t.Fatal("the gemini CLI's own files must stay where they are")
	}

	b, err := EnsureAgyHome(Instance{Type: TypeAgy, Name: "agy-b"})
	if err != nil || b == a {
		t.Fatalf("second instance %q err %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(AgyGeminiDir(b), "antigravity-cli", "antigravity-oauth-token")); !os.IsNotExist(err) {
		t.Fatal("only the first instance takes over the existing login")
	}

	own := t.TempDir()
	h, err := EnsureAgyHome(Instance{Type: TypeAgy, Name: "agy-c", Env: []string{"HOME=" + own}})
	if err != nil || h != own {
		t.Fatalf("an instance HOME wins: %q %v", h, err)
	}
	if env := OwnAccountEnv(Instance{Type: TypeAgy, Name: "agy-a"}); !containsKV(env, AgyHomeEnvKey+"="+a) {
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
