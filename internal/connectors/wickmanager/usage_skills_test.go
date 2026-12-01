package wickmanager

import (
	"net/url"
	"testing"
)

// A non-admin's people filter is always their own id, whatever they asked
// for; an admin's query passes through untouched.
func TestScopeSkillsQuery(t *testing.T) {
	q := url.Values{"people": {"someone-else"}, "window": {"7d"}}
	scopeSkillsQuery(q, false, "user-a")
	if q.Get("people") != "user-a" || q.Get("window") != "7d" {
		t.Fatalf("non-admin query = %v", q)
	}
	q = url.Values{"people": {"user-b"}}
	scopeSkillsQuery(q, true, "admin-1")
	if q.Get("people") != "user-b" {
		t.Fatalf("admin query = %v", q)
	}
	q = url.Values{}
	scopeSkillsQuery(q, true, "admin-1")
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
