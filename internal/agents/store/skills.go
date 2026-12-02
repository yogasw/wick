package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/agents/config"
	"github.com/yogasw/wick/internal/agents/event"
	"github.com/yogasw/wick/internal/agents/skillsync"
	"github.com/yogasw/wick/internal/agents/storage"
)

// skills.go keeps the skill ledger of a session in ONE file —
// <SessionDir>/skills.json — the same shape of idea as usage.json: the
// question asked of it is an aggregate one ("which skills does anybody
// actually use, and who"), so each session folds its own uses into a
// small document instead of a report re-reading every trace.
//
// A use is detected from the tool calls the agent makes, not from the
// prompt: claude's Skill tool names the skill outright, and every other
// provider (codex, a shell-only agent) loads a skill by reading its
// SKILL.md, so a read of a path ending /<name>/SKILL.md counts too. The
// two often happen back to back for one load — claude invokes Skill and
// then opens the file — and that pair is one use, not two.
//
// Best-effort like the token ledger: a failure to record never fails the
// turn, and a corrupt file reads as empty.

// SkillEventsMax caps the per-use trail. Totals stay exact; the trail is
// what a windowed report counts from, so a session that ran past it
// reports a floor for old windows, as usage.json does.
const SkillEventsMax = 2000

// Skill sources: where the loaded skill lives.
const (
	SkillSourceGlobal  = "global"  // a shared provider skill root (~/.claude/skills…)
	SkillSourceBuiltin = "builtin" // shipped with wick
	SkillSourceProject = "project" // <project>/.claude/skills and the like
	SkillSourcePlugin  = "plugin"  // "plugin:skill" names
)

// Ways a use was seen.
const (
	SkillViaTool = "skill_tool"
	SkillViaRead = "read"
)

