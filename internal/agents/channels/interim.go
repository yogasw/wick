package channels

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

// The in-between text of a Team lead (P60). After team_message returns,
// the model often writes a short line of its own ("Asked Franky and
// Atraxa, both still checking…") that goes stale once they reply. The
// web keeps it in the turn's trace; a chat (Slack, Telegram) holds the
// text of a turn that delegated until the turn ends and drops it while a
// teammate of that turn still works. The same rules as the web's
// isInterimText (fe/agents/conversation/src/lib/teamResults.ts).

// InterimMax is the length past which the text may carry a real answer.
const InterimMax = 600

var (
	// interimTeamTool is team_message under any namespace
	// (claude mcp__wick__team_message, omp mcp__wick_team_message,
	// codex wick.team_message).
	interimTeamTool = regexp.MustCompile(`(^|__|\.|^mcp__wick_)team_message$`)
	// interimNeutralTool is bookkeeping that does no work of its own:
	// it neither starts nor cancels the hold.
	interimNeutralTool = regexp.MustCompile(`(^|__|\.|^mcp__wick_)(ToolSearch|todo|TodoWrite|wick_set_title|set_title)$`)
	// interimAnswer is a team_message input that answers a task rather
	// than sending a new one.
	interimAnswer = regexp.MustCompile(`"task_id"\s*:\s*"[^"\s]`)
	// interimTaskID reads a task id out of a team_message result (the
	// Hub's JSON, maybe inside an MCP text envelope, quotes escaped).
	interimTaskID = regexp.MustCompile(`"task_id\\?"\s*:\s*\\?"([^"\\]+)`)
	interimFence  = regexp.MustCompile("(?m)^\\s*(```|~~~)")
	interimRow    = regexp.MustCompile(`^\s*\|.*\|\s*$`)
	interimRule   = regexp.MustCompile(`^\s*\|?\s*:?-{3,}`)
)

// HideInterimFn reports whether a session's agent keeps its in-between
// text out of channels ("Hide in-between messages in channels"). Read
// at most once per call site per event, cached by the server: never a
// database read under a channel lock.
type HideInterimFn func(sessionID string) bool

// TasksActiveFn reports whether any of the task ids is still open
// (working, or asking its sender a question).
type TasksActiveFn func(taskIDs []string) bool

// HideInterim and TasksActive are wired by the server at boot; nil
// leaves every text as it was (the hold never starts).
var (
	HideInterim HideInterimFn
	TasksActive TasksActiveFn
)

// WakePending reports whether the Hub handed sessionID a teammate's
// reply that no turn has taken yet. Wired by the server; nil reads as
// none.
var WakePending func(sessionID string) bool

// The follow-up of a dropped in-between line (FollowDropped). Variables
// so tests can shorten them.
var (
	droppedPoll  = 5 * time.Second
	droppedGrace = 5 * time.Second
	droppedMax   = 6 * time.Hour
)

// HidesInterim is the session's switch, false without a resolver.
func HidesInterim(sessionID string) bool {
	return HideInterim != nil && HideInterim(sessionID)
}

// IsTeamMessageTool reports a team_message call, any namespace.
func IsTeamMessageTool(name string) bool { return interimTeamTool.MatchString(name) }

// IsNeutralTool reports a bookkeeping call (ToolSearch, todo, TodoWrite,
// wick_set_title / set_title), any namespace: it does not count as work.
func IsNeutralTool(name string) bool { return interimNeutralTool.MatchString(name) }

// IsTeamSend reports a team_message call that sends a new task: an
// answer to a task (task_id set) is a reply, not a delegation.
func IsTeamSend(name, input string) bool {
	return IsTeamMessageTool(name) && !interimAnswer.MatchString(input)
}

