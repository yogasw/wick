package provider

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A type whose usage probe execs its own CLI must carry the resolved
// binary in AccountEnv even when it has no account-store keys; otherwise
// the probe falls back to a bare PATH lookup.
func TestAccountEnvCarriesBinForCLIProbeType(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ins := Instance{Type: TypeAgy, Binary: bin, Env: []string{"FOO=1"}}
	env := AccountEnv(ins)
	if !slices.Contains(env, AccountBinEnvKey+"="+bin) {
		t.Fatalf("agy account env lacks %s: %v", AccountBinEnvKey, env)
	}
	if !slices.Contains(env, "FOO=1") {
		t.Fatalf("agy account env dropped instance env: %v", env)
	}
}

// Types with neither store keys nor a CLI probe keep ins.Env unchanged.
func TestAccountEnvUnchangedForPlainType(t *testing.T) {
	ins := Instance{Type: TypeClaude, Env: []string{"FOO=1"}}
	if got := AccountEnv(ins); !slices.Equal(got, ins.Env) {
		t.Fatalf("claude account env changed: %v", got)
	}
}
