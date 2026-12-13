package agents

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/yogasw/wick/internal/agents/event"
	"github.com/yogasw/wick/internal/agents/gate"
	"github.com/yogasw/wick/internal/agents/store"
)

// subBuffer is per-subscriber channel depth. Sized for tool_use bursts
// where a single agent turn can fire 20-50 events back-to-back; 256
// gives slow clients (browser tab backgrounded, slow network) room to
// catch up before we start dropping. Drop-on-full is still the policy —
// a stuck client must never stall the agent reader goroutine.
const subBuffer = 256

// Event is one SSE payload pushed to browser subscribers. Type
// distinguishes agent stream events ("text_delta", "tool_use", ...)
// from lifecycle events ("lifecycle"); the latter carry PID +
// lifecycle label in Data so the UI can update the status badge
// without re-fetching the page.
type Event struct {
	SessionID string `json:"session_id"`
	AgentName string `json:"agent_name"`
	Type      string `json:"type"`
	Data      string `json:"data"`
	// Raw is the verbatim provider line, carried IN-MEMORY for the
	// delegation bridge and never serialized to browser subscribers
	// (hence json:"-"): token usage and the provider's own turn count
	// (num_turns) only exist here. Dropping it at this hop was why a
	// sub-agent's spend read tokens_used:0 and a 49-call run billed
	// turns_used:0 — every cap keyed on usage was flying blind.
	Raw string `json:"-"`
	// ToolName, ToolInput, ToolUseID are populated for tool_use events;
	// ToolUseID and IsError are also set for tool_result events.
	ToolName  string `json:"tool_name,omitempty"`
	ToolInput string `json:"tool_input,omitempty"`
	ToolUseID string `json:"tool_use_id,omitempty"`
	IsError   bool   `json:"is_error,omitempty"`
	PID       int    `json:"pid,omitempty"`
	Lifecycle string `json:"lifecycle,omitempty"`
	// SubAgent carries a DELEGATED lifecycle attributed to the session in
	// SessionID — set when a sub-agent of that conversation transitioned,
	// not the conversation's own process. Kept separate from Lifecycle so
	// a child's work can never be mistaken for the leader's, and so a
	// subscriber can render both at once. Sidebar-stream only.
	SubAgent string `json:"sub_agent,omitempty"`
	// At / EndAt carry Unix ms timestamps for tool_use/tool_result events
	// so the UI can show "started HH:MM:SS, took Ns".
	At    int64 `json:"at,omitempty"`
	EndAt int64 `json:"end_at,omitempty"`
	// ContextUsed is how full the window was for the request this frame
	// came from — a mid-turn reading, so the meter beside the composer
	// moves while a long turn is running instead of after it. Carried on
	// whatever event happened to be the one that knew (see
	// event.AgentEvent.ContextUsed); 0 means this event said nothing
	// about the window.
	ContextUsed int `json:"context_used,omitempty"`
	// FailedOver marks the warning of a turn a provider failover took
	// over (event.AgentEvent.FailedOver): collectors drop the text they
	// hold of that turn, the failed provider's.
	FailedOver bool `json:"failed_over,omitempty"`
	// Synthetic marks a text event the CLI wrote itself ("You've hit
	// your weekly limit"), not the model (event.AgentEvent.Synthetic):
	// collectors never take it as the turn's answer.
	Synthetic bool `json:"synthetic,omitempty"`
}

func (e Event) JSON() string {
	b, _ := json.Marshal(e)
	return string(b)
}