// IsInterimText applies the tool rule and guard 1: the turn's tool calls
// are team_message only (at least one), and its text asks nothing (no
// line with "?"), has no code fence or markdown table, and is short.
// Neutral calls (IsNeutralTool) are skipped.
func IsInterimText(toolNames []string, text string) bool {
	team := false
	for _, n := range toolNames {
		if IsNeutralTool(n) {
			continue
		}
		if !IsTeamMessageTool(n) {
			return false
		}
		team = true
	}
	if !team {
		return false
	}
	body := strings.TrimSpace(text)
	if body == "" || len(body) > InterimMax {
		return false
	}
	lines := strings.Split(body, "\n")
	row, rule := false, false
	for _, l := range lines {
		if strings.Contains(l, "?") {
			return false
		}
		row = row || interimRow.MatchString(l)
		rule = rule || interimRule.MatchString(l)
	}
	if row && rule {
		return false
	}
	return !interimFence.MatchString(body)
}

// InterimTurn follows one turn's tool calls for the hold. The zero
// value is a turn that has called nothing. Not safe for concurrent use:
// the channel keeps it on its turn, under its own lock.
type InterimTurn struct {
	held  bool            // a team_message send asked for the hold (switch on)
	other bool            // the turn did other work: never held
	names []string        // the team_message sends
	uses  map[string]bool // their tool_use ids, to pair the results
	tasks []string        // the task ids those results name
}

// Tool records a ToolUse. hide is the session's switch, read by the
// caller outside its lock (only needed when IsTeamSend). A neutral call
// changes nothing.
func (it *InterimTurn) Tool(name, input, useID string, hide bool) {
	if IsNeutralTool(name) {
		return
	}
	if !IsTeamSend(name, input) {
		it.other = true
		return
	}
	it.names = append(it.names, name)
	if hide {
		it.held = true
	}
	if useID != "" {
		if it.uses == nil {
			it.uses = map[string]bool{}
		}
		it.uses[useID] = true
	}
}

// Result records a ToolResult: a team_message result names its task.
func (it *InterimTurn) Result(name, useID, text string) {
	if !it.uses[useID] && !IsTeamMessageTool(name) {
		return
	}
	for _, m := range interimTaskID.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(it.tasks, m[1]) {
			it.tasks = append(it.tasks, m[1])
		}
	}
}

// Holding reports whether the turn's text waits for the turn end: it
// sent through team_message, the switch is on, and it did nothing else.
func (it *InterimTurn) Holding() bool { return it.held && !it.other }

// Final decides at turn end, outside the channel lock, and returns the
// text to post. The turn's whole text is judged: it is dropped only when
// it is in-between text (IsInterimText) and a task the turn sent is still
// open (guard 2). All settled, or no task found → it posts as usual, so
// the lead is never silent. dropped reports that it was left out.
func (it *InterimTurn) Final(text string) (post string, dropped bool) {
	if !it.Holding() || !IsInterimText(it.names, text) || len(it.tasks) == 0 || TasksActive == nil {
		return text, false
	}
	if !TasksActive(it.tasks) {
		return text, false
	}
	return "", true
}

// Tasks returns the task ids the turn's sends named.
func (it *InterimTurn) Tasks() []string { return slices.Clone(it.tasks) }

// FollowDropped keeps a dropped in-between line from being lost. The
// line was left out because a teammate's reply was expected to wake the
// lead into a real answer; a teammate that ends with no text (or
// [silent]) or is canceled wakes nobody, and the person who asked would
// see nothing at all. Once every task settled, and after a short grace
// for the Hub to hand a reply over, post(text) runs unless moved reports
// a newer turn of the session (a woken lead, a new message) or the Hub
// still holds a reply for it. It runs in its own goroutine.
func FollowDropped(sessionID string, tasks []string, text string, moved func() bool, post func(string)) {
	if strings.TrimSpace(text) == "" || len(tasks) == 0 || TasksActive == nil || moved == nil || post == nil {
		return
	}
	tasks = slices.Clone(tasks)
	// Capture the hooks now: tests swap these package vars, and a goroutine
	// outliving its test must not read a nil one.
	active, wakePending := TasksActive, WakePending
	maxWait, poll, grace := droppedMax, droppedPoll, droppedGrace
	go func() {
		deadline := time.Now().Add(maxWait)
		for active(tasks) && time.Now().Before(deadline) {
			if moved() {
				return
			}
			time.Sleep(poll)
		}
		time.Sleep(grace)
		if moved() || (wakePending != nil && wakePending(sessionID)) {
			return
		}
		post(text)
	}()
}
