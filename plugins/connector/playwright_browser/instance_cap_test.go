package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/pkg/connector"
)

// fakeCDP answers the two HTTP endpoints the plugin reads without attaching a
// client: /json/version (liveness) and /json/list (tabs).
func fakeCDP(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json/version":
			_, _ = w.Write([]byte(`{"Browser":"fake"}`))
		case "/json/list", "/json":
			_, _ = w.Write([]byte(`[{"id":"t1","type":"page","url":"https://example.com/","title":"Example"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// The live-browser panel polls session_list every few seconds. Listing must
// not count as activity, or a browser nobody uses lives as long as the panel
// is open.
func TestSessionList_DoesNotRefreshIdleClock(t *testing.T) {
	c, dir := reapCtx(t, map[string]string{"profile_idle_timeout_min": "60"})
	cdp := fakeCDP(t)
	old := time.Now().Add(-30 * time.Minute)
	id := instanceTag(c) + "-1"
	if err := writeMeta(dir, sessionMeta{ID: id, CDPURL: cdp, Profile: "bot", Created: old, LastUsed: old}); err != nil {
		t.Fatal(err)
	}

	out, err := sessionList(c)
	if err != nil {
		t.Fatalf("sessionList: %v", err)
	}
	rows := out.(map[string]any)["sessions"].([]map[string]any)
	if len(rows) != 1 {
		t.Fatalf("sessions = %v, want 1", rows)
	}
	if tabs, _ := rows[0]["tabs"].([]map[string]any); len(tabs) != 1 {
		t.Fatalf("tabs = %v, want the one page from /json/list", rows[0]["tabs"])
	}
	got, err := readMeta(dir, id)
	if err != nil {
		t.Fatal(err)
	}
	if !got.LastUsed.Equal(old) {
		t.Fatalf("LastUsed moved to %v after a listing, want it unchanged at %v", got.LastUsed, old)
	}
}

// Each instance has its own cap: a browser of another instance must not
// count against this one.
func TestOwnedLiveSessions_SkipsOtherInstances(t *testing.T) {
	c, dir := reapCtx(t, nil)
	cdp := fakeCDP(t)
	now := time.Now()
	for _, id := range []string{instanceTag(c) + "-1", "other0-1"} {
		if err := writeMeta(dir, sessionMeta{ID: id, CDPURL: cdp, Created: now, LastUsed: now}); err != nil {
			t.Fatal(err)
		}
	}
	live, err := ownedLiveSessions(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 1 || live[0].ID != instanceTag(c)+"-1" {
		t.Fatalf("owned = %v, want only this instance's session", live)
	}
}

// A full cap frees the longest-idle session past evict_idle_min and leaves a
// session in use alone.
func TestEvictForSlot_ClosesLongIdleKeepsActive(t *testing.T) {
	c, dir := reapCtx(t, map[string]string{"evict_idle_min": "5"})
	now := time.Now()
	idle := sessionMeta{ID: "a-idle", Profile: "bot", Created: now.Add(-2 * time.Hour), LastUsed: now.Add(-90 * time.Minute)}
	busy := sessionMeta{ID: "a-busy", Profile: "other", Created: now.Add(-time.Hour), LastUsed: now.Add(-30 * time.Second)}
	for _, m := range []sessionMeta{idle, busy} {
		if err := writeMeta(dir, m); err != nil {
			t.Fatal(err)
		}
	}

	left := evictForSlot(c, []sessionMeta{busy, idle}, 2)
	if len(left) != 1 || left[0].ID != "a-busy" {
		t.Fatalf("left = %v, want only a-busy", left)
	}
	if _, err := os.Stat(metaPath(dir, "a-idle")); !os.IsNotExist(err) {
		t.Fatal("evicted session metadata should be removed")
	}

	// Nothing idle long enough: the cap stays full, nobody is closed.
	left = evictForSlot(c, []sessionMeta{busy}, 1)
	if len(left) != 1 {
		t.Fatalf("left = %v, want the busy session kept", left)
	}
}

func TestEvictForSlot_ZeroDisables(t *testing.T) {
	c, _ := reapCtx(t, map[string]string{"evict_idle_min": "0"})
	m := sessionMeta{ID: "a-old", LastUsed: time.Now().Add(-24 * time.Hour)}
	if left := evictForSlot(c, []sessionMeta{m}, 1); len(left) != 1 {
		t.Fatalf("left = %v, want no eviction when evict_idle_min is 0", left)
	}
}

// A profile reserved for another instance is refused before any browser is
// launched, with a message that says where it lives.
func TestOpenSession_RefusesReservedProfile(t *testing.T) {
	dir := t.TempDir()
	cfg := map[string]string{"session_dir": dir, "reserved_profiles": "chat-test, other"}
	c := connector.NewCtx(context.Background(), "test-instance", cfg, map[string]string{"profile": "chat-test"}, nil, nil, nil)
	_, err := openSession(c)
	if err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("err = %v, want a reserved-profile refusal", err)
	}
	if !profileReserved(c, "OTHER") || profileReserved(c, "free") {
		t.Fatal("profileReserved should match listed names case-insensitively and nothing else")
	}
}
