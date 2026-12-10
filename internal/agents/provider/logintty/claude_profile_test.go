package logintty

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/agents/provider"
)

func ptr[T any](v T) *T { return &v }

func detailByLabel(ds []AccountDetail, label string) (AccountDetail, bool) {
	for _, d := range ds {
		if d.Label == label {
			return d, true
		}
	}
	return AccountDetail{}, false
}

func TestClaudeProfileRows(t *testing.T) {
	rows := claudeProfileRows(claudeProfileOrg{
		SeatTier:             "team_tier_1",
		RateLimitTier:        "tier_x",
		HasExtraUsageEnabled: ptr(true),
		SubscriptionStatus:   "active",
	})
	seat, ok := detailByLabel(rows, "Seat")
	if !ok || seat.Value != "Premium" || seat.Hint != "team_tier_1 · tier_x" || !seat.Short {
		t.Fatalf("seat = %+v ok=%v", seat, ok)
	}
	if d, ok := detailByLabel(rows, "Extra usage"); !ok || d.Value != "On" {
		t.Fatalf("extra usage = %+v ok=%v", d, ok)
	}
	if _, ok := detailByLabel(rows, "Subscription"); ok {
		t.Fatal("an active subscription must not get a row")
	}

	std := claudeProfileRows(claudeProfileOrg{SeatTier: "team_standard", HasExtraUsageEnabled: ptr(false)})
	if d, _ := detailByLabel(std, "Seat"); d.Value != "Standard" || d.Hint != "team_standard" {
		t.Fatalf("standard seat = %+v", d)
	}
	if d, _ := detailByLabel(std, "Extra usage"); d.Value != "Off" {
		t.Fatalf("extra usage off = %+v", d)
	}

	// A tier nobody mapped is shown as sent, and a lapsed subscription
	// surfaces.
	odd := claudeProfileRows(claudeProfileOrg{SeatTier: "team_future", SubscriptionStatus: "past_due"})
	if d, _ := detailByLabel(odd, "Seat"); d.Value != "team_future" {
		t.Fatalf("unmapped seat = %+v", d)
	}
	if d, _ := detailByLabel(odd, "Subscription"); d.Value != "past_due" {
		t.Fatalf("subscription = %+v", d)
	}

	// Nothing reported, nothing shown.
	if rows := claudeProfileRows(claudeProfileOrg{}); len(rows) != 0 {
		t.Fatalf("empty org must give no rows, got %+v", rows)
	}
}

// fakeClaudeAPI answers the usage and profile endpoints and counts the
// profile requests.
func fakeClaudeAPI(t *testing.T, profileStatus int, profileBody string) (*int32, func()) {
	t.Helper()
	var profileCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/oauth/usage":
			_, _ = w.Write([]byte(`{"five_hour":{"utilization":5}}`))
		case "/api/oauth/profile":
			atomic.AddInt32(&profileCalls, 1)
			w.WriteHeader(profileStatus)
			_, _ = w.Write([]byte(profileBody))
		default:
			http.NotFound(w, r)
		}
	}))
	old := anthropicAPIBase
	anthropicAPIBase = srv.URL
	// The memo is keyed by login, and tests reuse addresses: start clean.
	resetProfile := func() {
		claudeProfileMu.Lock()
		claudeProfileByDir = map[string]claudeProfileMemo{}
		claudeProfileMu.Unlock()
	}
	resetProfile()
	return &profileCalls, func() { anthropicAPIBase = old; srv.Close(); resetProfile() }
}

func claudeTestDir(t *testing.T, email string) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ".credentials.json"), `{"claudeAiOauth":{"accessToken":"synthetic","subscriptionType":"team"}}`)
	writeFile(t, filepath.Join(dir, ".claude.json"), `{"oauthAccount":{"emailAddress":"`+email+`"}}`)
	return dir, []string{"CLAUDE_CONFIG_DIR=" + dir}
}

