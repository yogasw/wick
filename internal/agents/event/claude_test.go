package event

import (
	"strings"
	"testing"
)

func TestClaudeParserResultErrorIncludesSubtype(t *testing.T) {
	p := NewClaudeParser()
	// error_during_execution leaves .result empty (detail is on stderr),
	// so the subtype must surface or the node error is blank.
	ev, err := p.Parse(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":""}`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if ev.Type != Error {
		t.Fatalf("type = %v, want Error", ev.Type)
	}
	if !strings.Contains(ev.ErrorMsg, "error_during_execution") {
		t.Fatalf("ErrorMsg = %q, want it to carry the subtype", ev.ErrorMsg)
	}
}

func TestClaudeParserResultErrorKeepsResultText(t *testing.T) {
	p := NewClaudeParser()
	ev, err := p.Parse(`{"type":"result","subtype":"error","is_error":true,"result":"boom"}`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !strings.Contains(ev.ErrorMsg, "boom") {
		t.Fatalf("ErrorMsg = %q, want it to keep the result text", ev.ErrorMsg)
	}
}

// parseAll feeds lines through a parser and returns all non-Unknown
// events. Errors fail the test.
func parseAll(t *testing.T, p Parser, lines []string) []AgentEvent {
	t.Helper()
	var out []AgentEvent
	for i, line := range lines {
		ev, err := p.Parse(line)
		if err != nil {
			t.Fatalf("line %d parse: %v\nline: %s", i, err, line)
		}
		if ev.Type == Unknown {
			continue
		}
		out = append(out, ev)
	}
	return out
}

func TestClaudeParserSessionStartOnce(t *testing.T) {
	// Real claude shape: `system subtype=init` carries the session_id.
	// Subsequent init events (next turn within the same process)
	// should not re-fire SessionStart.
	p := NewClaudeParser()
	lines := []string{
		`{"type":"system","subtype":"init","session_id":"abc-123","cwd":"/tmp"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"hi"}]},"session_id":"abc-123"}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"hi","session_id":"abc-123"}`,
		`{"type":"system","subtype":"init","session_id":"abc-123","cwd":"/tmp"}`, // turn 2 init
		`{"type":"assistant","message":{"content":[{"type":"text","text":"again"}]},"session_id":"abc-123"}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"again","session_id":"abc-123"}`,
	}
	events := parseAll(t, p, lines)
	// Expect: 1× SessionStart, 2× TextDelta, 2× Done = 5 events.
	if len(events) != 5 {
		t.Fatalf("events: got %d, want 5: %+v", len(events), events)
	}
	if events[0].Type != SessionStart || events[0].SessionID != "abc-123" {
		t.Fatalf("first event: %+v", events[0])
	}
	// Second SessionStart should NOT fire — second event must be TextDelta.
	if events[1].Type != TextDelta {
		t.Fatalf("expected TextDelta after init, got %+v", events[1])
	}
	if p.SessionID() != "abc-123" {
		t.Fatalf("SessionID(): %q", p.SessionID())
	}
}

func TestClaudeParserAssistantText(t *testing.T) {
	p := NewClaudeParser()
	lines := []string{
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"hello world"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"hello world"}`,
	}
	events := parseAll(t, p, lines)
	if len(events) != 3 {
		t.Fatalf("events: %d (%+v)", len(events), events)
	}
	if events[1].Type != TextDelta || events[1].Text != "hello world" {
		t.Fatalf("text event: %+v", events[1])
	}
	if events[2].Type != Done {
		t.Fatalf("last event not Done: %+v", events[2])
	}
}

func TestClaudeParserAssistantConcatenatesTextBlocks(t *testing.T) {
	// Claude can pack multiple text blocks in one assistant frame.
	p := NewClaudeParser()
	lines := []string{
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"hello "},{"type":"text","text":"world"}]}}`,
	}
	events := parseAll(t, p, lines)
	if len(events) != 2 {
		t.Fatalf("events: %d (%+v)", len(events), events)
	}
	if events[1].Text != "hello world" {
		t.Fatalf("concat: %q", events[1].Text)
	}
}

