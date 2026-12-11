package logintty

import (
	"os"
	"path/filepath"
)

// agyConfigDir is the Antigravity CLI settings folder. The OAuth login
// itself lives in the OS keyring, so ReadAccount reports nothing for agy:
// "connected" is learned from a spawn, not from a file.
func agyConfigDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli")
}