// The usage probe parks the profile; the account reader serves it with
// no request of its own, and a second probe does not ask again.
func TestClaudeProfileRefreshedByUsageAndCached(t *testing.T) {
	calls, restore := fakeClaudeAPI(t, 200,
		`{"organization":{"seat_tier":"team_tier_1","rate_limit_tier":"tier_x","has_extra_usage_enabled":true,"subscription_status":"active"}}`)
	defer restore()
	dir, env := claudeTestDir(t, "a@example.com")

	if got := ReadAccount(provider.TypeClaude, env).Details; len(got) != 0 {
		t.Fatalf("before any probe there is nothing to show, got %+v", got)
	}
	if _, err := ReadUsage(provider.TypeClaude, env); err != nil {
		t.Fatal(err)
	}
	acc := ReadAccount(provider.TypeClaude, env)
	if d, ok := detailByLabel(acc.Details, "Seat"); !ok || d.Value != "Premium" {
		t.Fatalf("seat after probe = %+v ok=%v", d, ok)
	}
	if _, err := ReadUsage(provider.TypeClaude, env); err != nil {
		t.Fatal(err)
	}
	if n := atomic.LoadInt32(calls); n != 1 {
		t.Fatalf("profile requests = %d, want 1 (cached)", n)
	}

	// Past the max age the next probe asks again.
	refreshClaudeProfile(dir, "synthetic", time.Now().Add(claudeProfileMaxAge+time.Minute))
	if n := atomic.LoadInt32(calls); n != 2 {
		t.Fatalf("profile requests after expiry = %d, want 2", n)
	}
}

// A different login in the same dir must not inherit the old reading.
func TestClaudeProfileDroppedOnRelogin(t *testing.T) {
	_, restore := fakeClaudeAPI(t, 200, `{"organization":{"seat_tier":"team_tier_1"}}`)
	defer restore()
	dir, env := claudeTestDir(t, "a@example.com")
	if _, err := ReadUsage(provider.TypeClaude, env); err != nil {
		t.Fatal(err)
	}
	if len(ReadAccount(provider.TypeClaude, env).Details) == 0 {
		t.Fatal("setup: expected a parked reading")
	}
	writeFile(t, filepath.Join(dir, ".claude.json"), `{"oauthAccount":{"emailAddress":"b@example.com"}}`)
	if got := ReadAccount(provider.TypeClaude, env).Details; len(got) != 0 {
		t.Fatalf("a new login must hide the old account's rows, got %+v", got)
	}
}

// A failing profile endpoint hides the rows, leaves usage working, and
// is not hammered on every probe.
func TestClaudeProfileFailureHidesAndBacksOff(t *testing.T) {
	calls, restore := fakeClaudeAPI(t, 500, `{}`)
	defer restore()
	_, env := claudeTestDir(t, "a@example.com")
	for i := 0; i < 3; i++ {
		ws, err := ReadUsage(provider.TypeClaude, env)
		if err != nil || len(ws) != 1 {
			t.Fatalf("usage must not depend on the profile: ws=%+v err=%v", ws, err)
		}
	}
	if got := ReadAccount(provider.TypeClaude, env).Details; len(got) != 0 {
		t.Fatalf("a failed profile must show nothing, got %+v", got)
	}
	if n := atomic.LoadInt32(calls); n != 1 {
		t.Fatalf("profile requests = %d, want 1 (backoff)", n)
	}
}

// Instances that share one login share the reading: the usage cache
// probes only one of them, the others must still show the seat.
func TestClaudeProfileSharedAcrossDirsOfOneLogin(t *testing.T) {
	_, restore := fakeClaudeAPI(t, 200, `{"organization":{"seat_tier":"team_tier_1"}}`)
	defer restore()
	_, envA := claudeTestDir(t, "shared@example.com")
	_, envB := claudeTestDir(t, "shared@example.com")
	if _, err := ReadUsage(provider.TypeClaude, envA); err != nil {
		t.Fatal(err)
	}
	acc := ReadAccount(provider.TypeClaude, envB)
	if d, ok := detailByLabel(acc.Details, "Seat"); !ok || d.Value != "Premium" {
		t.Fatalf("sibling instance seat = %+v ok=%v", d, ok)
	}
}