func TestClaudeParserToolUseExtractsName(t *testing.T) {
	p := NewClaudeParser()
	lines := []string{
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls -la"}}]}}`,
	}
	events := parseAll(t, p, lines)
	if len(events) != 2 {
		t.Fatalf("events: %d (%+v)", len(events), events)
	}
	tu := events[1]
	if tu.Type != ToolUse {
		t.Fatalf("tool use: %+v", tu)
	}
	if tu.ToolName != "Bash" {
		t.Fatalf("tool name: %q", tu.ToolName)
	}
	if tu.ToolInput == "" || !contains(tu.ToolInput, "ls -la") {
		t.Fatalf("tool input: %q", tu.ToolInput)
	}
}

func TestClaudeParserToolUsePreferredOverText(t *testing.T) {
	// When an assistant frame contains BOTH text and tool_use, we
	// surface tool_use because it's gate-relevant. The trailing
	// `result` event still carries the final user-visible text.
	p := NewClaudeParser()
	line := `{"type":"assistant","message":{"content":[{"type":"text","text":"running command"},{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}`
	ev, err := p.Parse(line)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Type != ToolUse {
		t.Fatalf("expected ToolUse, got %v", ev.Type)
	}
}

func TestClaudeParserToolResultFromUserMessage(t *testing.T) {
	// Tool results come back as `user` messages with tool_result blocks.
	p := NewClaudeParser()
	line := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"file1\nfile2"}]}}`
	ev, err := p.Parse(line)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Type != ToolResult {
		t.Fatalf("expected ToolResult, got %v", ev.Type)
	}
	if !contains(ev.Text, "file1") {
		t.Fatalf("text: %q", ev.Text)
	}
}

func TestClaudeParserResultErrorBecomesErrorEvent(t *testing.T) {
	p := NewClaudeParser()
	ev, err := p.Parse(`{"type":"result","subtype":"success","is_error":true,"result":"rate limited"}`)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Type != Error || ev.ErrorMsg != "rate limited" {
		t.Fatalf("event: %+v", ev)
	}
}

func TestClaudeParserUnknownSystemSubtypeSkipped(t *testing.T) {
	// hook_started / hook_response / rate_limit_event / etc. should
	// not drive downstream state. They map to Unknown.
	p := NewClaudeParser()
	cases := []string{
		`{"type":"system","subtype":"hook_started"}`,
		`{"type":"system","subtype":"hook_response"}`,
		`{"type":"rate_limit_event","rate_limit_info":{}}`,
	}
	for _, line := range cases {
		ev, err := p.Parse(line)
		if err != nil {
			t.Fatalf("parse %q: %v", line, err)
		}
		if ev.Type != Unknown {
			t.Fatalf("expected Unknown for %q, got %v", line, ev.Type)
		}
	}
}

func TestClaudeParserBlankLine(t *testing.T) {
	p := NewClaudeParser()
	ev, err := p.Parse("   ")
	if err != nil {
		t.Fatalf("blank line errored: %v", err)
	}
	if ev.Type != Unknown {
		t.Fatalf("blank should be Unknown, got %v", ev.Type)
	}
}

func TestClaudeParserMalformedReturnsError(t *testing.T) {
	p := NewClaudeParser()
	if _, err := p.Parse("not json"); err == nil {
		t.Fatal("expected parse error on garbage input")
	}
}

func TestClaudeParserThinkingBlock(t *testing.T) {
	p := NewClaudeParser()
	line := `{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"let me reason about this"}]}}`
	ev, err := p.Parse(line)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Type != Thinking {
		t.Fatalf("expected Thinking, got %v", ev.Type)
	}
	if ev.Text != "let me reason about this" {
		t.Fatalf("thinking text: %q", ev.Text)
	}
}

func TestClaudeParserEmptyThinkingBlockSkipped(t *testing.T) {
	// Empty thinking block should not emit Thinking — fall through to text/Unknown.
	p := NewClaudeParser()
	line := `{"type":"assistant","message":{"content":[{"type":"thinking","thinking":""},{"type":"text","text":"hi"}]}}`
	ev, err := p.Parse(line)
	if err != nil {
		t.Fatal(err)
	}
	// Empty thinking is skipped; text block emitted as TextDelta.
	if ev.Type != TextDelta {
		t.Fatalf("expected TextDelta after empty thinking, got %v", ev.Type)
	}
}

func TestClaudeParserToolUseCarriesID(t *testing.T) {
	p := NewClaudeParser()
	line := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_01","name":"Bash","input":{"command":"pwd"}}]}}`
	ev, err := p.Parse(line)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Type != ToolUse {
		t.Fatalf("expected ToolUse, got %v", ev.Type)
	}
	if ev.ToolUseID != "toolu_01" {
		t.Fatalf("ToolUseID: %q", ev.ToolUseID)
	}
	if ev.ToolName != "Bash" {
		t.Fatalf("ToolName: %q", ev.ToolName)
	}
}

