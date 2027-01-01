package wickmanager

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentconfig "github.com/yogasw/wick/internal/agents/config"
	"github.com/yogasw/wick/internal/agents/session"
	"github.com/yogasw/wick/internal/agents/sessionworkspace"
	"github.com/yogasw/wick/internal/entity"
)

var (
	sessAdmin    = &entity.User{ID: "u-admin", Role: entity.RoleAdmin, Approved: true}
	sessStranger = &entity.User{ID: "u-user", Role: entity.RoleUser, Approved: true}
)

// seedSession writes one session with a two-turn conversation.
func seedSession(t *testing.T, layout agentconfig.Layout, id string, meta session.Meta, texts ...string) {
	t.Helper()
	if err := os.MkdirAll(layout.SessionDir(id), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := session.SaveMeta(layout, id, meta); err != nil {
		t.Fatalf("save meta: %v", err)
	}
	var b strings.Builder
	for i, txt := range texts {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		line, _ := json.Marshal(map[string]any{"role": role, "text": txt, "ts": meta.LastActive})
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.MkdirAll(filepath.Dir(layout.SessionConversation(id)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.SessionConversation(id), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func sessionsHandlers(t *testing.T) (*handlers, agentconfig.Layout) {
	t.Helper()
	layout := agentconfig.NewLayout(t.TempDir())
	now := time.Now()
	seedSession(t, layout, "sess-old", session.Meta{Label: "Old chat", Origin: "slack", Status: "idle", UserID: "u-a", CreatedAt: now.Add(-72 * time.Hour), LastActive: now.Add(-48 * time.Hour)}, "hi", "hello")
	seedSession(t, layout, "sess-new", session.Meta{Label: "Billing bug", Origin: "ui", Status: "idle", UserID: "u-b", CreatedAt: now.Add(-2 * time.Hour), LastActive: now.Add(-time.Hour)}, "it broke", "looking")
	return newHandlers(Deps{Sessions: layout}), layout
}

func TestSessionOpsAreAdminOnly(t *testing.T) {
	h, _ := sessionsHandlers(t)
	for name, run := range map[string]func() (any, error){
		"list": func() (any, error) { return h.sessionList(peopleCtx(sessStranger, nil)) },
		"get": func() (any, error) {
			return h.sessionGet(peopleCtx(sessStranger, map[string]string{"session_id": "sess-new"}))
		},
		"state": func() (any, error) {
			return h.sessionState(peopleCtx(sessStranger, map[string]string{"session_id": "sess-new"}))
		},
	} {
		if _, err := run(); err == nil {
			t.Errorf("%s: a non-admin read another user's session", name)
		}
	}
}

func TestSessionListFiltersAndSortsNewestFirst(t *testing.T) {
	h, _ := sessionsHandlers(t)
	out, err := h.sessionList(peopleCtx(sessAdmin, nil))
	if err != nil {
		t.Fatal(err)
	}
	rows := out.(map[string]any)["sessions"].([]map[string]any)
	if len(rows) != 2 || rows[0]["session_id"] != "sess-new" {
		t.Fatalf("want newest first, got %+v", rows)
	}
	out, err = h.sessionList(peopleCtx(sessAdmin, map[string]string{"query": "billing"}))
	if err != nil {
		t.Fatal(err)
	}
	if rows := out.(map[string]any)["sessions"].([]map[string]any); len(rows) != 1 || rows[0]["session_id"] != "sess-new" {
		t.Fatalf("query filter: %+v", rows)
	}
	out, err = h.sessionList(peopleCtx(sessAdmin, map[string]string{"active_since": "1d"}))
	if err != nil {
		t.Fatal(err)
	}
	if n := out.(map[string]any)["total"]; n != 1 {
		t.Fatalf("active_since 1d: total %v, want 1", n)
	}
}

func TestSessionGetReadsAnotherUsersConversation(t *testing.T) {
	h, _ := sessionsHandlers(t)
	out, err := h.sessionGet(peopleCtx(sessAdmin, map[string]string{"session_id": "sess-new", "order": "oldest"}))
	if err != nil {
		t.Fatal(err)
	}
	res := out.(map[string]any)
	if res["total"] != 2 || res["session"].(map[string]any)["user_id"] != "u-b" {
		t.Fatalf("unexpected page: %+v", res)
	}
	if _, err := h.sessionGet(peopleCtx(sessAdmin, map[string]string{"session_id": "../etc"})); err == nil {
		t.Fatal("a path-mangling id must be refused")
	}
	if _, err := h.sessionGet(peopleCtx(sessAdmin, map[string]string{"session_id": "missing"})); err == nil {
		t.Fatal("an unknown session must be an error")
	}
}

func TestSessionStateNeverShowsConfigValues(t *testing.T) {
	h, layout := sessionsHandlers(t)
	if _, err := sessionworkspace.Add(layout, "sess-new", sessionworkspace.Instance{
		BaseKey: "httprest", Label: "staging", Config: map[string]string{"base_url": "https://acme.example", "token": "wick_cenc_secretvalue"},
	}); err != nil {
		t.Fatal(err)
	}
	out, err := h.sessionState(peopleCtx(sessAdmin, map[string]string{"session_id": "sess-new"}))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "acme.example") || strings.Contains(string(raw), "secretvalue") {
		t.Fatalf("config values leaked: %s", raw)
	}
	if !strings.Contains(string(raw), `"config_set":["base_url","token"]`) {
		t.Fatalf("expected the set keys, got %s", raw)
	}
}

func TestSessionOpsUnavailableWithoutLayout(t *testing.T) {
	h := newHandlers(Deps{})
	if _, err := h.sessionList(peopleCtx(sessAdmin, nil)); err != errSessionsUnavailable {
		t.Fatalf("want unavailable, got %v", err)
	}
}
