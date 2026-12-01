package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/agents/event"
)

// pinSkillRoots points classification at a throwaway global root holding
// one skill, and treats wick-* as the shipped ones.
func pinSkillRoots(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "global", "skills")
	if err := os.MkdirAll(filepath.Join(root, "acme-report"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "acme-report", "SKILL.md"), []byte("---\nname: acme-report\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldRoots, oldBuiltin := skillRoots, isBuiltinSkill
	skillRoots = func() []string { return []string{root} }
	isBuiltinSkill = func(n string) bool { return strings.HasPrefix(n, "wick-") }
	t.Cleanup(func() { skillRoots, isBuiltinSkill = oldRoots, oldBuiltin })
	return root
}

func TestDetectSkills(t *testing.T) {
	root := pinSkillRoots(t)
	cases := []struct {
		name, tool, input string
		want              []SkillHit
	}{
		{"skill tool", "Skill", `{"skill":"acme-report","args":"x"}`,
			[]SkillHit{{Name: "acme-report", Source: SkillSourceGlobal, Via: SkillViaTool}}},
		{"skill tool, project skill", "Skill", `{"skill":"client-a-notes"}`,
			[]SkillHit{{Name: "client-a-notes", Source: SkillSourceProject, Via: SkillViaTool}}},
		{"skill tool, plugin", "Skill", `{"skill":"tools:deck-pdf"}`,
			[]SkillHit{{Name: "tools:deck-pdf", Source: SkillSourcePlugin, Via: SkillViaTool}}},
		{"skill tool, builtin", "Skill", `{"command":"wick-docs"}`,
			[]SkillHit{{Name: "wick-docs", Source: SkillSourceBuiltin, Via: SkillViaTool}}},
		{"read global", "Read", `{"file_path":"` + root + `/acme-report/SKILL.md"}`,
			[]SkillHit{{Name: "acme-report", Source: SkillSourceGlobal, Via: SkillViaRead}}},
		{"read project", "Read", `{"file_path":"/srv/proj/.claude/skills/client-a-notes/SKILL.md"}`,
			[]SkillHit{{Name: "client-a-notes", Source: SkillSourceProject, Via: SkillViaRead}}},
		{"shell cat, codex argv", "exec_command", `{"command":["bash","-lc","cat /srv/proj/.claude/skills/acme-sync/SKILL.md | head -50"]}`,
			[]SkillHit{{Name: "acme-sync", Source: SkillSourceProject, Via: SkillViaRead}}},
		{"shell two skills, one repeated", "Bash", `{"command":"sed -n 1,40p a/skills/one/SKILL.md b/skills/two/SKILL.md a/skills/one/SKILL.md"}`,
			[]SkillHit{{Name: "one", Source: SkillSourceProject, Via: SkillViaRead}, {Name: "two", Source: SkillSourceProject, Via: SkillViaRead}}},
		{"redirect writes, not a load", "Bash", `{"command":"echo hi > skills/one/SKILL.md"}`, nil},
		{"write tool", "Write", `{"file_path":"/srv/skills/one/SKILL.md","content":"x"}`, nil},
		{"glob pattern", "Glob", `{"pattern":"**/SKILL.md"}`, nil},
		{"unrelated", "Bash", `{"command":"ls"}`, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := DetectSkills(c.tool, c.input)
			if len(got) != len(c.want) {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Fatalf("hit %d = %+v, want %+v", i, got[i], c.want[i])
				}
			}
		})
	}
}

// A Skill call and the read of its SKILL.md in the same turn are one
// load; the same way twice is two; a new turn starts over.
func TestSkillFoldDedupesWithinTurn(t *testing.T) {
	ss := newSessionSkills("s1")
	t0 := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	tool := SkillHit{Name: "acme-report", Source: SkillSourceGlobal, Via: SkillViaTool}
	read := SkillHit{Name: "acme-report", Source: SkillSourceGlobal, Via: SkillViaRead}

	turn := skillTurn{}
	ss.fold(turn, tool, "user-a", "", t0)
	ss.fold(turn, read, "user-a", "", t0.Add(time.Second))
	if got := ss.Skills["acme-report"].Count; got != 1 {
		t.Fatalf("Skill + Read in one turn counted %d, want 1", got)
	}
	ss.fold(turn, tool, "user-a", "", t0.Add(2*time.Second))
	if got := ss.Skills["acme-report"].Count; got != 2 {
		t.Fatalf("second Skill call counted %d total, want 2", got)
	}
	ss.fold(skillTurn{}, read, "user-b", "", t0.Add(time.Hour))
	tally := ss.Skills["acme-report"]
	if tally.Count != 3 || tally.BySender["user-a"] != 2 || tally.BySender["user-b"] != 1 {
		t.Fatalf("tally = %+v, want 3 uses, user-a 2, user-b 1", tally)
	}
	if tally.Via[SkillViaTool] != 2 || tally.Via[SkillViaRead] != 2 {
		t.Fatalf("via = %v, want every sighting counted", tally.Via)
	}
	if !tally.FirstAt.Equal(t0) || !tally.LastAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("first/last = %v / %v", tally.FirstAt, tally.LastAt)
	}
	if len(ss.Events) != 3 || ss.Events[2].Sender != "user-b" {
		t.Fatalf("events = %+v, want one per use", ss.Events)
	}
}