// Broadcaster fans out agent events to all subscribed SSE connections.
// Subscribe returns a receive channel and an unsub func. Publish is
// called from ClaudeFactory.OnEvent on every AgentEvent.
//
// subs is keyed by sessionID ("" = global subscribers that receive all
// events). Channels are buffered at 64 so a slow client never stalls
// the agent reader goroutine.
type Broadcaster struct {
	mu   sync.RWMutex
	subs map[string][]chan Event
	// lastGit keeps the most recent git_status payload per session so a
	// subscriber that joins later can be told the current state.
	//
	// git_status is the only event the FE treats as authoritative STATE
	// rather than an increment: the Source rail badge is rendered purely
	// from it, with no REST fallback. And because the SharedWorker keeps
	// ONE stream alive across page loads, a reload does not re-open the
	// stream — so without a replay the reloaded page waited for the next
	// filesystem change and showed no counter at all until then.
	lastGit map[string]string
	// parentOf resolves a session's direct parent for the sub_agent signal
	// (see subAgentSignal). Defaults to the registry; tests inject one.
	parentOf func(string) (string, bool)
	// turnEnd, when set (OnTurnEnd), hears every session's Done.
	turnEnd atomic.Pointer[func(sessionID string)]
	// turnActivity, when set (OnTurnActivity), hears every session's
	// streamed text and tool calls.
	turnActivity atomic.Pointer[func(sessionID string, ev event.AgentEvent)]
}

// OnTurnEnd registers fn to hear that a turn of a session ended (its
// Done went out). fn runs on the publishing goroutine: keep it short.
func (b *Broadcaster) OnTurnEnd(fn func(sessionID string)) { b.turnEnd.Store(&fn) }

// OnTurnActivity registers fn to hear a session's streamed text
// (TextDelta) and tool calls (ToolUse) as they are published. fn runs on
// the publishing goroutine, for every chunk: keep it short.
func (b *Broadcaster) OnTurnActivity(fn func(sessionID string, ev event.AgentEvent)) {
	b.turnActivity.Store(&fn)
}

// NewBroadcaster returns a ready Broadcaster.
func NewBroadcaster() *Broadcaster {
	return &Broadcaster{subs: make(map[string][]chan Event), lastGit: make(map[string]string), parentOf: sessionParentOf}
}

// Subscribe registers a listener for a specific session (or "" for all).
// The caller must call the returned unsub func when the SSE connection closes.
func (b *Broadcaster) Subscribe(sessionID string) (<-chan Event, func()) {
	ch := make(chan Event, subBuffer)
	b.mu.Lock()
	b.subs[sessionID] = append(b.subs[sessionID], ch)
	b.mu.Unlock()
	unsub := func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		list := b.subs[sessionID]
		for i, c := range list {
			if c == ch {
				b.subs[sessionID] = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(b.subs[sessionID]) == 0 {
			delete(b.subs, sessionID)
		}
		close(ch)
	}
	return ch, unsub
}

// HasSubscribers reports whether any SSE connection is currently
// watching sessionID. Global ("") subscribers count too: the sidebar
// stream renders approval prompts as well, so a user sitting on the
// session list is still able to answer one.
//
// Used by the approval gate to decide whether a prompt still has a
// human behind it. Liveness is only as fresh as the SSE keepalive
// (15s in serveStream) — a tab closed abruptly stays counted until the
// next keepalive write fails and the handler unsubscribes.
func (b *Broadcaster) HasSubscribers(sessionID string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subs[sessionID]) > 0 || len(b.subs[""]) > 0
}

// Publish fires ev to all subscribers of sessionID and all global ("") subscribers.
// Non-blocking: a full channel's event is dropped rather than blocking.
func (b *Broadcaster) Publish(sessionID, agentName string, ev event.AgentEvent) {
	payload := Event{
		SessionID:   sessionID,
		AgentName:   agentName,
		Type:        ev.Type.String(),
		Data:        ev.Text,
		Raw:         ev.Raw,
		ContextUsed: ev.ContextUsed,
		Synthetic:   ev.Type == event.TextDelta && ev.Synthetic,
	}
	now := time.Now().UnixMilli()
	switch ev.Type {
	case event.ToolUse:
		payload.Data = ev.ToolName
		payload.ToolName = ev.ToolName
		payload.ToolInput = ev.ToolInput
		payload.ToolUseID = ev.ToolUseID
		payload.At = now
	case event.ToolResult:
		payload.Data = ev.Text
		payload.ToolUseID = ev.ToolUseID
		payload.IsError = ev.IsError
		payload.At = now
	case event.Thinking:
		payload.At = now
	case event.Error, event.Warning:
		payload.Data = ev.ErrorMsg
		payload.FailedOver = ev.FailedOver
	}
	log.Debug().
		Str("session", sessionID).
		Str("agent", agentName).
		Str("event_type", payload.Type).
		Str("data", payload.Data).
		Str("tool_name", payload.ToolName).
		Str("tool_use_id", payload.ToolUseID).
		Msg("sse.publish: broadcasting event")
	b.fanout(sessionID, payload)
	if fn := b.turnEnd.Load(); fn != nil && ev.Type == event.Done && sessionID != "" {
		(*fn)(sessionID)
	}
	if fn := b.turnActivity.Load(); fn != nil && sessionID != "" && (ev.Type == event.TextDelta || ev.Type == event.ToolUse) {
		(*fn)(sessionID, ev)
	}
}

