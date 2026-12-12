package provider

import (
	"os"
	"path/filepath"
	"strings"
)

// agyhome.go pins where an agy instance keeps its files. agy stores its
// login, conversations, memory and MCP caches under <home>/.gemini. Like
// CLAUDE_CONFIG_DIR, the folder belongs to the provider instance: the
// default instance keeps the user's own ~/.gemini (its login is used as
// is, never copied or moved), an instance with HOME in its env gets that
// folder instead. Sessions of one instance share it and differ only by
// their working directory.

// AgyHomeEnvKey carries an agy instance's home through AccountEnv to the
// login, usage and account readers. wick-internal: agy never reads it.
const AgyHomeEnvKey = "WICK_AGY_HOME"

// AgyHome is the folder ins's agy treats as its home: a HOME set in the
// instance's own env, otherwise the user's home.
func AgyHome(ins Instance) (string, error) {
	for i := len(ins.Env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(ins.Env[i], "HOME="); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v), nil
		}
	}
	return os.UserHomeDir()
}

// AgyGeminiDir is the --gemini-dir agy runs with for ins.
func AgyGeminiDir(home string) string { return filepath.Join(home, ".gemini") }

// EnsureAgyHome returns ins's agy home with its .gemini folder in place
// (0700 when created). Nothing is copied into it: an instance with its
// own HOME signs in on its own.
func EnsureAgyHome(ins Instance) (string, error) {
	home, err := AgyHome(ins)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(AgyGeminiDir(home), 0o700); err != nil {
		return "", err
	}
	return home, nil
}