func TestClaudeParserToolResultCarriesID(t *testing.T) {
	p := NewClaudeParser()
	line := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_01","content":"output text"}]}}`
	ev, err := p.Parse(line)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Type != ToolResult {
		t.Fatalf("expected ToolResult, got %v", ev.Type)
	}
	if ev.ToolUseID != "toolu_01" {
		t.Fatalf("ToolUseID: %q", ev.ToolUseID)
	}
}

func TestClaudeParserToolResultIsError(t *testing.T) {
	p := NewClaudeParser()
	line := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_02","is_error":true,"content":"command failed"}]}}`
	ev, err := p.Parse(line)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Type != ToolResult {
		t.Fatalf("expected ToolResult, got %v", ev.Type)
	}
	if !ev.IsError {
		t.Fatal("expected IsError=true")
	}
	if ev.ToolUseID != "toolu_02" {
		t.Fatalf("ToolUseID: %q", ev.ToolUseID)
	}
}

func TestClaudeParserFullTurnWithThinkingAndToolUse(t *testing.T) {
	// Simulate a realistic multi-event turn: thinking → tool_use → tool_result → text → done.
	p := NewClaudeParser()
	lines := []string{
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"I should run ls"}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"file1\nfile2"}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"found 2 files"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"found 2 files"}`,
	}
	events := parseAll(t, p, lines)
	// SessionStart + Thinking + ToolUse + ToolResult + TextDelta + Done = 6
	if len(events) != 6 {
		t.Fatalf("events: got %d, want 6: %+v", len(events), events)
	}
	if events[0].Type != SessionStart {
		t.Fatalf("[0] want SessionStart: %v", events[0].Type)
	}
	if events[1].Type != Thinking || events[1].Text != "I should run ls" {
		t.Fatalf("[1] want Thinking: %+v", events[1])
	}
	if events[2].Type != ToolUse || events[2].ToolName != "Bash" || events[2].ToolUseID != "t1" {
		t.Fatalf("[2] want ToolUse: %+v", events[2])
	}
	if events[3].Type != ToolResult || events[3].ToolUseID != "t1" {
		t.Fatalf("[3] want ToolResult: %+v", events[3])
	}
	if events[4].Type != TextDelta || events[4].Text != "found 2 files" {
		t.Fatalf("[4] want TextDelta: %+v", events[4])
	}
	if events[5].Type != Done {
		t.Fatalf("[5] want Done: %v", events[5].Type)
	}
}

// contains is a tiny substring helper to keep tests strings.HasPrefix-free
// (we don't import strings here on purpose — keeps the test file lean).
func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// TestClaudeTokenUsage pins the context reading taken off a `result`
// frame. The numbers are a real run (session 2ccc5e51): claude's own
// /context reported 31.2k of 200k for exactly this frame, so the sum
// below is not a convention we invented — it is the number the CLI
// shows the user, and the test exists to keep it that way.
func TestClaudeTokenUsage(t *testing.T) {
	p := NewClaudeParser()
	line := `{"type":"result","subtype":"success","is_error":false,"result":"4",` +
		`"usage":{"input_tokens":10,"cache_creation_input_tokens":31158,"cache_read_input_tokens":0,"output_tokens":85},` +
		`"modelUsage":{"claude-haiku-4-5-20251001":{"inputTokens":1033,"cacheReadInputTokens":0,` +
		`"cacheCreationInputTokens":31158,"contextWindow":200000}}}`

	ev, err := p.Parse(line)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if ev.Type != Done {
		t.Fatalf("want Done, got %v", ev.Type)
	}
	if ev.Usage == nil {
		t.Fatal("want a context reading, got nil")
	}
	// 10 + 31158 + 0 — the last message's input, not the turn-wide
	// modelUsage totals (those would say 32191 and over-report).
	if ev.Usage.ContextUsed != 31168 {
		t.Fatalf("used: want 31168, got %d", ev.Usage.ContextUsed)
	}
	if ev.Usage.Window != 200000 {
		t.Fatalf("window: want 200000, got %d", ev.Usage.Window)
	}
	if ev.Usage.Model != "claude-haiku-4-5-20251001" {
		t.Fatalf("model: got %q", ev.Usage.Model)
	}
}

// TestClaudeTokenUsagePicksBusiestModel: a turn that touched two
// models must report the window of the one that carried the
// conversation, not whichever key the map happened to yield first.
func TestClaudeTokenUsagePicksBusiestModel(t *testing.T) {
	p := NewClaudeParser()
	line := `{"type":"result","subtype":"success","is_error":false,` +
		`"usage":{"input_tokens":2,"cache_creation_input_tokens":16409,"cache_read_input_tokens":194475},` +
		`"modelUsage":{"claude-haiku-4-5-20251001":{"inputTokens":40,"contextWindow":200000},` +
		`"claude-opus-5":{"inputTokens":2,"cacheReadInputTokens":194475,"cacheCreationInputTokens":16409,"contextWindow":1000000}}}`

	ev, err := p.Parse(line)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if ev.Usage == nil {
		t.Fatal("want a context reading, got nil")
	}
	if ev.Usage.ContextUsed != 210886 {
		t.Fatalf("used: want 210886, got %d", ev.Usage.ContextUsed)
	}
	if ev.Usage.Model != "claude-opus-5" || ev.Usage.Window != 1000000 {
		t.Fatalf("want the opus window, got %q / %d", ev.Usage.Model, ev.Usage.Window)
	}
}

// TestClaudeTokenUsageAbsent: a result frame without usage (or with
// an all-zero one, which local slash commands emit) yields no reading
// rather than a bogus 0-of-0 gauge.
func TestClaudeTokenUsageAbsent(t *testing.T) {
	for _, line := range []string{
		`{"type":"result","subtype":"success","is_error":false,"result":"ok"}`,
		`{"type":"result","subtype":"success","is_error":false,"usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}`,
	} {
		ev, err := NewClaudeParser().Parse(line)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if ev.Usage != nil {
			t.Fatalf("want no reading, got %+v", ev.Usage)
		}
	}
}