// PublishLifecycle pushes a lifecycle transition (Spawning, Killed)
// to subscribers. Idle/Working transitions are inferred from
// AgentEvent flow on the client side; only the bookend transitions —
// which never carry an AgentEvent — go through this channel.
// PublishLifecycle takes the spawn-time ctx so the broadcast log line
// carries the originating request_id (set by the HTTP middleware) when
// the spawn came from an HTTP path. Pass context.Background() when
// no spawn ctx is in scope.
func (b *Broadcaster) PublishLifecycle(ctx context.Context, sessionID, agentName, lifecycle, provider string, pid int) {
	log.Ctx(ctx).Debug().
		Str("component", "sse").
		Str("session", sessionID).
		Str("agent", agentName).
		Str("lifecycle", lifecycle).
		Int("pid", pid).
		Msg("sse.publish: broadcasting lifecycle")
	b.fanout(sessionID, Event{
		SessionID: sessionID,
		AgentName: agentName,
		Type:      "lifecycle",
		Lifecycle: lifecycle,
		Data:      provider,
		PID:       pid,
	})
}

// PublishSessionMeta broadcasts a session's current title + status so
// open tabs update the header/sidebar live — no page reload. Fired
// after session meta changes (wick_set_title, status transitions),
// including changes that originated in a sibling stdio process and
// were relayed in via the agentctl refresh_session op.
func (b *Broadcaster) PublishSessionMeta(sessionID, title string, titleCustom bool, status string) {
	body, _ := json.Marshal(map[string]any{
		"session_id":   sessionID,
		"title":        title,
		"title_custom": titleCustom,
		"status":       status,
	})
	b.fanout(sessionID, Event{
		SessionID: sessionID,
		Type:      "session_meta",
		Data:      string(body),
	})
}

// PublishConnectorRun broadcasts the start/finish of a connector run to a
// session's subscribers so the conversation UI can show a per-run Cancel button
// on an in-flight tool call. running=true is the start (status "running"),
// carrying the run_id + connector_id the FE needs to hit the cancel route;
// running=false is the terminal update carrying the final status so the FE drops
// the button. Wired from connectors.Service via SetRunObserver.
func (b *Broadcaster) PublishConnectorRun(sessionID, runID, connectorID, opKey, status string, running bool) {
	body, _ := json.Marshal(map[string]any{
		"session_id":   sessionID,
		"run_id":       runID,
		"connector_id": connectorID,
		"op":           opKey,
		"status":       status,
		"running":      running,
	})
	b.fanout(sessionID, Event{
		SessionID: sessionID,
		Type:      "connector_run",
		Data:      string(body),
	})
}

// PublishGitStatusJSON broadcasts a pre-marshalled git_status payload to
// a session's subscribers. The payload is the full repo+status snapshot
// (built by the fs watcher) so the FE updates entirely from the event —
// no follow-up fetch, hence no polling. The marshalling lives in the
// caller (scm_watch.go) to avoid an import cycle on the scm types.
func (b *Broadcaster) PublishGitStatusJSON(sessionID, jsonPayload string) {
	if sessionID != "" {
		b.mu.Lock()
		if b.lastGit == nil {
			b.lastGit = make(map[string]string)
		}
		b.lastGit[sessionID] = jsonPayload
		b.mu.Unlock()
	}
	b.fanout(sessionID, Event{
		SessionID: sessionID,
		Type:      "git_status",
		Data:      jsonPayload,
	})
}

