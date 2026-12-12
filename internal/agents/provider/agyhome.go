package provider

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/yogasw/wick/internal/userconfig"
)

// agyhome.go pins where an agy instance keeps its files. agy stores its
// login, conversations, memory and MCP caches under <home>/.gemini; with
// the user's real home every agy instance (and so every person and agent
// on the host) shared one store. Like opencode's data dir, each instance
// now gets its own folder; sessions of one instance share it and differ
// only by their working directory, as claude's projects do.

// AgyHomeEnvKey carries an agy instance's home through AccountEnv to the
// login, usage and account readers. wick-internal: agy never reads it.
const AgyHomeEnvKey = "WICK_AGY_HOME"

// DefaultAgyHome is <config>/providers/agy/<instance>.
func DefaultAgyHome(instanceName string) (string, error) {
	root, err := userconfig.Dir(AppName())
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(instanceName)
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return "", fmt.Errorf("agy: unusable instance name %q for a home dir", instanceName)
	}
	return filepath.Join(root, "providers", "agy", name), nil
}

// AgyHome is the folder ins's agy treats as its home. A HOME set in the
// instance's own env wins (an explicit choice); otherwise DefaultAgyHome.
func AgyHome(ins Instance) (string, error) {
	for i := len(ins.Env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(ins.Env[i], "HOME="); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v), nil
		}
	}
	return DefaultAgyHome(ins.Name)
}

// AgyGeminiDir is the --gemini-dir agy runs with for ins.
func AgyGeminiDir(home string) string { return filepath.Join(home, ".gemini") }

var agyHomeMu sync.Mutex

// EnsureAgyHome creates ins's agy home (0700) and, once per host, moves
// the login and history agy kept in the real home into the first instance
// that asks: that instance stays signed in and its sessions can resume.
// Other instances start empty and sign in on their own. Only agy's own
// folders are copied (.gemini/antigravity-cli and .gemini/config); the
// gemini CLI's files in the same .gemini are left alone.
func EnsureAgyHome(ins Instance) (string, error) {
	home, err := AgyHome(ins)
	if err != nil {
		return "", err
	}
	agyHomeMu.Lock()
	defer agyHomeMu.Unlock()
	gd := AgyGeminiDir(home)
	if err := os.MkdirAll(gd, 0o700); err != nil {
		return "", err
	}
	def, derr := DefaultAgyHome(ins.Name)
	if derr != nil || def != home {
		return home, nil // an explicit HOME is the operator's folder
	}
	marker := filepath.Join(filepath.Dir(home), ".migrated-from-home")
	if _, err := os.Stat(marker); err == nil {
		return home, nil
	}
	real, err := os.UserHomeDir()
	if err != nil {
		return home, nil
	}
	for _, sub := range []string{"antigravity-cli", "config"} {
		src := filepath.Join(real, ".gemini", sub)
		dst := filepath.Join(gd, sub)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		if err := copyTree(src, dst); err != nil {
			return home, fmt.Errorf("agy: move %s into instance %q: %w", sub, ins.Name, err)
		}
	}
	_ = os.WriteFile(marker, []byte(ins.Name+"\n"), 0o600)
	return home, nil
}

// copyTree copies regular files and folders (modes kept, symlinks
// skipped) from src into a new dst.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		case !info.Mode().IsRegular():
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, info.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	})
}