func TestSkillEventsCapped(t *testing.T) {
	ss := newSessionSkills("s1")
	t0 := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	for i := 0; i < SkillEventsMax+5; i++ {
		ss.fold(skillTurn{}, SkillHit{Name: "one", Via: SkillViaRead}, "", "", t0.Add(time.Duration(i)*time.Second))
	}
	if len(ss.Events) != SkillEventsMax || ss.Dropped != 5 || ss.Skills["one"].Count != SkillEventsMax+5 {
		t.Fatalf("events %d dropped %d count %d", len(ss.Events), ss.Dropped, ss.Skills["one"].Count)
	}
}

func TestSenderKey(t *testing.T) {
	if k := SenderKey(&Sender{ID: "C01TESTCHAN", Channel: "slack", WickUserID: "w-1"}); k != "w-1" {
		t.Fatalf("mapped sender = %q, want the wick account", k)
	}
	if k := SenderKey(&Sender{ID: "U01TEST", Channel: "slack"}); k != "slack:U01TEST" {
		t.Fatalf("unmapped sender = %q", k)
	}
	if SenderKey(nil) != "" {
		t.Fatal("nil sender must be unattributed")
	}
}

// The live recorder and the backfill read the same session and must
// agree: the backfill is what an older session gets instead.
func TestRecordSkillsLiveAndBackfillAgree(t *testing.T) {
	root := pinSkillRoots(t)
	l := usageLayout(t)
	clock := time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC)
	now := func() time.Time { clock = clock.Add(time.Second); return clock }
	s := New(Options{Layout: l, SessionID: "sess-1", Now: now})

	apply := func(ev event.AgentEvent) {
		t.Helper()
		if _, err := s.Apply(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AppendUserTurnWithSender("user", "ui", "make the report", nil, &Sender{ID: "dev", Channel: "ui", WickUserID: "user-a"}); err != nil {
		t.Fatal(err)
	}
	apply(event.AgentEvent{Type: event.ToolUse, ToolName: "Skill", ToolUseID: "t1", ToolInput: `{"skill":"acme-report"}`})
	apply(event.AgentEvent{Type: event.ToolUse, ToolName: "Read", ToolUseID: "t2", ToolInput: `{"file_path":"` + root + `/acme-report/SKILL.md"}`})
	apply(event.AgentEvent{Type: event.TextDelta, Text: "done"})
	apply(event.AgentEvent{Type: event.Done})

	if err := s.AppendUserTurnWithSender("user", "slack", "again", nil, &Sender{ID: "U01TEST", Channel: "slack"}); err != nil {
		t.Fatal(err)
	}
	apply(event.AgentEvent{Type: event.ToolUse, ToolName: "Bash", ToolUseID: "t3", ToolInput: `{"command":"cat ` + root + `/acme-report/SKILL.md"}`})
	apply(event.AgentEvent{Type: event.TextDelta, Text: "ok"})
	apply(event.AgentEvent{Type: event.Done})

	live, err := LoadSessionSkills(l, "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	check := func(label string, ss *SessionSkills) {
		t.Helper()
		tally := ss.Skills["acme-report"]
		if tally == nil || tally.Count != 2 || tally.Source != SkillSourceGlobal {
			t.Fatalf("%s: tally = %+v, want 2 global uses", label, tally)
		}
		if tally.BySender["user-a"] != 1 || tally.BySender["slack:U01TEST"] != 1 {
			t.Fatalf("%s: by sender = %v", label, tally.BySender)
		}
	}
	check("live", live)
	if live.Backfilled {
		t.Fatal("live ledger must not be marked backfilled")
	}

	if err := os.Remove(l.SessionSkills("sess-1")); err != nil {
		t.Fatal(err)
	}
	back, err := LoadSessionSkills(l, "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	check("backfill", back)
	if !back.Backfilled {
		t.Fatal("rebuilt ledger must be marked backfilled")
	}
	if _, err := os.Stat(l.SessionSkills("sess-1")); err != nil {
		t.Fatalf("backfill must be written once: %v", err)
	}
}

// A session with no skills.json and no traces reads as empty, and gets an
// empty ledger so it is not rebuilt on every report.
func TestLoadSessionSkillsEmptySession(t *testing.T) {
	l := usageLayout(t)
	if err := os.MkdirAll(l.SessionDir("sess-2"), 0o755); err != nil {
		t.Fatal(err)
	}
	ss, err := LoadSessionSkills(l, "sess-2")
	if err != nil || len(ss.Skills) != 0 {
		t.Fatalf("ss = %+v err = %v", ss, err)
	}
	if _, err := os.Stat(l.SessionSkills("sess-2")); err != nil {
		t.Fatalf("empty ledger not written: %v", err)
	}
}