// SessionSkills is the whole skill ledger for one session.
type SessionSkills struct {
	SessionID string                 `json:"session_id"`
	Skills    map[string]*SkillTally `json:"skills"`
	// Events is the bounded per-use trail, oldest first.
	Events []SkillEvent `json:"events,omitempty"`
	// Dropped counts trail entries that fell off the front.
	Dropped   int       `json:"dropped,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	// Backfilled marks a ledger rebuilt from the session's traces, so the
	// rebuild happens once.
	Backfilled bool `json:"backfilled,omitempty"`
}

// SkillTally is one skill's totals within a session. Via counts every
// sighting (a Skill call merged with its SKILL.md read shows in both),
// Count only the uses.
type SkillTally struct {
	Source   string         `json:"source"`
	Count    int            `json:"count"`
	FirstAt  time.Time      `json:"first_at"`
	LastAt   time.Time      `json:"last_at"`
	Via      map[string]int `json:"via,omitempty"`
	BySender map[string]int `json:"by_sender,omitempty"`
	// ByProvider counts uses per provider type (claude, codex, omp…).
	ByProvider map[string]int `json:"by_provider,omitempty"`
}

// SkillEvent is one use on the trail.
type SkillEvent struct {
	At     time.Time `json:"at"`
	Skill  string    `json:"skill"`
	Sender string    `json:"sender,omitempty"`
	// Provider is the provider type that ran the turn.
	Provider string `json:"provider,omitempty"`
}

// SkillHit is one skill load seen in a tool call.
type SkillHit struct {
	Name   string
	Source string
	Via    string
}

// SenderKey names the person behind a turn for the ledger: the wick
// account when the channel mapped one, else the platform id qualified by
// its channel. Empty for a turn with no human behind it.
func SenderKey(s *Sender) string {
	if s == nil {
		return ""
	}
	if s.WickUserID != "" {
		return s.WickUserID
	}
	if s.ID == "" {
		return ""
	}
	if s.Channel == "" {
		return s.ID
	}
	return s.Channel + ":" + s.ID
}

// skillRoots and isBuiltinSkill classify a hit. Vars so tests can pin
// them without a real home directory.
var (
	skillRoots     = skillsync.ReadDirs
	isBuiltinSkill = skillsync.IsBuiltinName
)

// skillPathRe finds a path ending /<name>/SKILL.md. The name excludes
// glob characters, so a search pattern like **/SKILL.md is not a load.
var skillPathRe = regexp.MustCompile(`([^\s"'` + "`" + `=]*/)?([A-Za-z0-9._:@+-]+)/SKILL\.md\b`)

// writeTools change a SKILL.md rather than load it.
var writeTools = map[string]bool{
	"write": true, "edit": true, "multiedit": true, "notebookedit": true,
	"apply_patch": true, "str_replace_based_edit_tool": true,
}

// ProviderType is the type half of a "type/name" provider label.
func ProviderType(p string) string {
	typ, _, _ := strings.Cut(strings.TrimSpace(p), "/")
	return typ
}

// skillTools are the tool names providers use to load a skill by name:
// claude's Skill, opencode's skill, and the load/use forms other agents
// expose. An MCP-namespaced tool (server__skill) counts too.
var skillTools = map[string]bool{"skill": true, "skills": true, "load_skill": true, "use_skill": true}

func isSkillTool(name string) bool {
	if skillTools[name] {
		return true
	}
	if i := strings.LastIndex(name, "__"); i >= 0 {
		return skillTools[name[i+2:]]
	}
	return false
}

// DetectSkills reports the skills one tool call loads: a skill tool by
// name (field skill, name, skill_name or command), or a read of a
// .../<name>/SKILL.md by any tool and any path field (path, file_path,
// filePath, a shell command) — how codex, omp, opencode and wick's own
// providers load one.
func DetectSkills(toolName, toolInput string) []SkillHit {
	name := strings.ToLower(strings.TrimSpace(toolName))
	if isSkillTool(name) {
		var in struct {
			Skill     string `json:"skill"`
			Command   string `json:"command"`
			Name      string `json:"name"`
			SkillName string `json:"skill_name"`
		}
		if json.Unmarshal([]byte(toolInput), &in) != nil {
			return nil
		}
		s := strings.TrimSpace(in.Skill)
		if s == "" {
			s = strings.TrimSpace(in.Name)
		}
		if s == "" {
			s = strings.TrimSpace(in.SkillName)
		}
		if s == "" {
			s = strings.TrimSpace(in.Command)
		}
		s = strings.TrimPrefix(s, "/")
		if s == "" {
			return nil
		}
		return []SkillHit{{Name: s, Source: classifySkill(s, ""), Via: SkillViaTool}}
	}
	if writeTools[name] || !strings.Contains(toolInput, "SKILL.md") {
		return nil
	}
	text := toolInput
	// A JSON input carries its paths escaped; unwrap the common case so a
	// shell command string reads as the shell sees it.
	var in map[string]any
	if json.Unmarshal([]byte(toolInput), &in) == nil {
		var parts []string
		collectStrings(in, &parts)
		text = strings.Join(parts, "\n")
	}
	var out []SkillHit
	seen := map[string]bool{}
	for _, m := range skillPathRe.FindAllStringSubmatchIndex(text, -1) {
		before := strings.TrimRight(text[:m[0]], " \t")
		if strings.HasSuffix(before, ">") || strings.HasSuffix(before, "tee") {
			continue // a redirect or tee writes the file
		}
		skill := text[m[4]:m[5]]
		if seen[skill] {
			continue
		}
		seen[skill] = true
		out = append(out, SkillHit{Name: skill, Source: classifySkill(skill, text[m[0]:m[1]]), Via: SkillViaRead})
	}
	return out
}

func collectStrings(v any, out *[]string) {
	switch x := v.(type) {
	case string:
		*out = append(*out, x)
	case []any:
		for _, e := range x {
			collectStrings(e, out)
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			collectStrings(x[k], out)
		}
	}
}

// classifySkill files a skill under its source. path is the SKILL.md
// path when the hit came from a read, empty for a Skill tool call.
func classifySkill(name, path string) string {
	if strings.Contains(name, ":") {
		return SkillSourcePlugin
	}
	if isBuiltinSkill != nil && isBuiltinSkill(name) {
		return SkillSourceBuiltin
	}
	var roots []string
	if skillRoots != nil {
		roots = skillRoots()
	}
	if path != "" {
		root := filepath.Dir(filepath.Dir(expandHome(path)))
		for _, r := range roots {
			if filepath.Clean(r) == root {
				return SkillSourceGlobal
			}
		}
		return SkillSourceProject
	}
	for _, r := range roots {
		if _, err := os.Stat(filepath.Join(r, name, "SKILL.md")); err == nil {
			return SkillSourceGlobal
		}
	}
	return SkillSourceProject
}

func expandHome(p string) string {
	home, _ := os.UserHomeDir()
	switch {
	case home == "":
	case strings.HasPrefix(p, "~/"):
		p = filepath.Join(home, p[2:])
	case strings.HasPrefix(p, "$HOME/"):
		p = filepath.Join(home, p[6:])
	case strings.HasPrefix(p, "${HOME}/"):
		p = filepath.Join(home, p[8:])
	}
	return filepath.Clean(p)
}

// skillTurn dedupes within one turn: per skill, the ways it was already
// seen since it last counted. A sighting by a way not seen yet merges
// into that use (Skill then Read of its SKILL.md); a repeat of the same
// way is a new use.
type skillTurn map[string]map[string]bool

// fold applies one hit to the ledger, honouring the turn's dedupe.
func (ss *SessionSkills) fold(turn skillTurn, h SkillHit, sender, provider string, at time.Time) {
	t := ss.Skills[h.Name]
	if t == nil {
		t = &SkillTally{Source: h.Source, FirstAt: at}
		ss.Skills[h.Name] = t
	}
	if t.Via == nil {
		t.Via = map[string]int{}
	}
	t.Via[h.Via]++
	if h.Source != "" && (t.Source == "" || t.Source == SkillSourceProject) {
		t.Source = h.Source
	}
	if ways, ok := turn[h.Name]; ok && !ways[h.Via] {
		ways[h.Via] = true
		return
	}
	turn[h.Name] = map[string]bool{h.Via: true}
	t.Count++
	if at.Before(t.FirstAt) || t.FirstAt.IsZero() {
		t.FirstAt = at
	}
	if at.After(t.LastAt) {
		t.LastAt = at
	}
	if sender != "" {
		if t.BySender == nil {
			t.BySender = map[string]int{}
		}
		t.BySender[sender]++
	}
	if provider != "" {
		if t.ByProvider == nil {
			t.ByProvider = map[string]int{}
		}
		t.ByProvider[provider]++
	}
	ss.Events = append(ss.Events, SkillEvent{At: at, Skill: h.Name, Sender: sender, Provider: provider})
	if n := len(ss.Events); n > SkillEventsMax {
		ss.Dropped += n - SkillEventsMax
		ss.Events = append(ss.Events[:0], ss.Events[n-SkillEventsMax:]...)
	}
	ss.UpdatedAt = at
}

func newSessionSkills(id string) *SessionSkills {
	return &SessionSkills{SessionID: id, Skills: map[string]*SkillTally{}}
}

// readSkillsFile reads a ledger. ok=false when the file does not exist;
// a corrupt file reads as an empty, existing ledger.
func readSkillsFile(path, id string) (*SessionSkills, bool) {
	ss := newSessionSkills(id)
	err := storage.ReadJSON(path, ss)
	if os.IsNotExist(err) {
		return newSessionSkills(id), false
	}
	if err != nil {
		ss = newSessionSkills(id)
	}
	if ss.Skills == nil {
		ss.Skills = map[string]*SkillTally{}
	}
	ss.SessionID = id
	return ss, true
}

// LoadSessionSkills reads one session's skill ledger, rebuilding it once
// from the traces when the session predates the ledger.
func LoadSessionSkills(layout config.Layout, sessionID string) (*SessionSkills, error) {
	path := layout.SessionSkills(sessionID)
	if ss, ok := readSkillsFile(path, sessionID); ok {
		return ss, nil
	}
	ss, err := BackfillSessionSkills(layout, sessionID)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(layout.SessionDir(sessionID)); err == nil {
		_ = storage.WriteJSON(path, ss)
	}
	return ss, nil
}

// BackfillSessionSkills derives a ledger from conversation.jsonl and the
// per-turn traces, without writing it. The sender of each use is the
// sender of the user turn before it.
func BackfillSessionSkills(layout config.Layout, sessionID string) (*SessionSkills, error) {
	ss := newSessionSkills(sessionID)
	ss.Backfilled = true
	sender := ""
	err := storage.ReadJSONL(layout.SessionConversation(sessionID), func(line []byte) bool {
		var t ConversationTurn
		if json.Unmarshal(line, &t) != nil {
			return true
		}
		if t.Role == "user" {
			sender = SenderKey(t.Sender)
			return true
		}
		if t.Role != "assistant" || t.TurnID == "" {
			return true
		}
		turn := skillTurn{}
		for _, ev := range readTraceToolUses(layout, sessionID, t.TurnID) {
			at := ev.At
			if at.IsZero() {
				at = t.Timestamp
			}
			for _, h := range DetectSkills(ev.ToolName, ev.ToolInput) {
				ss.fold(turn, h, sender, ProviderType(t.Provider), at.UTC())
			}
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	return ss, nil
}

// readTraceToolUses returns a turn's tool_use events with their inputs,
// fetching the payload file of a large event.
func readTraceToolUses(layout config.Layout, sessionID, turnID string) []TurnEventIndex {
	var idx TurnTraceIndex
	if err := storage.ReadJSON(layout.SessionThinking(sessionID, turnID), &idx); err != nil {
		// Older layout: one file per turn.
		if err := storage.ReadJSON(filepath.Join(layout.SessionThinkingDir(sessionID), turnID+".json"), &idx); err != nil {
			return nil
		}
	}
	var out []TurnEventIndex
	for _, ev := range idx.Events {
		if ev.Type != "tool_use" {
			continue
		}
		if ev.Large && ev.ToolInput == "" && ev.EventID != "" {
			var p TurnEventPayload
			if storage.ReadJSON(layout.SessionThinkingEvent(sessionID, turnID, ev.EventID), &p) == nil {
				ev.ToolInput = p.ToolInput
			}
		}
		out = append(out, ev)
	}
	return out
}

// recordSkills folds one live tool call into the ledger. Best-effort.
func (s *Store) recordSkills(ev event.AgentEvent, at time.Time) error {
	hits := DetectSkills(ev.ToolName, ev.ToolInput)
	if len(hits) == 0 {
		return nil
	}
	path := s.layout.SessionSkills(s.sessionID)
	ss, ok := readSkillsFile(path, s.sessionID)
	if !ok {
		// First use in a session that predates the ledger: rebuild what
		// the finished turns did, then add this one. The running turn's
		// trace is not written yet, so nothing counts twice.
		if b, err := BackfillSessionSkills(s.layout, s.sessionID); err == nil {
			ss = b
			ss.Backfilled = len(b.Skills) > 0
		}
	}
	s.mu.Lock()
	if s.turnSkills == nil {
		s.turnSkills = skillTurn{}
	}
	turn := s.turnSkills
	sender := s.skillSender()
	provider := ProviderType(s.provider)
	s.mu.Unlock()
	for _, h := range hits {
		ss.fold(turn, h, sender, provider, at)
	}
	return storage.WriteJSON(path, ss)
}

// skillSender is the sender of the latest user turn: remembered when this
// store appended it, else read once from conversation.jsonl. Caller holds mu.
func (s *Store) skillSender() string {
	if s.senderKnown {
		return s.lastSender
	}
	s.senderKnown = true
	_ = storage.ReadJSONL(s.layout.SessionConversation(s.sessionID), func(line []byte) bool {
		var t ConversationTurn
		if json.Unmarshal(line, &t) == nil && t.Role == "user" {
			s.lastSender = SenderKey(t.Sender)
		}
		return true
	})
	return s.lastSender
}

// noteUserSender remembers who sent the latest user turn.
func (s *Store) noteUserSender(role string, sender *Sender) {
	if role != "user" {
		return
	}
	s.mu.Lock()
	s.lastSender = SenderKey(sender)
	s.senderKnown = true
	s.mu.Unlock()
}

// endSkillTurn closes the turn's dedupe window.
func (s *Store) endSkillTurn() {
	s.mu.Lock()
	s.turnSkills = nil
	s.mu.Unlock()
}