// TestClaudeCompactBoundary pins the frame captured from a live run:
// wick must see a compaction as a first-class event, because the two
// frames claude emits alongside it (the replacement summary as a `user`
// message, and the <local-command-stdout> echo) are deliberately dropped
// — without this marker the conversation would just lose messages with
// no explanation.
func TestClaudeCompactBoundary(t *testing.T) {
	line := `{"type":"system","subtype":"compact_boundary","session_id":"S1",` +
		`"compact_metadata":{"trigger":"manual","pre_tokens":31261,"post_tokens":4051,` +
		`"cumulative_dropped_tokens":27210,"duration_ms":13226}}`
	ev, err := NewClaudeParser().Parse(line)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if ev.Type != Compaction {
		t.Fatalf("want Compaction, got %v", ev.Type)
	}
	c := ev.Compaction
	if c == nil {
		t.Fatal("no compaction info")
	}
	if c.Trigger != "manual" || c.PreTokens != 31261 || c.PostTokens != 4051 {
		t.Fatalf("info: %+v", c)
	}
	if c.DroppedTokens != 27210 || c.DurationMS != 13226 {
		t.Fatalf("info: %+v", c)
	}
}

// TestClaudeCompactionCompanionFramesStaySilent: the summary and the
// stdout echo must NOT surface as user messages — nobody typed them.
func TestClaudeCompactionCompanionFramesStaySilent(t *testing.T) {
	p := NewClaudeParser()
	for _, line := range []string{
		`{"type":"user","message":{"role":"user","content":"This session is being continued from a previous conversation…"}}`,
		`{"type":"user","message":{"role":"user","content":"<local-command-stdout>Compacted </local-command-stdout>"}}`,
	} {
		ev, err := p.Parse(line)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if ev.Type != Unknown {
			t.Fatalf("want Unknown for %s, got %v", line, ev.Type)
		}
	}
}

