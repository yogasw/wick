package provider

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureAgyHomeOwnFolderSharedBrain(t *testing.T) {
	real, cfg := t.TempDir(), t.TempDir()
	t.Setenv("HOME", real)
	t.Setenv("XDG_CONFIG_HOME", cfg)
	tok := filepath.Join(real, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	if err := os.MkdirAll(filepath.Dir(tok), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tok, []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}

	a, err := EnsureAgyHome(Instance{Type: TypeAgy, Name: "agy-a"})
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := DefaultAgyHome("agy-a"); a != want || a == real {
		t.Fatalf("home %q want %q", a, want)
	}
	if _, err := os.Lstat(AgyTokenFile(a)); !os.IsNotExist(err) {
		t.Fatal("the user's login must not be copied into an instance")
	}
	if b, _ := os.ReadFile(tok); string(b) != "tok" {
		t.Fatalf("user login touched: %q", b)
	}
	b, err := EnsureAgyHome(Instance{Type: TypeAgy, Name: "agy-b"})
	if err != nil || b == a {
		t.Fatalf("second home %q err %v", b, err)
	}
	brainA := filepath.Join(AgyGeminiDir(a), "antigravity-cli", "brain")
	brainB := filepath.Join(AgyGeminiDir(b), "antigravity-cli", "brain")
	if err := os.MkdirAll(filepath.Join(brainA, "c1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(brainB, "c1")); err != nil {
		t.Fatalf("brain is not shared: %v", err)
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

func TestLinkSharedBrainMovesExistingOutputs(t *testing.T) {
	dir := t.TempDir()
	shared, link := filepath.Join(dir, "shared"), filepath.Join(dir, "brain")
	if err := os.MkdirAll(filepath.Join(link, "old"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := linkSharedBrain(shared, link); err != nil {
		t.Fatal(err)
	}
	if cur, err := os.Readlink(link); err != nil || cur != shared {
		t.Fatalf("link %q %v", cur, err)
	}
	if _, err := os.Stat(filepath.Join(shared, "old")); err != nil {
		t.Fatalf("existing output lost: %v", err)
	}
	if err := linkSharedBrain(shared, link); err != nil {
		t.Fatalf("second call: %v", err)
	}
}

func TestAgyAuthShare(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	owner := Instance{Type: TypeAgy, Name: "agy-a"}
	sharer := Instance{Type: TypeAgy, Name: "agy-b", AuthFrom: "agy-a"}
	restore := SwapAuthInstanceLookup(func(_ Type, name string) (Instance, error) {
		if name == owner.Name {
			return owner, nil
		}
		return Instance{}, os.ErrNotExist
	})
	defer restore()

	oh, _ := EnsureAgyHome(owner)
	if err := os.WriteFile(AgyTokenFile(oh), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EnsureAgyAuthLink(sharer); err != nil {
		t.Fatal(err)
	}
	sh, _ := AgyHome(sharer)
	if b, err := os.ReadFile(AgyTokenFile(sh)); err != nil || string(b) != "tok" {
		t.Fatalf("sharer token %q %v", b, err)
	}
	if cur, err := os.Readlink(AgyTokenFile(sh)); err != nil || cur != AgyTokenFile(oh) {
		t.Fatalf("sharer token must be a link, got %q %v", cur, err)
	}
	if err := EnsureAgyAuthLink(owner); err != nil {
		t.Fatalf("owner: %v", err)
	}
	if err := UnlinkAgyAuth(sharer); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(AgyTokenFile(sh)); !os.IsNotExist(err) {
		t.Fatal("unlink left the link")
	}
	if b, _ := os.ReadFile(AgyTokenFile(oh)); string(b) != "tok" {
		t.Fatal("owner token touched")
	}

	if err := os.WriteFile(AgyTokenFile(sh), []byte("own"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EnsureAgyAuthLink(sharer); err == nil {
		t.Fatal("a sharer with its own login must not be overwritten")
	}
	if b, _ := os.ReadFile(AgyTokenFile(sh)); string(b) != "own" {
		t.Fatal("own login deleted")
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
