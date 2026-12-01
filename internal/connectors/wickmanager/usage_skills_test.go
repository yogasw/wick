package wickmanager

import (
	"net/url"
	"testing"
)

// A non-admin's people filter is always their own id, whatever they asked
// for; an admin's query passes through untouched.
func TestScopeSkillsQuery(t *testing.T) {
	q := url.Values{"people": {"someone-else"}, "window": {"7d"}}
	scopeSkillsQuery(q, false, "user-a", "sess-1")
	if q.Get("people") != "user-a" || q.Get("window") != "7d" || q.Get("scope_self") != "1" || q.Get("scope_session") != "sess-1" {
		t.Fatalf("non-admin query = %v", q)
	}
	q = url.Values{"people": {"user-b"}, "scope_self": {"1"}}
	scopeSkillsQuery(q, true, "admin-1", "sess-1")
	if q.Get("people") != "user-b" || q.Has("scope_self") || q.Has("scope_session") {
		t.Fatalf("admin query = %v", q)
	}
	q = url.Values{}
	scopeSkillsQuery(q, true, "admin-1", "")
	if q.Has("people") {
		t.Fatalf("admin with no filter must see everything: %v", q)
	}
}

func TestUsageSkillsOpRegistered(t *testing.T) {
	for _, op := range usageOps(&handlers{}) {
		if op.Key == "usage_skills" {
			return
		}
	}
	t.Fatal("usage_skills op missing")
}

// The self-scope markers can never come from the caller's own input.
func TestScopeKeysNotCallerInput(t *testing.T) {
	for _, k := range usageQueryKeys {
		if k == "scope_self" || k == "scope_user" || k == "scope_session" {
			t.Fatalf("%s must not be a caller input", k)
		}
	}
}
