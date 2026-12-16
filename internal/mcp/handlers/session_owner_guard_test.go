package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/agents/askuser"
	agentconfig "github.com/yogasw/wick/internal/agents/config"
	"github.com/yogasw/wick/internal/agents/session"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
)

// guardOwner makes victim a session owned by "user-owner" for the test.
func guardOwner(t *testing.T, victim string) {
	t.Helper()
	SetSessionOwnerResolver(func(sid string) (string, bool) { return "user-owner", sid == victim })
	t.Cleanup(func() { SetSessionOwnerResolver(nil) })
}

func guardRequest(ctx context.Context) *http.Request {
	return httptest.NewRequest("POST", "/mcp", nil).WithContext(ctx)
}

func todoActive(t *testing.T, layout agentconfig.Layout, sid string) bool {
	t.Helper()
	td, err := session.LoadTodos(layout, sid)
	return err == nil && td != nil && td.Active != nil && len(td.Active.Items) > 0
}

// A caller naming somebody else's session (header they typed, or the
// session_id argument) must not write its checklist or plant a goal.
func TestWickTodoRefusesSessionOfAnotherOwner(t *testing.T) {
	layout, victim := newTestLayout(t)
	guardOwner(t, victim)

	cases := map[string]*http.Request{
		"unverified header": guardRequest(WithUnverifiedSessionID(asUser("user-stranger"), victim)),
		"argument":          guardRequest(asUser("user-stranger")),
	}
	for name, req := range cases {
		var got ToolCallResult
		WickTodo(httptest.NewRecorder(), req, RPCRequest{}, captureResponder(t, &got), layout, map[string]any{
			"session_id": victim,
			"items":      []map[string]any{{"title": "planted", "status": "in_progress"}},
			"goal":       "keep going",
		})
		if todoActive(t, layout, victim) {
			t.Fatalf("%s: checklist written into another owner's session", name)
		}
		if session.HasOpenGoal(layout, victim) {
			t.Fatalf("%s: goal planted in another owner's session", name)
		}
		if got.IsError || !strings.Contains(got.Content[0].Text, "[goal] skipped") {
			t.Fatalf("%s: expected a skipped goal, got %+v", name, got)
		}
	}
}

// A foreign session_id argument falls back to the call's own session
// instead of failing the call.
func TestWickTodoForeignArgFallsBackToOwnSession(t *testing.T) {
	layout, victim := newTestLayout(t)
	guardOwner(t, victim)
	own := "sess-own"

	req := guardRequest(WithSessionID(asUser("user-stranger"), own))
	var got ToolCallResult
	WickTodo(httptest.NewRecorder(), req, RPCRequest{}, captureResponder(t, &got), layout, map[string]any{
		"session_id": victim,
		"items":      []map[string]any{{"title": "mine", "status": "in_progress"}},
	})
	if todoActive(t, layout, victim) {
		t.Fatal("checklist written into the foreign session")
	}
	if !todoActive(t, layout, own) {
		t.Fatalf("checklist not written into the caller's own session: %+v", got)
	}
}

// Legitimate callers keep working: the session the credential named, the
// owner (by argument or by their own header), and wick's own principal.
func TestWickTodoAcceptsLegitimateCallers(t *testing.T) {
	cases := map[string]func(sid string) (context.Context, map[string]any){
		"credential-named session": func(sid string) (context.Context, map[string]any) {
			return WithSessionID(asUser("user-chatting"), sid), map[string]any{}
		},
		"owner by argument": func(sid string) (context.Context, map[string]any) {
			return asUser("user-owner"), map[string]any{"session_id": sid}
		},
		"owner by own header": func(sid string) (context.Context, map[string]any) {
			return WithUnverifiedSessionID(asUser("user-owner"), sid), map[string]any{}
		},
		"wick internal principal": func(sid string) (context.Context, map[string]any) {
			return WithSessionTrustAll(context.Background()), map[string]any{"session_id": sid}
		},
	}
	for name, mk := range cases {
		layout, sid := newTestLayout(t)
		guardOwner(t, sid)
		ctx, args := mk(sid)
		args["items"] = []map[string]any{{"title": "step", "status": "in_progress"}}
		var got ToolCallResult
		WickTodo(httptest.NewRecorder(), guardRequest(ctx), RPCRequest{}, captureResponder(t, &got), layout, args)
		if got.IsError || !todoActive(t, layout, sid) {
			t.Errorf("%s: checklist not written: %+v", name, got)
		}
	}
}

type guardAsker struct{ asked bool }

func (a *guardAsker) Ask(askuser.Question, <-chan struct{}) (askuser.Answer, error) {
	a.asked = true
	return askuser.Answer{Value: "ok"}, nil
}

func TestAskUserRefusesSessionOfAnotherOwner(t *testing.T) {
	victim := "sess-victim"
	guardOwner(t, victim)

	asker := &guardAsker{}
	var got ToolCallResult
	req := guardRequest(WithUnverifiedSessionID(asUser("user-stranger"), victim))
	AskUser(httptest.NewRecorder(), req, RPCRequest{}, captureResponder(t, &got), asker, nil, map[string]any{"question": "ok?"})
	if asker.asked {
		t.Fatal("prompt shown in another owner's session")
	}
	if !got.IsError || !strings.Contains(got.Content[0].Text, "not yours") {
		t.Fatalf("expected a refusal, got %+v", got)
	}

	// The session the credential named still prompts.
	asker = &guardAsker{}
	got = ToolCallResult{}
	req = guardRequest(WithSessionID(asUser("user-chatting"), victim))
	AskUser(httptest.NewRecorder(), req, RPCRequest{}, captureResponder(t, &got), asker, nil, map[string]any{"question": "ok?"})
	if got.IsError || !asker.asked {
		t.Fatalf("own session must still prompt: asked=%v %+v", asker.asked, got)
	}
}

func TestSessionWorkspaceRefusesSessionOfAnotherOwner(t *testing.T) {
	layout, victim, _ := addTrustInstance(t)
	guardOwner(t, victim)

	stranger := &entity.User{ID: "user-stranger", Role: entity.RoleUser, Approved: true}
	cases := map[string]*http.Request{
		"unverified header": guardRequest(WithUnverifiedSessionID(asUser(stranger.ID), victim)),
		"argument":          guardRequest(asUser(stranger.ID)),
	}
	for name, req := range cases {
		var got ToolCallResult
		WickSessionWorkspace(httptest.NewRecorder(), req, RPCRequest{}, captureResponder(t, &got), nil, layout, nil, nil,
			map[string]any{"action": "remove", "session_id": victim}, stranger, nil)
		if !got.IsError || !strings.Contains(got.Content[0].Text, "not yours") {
			t.Fatalf("%s: expected a refusal, got %+v", name, got)
		}
	}
}

// A wick admin gets no exemption here: acting inside somebody else's
// session goes through the admin tooling, not the session tools.
func TestSessionToolsGiveAdminNoExemption(t *testing.T) {
	victim := "sess-victim"
	guardOwner(t, victim)
	admin := &entity.User{ID: "user-admin", Role: entity.RoleAdmin, Approved: true}
	var got ToolCallResult
	asker := &guardAsker{}
	req := guardRequest(WithUnverifiedSessionID(login.WithUser(context.Background(), admin, nil), victim))
	AskUser(httptest.NewRecorder(), req, RPCRequest{}, captureResponder(t, &got), asker, nil, map[string]any{"question": "ok?"})
	if asker.asked || !got.IsError {
		t.Fatalf("admin prompted in another owner's session: %+v", got)
	}
}