// TestClaudeReInitAfterCompactionIsNotANewSession: claude re-emits
// `init` with the SAME session id right after compacting. Treating that
// as a new session would reset state mid-conversation.
func TestClaudeReInitAfterCompaction(t *testing.T) {
	p := NewClaudeParser()
	first, _ := p.Parse(`{"type":"system","subtype":"init","session_id":"S1"}`)
	if first.Type != SessionStart {
		t.Fatalf("first init should start the session, got %v", first.Type)
	}
	again, _ := p.Parse(`{"type":"system","subtype":"init","session_id":"S1"}`)
	if again.Type != Unknown {
		t.Fatalf("second init should be silent, got %v", again.Type)
	}
}

// TestClaudeStringContentDoesNotError guards the regression the
// compaction work uncovered: .content arrives as a plain string for the
// post-compaction summary and for local-command echoes. A decode failure
// there is not cosmetic — upstream turns any parse error into an Error
// event, which ends the turn and writes "cannot unmarshal string…" into
// the user's conversation.
func TestClaudeStringContentDoesNotError(t *testing.T) {
	p := NewClaudeParser()
	for _, line := range []string{
		`{"type":"user","message":{"role":"user","content":"plain string body"}}`,
		`{"type":"user","message":{"role":"user","content":null}}`,
		`{"type":"assistant","message":{"role":"assistant","content":"also a string"}}`,
	} {
		if _, err := p.Parse(line); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
	}
}

// Resuming a session whose background task died with the last process,
// claude closes an empty task-notification turn before the message wick
// sent. That result must not end wick's turn; the real one after it must.
func TestClaudeParserSkipsCLINotificationTurnResult(t *testing.T) {
	p := NewClaudeParser()
	lines := []string{
		`{"type":"system","subtype":"task_notification","status":"stopped","reason":"unfinished_at_resume"}`,
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"result","subtype":"success","is_error":false,"num_turns":0,"result":"","origin":{"kind":"task-notification"},"session_id":"s1"}`,
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"ok","session_id":"s1"}`,
	}
	var done int
	for i, l := range lines {
		ev, err := p.Parse(l)
		if err != nil {
			t.Fatalf("line %d: %v", i, err)
		}
		if ev.Type == Done {
			done++
			if i != len(lines)-1 {
				t.Fatalf("line %d ended the turn: %s", i, l)
			}
		}
	}
	if done != 1 {
		t.Fatalf("Done events = %d, want 1 (the real result)", done)
	}
	// A task-notification turn that did work is a real turn.
	ev, _ := NewClaudeParser().Parse(`{"type":"result","subtype":"success","num_turns":2,"result":"x","origin":{"kind":"task-notification"}}`)
	if ev.Type != Done {
		t.Fatalf("a notification turn with work = %v, want Done", ev.Type)
	}
}
