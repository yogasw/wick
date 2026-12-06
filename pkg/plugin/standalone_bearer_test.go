package plugin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStandaloneBearerPersistsAndKeepsOverridesSeparate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token.json")
	opts := standaloneBearerOptions{path: path}
	generated, gotPath, err := standaloneBearerToken("demo", opts, "")
	if err != nil || generated == "" || gotPath != path {
		t.Fatalf("could not generate token at %s: %v", gotPath, err)
	}
	got, _, err := standaloneBearerToken("demo", opts, "")
	if err != nil || got != generated {
		t.Fatal("saved token was not reused")
	}
	got, gotPath, err = standaloneBearerToken("demo", opts, "environment")
	if err != nil || got != "environment" || gotPath != "" {
		t.Fatal("environment token did not override the config")
	}
	opts.token = "flag"
	got, gotPath, err = standaloneBearerToken("demo", opts, "environment")
	if err != nil || got != "flag" || gotPath != "" {
		t.Fatal("flag token did not override the environment")
	}
	opts.token = ""
	got, _, err = standaloneBearerToken("demo", opts, "")
	if err != nil || got != generated {
		t.Fatal("an override replaced the saved token")
	}
}

func TestStandaloneBearerRejectsInvalidConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token.json")
	content := `{"mcp_bearer_token":"invalid token"}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := standaloneBearerToken("demo", standaloneBearerOptions{path: path}, ""); err == nil {
		t.Fatal("invalid token was accepted")
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != content {
		t.Fatal("invalid config was overwritten")
	}
}

func TestStandaloneBearerFlagsAreHTTPOnly(t *testing.T) {
	for _, args := range [][]string{
		{"--stdio", "--token", "demo"},
		{"--port", "8765", "--auth=oauth", "--token", "demo"},
	} {
		if _, err := parseMCPOptions(args); err == nil {
			t.Fatalf("bearer option accepted in %v", args)
		}
	}
	if _, err := parseMCPOptions([]string{"--port", "8765", "--auth", "--token", "demo"}); err != nil {
		t.Fatal(err)
	}
}
