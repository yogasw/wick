package logintty

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/yogasw/wick/internal/agents/provider"
)

// ErrUsageUnsupported marks provider types that expose no usage/limit
// API wick can read yet. codex/gemini support lands in their own files.
var ErrUsageUnsupported = errors.New("usage not supported for this provider type")

// RateLimitedError is the usage endpoint answering 429. It is its own
// type so callers can back off on it specifically instead of retrying
// like they would a timeout — retrying a 429 is what earns the next one.
type RateLimitedError struct {
	// Status is the HTTP status line, kept so the user-facing message
	// reads the same as any other endpoint failure.
	Status string
	// RetryAfter is the server's own Retry-After, zero when absent.
	RetryAfter time.Duration
}

func (e *RateLimitedError) Error() string {
	return fmt.Sprintf("usage endpoint: %s", e.Status)
}

// RetryAfterOf reports the server-requested cooldown carried by err,
// or 0 when err is not a rate-limit answer (or carried no header).
func RetryAfterOf(err error) time.Duration {
	var rl *RateLimitedError
	if errors.As(err, &rl) {
		return rl.RetryAfter
	}
	return 0
}

// IsRateLimited reports whether err is the usage endpoint refusing on
// rate-limit grounds.
func IsRateLimited(err error) bool {
	var rl *RateLimitedError
	return errors.As(err, &rl)
}

// parseRetryAfter reads the Retry-After header in either form the spec
// allows: delay-seconds, or an HTTP date. Unparseable or past values
// give 0, meaning "no server guidance — use our own backoff".
func parseRetryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if ts, err := http.ParseTime(v); err == nil {
		if d := time.Until(ts); d > 0 {
			return d
		}
	}
	return 0
}

// UsageWindow is one rate-limit window's utilization (e.g. claude's
// rolling 5-hour and 7-day windows).
type UsageWindow struct {
	Key         string    `json:"key"`
	Utilization float64   `json:"utilization"` // percent, 0-100
	ResetsAt    time.Time `json:"resets_at,omitempty"`
	// ObservedAt is when the PROVIDER reported this figure, which is
	// not always when wick read it. Claude answers a live request, so
	// it leaves this empty and "checked just now" is the truth. Codex
	// publishes its limits only while it runs (codex_usage.go reads
	// them out of the last turn's journal), so a reading can be hours
	// old and has to say so.
	ObservedAt time.Time `json:"observed_at,omitempty"`
	// Account tags the window with the account it belongs to when one
	// probe reads several (omp's credential pool, opencode's account
	// folders): the PoolAccount ID. "" for single-account types.
	Account string `json:"account,omitempty"`
	// Error marks a placeholder (Key "") for an account whose reading
	// failed inside a multi-account probe, so one expired login does not
	// fail the whole instance. Headline skips it.
	Error string `json:"error,omitempty"`
}

// Headline is the instance-level view of a multi-account reading: the
// first window per key in pool order (so the first account wins), with
// per-account error placeholders dropped. Single-account readings pass
// through unchanged.
func Headline(ws []UsageWindow) []UsageWindow {
	tagged := false
	for _, w := range ws {
		if w.Account != "" || w.Key == "" {
			tagged = true
			break
		}
	}
	if !tagged {
		return ws
	}
	var out []UsageWindow
	seen := map[string]bool{}
	for _, w := range ws {
		if w.Key == "" || seen[w.Key] {
			continue
		}
		seen[w.Key] = true
		w.Account = ""
		out = append(out, w)
	}
	return out
}

// AccountWindows are the windows of one account of a tagged reading.
func AccountWindows(ws []UsageWindow, account string) (windows []UsageWindow, errMsg string) {
	for _, w := range ws {
		if w.Account != account {
			continue
		}
		if w.Key == "" {
			errMsg = w.Error
			continue
		}
		windows = append(windows, w)
	}
	return windows, errMsg
}

// SupportsUsage reports whether this provider type has a usage API wick
// can read. Callers use it to skip the probe machinery entirely for
// types that would only answer ErrUsageUnsupported — no cache entry, no
// pacing slot, no goroutine for a verdict that is a build constant.
func SupportsUsage(t provider.Type) bool { return provider.UsageSupported(t) }

// ReadUsage fetches the current rate-limit utilization for one
// instance using its stored credentials (claude) or the journal it
// already wrote (codex).
func ReadUsage(t provider.Type, env []string) ([]UsageWindow, error) {
	switch t {
	case provider.TypeClaude:
		return readClaudeUsage(env)
	case provider.TypeCodex:
		// Not a network probe: codex writes its limits into its own
		// rollout, so this is a file read that cannot fail upstream or
		// be rate-limited. See codex_usage.go.
		return readCodexUsage(env)
	case provider.TypeOMP:
		// A network probe run by omp itself (`omp usage --json`); the
		// caller's per-account cache + pace gate bounds how often.
		return readOMPUsage(env)
	case provider.TypeOpencode:
		// opencode has no usage command; its ChatGPT logins are read
		// from the same endpoint omp and codex use. See opencode_usage.go.
		return readOpencodeUsage(env)
	case provider.TypeAgy:
		// `agy usage --json`: the share left of each weekly limit.
		return readAgyUsage(env)
	default:
		return nil, ErrUsageUnsupported
	}
}

// CredentialsChangedAt reports when the instance's stored credentials
// last changed on disk, or the zero time when that cannot be known.
//
// It is the cheap, honest signal for "the login was renewed": the CLI
// rewrites the file every time it trades the refresh token for a new
// access token, so a file newer than our last failed probe means the
// token we failed with is no longer the token on disk. Callers use it
// to allow ONE retry without re-introducing polling — see usageCache.
func CredentialsChangedAt(t provider.Type, env []string) time.Time {
	switch t {
	case provider.TypeClaude:
		return claudeCredentialsChangedAt(env)
	case provider.TypeOMP:
		return ompCredentialsChangedAt(env)
	case provider.TypeOpencode:
		return opencodeCredentialsChangedAt(env)
	default:
		return time.Time{}
	}
}

// UsageIdentity names the ACCOUNT behind an instance, so callers can
// probe once per account rather than once per instance.
//
// The upstream rate limit applies to the login, not to the folder it
// sits in: several instances routinely point at one credential dir
// (same account, different flags), and a copied dir is still the same
// account. Two instances sharing an identity must share one probe.
//
// The key is only ever allowed to MERGE instances that are provably the
// same login — a readable email, or an identical access token. When
// neither is readable the config dir is the key, which can only ever
// split (an extra request), never wrongly merge two accounts into one.
func UsageIdentity(t provider.Type, env []string) string {
	switch t {
	case provider.TypeClaude:
		return claudeUsageIdentity(env)
	default:
		return string(t) + ":dir:" + ConfigDir(t, env)
	}
}
