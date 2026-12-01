package usagereport

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/agents/config"
	"github.com/yogasw/wick/internal/agents/storage"
	"github.com/yogasw/wick/internal/agents/store"
)

// skillsFixture writes three sessions' ledgers: two in project A (one
// shared with a second person), one in project B.
func skillsFixture(t *testing.T) (*Builder, []string, time.Time) {
	t.Helper()
	l := config.NewLayout(t.TempDir())
	if err := l.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	ledger := func(id string, uses ...store.SkillEvent) {
		ss := &store.SessionSkills{SessionID: id, Skills: map[string]*store.SkillTally{}}
		for _, u := range uses {
			tl := ss.Skills[u.Skill]
			if tl == nil {
				tl = &store.SkillTally{Source: store.SkillSourceGlobal, FirstAt: u.At, BySender: map[string]int{}}
				ss.Skills[u.Skill] = tl
			}
			tl.Count++
			tl.LastAt = u.At
			if u.Sender != "" {
				tl.BySender[u.Sender]++
			}
			ss.Events = append(ss.Events, u)
		}
		if err := storage.WriteJSON(l.SessionSkills(id), ss); err != nil {
			t.Fatal(err)
		}
	}
	old := t0.AddDate(0, 0, -60)
	ledger("s1",
		store.SkillEvent{At: old, Skill: "acme-report", Sender: "user-a"},
		store.SkillEvent{At: t0, Skill: "acme-report", Sender: "user-a"},
		store.SkillEvent{At: t0.Add(time.Hour), Skill: "deck-pdf", Sender: "user-b"},
	)
	ledger("s2", store.SkillEvent{At: t0.Add(2 * time.Hour), Skill: "acme-report"})
	ledger("s3", store.SkillEvent{At: t0.Add(3 * time.Hour), Skill: "acme-report", Sender: "user-b"})

	tags := map[string]store.SessionTags{
		"s1": {ProjectID: "proj-a", UserID: "user-a", Channel: "ui", People: []string{"user-a", "user-b"}},
		"s2": {ProjectID: "proj-a", Channel: "slack"},
		"s3": {ProjectID: "proj-b", UserID: "user-b", Channel: "ui", People: []string{"user-b"}},
	}
	b := New(l, func(id string) string {
		if id == "user-a" {
			return "Dev A"
		}
		return ""
	})
	b.Tags = func(id string) store.SessionTags { return tags[id] }
	return b, []string{"s1", "s2", "s3"}, t0
}

var installed = []InstalledSkill{
	{Name: "acme-report", Source: store.SkillSourceGlobal},
	{Name: "deck-pdf", Source: store.SkillSourceGlobal},
	{Name: "wick-docs", Source: store.SkillSourceBuiltin},
	{Name: "client-a-notes", Source: store.SkillSourceGlobal},
}

func TestSkillsReportBySkillAllTime(t *testing.T) {
	b, ids, _ := skillsFixture(t)
	r := b.skillsFor(ids, Window{Key: "all", Label: "All time"}, Scope{}, SkillsOptions{Installed: installed})
	if r.Uses != 5 || r.Sessions != 3 || r.Skills != 2 {
		t.Fatalf("totals = uses %d sessions %d skills %d, want 5/3/2", r.Uses, r.Sessions, r.Skills)
	}
	if len(r.Rows) != 4 {
		t.Fatalf("rows = %+v, want 2 used + 2 never used", r.Rows)
	}
	top := r.Rows[0]
	if top.Key != "acme-report" || top.Uses != 4 || top.Sessions != 3 || top.Agents != 2 || top.People != 2 || top.SingleAgent {
		t.Fatalf("top row = %+v", top)
	}
	// user-a has a name; the unattributed use is its own bucket.
	if top.PeopleList[0] != NoPerson && top.PeopleList[0] != "Dev A" {
		t.Fatalf("people list = %v", top.PeopleList)
	}
	deck := r.Rows[1]
	if deck.Key != "deck-pdf" || deck.Uses != 1 || !deck.SingleAgent || deck.AgentList[0] != "proj-a" {
		t.Fatalf("deck row = %+v, want a single-agent skill", deck)
	}
	if !r.Rows[2].NeverUsed || r.Rows[2].Key != "client-a-notes" || !r.Rows[3].NeverUsed || r.Rows[3].Source != store.SkillSourceBuiltin {
		t.Fatalf("never-used rows = %+v %+v", r.Rows[2], r.Rows[3])
	}
	if len(r.NeverUsed) != 2 {
		t.Fatalf("never_used = %+v", r.NeverUsed)
	}
	data, _ := json.MarshalIndent(r, "", "  ")
	t.Logf("usage_skills example:\n%s", data)
}