// ForgetGitStatus drops a session's cached payload — called when its
// watcher stops, so the cache tracks live sessions only.
func (b *Broadcaster) ForgetGitStatus(sessionID string) {
	if sessionID == "" {
		return
	}
	b.mu.Lock()
	delete(b.lastGit, sessionID)
	b.mu.Unlock()
}

// LastGitStatus returns the most recent git_status payload for a session,
// for replaying state to a subscriber that joined after it was published.
func (b *Broadcaster) LastGitStatus(sessionID string) (string, bool) {
	if sessionID == "" {
		return "", false
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	v, ok := b.lastGit[sessionID]
	return v, ok
}

// PublishApprovalRequest fires when the gate binary dials the daemon socket
// with an unrecognised command. Browsers render this as a modal with
// 4 decision buttons (approve_once / approve_session / approve_always
// / block); the user's pick rides back through POST /approve.
//
// Data is the JSON-encoded ApprovalRequest so the front-end can
// decode it once and use every field (cmd, work_dir, match_key, ...).
func (b *Broadcaster) PublishApprovalRequest(sessionID string, req gate.ApprovalRequest) {
	body, err := json.Marshal(req)
	if err != nil {
		log.Warn().Err(err).Str("session_id", sessionID).Msg("approval request marshal failed")
		return
	}
	b.fanout(sessionID, Event{
		SessionID: sessionID,
		AgentName: req.AgentName,
		Type:      "approval_request",
		Data:      string(body),
	})
}

// PublishApprovalResolved fires once a decision is delivered (UI
// click, timeout, or listener close). Browsers use this to dismiss
// any open modal across all tabs subscribed to the session.
func (b *Broadcaster) PublishApprovalResolved(sessionID, requestID, decision string) {
	body, _ := json.Marshal(map[string]string{
		"id":       requestID,
		"decision": decision,
	})
	b.fanout(sessionID, Event{
		SessionID: sessionID,
		Type:      "approval_resolved",
		Data:      string(body),
	})
}

// PublishAskUser fires when the ask_user MCP tool is invoked by an
// agent. Front-end renders an inline card with options + freeform
// input; user's pick rides back through POST /answer. Data is the
// JSON-encoded request body so every field (question, options,
// allow_freeform, ...) round-trips exactly once.
func (b *Broadcaster) PublishAskUser(sessionID, agentName string, payload []byte) {
	b.fanout(sessionID, Event{
		SessionID: sessionID,
		AgentName: agentName,
		Type:      "ask_user",
		Data:      string(payload),
	})
}

// PublishAskUserResolved fires once an ask_user request resolves
// (UI answer or timeout). Used by the UI to dismiss the inline card
// across all tabs subscribed to the session.
func (b *Broadcaster) PublishAskUserResolved(sessionID, requestID string) {
	body, _ := json.Marshal(map[string]string{"id": requestID})
	b.fanout(sessionID, Event{
		SessionID: sessionID,
		Type:      "ask_user_resolved",
		Data:      string(body),
	})
}

// PublishRaw fires an arbitrary typed SSE event. Used to inject synthetic
// agent events (e.g. text_delta + done for a switch confirmation reply).
// PoolStatsPayload is the JSON shape of a pool_stats SSE event.
// Sent to global ("") subscribers on every lifecycle transition so
// the Providers page can update the Active Processes panel without reload.
type PoolStatsPayload struct {
	Active        int                `json:"active"`
	Max           int                `json:"max"`
	QueueLen      int                `json:"queue_len"`
	LiveProcesses []LiveProcessEntry `json:"live_processes"`
}

// LiveProcessEntry is one row in PoolStatsPayload.
type LiveProcessEntry struct {
	SessionID string `json:"session_id"`
	AgentName string `json:"agent_name"`
	Provider  string `json:"provider,omitempty"` // "type/name"
	PID       int    `json:"pid,omitempty"`
	Queued    int    `json:"queued,omitempty"` // messages waiting after current turn
	Alive     bool   `json:"alive"`            // false only for a genuinely dead process (zombie). Respawn-mode idle-between-turns is alive.
	Lifecycle string `json:"lifecycle"`
	Substate  string `json:"substate,omitempty"`
}

// PublishPoolStats broadcasts a pool_stats event to all global SSE
// subscribers (sessionID == ""). Called after every lifecycle
// transition so the Providers page stays live.
func (b *Broadcaster) PublishPoolStats(active, max, queueLen int, procs []LiveProcessEntry) {
	body, _ := json.Marshal(PoolStatsPayload{
		Active:        active,
		Max:           max,
		QueueLen:      queueLen,
		LiveProcesses: procs,
	})
	b.fanout("", Event{
		Type: "pool_stats",
		Data: string(body),
	})
}

func (b *Broadcaster) PublishRaw(sessionID, agentName, evType, data string) {
	b.fanout(sessionID, Event{
		SessionID: sessionID,
		AgentName: agentName,
		Type:      evType,
		Data:      data,
	})
}

// PublishUserMessage fires a user_message event so connected web viewers
// render a user turn injected from a NON-web source (a channel or the
// schedule runner) live, instead of only after a manual refresh. Without
// this the SSE stream carries only the assistant reply, so the incoming
// user turn silently goes missing until a refetch. Data is JSON with the
// text + source so the UI can badge where the message came from, plus the
// resolved sender (when the channel had one) so the live chip names the same
// person a reloaded turn does.
func (b *Broadcaster) PublishUserMessage(sessionID, agentName, source, text string, sender *store.Sender) {
	payload := map[string]any{
		"text":   text,
		"source": source,
	}
	if sender != nil {
		payload["sender"] = sender
	}
	body, err := json.Marshal(payload)
	if err != nil {
		log.Warn().Err(err).Str("session_id", sessionID).Msg("user_message marshal failed")
		return
	}
	b.fanout(sessionID, Event{
		SessionID: sessionID,
		AgentName: agentName,
		Type:      "user_message",
		Data:      string(body),
	})
}

// PublishSystemTurn fires a system_turn event so the UI can append it
// to the conversation without a page reload. Data is JSON with text +
// steps so the front-end can render the pill + checklist inline.
func (b *Broadcaster) PublishSystemTurn(sessionID, agentName, text string, steps []string) {
	body, _ := json.Marshal(map[string]any{
		"text":  text,
		"steps": steps,
	})
	b.fanout(sessionID, Event{
		SessionID: sessionID,
		AgentName: agentName,
		Type:      "system_turn",
		Data:      string(body),
	})
}

func (b *Broadcaster) fanout(sessionID string, payload Event) {
	// Resolved before taking the lock: it reads the session registry.
	parentID, signal, hasSignal := b.subAgentSignal(sessionID, payload)
	b.mu.RLock()
	defer b.mu.RUnlock()
	if hasSignal {
		b.sendTo(parentID, signal)
	}
	b.sendTo("", payload)
	// A global-only publish (sessionID "") must not reach the global
	// subscribers twice.
	if sessionID != "" {
		b.sendTo(sessionID, payload)
	}
}

// sendTo delivers payload to the subscribers of one key without blocking.
// The caller holds b.mu.
func (b *Broadcaster) sendTo(key string, payload Event) {
	for _, ch := range b.subs[key] {
		select {
		case ch <- payload:
		default:
			log.Warn().
				Str("session_id", payload.SessionID).
				Str("agent", payload.AgentName).
				Str("event_type", payload.Type).
				Int("buffer", subBuffer).
				Msg("sse: subscriber buffer full, dropping event")
		}
	}
}
