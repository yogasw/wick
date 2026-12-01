package admin

import (
	"net/url"
	"testing"

	"github.com/yogasw/wick/internal/agents/skillsync"
)

func TestInstalledSkillsKeepsFoldersOnly(t *testing.T) {
	got := installedSkills([]skillsync.SkillInfo{
		{Name: "acme-report", IsDir: true},
		{Name: "wick-docs", IsDir: true, Builtin: true},
		{Name: "README.md"},
	})
	if len(got) != 2 || got[0].Source != "global" || got[1].Source != "builtin" {
		t.Fatalf("installed = %+v", got)
	}
}

// A non-admin agent session is pinned to its own project, whatever agent
// or people it asked for; an admin's filter passes through.
func TestSkillsScopeSelfAgent(t *testing.T) {
	projectOf := func(sid string) string {
		return map[string]string{"sess-a": "proj-a", "sess-b": "proj-b"}[sid]
	}
	q := url.Values{"agent": {"proj-b"}, "people": {"user-a"}, "scope_self": {"1"}, "scope_user": {"user-a"}, "scope_session": {"sess-a"}}
	agent, exact := skillsScope(q, projectOf)
	if agent != "proj-a" || !exact || q.Has("people") {
		t.Fatalf("self scope = %q exact=%v q=%v, want own project only", agent, exact, q)
	}

	// No agent session: the person's own conversations.
	q = url.Values{"agent": {"proj-b"}, "scope_self": {"1"}, "scope_user": {"user-a"}}
	agent, exact = skillsScope(q, projectOf)
	if exact || q.Get("people") != "user-a" || agent != "proj-b" {
		t.Fatalf("person scope = %q exact=%v q=%v", agent, exact, q)
	}

	// Admin: as given.
	q = url.Values{"agent": {"proj-b"}}
	if agent, exact = skillsScope(q, projectOf); agent != "proj-b" || exact {
		t.Fatalf("admin scope = %q exact=%v", agent, exact)
	}
}

func TestProjectSkillsLabelledByProvider(t *testing.T) {
	got := projectSkills([]skillsync.ProjectSkill{{Name: "acme-sync", Provider: "claude"}, {Name: "acme-sync", Provider: "codex"}})
	if len(got) != 2 || got[0].Source != "project:claude" || got[1].Source != "project:codex" {
		t.Fatalf("project skills = %+v", got)
	}
}

// usage_connectors: a non-admin agent session is pinned to its own Team
// agent whatever it asked; a person without one keeps only their own
// uses and loses any agent filter; an admin's filter passes through.
func TestConnectorsScopeSelf(t *testing.T) {
	agentOf := func(sid string) string { return map[string]string{"sess-a": "agent-a"}[sid] }
	q := url.Values{"agent": {"agent-b"}, "scope_self": {"1"}, "scope_user": {"user-a"}, "scope_session": {"sess-a"}}
	if agent, exact := connectorsScope(q, agentOf); agent != "agent-a" || !exact {
		t.Fatalf("agent session scope = %q exact=%v", agent, exact)
	}
	q = url.Values{"agent": {"agent-b"}, "scope_self": {"1"}, "scope_user": {"user-a"}, "scope_session": {"sess-plain"}}
	if agent, exact := connectorsScope(q, agentOf); agent != "" || exact || q.Get("people") != "user-a" {
		t.Fatalf("person scope = %q exact=%v q=%v", agent, exact, q)
	}
	q = url.Values{"agent": {"agent-b"}}
	if agent, exact := connectorsScope(q, agentOf); agent != "agent-b" || exact {
		t.Fatalf("admin scope = %q exact=%v", agent, exact)
	}
}
