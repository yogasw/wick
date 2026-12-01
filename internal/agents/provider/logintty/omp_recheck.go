package logintty

// Usage-limit blocks and Re-check for omp accounts.
//
// When an account hits a usage limit, omp parks it in agent.db
// auth_credential_blocks (credential_id, provider_key, block_scope,
// blocked_until_ms) and skips it until blocked_until_ms. That estimate can
// outlive the provider's real reset, and `omp usage --json` does not
// report blocks at all, so the panel showed "active" for an account omp
// would not use. wick reads the blocks itself (read-only, only the
// columns named here; a credential's data is never read except its
// email) and lets the user clear them: Re-check deletes the account's
// blocks with the same statement omp uses (DELETE … WHERE credential_id
// = ?) — omp's triggers mirror the delete across its scopes and bump
// auth_change_revision, so running omp processes reload — then asks omp
// for a fresh usage reading.
//
// A DISABLED account is different: omp disables a credential only when
// its OAuth refresh token is rejected for good (e.g. refresh_token_
// invalidated). Clearing that would not revive the token, and omp's
// usage probe never disables, so a re-enabled dead token would look
// healthy until the next real turn. Re-check therefore refuses disabled
// accounts and says to log in again.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "github.com/glebarez/go-sqlite" // pure-Go sqlite

	"github.com/yogasw/wick/internal/agents/provider"
)

// ErrRecheckDisabled: the account's credential was torn down by omp
// (refresh token rejected); only a new login restores it.
var ErrRecheckDisabled = errors.New("this account was disabled because the provider rejected its login (refresh token no longer valid); a re-check cannot restore it, log in again")

// ompAgentDB is the profile's agent.db path.
func ompAgentDB(env []string) string {
	dir := ompConfigDir(env)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "agent.db")
}

func openOMPDB(path string, write bool) (*sql.DB, error) {
	if path == "" {
		return nil, errors.New("omp profile not found")
	}
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	q := "_pragma=busy_timeout(3000)"
	if !write {
		q = "mode=ro&" + q + "&_pragma=query_only(1)"
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: q}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func blockKey(prov, email string) string { return prov + "\x00" + email }

// readOMPBlocks maps provider+email of each live credential to the latest
// blocked_until still in the future. Best-effort: nil on any error (an
// older omp without the table, a locked file).
func readOMPBlocks(env []string, now time.Time) map[string]time.Time {
	db, err := openOMPDB(ompAgentDB(env), false)
	if err != nil {
		return nil
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rows, err := db.QueryContext(ctx, `SELECT c.provider, COALESCE(json_extract(c.data, '$.email'), ''), MAX(b.blocked_until_ms)
		FROM auth_credential_blocks b JOIN auth_credentials c ON c.id = b.credential_id
		WHERE b.blocked_until_ms > ? AND c.disabled_cause IS NULL
		GROUP BY c.id`, now.UnixMilli())
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var prov, email string
		var until int64
		if rows.Scan(&prov, &email, &until) != nil {
			continue
		}
		t := time.UnixMilli(until)
		if prev, ok := out[blockKey(prov, email)]; !ok || t.After(prev) {
			out[blockKey(prov, email)] = t
		}
	}
	return out
}

// withOMPBlocks stamps BlockedUntil on the live rows of pool.
func withOMPBlocks(pool []PoolAccount, blocks map[string]time.Time) []PoolAccount {
	if len(blocks) == 0 {
		return pool
	}
	for i := range pool {
		a := &pool[i]
		if a.Status != "active" {
			continue
		}
		if t, ok := blocks[blockKey(a.Provider, a.Email)]; ok {
			a.BlockedUntil = t
		}
	}
	return pool
}

// RecheckResult is what a Re-check did and the account afterwards.
type RecheckResult struct {
	// Cleared is how many block rows were removed (0 = it was not blocked).
	Cleared int `json:"cleared"`
	// Account is the account as omp reports it after the fresh reading;
	// nil when it no longer appears.
	Account *PoolAccount `json:"account,omitempty"`
	// UsageError is set when the fresh usage reading itself failed.
	UsageError string `json:"usage_error,omitempty"`
}

// recheckUsage re-reads the pool bypassing the cache. Swapped in tests.
var recheckUsage = func(env []string) (*ompUsageJSON, error) { return fetchOMPUsage(env, true) }

// RecheckAccount clears accountID's usage-limit blocks and re-reads it.
// Only omp keeps such blocks; other types return an error.
func RecheckAccount(t provider.Type, env []string, accountID string) (RecheckResult, error) {
	var res RecheckResult
	if t != provider.TypeOMP {
		return res, fmt.Errorf("re-check is not supported for %s", t)
	}
	var target *PoolAccount
	for _, a := range ListAccounts(t, env) {
		if a.ID == accountID {
			a := a
			target = &a
			break
		}
	}
	if target == nil {
		return res, fmt.Errorf("unknown account %q", accountID)
	}
	if target.Status == "disabled" {
		return res, ErrRecheckDisabled
	}
	n, err := clearOMPBlocks(ompAgentDB(env), target.Provider, target.Email)
	if err != nil {
		return res, err
	}
	res.Cleared = n
	invalidateOMPUsage(env)
	u, err := recheckUsage(env)
	if err != nil {
		res.UsageError = err.Error()
		return res, nil
	}
	pool := labelPool(withOMPBlocks(ompPool(u), readOMPBlocks(env, time.Now())))
	for i := range pool {
		if pool[i].Provider == target.Provider && pool[i].Email == target.Email {
			res.Account = &pool[i]
			break
		}
	}
	return res, nil
}

// clearOMPBlocks deletes every block of the live credentials matching
// prov+email and reports how many rows went (omp's mirror triggers may
// remove sibling scopes too; those are not counted).
func clearOMPBlocks(path, prov, email string) (int, error) {
	db, err := openOMPDB(path, true)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := db.QueryContext(ctx, `SELECT id FROM auth_credentials
		WHERE provider = ? AND COALESCE(json_extract(data, '$.email'), '') = ? AND disabled_cause IS NULL`, prov, email)
	if err != nil {
		return 0, fmt.Errorf("read omp credentials: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	total := 0
	for _, id := range ids {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM auth_credential_blocks WHERE credential_id = ?`, id).Scan(&n); err != nil {
			return total, fmt.Errorf("read omp blocks: %w", err)
		}
		if n == 0 {
			continue
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM auth_credential_blocks WHERE credential_id = ?`, id); err != nil {
			return total, fmt.Errorf("clear omp blocks: %w", err)
		}
		total += n
	}
	return total, nil
}
