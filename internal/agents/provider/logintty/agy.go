package logintty

import (
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// agyNotLoggedIn is what the CLI logs on every start without a login.
const agyNotLoggedIn = "You are not logged into Antigravity"

// agyConfigDir is the Antigravity CLI settings folder. The OAuth login
// itself lives in the OS keyring (or a file it does not document), so the
// account is read from the CLI's own per-run log instead.
func agyConfigDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

// readAgyAccount reads the newest CLI run log: a run without a login says
// so in it. No log at all means agy never ran here, so it is not connected
// either. A newest log without that line is a run that was signed in.
func readAgyAccount(dir string) Account {
	logs, _ := filepath.Glob(filepath.Join(dir, "log", "cli-*.log"))
	if len(logs) == 0 {
		return Account{}
	}
	sort.Strings(logs) // cli-YYYYMMDD_HHMMSS.log sorts by time
	f, err := os.Open(logs[len(logs)-1])
	if err != nil {
		return Account{Unknown: true}
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 4<<20))
	if err != nil {
		return Account{Unknown: true}
	}
	if strings.Contains(string(b), agyNotLoggedIn) {
		return Account{}
	}
	return Account{Connected: true, AuthMethod: "Google"}
}
