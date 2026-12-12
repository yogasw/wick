package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/yogasw/wick/internal/userconfig"
)

// agyhome.go pins where an agy instance keeps its files. agy stores its
// login, conversations, memory and MCP caches under <home>/.gemini. Like
// opencode's data dir and omp's profile, every instance gets its own
// folder (<config>/providers/agy/<instance>); the user's own ~/.gemini is
// never read or written. Sessions of one instance share it and differ only
// by their working directory.
//
//   - brain (per-conversation tool outputs) is one folder shared by every
//     agy instance: each instance's antigravity-cli/brain links to it.
//   - the login is the instance's own unless AuthFrom names another agy
//     instance: then its token file links to that owner's (authshare.go).
//     Nothing is ever copied.

// AgyHomeEnvKey carries an agy instance's home through AccountEnv to the
// login, usage and account readers. wick-internal: agy never reads it.
const AgyHomeEnvKey = "WICK_AGY_HOME"

// agySharedBrain is the brain folder every agy instance links to, kept
// beside the instance folders (a dot name no instance can take).
const agySharedBrain = ".shared-brain"

func agyRoot() (string, error) {
	root, err := userconfig.Dir(AppName())
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "providers", "agy"), nil
}

// DefaultAgyHome is <config>/providers/agy/<instance>.
func DefaultAgyHome(instanceName string) (string, error) {
	root, err := agyRoot()
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(instanceName)
	if name == "" || strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, ".") {
		return "", fmt.Errorf("agy: unusable instance name %q for a home dir", instanceName)
	}
	return filepath.Join(root, name), nil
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

// AgyTokenFile is where agy keeps the login under home.
func AgyTokenFile(home string) string {
	return filepath.Join(AgyGeminiDir(home), "antigravity-cli", "antigravity-oauth-token")
}

var agyHomeMu sync.Mutex

// EnsureAgyHome creates ins's agy home (0700) and, for a wick-managed
// home, links its brain to the shared one. An explicit HOME is the
// operator's folder and is left as it is.
func EnsureAgyHome(ins Instance) (string, error) {
	home, err := AgyHome(ins)
	if err != nil {
		return "", err
	}
	agyHomeMu.Lock()
	defer agyHomeMu.Unlock()
	cli := filepath.Join(AgyGeminiDir(home), "antigravity-cli")
	if err := os.MkdirAll(cli, 0o700); err != nil {
		return "", err
	}
	if def, derr := DefaultAgyHome(ins.Name); derr != nil || def != home {
		return home, nil
	}
	return home, linkSharedBrain(filepath.Join(filepath.Dir(home), agySharedBrain), filepath.Join(cli, "brain"))
}

// linkSharedBrain points link at shared. A real brain folder already
// there has its entries moved into shared first (names already in shared
// stay where they are), so no conversation output is lost.
func linkSharedBrain(shared, link string) error {
	if err := os.MkdirAll(shared, 0o700); err != nil {
		return err
	}
	if cur, err := os.Readlink(link); err == nil {
		if cur == shared {
			return nil
		}
		if err := os.Remove(link); err != nil {
			return err
		}
	} else if fi, err := os.Lstat(link); err == nil && fi.IsDir() {
		entries, err := os.ReadDir(link)
		if err != nil {
			return err
		}
		for _, e := range entries {
			dst := filepath.Join(shared, e.Name())
			if _, err := os.Lstat(dst); err == nil {
				continue
			}
			if err := os.Rename(filepath.Join(link, e.Name()), dst); err != nil {
				return err
			}
		}
		if err := os.Remove(link); err != nil {
			return fmt.Errorf("agy: brain folder %s kept (not empty): %w", link, err)
		}
	}
	return os.Symlink(shared, link)
}

// EnsureAgyAuthLink (spawn path) makes a sharer's token file a link to its
// owner's. A no-op for an instance with its own login.
func EnsureAgyAuthLink(sharer Instance) error {
	owner, ok := AuthOwner(sharer)
	if !ok || sharer.Type != TypeAgy {
		return nil
	}
	return LinkAgyAuth(sharer, owner)
}

// LinkAgyAuth links sharer's token file to owner's. A sharer holding a
// real token of its own keeps it: credentials are never deleted.
func LinkAgyAuth(sharer, owner Instance) error {
	oh, err := EnsureAgyHome(owner)
	if err != nil {
		return err
	}
	sh, err := EnsureAgyHome(sharer)
	if err != nil {
		return err
	}
	src, dst := AgyTokenFile(oh), AgyTokenFile(sh)
	if filepath.Clean(src) == filepath.Clean(dst) {
		return fmt.Errorf("agy instance %s: owner and sharer have the same home", sharer.Name)
	}
	if cur, err := os.Readlink(dst); err == nil && cur == src {
		return nil
	}
	if fi, err := os.Lstat(dst); err == nil && fi.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("agy instance %s already has its own login — log out of this instance first", sharer.Name)
	}
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.Symlink(src, dst)
}

// UnlinkAgyAuth removes sharer's token link, leaving a real token alone.
func UnlinkAgyAuth(sharer Instance) error {
	sharer.AuthFrom = ""
	h, err := AgyHome(sharer)
	if err != nil {
		return err
	}
	return removeIfSymlink(AgyTokenFile(h))
}
