package logintty

import (
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	provider "github.com/yogasw/wick/internal/agents/provider"
)

// agyNotLoggedIn is what the CLI logs on every start without a login. A
// signed-in run logs it too, while its token is still loading, so it only
// decides when the run never authenticated (agyAuthedAs).
const agyNotLoggedIn = "You are not logged into Antigravity"

// agyAuthedAs precedes the account email once the CLI has signed in:
// "OAuth: authenticated successfully as <email>".
const agyAuthedAs = "authenticated successfully as "

// agyConfigDir is the Antigravity CLI settings folder. The OAuth login
// itself lives in the OS keyring (or a file it does not document), so the
// account is read from the CLI's own per-run log instead.
func agyConfigDir(env []string) string {
	if h := envValue(env, provider.AgyHomeEnvKey); h != "" {
		return filepath.Join(provider.AgyGeminiDir(h), "antigravity-cli")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

// agyHomeEnv points a helper agy run (login, usage: commands without
// --gemini-dir) at the instance's own folder by giving it that HOME.
func agyHomeEnv(env []string) []string {
	if h := envValue(env, provider.AgyHomeEnvKey); h != "" {
		return append(append([]string{}, env...), "HOME="+h)
	}
	return env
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
	text := string(b)
	if i := strings.LastIndex(text, agyAuthedAs); i >= 0 {
		email := text[i+len(agyAuthedAs):]
		if j := strings.IndexAny(email, " \t\r\n"); j >= 0 {
			email = email[:j]
		}
		return Account{Connected: true, AuthMethod: "Google", Email: email}
	}
	if strings.Contains(text, agyNotLoggedIn) {
		return Account{}
	}
	return Account{Connected: true, AuthMethod: "Google"}
}