func TestSkillsReportWindowAndGrouping(t *testing.T) {
	b, ids, t0 := skillsFixture(t)
	w := CustomWindow(t0.AddDate(0, 0, -1), t0.AddDate(0, 0, 1))

	bySkill := b.skillsFor(ids, w, Scope{}, SkillsOptions{Installed: installed})
	if bySkill.Uses != 4 || bySkill.Rows[0].Uses != 3 {
		t.Fatalf("window must drop the 60-day-old use: %+v", bySkill)
	}

	byAgent := b.skillsFor(ids, w, Scope{}, SkillsOptions{GroupBy: SkillsByAgent, Installed: installed})
	if len(byAgent.Rows) != 2 || byAgent.Rows[0].Key != "proj-a" || byAgent.Rows[0].Uses != 3 || len(byAgent.Rows[0].SkillList) != 2 {
		t.Fatalf("by agent = %+v", byAgent.Rows)
	}
	if len(byAgent.NeverUsed) != 2 {
		t.Fatalf("never_used must ride along in every grouping: %+v", byAgent.NeverUsed)
	}

	byPerson := b.skillsFor(ids, w, Scope{}, SkillsOptions{GroupBy: SkillsByPerson})
	got := map[string]int{}
	for _, r := range byPerson.Rows {
		got[r.Key] = r.Uses
		if r.Key == "user-a" && r.Label != "Dev A" {
			t.Fatalf("person row label = %q", r.Label)
		}
	}
	if got["user-a"] != 1 || got["user-b"] != 2 || got[NoPerson] != 1 {
		t.Fatalf("by person = %v", got)
	}

	one := b.skillsFor(ids, w, Scope{}, SkillsOptions{Agent: "PROJ-B", Installed: installed})
	if one.Uses != 1 || one.Rows[0].Key != "acme-report" {
		t.Fatalf("agent filter = %+v", one)
	}
	// deck-pdf was used, but not by this agent: never used here.
	found := false
	for _, s := range one.NeverUsed {
		found = found || s.Name == "deck-pdf"
	}
	if !found {
		t.Fatalf("agent-scoped never_used = %+v", one.NeverUsed)
	}
}

// A non-admin is scoped by people: only conversations they took part in.
func TestSkillsReportPeopleScope(t *testing.T) {
	b, ids, _ := skillsFixture(t)
	r := b.skillsFor(ids, Window{Key: "all"}, Scope{People: []string{"user-a"}}, SkillsOptions{})
	if r.Sessions != 1 || r.Uses != 3 {
		t.Fatalf("user-a scope = %+v, want only the session they joined", r)
	}
}

func TestSkillsReportPartialWhenTrailDropped(t *testing.T) {
	b, _, t0 := skillsFixture(t)
	ss := &store.SessionSkills{SessionID: "s9", Dropped: 3,
		Skills: map[string]*store.SkillTally{"acme-report": {Count: 4, FirstAt: t0.AddDate(0, 0, -9), LastAt: t0}},
		Events: []store.SkillEvent{{At: t0, Skill: "acme-report"}}}
	if err := storage.WriteJSON(b.Layout.SessionSkills("s9"), ss); err != nil {
		t.Fatal(err)
	}
	r := b.skillsFor([]string{"s9"}, CustomWindow(t0.AddDate(0, 0, -30), t0.AddDate(0, 0, 1)), Scope{}, SkillsOptions{})
	if !r.Partial || r.Note == "" {
		t.Fatalf("report = %+v, want partial", r)
	}
}

// An agent auditing itself: global + builtin + its own project skills in
// two provider folders, some used, some not, split by source. Another
// agent's sessions never show, even when they used the same skill.
func TestSkillsReportAgentSelfAudit(t *testing.T) {
	b, ids, _ := skillsFixture(t)
	inv := []InstalledSkill{
		{Name: "acme-report", Source: store.SkillSourceGlobal},
		{Name: "client-a-notes", Source: store.SkillSourceGlobal},
		{Name: "wick-docs", Source: store.SkillSourceBuiltin},
		{Name: "deck-pdf", Source: "project:claude"},
		{Name: "acme-sync", Source: "project:claude"},
		{Name: "acme-sync", Source: "project:codex"},
	}
	r := b.skillsFor(ids, Window{Key: "all"}, Scope{}, SkillsOptions{Agent: "proj-a", AgentExact: true, Installed: inv})
	if r.Sessions != 2 || r.Uses != 4 {
		t.Fatalf("proj-a self audit = uses %d sessions %d, want only its 2 sessions", r.Uses, r.Sessions)
	}
	for _, row := range r.Rows {
		for _, a := range row.AgentList {
			if a != "proj-a" {
				t.Fatalf("row %s leaks agent %s", row.Key, a)
			}
		}
		if row.Key == "deck-pdf" && row.Source != "project:claude" {
			t.Fatalf("deck-pdf source = %q, want the project folder it lives in", row.Source)
		}
	}
	want := map[string][2]int{ // source -> used, never used
		store.SkillSourceGlobal:  {1, 1},
		store.SkillSourceBuiltin: {0, 1},
		"project:claude":         {1, 1},
		"project:codex":          {0, 1},
	}
	for src, w := range want {
		sp := r.BySource[src]
		if sp == nil || len(sp.Used) != w[0] || len(sp.NeverUsed) != w[1] {
			t.Fatalf("by_source[%s] = %+v, want %d used / %d never used", src, sp, w[0], w[1])
		}
	}

	// Exact scope: a project NAME equal to another id does not widen it.
	none := b.skillsFor(ids, Window{Key: "all"}, Scope{}, SkillsOptions{Agent: "PROJ-A", AgentExact: true})
	if none.Uses != 0 {
		t.Fatalf("exact scope matched case-insensitively: %+v", none)
	}
	data, _ := json.MarshalIndent(r.BySource, "", "  ")
	t.Logf("by_source example:\n%s", data)
}
