package logintty

// Claude account profile.
//
// The OAuth profile endpoint (the one the claude CLI reads at login)
// knows more about an account than its credential files do: the seat
// tier, whether extra usage is on, the subscription state. They change
// rarely, so readClaudeUsage refreshes them on the OAuth token it already
// holds, at most once per claudeProfileMaxAge per login, and parks the
// result here. The account reader only hands that back: it never calls
// the endpoint itself, so showing an account costs no request.
//
// Everything is best effort. A failed or empty answer leaves the rows out
// (the UI hides what is not there) and is retried after
// claudeProfileRetryAfter, never on every probe.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

const (
	// claudeProfileMaxAge is how long a good reading is served before
	// the profile is asked again.
	claudeProfileMaxAge = 6 * time.Hour
	// claudeProfileRetryAfter spaces out attempts after a failure.
	claudeProfileRetryAfter = 30 * time.Minute
)

type claudeProfileMemo struct {
	email   string // login the reading belongs to; a re-login drops it
	tried   time.Time
	ok      time.Time
	details []AccountDetail
}

var (
	claudeProfileMu sync.Mutex
	// claudeProfileByDir is keyed by login (email) rather than by
	// credential dir: several instances can be the same login, but the
	// usage cache probes only one of them, so a per-dir memo would stay
	// empty for the others. Without an email the dir is the key.
	claudeProfileByDir = map[string]claudeProfileMemo{}
)

func claudeProfileKey(dir, email string) string {
	if email != "" {
		return "email:" + strings.ToLower(email)
	}
	return "dir:" + dir
}

// claudeProfileOrg is the subset of the profile's organization block
// wick reads.
type claudeProfileOrg struct {
	SeatTier             string `json:"seat_tier"`
	RateLimitTier        string `json:"rate_limit_tier"`
	HasExtraUsageEnabled *bool  `json:"has_extra_usage_enabled"`
	SubscriptionStatus   string `json:"subscription_status"`
}

// claudeSeatLabel names the seat tiers whose meaning is known; any other
// value is shown as the API sent it rather than guessed at.
func claudeSeatLabel(tier string) string {
	switch tier {
	case "team_tier_1":
		return "Premium"
	case "team_standard":
		return "Standard"
	}
	return tier
}

// claudeProfileRows turns the organization block into display rows. A
// field the account does not report yields no row.
func claudeProfileRows(o claudeProfileOrg) []AccountDetail {
	var rows []AccountDetail
	if o.SeatTier != "" {
		hint := o.SeatTier
		if o.RateLimitTier != "" {
			hint += " · " + o.RateLimitTier
		}
		rows = append(rows, AccountDetail{Label: "Seat", Value: claudeSeatLabel(o.SeatTier), Hint: hint, Short: true})
	}
	if o.HasExtraUsageEnabled != nil {
		v := "Off"
		if *o.HasExtraUsageEnabled {
			v = "On"
		}
		rows = append(rows, AccountDetail{Label: "Extra usage", Value: v})
	}
	// Only a subscription that is not in good standing is worth a row.
	if s := o.SubscriptionStatus; s != "" && s != "active" {
		rows = append(rows, AccountDetail{Label: "Subscription", Value: s})
	}
	return rows
}

// claudeProfileDetails serves the parked rows of one credential dir, or
// nil when there is no reading for the login currently in it.
func claudeProfileDetails(dir string) []AccountDetail {
	email := claudeAccountEmail(dir)
	claudeProfileMu.Lock()
	defer claudeProfileMu.Unlock()
	m, ok := claudeProfileByDir[claudeProfileKey(dir, email)]
	if !ok || m.email != email || len(m.details) == 0 {
		return nil
	}
	return append([]AccountDetail(nil), m.details...)
}

// refreshClaudeProfile asks the profile endpoint when the parked reading
// is stale (or never taken) and parks the answer. It is safe to call on
// every usage probe: the gate below keeps it to one request per window.
func refreshClaudeProfile(dir, token string, now time.Time) {
	email := claudeAccountEmail(dir)
	claudeProfileMu.Lock()
	key := claudeProfileKey(dir, email)
	m := claudeProfileByDir[key]
	sameLogin := m.email == email
	fresh := sameLogin && !m.ok.IsZero() && now.Sub(m.ok) < claudeProfileMaxAge
	backoff := sameLogin && now.Sub(m.tried) < claudeProfileRetryAfter
	if fresh || backoff {
		claudeProfileMu.Unlock()
		return
	}
	if !sameLogin {
		m = claudeProfileMemo{email: email}
	}
	// Mark the attempt before releasing the lock so two probes of one
	// dir cannot both ask.
	m.tried = now
	claudeProfileByDir[key] = m
	claudeProfileMu.Unlock()

	org, err := fetchClaudeProfile(token)
	if err != nil {
		log.Debug().Err(err).Msg("agents.providers: claude profile")
		return
	}
	claudeProfileMu.Lock()
	defer claudeProfileMu.Unlock()
	m = claudeProfileByDir[key]
	m.email = email
	m.ok = now
	m.details = claudeProfileRows(org)
	claudeProfileByDir[key] = m
}

func fetchClaudeProfile(token string) (claudeProfileOrg, error) {
	req, err := http.NewRequest(http.MethodGet, anthropicAPIBase+"/api/oauth/profile", nil)
	if err != nil {
		return claudeProfileOrg{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	req.Header.Set("User-Agent", claudeUsageUserAgent)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return claudeProfileOrg{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return claudeProfileOrg{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return claudeProfileOrg{}, fmt.Errorf("profile endpoint: %s", resp.Status)
	}
	var p struct {
		Organization claudeProfileOrg `json:"organization"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return claudeProfileOrg{}, err
	}
	return p.Organization, nil
}
