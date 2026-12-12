package agy

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// agyAppDir is the folder agy keeps everything in, under its gemini dir
// (default ~/.gemini): the OAuth login, conversations, memory ("brain",
// "implicit", conversation summaries) and MCP schema caches.
const agyAppDir = "antigravity-cli"

// agyTokenFile is the login agy reads from agyAppDir.
const agyTokenFile = "antigravity-oauth-token"

// sessionDataDir prepares <sessionDir>/agy as this session's own agy gemini
// dir and returns it ("" when the session has no folder). Only the login
// is shared: the instance's token (home/.gemini/antigravity-cli) is copied
// in whenever it is newer than the session's copy, so a login made in the
// provider settings reaches every session while nothing else crosses
// between sessions. Without a login to copy, the folder is still used and
// agy reports "not logged in" as it would anywhere.
func sessionDataDir(sessionDir, home string) (string, error) {
	if sessionDir == "" {
		return "", nil
	}
	dir := filepath.Join(sessionDir, "agy")
	app := filepath.Join(dir, agyAppDir)
	if err := os.MkdirAll(app, 0o700); err != nil {
		return "", err
	}
	if home == "" {
		return dir, nil
	}
	src := filepath.Join(home, ".gemini", agyAppDir, agyTokenFile)
	if err := copyIfNewer(src, filepath.Join(app, agyTokenFile)); err != nil {
		return dir, fmt.Errorf("copy agy login: %w", err)
	}
	return dir, nil
}

// copyIfNewer copies src over dst (0600, via a temp file) when dst is
// missing or older. A missing src is not an error.
func copyIfNewer(src, dst string) error {
	si, err := os.Stat(src)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if di, err := os.Stat(dst); err == nil && !di.ModTime().Before(si.ModTime()) {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".wick.tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Chtimes(tmp, si.ModTime(), si.ModTime()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
