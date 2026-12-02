package logintty

import (
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/agents/provider"
)

// seedOMPDB writes a minimal agent.db for profile "p" under a fake HOME:
// the two credential tables omp uses, plus omp's own revision trigger so
// a delete is seen the way running omp processes see it.
func seedOMPDB(t *testing.T) (env []string, path string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".omp", "profiles", "p", "agent")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(dir, "agent.db")
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path}).String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stmts := []string{
		`CREATE TABLE auth_credentials (id INTEGER PRIMARY KEY AUTOINCREMENT, provider TEXT NOT NULL, credential_type TEXT NOT NULL, data TEXT NOT NULL, disabled_cause TEXT DEFAULT NULL, identity_key TEXT DEFAULT NULL, created_at INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE auth_credential_blocks (credential_id INTEGER NOT NULL, provider_key TEXT NOT NULL, block_scope TEXT NOT NULL DEFAULT '', blocked_until_ms INTEGER NOT NULL, updated_at INTEGER NOT NULL, PRIMARY KEY (credential_id, provider_key, block_scope))`,
		`CREATE TABLE auth_change_revision (id INTEGER PRIMARY KEY, revision INTEGER NOT NULL)`,
		`INSERT INTO auth_change_revision VALUES (1, 0)`,
		`CREATE TRIGGER rev_del AFTER DELETE ON auth_credential_blocks BEGIN UPDATE auth_change_revision SET revision = revision + 1 WHERE id = 1; END`,
		`INSERT INTO auth_credentials (id, provider, credential_type, data) VALUES (1, 'openai-codex', 'oauth', '{"email":"a@example.test","refresh":"x"}')`,
		`INSERT INTO auth_credentials (id, provider, credential_type, data) VALUES (2, 'openai-codex', 'oauth', '{"email":"b@example.test","refresh":"y"}')`,
		`INSERT INTO auth_credentials (id, provider, credential_type, data, disabled_cause) VALUES (3, 'anthropic', 'oauth', '{"email":"c@example.test"}', 'invalid_grant')`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	return []string{"OMP_PROFILE=p"}, path
}

func addBlock(t *testing.T, path string, cred int, scope string, until time.Time) {
	t.Helper()
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path}).String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO auth_credential_blocks VALUES (?, 'openai-codex:oauth', ?, ?, 0)`, cred, scope, until.UnixMilli()); err != nil {
		t.Fatal(err)
	}
}

func revision(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path}).String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT revision FROM auth_change_revision WHERE id = 1`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestListAccountsShowsOMPBlocks(t *testing.T) {
	env, path := seedOMPDB(t)
	stubOMPUsage(t, ompPoolFixture)
	until := time.Now().Add(2 * time.Hour).Truncate(time.Millisecond)
	addBlock(t, path, 1, "chat", until)
	addBlock(t, path, 2, "chat", time.Now().Add(-time.Minute)) // expired: ignored

	got := map[string]PoolAccount{}
	for _, a := range ListAccounts(provider.TypeOMP, env) {
		got[a.Email] = a
	}
	if !got["a@example.test"].BlockedUntil.Equal(until) {
		t.Fatalf("a blocked_until = %v, want %v", got["a@example.test"].BlockedUntil, until)
	}
	if !got["b@example.test"].BlockedUntil.IsZero() {
		t.Fatalf("expired block shown for b: %v", got["b@example.test"].BlockedUntil)
	}
	if !got["c@example.test"].BlockedUntil.IsZero() || got["c@example.test"].Status != "disabled" {
		t.Fatalf("disabled row wrong: %+v", got["c@example.test"])
	}
}

func TestRecheckClearsOnlyThatAccount(t *testing.T) {
	env, path := seedOMPDB(t)
	stubOMPUsage(t, ompPoolFixture)
	addBlock(t, path, 1, "chat", time.Now().Add(time.Hour))
	addBlock(t, path, 1, "spark", time.Now().Add(time.Hour))
	addBlock(t, path, 2, "chat", time.Now().Add(time.Hour))
	before := revision(t, path)

	var id string
	for _, a := range ListAccounts(provider.TypeOMP, env) {
		if a.Email == "a@example.test" {
			id = a.ID
		}
	}
	res, err := RecheckAccount(provider.TypeOMP, env, id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Cleared != 2 {
		t.Fatalf("cleared = %d, want 2", res.Cleared)
	}
	if res.Account == nil || res.Account.Email != "a@example.test" || !res.Account.BlockedUntil.IsZero() {
		t.Fatalf("account after re-check = %+v", res.Account)
	}
	if revision(t, path) <= before {
		t.Fatal("delete did not bump omp's auth_change_revision")
	}
	for _, a := range ListAccounts(provider.TypeOMP, env) {
		if a.Email == "b@example.test" && a.BlockedUntil.IsZero() {
			t.Fatal("re-check of a cleared b's block too")
		}
	}

	// Not blocked: still OK, nothing cleared.
	res, err = RecheckAccount(provider.TypeOMP, env, id)
	if err != nil || res.Cleared != 0 {
		t.Fatalf("second re-check = %+v, %v", res, err)
	}
}

func TestRecheckRefusesDisabledAndUnknown(t *testing.T) {
	env, _ := seedOMPDB(t)
	stubOMPUsage(t, ompPoolFixture)
	var id string
	for _, a := range ListAccounts(provider.TypeOMP, env) {
		if a.Status == "disabled" {
			id = a.ID
		}
	}
	if _, err := RecheckAccount(provider.TypeOMP, env, id); !errors.Is(err, ErrRecheckDisabled) {
		t.Fatalf("disabled: err = %v", err)
	}
	if _, err := RecheckAccount(provider.TypeOMP, env, "nope#9"); err == nil {
		t.Fatal("unknown account accepted")
	}
	if _, err := RecheckAccount(provider.TypeOpencode, env, id); err == nil {
		t.Fatal("opencode accepted")
	}
}
