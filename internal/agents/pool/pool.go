package pool

import (
	"context"
	"errors"
	"fmt"
	agentchannels "github.com/yogasw/wick/internal/agents/channels"
	"github.com/yogasw/wick/internal/pkg/upgrade"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/yogasw/wick/internal/agents/config"
	"github.com/yogasw/wick/internal/agents/event"
	"github.com/yogasw/wick/internal/agents/project"
	"github.com/yogasw/wick/internal/agents/provider"
	"github.com/yogasw/wick/internal/agents/session"
	"github.com/yogasw/wick/internal/agents/state"
	"github.com/yogasw/wick/internal/agents/storage"
	"github.com/yogasw/wick/internal/agents/store"
	"github.com/yogasw/wick/internal/processctl"
)

// augmentWithAttachments returns text plus a trailing block listing
// the absolute on-disk paths of any uploaded files. The CLI subprocess
// reads the file content via its own Read/View tool — wick just hands
// it the paths. Returns text unchanged when atts is empty.
func augmentWithAttachments(text string, atts []store.Attachment) string {
	if len(atts) == 0 {
		return text
	}
	var b strings.Builder
	b.WriteString(text)
	if text != "" {
		b.WriteString("\n\n")
	}
	b.WriteString("[Attached files]")
	for _, a := range atts {
		path := a.AbsPath
		if path == "" {
			path = a.StoredName
		}
		b.WriteString("\n- ")
		if a.Name != "" && a.Name != filepath.Base(path) {
			b.WriteString(a.Name)
			b.WriteString(": ")
		}
		b.WriteString(path)
	}
	return b.String()
}

// senderVisibility resolves the configured level, defaulting to
// store.SenderName when unset or unrecognised.
func (p *Pool) senderVisibility() string {
	if p.cfg.SenderVisibilityLoader == nil {
		return store.SenderName
	}
	return store.NormalizeSenderVisibility(p.cfg.SenderVisibilityLoader())
}

// Pool is the global slot manager. It tracks how many agent
// subprocesses are alive across all sessions, FIFO-queues sessions
// that arrive while full, and grants slots when one frees up.
//
// Pool deliberately knows nothing about CLI specifics — it asks an
// AgentFactory to build an *provider.Agent for a given session+agent
// name. Tests inject a factory that returns agents wired to the
// fakeSpawner; production wires ClaudeSpawner.
type Pool struct {
	cfg PoolConfig

	mu           sync.Mutex
	active       map[string]*runEntry // key = sessionKey(sessionID, agentName)
	spawningKeys map[string]struct{}  // sessions mid-spawn: slot reserved, not yet in active
	queue        []queueEntry
	buffers      map[string]*Buffer // per-session buffer, lazily created
	// joinedSpawn names the source of a spawn-worthy send that found its
	// session mid-spawn and left the buffered message to that spawn. When
	// the spawn ends with no live process (it died before Start returned)
	// endSpawn starts the agent again for it instead of stranding it.
	joinedSpawn map[string]string
	// predWait: session+agent keys held for a draining predecessor's turn
	// (waitForPredecessor). Guarded by mu.
	predWait map[string]bool

	// keepTurn marks a session+agent whose current turn carries a message
	// a person sent, or a teammate's task (released per agent instead):
	// anything but a machine source. Read and cleared when the turn ends,
	// see afterTurn.
	keepTurn map[string]bool

	// leases are slots held by work that is not a session subprocess
	// (one-shot LLM helpers, see lease.go). Lazily created; guarded by mu.
	leases map[string]leaseEntry
	// pendingBindings holds thread bindings set before their session was
	// on disk (a channel binds on the message that creates the session);
	// ensureSession writes them once the meta exists. key = session id.
	pendingBindings sync.Map
	// bindingLocks serialises SetThreadBinding per session (*sync.Mutex), so
	// two Slack events for one thread cannot interleave their load-modify-
	// save of the binding and move last_seen_ts back.
	bindingLocks sync.Map
	// crashes tracks recent unexplained deaths per agent so a restart
	// budget can be enforced. Lazily created; see crashrecovery.go.
	crashes map[string]*crashState
	// idleRetries counts, per agent, the automatic re-deliveries of
	// messages an idle kill handed back (retryUnanswered).
	idleRetries map[string]*crashState
	// waitStates says what a session waits on (restart, queue) for the
	// cards of whoever waits on it; see waitstate.go.
	waitStates
	// ghostWarned remembers which active entries HandoverBlockers already
	// logged (and reaped) as ghosts, so a drain polling every few hundred
	// milliseconds says it once per entry. Lazily created; guarded by mu.
	ghostWarned map[string]bool
	closed      bool
	stopCh      chan struct{} // closed by Stop to unwind background loops

	// wg tracks tryGrantQueue background spawns + onAgentExit work so
	// Stop can wait for all post-exit disk writes (markStatus, queue
	// drain) to finish before returning. Without this, tests that
	// observe Active==0 race the trailing meta.json writes.
	wg sync.WaitGroup

	// providerMax resolves a provider instance's MaxConcurrent cap. Defaults
	// to the registry lookup (provider.Find); tests inject a pure stub so
	// capacity math is exercised without touching disk or the global
	// provider registry (which Save mutates via an async rescan).
	providerMax func(pType, pName string) int

	// foMu guards the failover bookkeeping (failover.go): foActive marks
	// the session agents being moved to another provider right now,
	// foRuns the pool's memory of each one's failover run.
	// foCancel marks a failover a person stopped (Kill) before its
	// re-send, foRetired the process each failover stopped until its exit
	// arrives, foResend the run a pending re-send spawn carries on.
	// foStage is a test seam (nil in production).
	foMu      sync.Mutex
	foActive  map[string]bool
	foRuns    map[string]*failoverRun
	foCancel  map[string]bool
	foRetired map[string]*provider.Agent
	foResend  map[string]resendMark
	foStage   func(stage string)
}

// PoolConfig knobs.
//
// A session with no project bound falls back to a per-session temp dir
// so claude still has a stable cwd. See agents-design.md §0.2 D4.
type PoolConfig struct {
	MaxConcurrent int
	IdleTimeout   time.Duration
	KillAfterIdle time.Duration
	// TurnIdleTimeout is the silence a spawn may keep while a turn is
	// open or a background task is pending (provider.Options). 0 = none:
	// IdleTimeout everywhere, the legacy behaviour. The server passes
	// DefaultTurnIdleTimeout.
	TurnIdleTimeout time.Duration
	// MinFreeMemoryLoader returns the floor, in MB, below which a spawn is
	// queued rather than started. 0 or a nil loader disables the check, so
	// a pool built without it behaves exactly as it always has.
	//
	// A loader rather than a value because the operator changes this in
	// the UI while wick is running — the same reason the factory's Gate
	// and MemGuard settings are loaders. MaxConcurrent above counts
	// PROCESSES; this counts BYTES, and a free slot says nothing about
	// whether the machine can host what would fill it.
	MinFreeMemoryLoader func() int

	// SpawnHold reports whether the resource guard wants new agents held
	// back because memory is FALLING toward the floor — the trend a static
	// MinFreeMemoryLoader floor cannot see. nil = no trend gate.
	SpawnHold func() bool
	// SpawnHoldReason says what the guard saw when it held a spawn
	// ("memory pressure full avg10 25%"), for the log. nil = unknown.
	SpawnHoldReason func() string

	// StopAfterMachineTurn reports whether a process whose turn no person
	// asked for (a schedule, a workflow, a watch, a sub-agent, the CLI…)
	// is stopped as soon as that turn ends, instead of idling until
	// IdleTimeout while it holds a slot and its memory. A person's turn
	// (web, Slack, Telegram…) always idles as usual. Read live; nil = off.
	// Team turns are decided per agent instead (StopAfterTeamTask).
	StopAfterMachineTurn func() bool
	// CallerUserID resolves the wick user behind a Send from its context.
	// The pool stays decoupled from the auth packages: the server injects
	// this. nil (or empty result) = no resolved caller, which disables
	// caller-change respawn for that message.
	CallerUserID func(ctx context.Context) string

	// CallerToken resolves the credential behind a Send — id and label of
	// the Personal Access Token, for channels that authenticate with one.
	// Recorded on the session at create time so a machine caller can be
	// identified later by WHAT called, not only by whose account it used.
	// nil (or an empty id) = nothing to record, which is the normal case
	// for a human typing in a browser.
	CallerToken func(ctx context.Context) (id, name string)

	// SenderFrom resolves WHO sent a message from its context — the human
	// identity the originating channel read off its own transport envelope.
	// Injected for the same reason as CallerUserID: the pool must not import
	// the channels package.
	//
	// Distinct from CallerUserID, which answers "whose wick account does this
	// turn run as" (a permissions question, and the reason a process gets
	// recycled). This answers "who is the agent talking to" — a display and
	// prompting question. They diverge whenever a Slack user has no mapped
	// wick account, or when several people share one channel-owner identity.
	//
	// nil (or a nil result) = anonymous turn: no `[wick-sender ...]` prefix
	// and no sender persisted, exactly how every turn behaved before this
	// existed.
	SenderFrom func(ctx context.Context) *store.Sender

	// TurnRole is told, before a person's message reaches the agent, who
	// sent it (sender nil = unknown) and whether the agent is mid-turn.
	// It sets that person's native-tool limits for the session (By role):
	// mid-turn it may only add limits, since the running turn now carries
	// both people's words. nil = no per-person tool limits.
	TurnRole func(ctx context.Context, sessionID string, sender *store.Sender, working bool)

	// SenderVisibilityLoader reports how much of the sender to write into the
	// text handed to the model: SenderOff / SenderName / SenderNameID /
	// SenderFull. nil or an empty result means SenderName.
	//
	// A loader rather than a value because the operator changes this in the
	// UI while wick is running, same as the memory-guard settings. It governs
	// the model's copy only — the store and the dashboard always get the full
	// sender.
	SenderVisibilityLoader func() string

	// RevokeMCPToken invalidates a per-session MCP credential once its
	// subprocess is gone, so a leaked token stops working at process death
	// instead of at its TTL. nil = no revocation (tokens simply expire).
	RevokeMCPToken func(token string)

	// RespawnOnCallerChange makes a session whose incoming message comes
	// from a DIFFERENT user than the running subprocess kill and respawn
	// that subprocess, so the new user's turn runs under their own MCP
	// identity rather than inheriting the previous caller's.
	//
	// Off by default: it costs the process's context (conversation history
	// is reloaded, but in-memory state is lost), which is the wrong trade
	// for the common single-user session. Turn it on for shared sessions
	// where per-user attribution matters more than continuity.
	RespawnOnCallerChange bool

	// IdentityFixed reports whether a session's spawn identity is the same
	// whoever triggers the turn (a Team agent running as its owner). Such a
	// session is never recycled on caller grounds: the respawn would mint
	// the very identity the running process already holds. nil = none is.
	IdentityFixed func(ctx context.Context, sessionID string) bool

	// PreemptIdle, when true, lets a queued send kick out the longest-idle
	// active subprocess (Lifecycle == Idle) so the new session doesn't have
	// to wait for the idle TTL. The preempted session keeps its CLI session
	// ID in agents.json and resumes via --resume on its next message.
	PreemptIdle bool
	// PredecessorHolds reports whether a still-draining previous process is
	// running sessionID's turn. During a handover this process already takes
	// the channels while that turn finishes there; a message for the same
	// session waits buffered until it does, so one session never runs two
	// agents at once. Nil = never.
	PredecessorHolds func(sessionID string) bool
	Layout           config.Layout
	Factory          AgentFactory
	// DefaultProvider is the instance key ("claude", "claude/work", ...)
	// used when a session's agent entry has no provider bound — the
	// channel/API/quick-create path where AddAgent is called with an empty
	// provider. Empty falls back to the per-type claude default (see
	// factory.go). Sourced from GeneralConfig.DefaultProvider.
	DefaultProvider string
	// OnSessionCreated is called after the pool auto-creates a session for a
	// channel message (e.g. Slack thread_ts). Wire this to
	// manager.Register so the dashboard sees the session immediately.
	OnSessionCreated func(s session.Session)
	// OnAgentAdded is called after the pool auto-adds an agent entry to
	// agents.json (channel sessions bypass the UI AddAgent flow). Wire
	// this to manager.RefreshSession so the in-memory registry reflects
	// the new agent before sendMessage resolves agentName.
	OnAgentAdded func(sessionID string)
	// OnSessionMeta is called after the pool mutates a session's meta on
	// disk (e.g. setLabelIfEmpty derives the first-message title). Wire
	// this to syncSessionMeta so the in-memory registry refreshes and the
	// new title broadcasts over SSE — otherwise the sidebar/list would
	// only catch up on the next page load. Optional; nil = no callback.
	OnSessionMeta func(sessionID string)
	// TurnNote, when set, returns a block put in front of the agent-facing
	// text of a user turn ("" for none): the [linked] line of sessions
	// working on the same matter right now. Never stored in the history.
	TurnNote func(sessionID string) string
	// OnFirstUserMessage fires once per session, right after the first
	// user message has been persisted and the auto-label derived. Wired
	// to the ticket auto-create evaluator: its rules can key off the
	// message text, which is only knowable at this point — not when the
	// session was created. Runs in the caller's goroutine, so keep it
	// cheap; failures are the callback's own to log. Optional.
	OnFirstUserMessage func(sessionID, text string)
	// OnLifecycle fires when the pool transitions a session+agent's
	// lifecycle (Spawning, Killed). Idle/Working transitions are
	// implicit from event flow and are NOT routed here — UIs that
	// want every transition should subscribe to AgentEvent via
	// the factory's OnEvent. Optional; nil = no callback.
	OnLifecycle func(LifecycleEvent)
	// OnFailoverNotify carries an automatic provider failover's notice
	// out, like SwitchOptions.Notify of a manual switch: the system turn's
	// chip and steps for the web UI. Channels get no notice (no Reply): to
	// a thread the turn just goes on, on the next provider. Optional.
	OnFailoverNotify func(sessionID, agentName, chip string, steps []string)
	// OnFailoverAbort publishes the end of a turn a failover took over
	// but could not carry on (switch refused, re-send failed, session
	// stopped): the original Error when there is one, then Done. Optional.
	OnFailoverAbort func(sessionID, agentName string, evs []event.AgentEvent)
	// OnUserMessage fires when a user-role message is injected into a
	// session from a NON-web source (a channel or the schedule runner).
	// It lets the web SSE layer push the incoming turn to connected
	// viewers, which otherwise only see the assistant reply (the web
	// composer renders its own sends optimistically, so "ui"-sourced
	// turns are skipped here to avoid a duplicate). Optional; nil = no
	// callback.
	OnUserMessage func(UserMessageEvent)
	// OnSend fires at the start of every Send, whatever its source or
	// role, before the message is routed to a live process or buffered,
	// with the sender's ctx. It may block: the team task gate holds a
	// message back while it stops a task's turn in the session. An error
	// refuses the message (Send returns it). Otherwise done is called once
	// the send is over, delivered telling whether the message was written
	// to the live process or the session's buffer. Optional; nil = no
	// callback.
	OnSend func(ctx context.Context, sessionID, role string) (done func(delivered bool), err error)
	// OnSpawnError fires when a spawn fails before the agent process starts
	// (e.g. the CLI binary can't be launched). The wiring surfaces Message
	// as a live error event so it shows inline in the conversation instead of
	// only as a request-level error/toast; the pool has already persisted the
	// same text as a system error turn. Optional; nil = no callback.
	OnSpawnError func(SpawnErrorEvent)
}

// SpawnErrorEvent carries a failed-spawn notice to the SSE layer. Message is
// the human-readable text already persisted to conversation.jsonl; the raw
// fields are there for logging/formatting by the wiring.
type SpawnErrorEvent struct {
	SessionID    string
	AgentName    string
	Ctx          context.Context
	Message      string
	Err          error
	ProviderType string
	ProviderName string
}

// UserMessageEvent carries an injected user turn to the SSE layer so
// already-connected web viewers render it live instead of only after a
// manual refresh. Source is the origin ("slack", "telegram", "schedule",
// …) so the UI can badge where the message came from.
type UserMessageEvent struct {
	SessionID string
	AgentName string
	Source    string
	Text      string
	// Sender is who sent it, when the channel resolved one. Carried here so
	// a live-rendered turn shows the same sender chip a reloaded one does —
	// without it, a Slack message would arrive anonymous and only grow its
	// name after a refetch.
	Sender *store.Sender
}

// LifecycleEvent is emitted for the two transitions the pool drives
// directly (no parser event triggers them): a fresh spawn coming
// online, or a subprocess dying. PID is populated for spawning →
// working; 0 for killed.
type LifecycleEvent struct {
	SessionID    string
	AgentName    string
	Lifecycle    string // "spawning" | "killed"
	PID          int
	At           time.Time
	ProviderType string
	ProviderName string
	// Ctx is the spawn-time context from the originating Send. Carries
	// the zerolog logger the HTTP middleware attached, so callbacks
	// can `log.Ctx(ev.Ctx)` and recover the request_id. Never nil —
	// pool sets it to context.Background() when no spawn ctx applies
	// (e.g. exit fired from an already-released runEntry).
	Ctx context.Context
}

// AgentFactory builds an agent ready to Start. The pool wires the
// OnExit hook itself (so it can free the slot); the factory should
// not.
//
// BuildResult.OnStarted is called by the pool right after a.Start
// succeeds — that's when the OS pid is known and the first user
// message has been drained from the buffer. Factories use it to
// finish writing the spawn `start` event with both fields. Optional;
// nil = nothing to record.
type AgentFactory interface {
	Build(opt FactoryOptions) (BuildResult, error)
}

// BuildResult bundles everything Build returns. New code should pull
// fields from here; the bare-tuple shape is gone so we don't have to
// thread one more channel through every callsite when we add another
// hook later.
type BuildResult struct {
	Agent     *provider.Agent
	State     *state.Machine
	Store     *store.Store
	OnStarted func(meta SpawnStartMeta)
	// MCPToken is the per-session credential baked into this spawn's argv,
	// reported back so the pool can revoke it when the subprocess dies
	// rather than leaving it valid until its TTL. Empty when the spawn used
	// the shared internal token, which is per-boot and must NOT be revoked.
	MCPToken string
	// RunAsUserID is the wick user that per-session credential was minted
	// for. Empty when no per-user credential was minted (shared token, or a
	// provider with no MCP surface).
	RunAsUserID string
}

// SpawnStartMeta is the post-Start snapshot the pool feeds back to
// the factory so the spawn log gets a complete `start` record. PID,
// argv, and binary path are only knowable after Spawner.Spawn
// returns; FirstUserMessage comes from the buffer drain.
type SpawnStartMeta struct {
	PID              int
	Binary           string
	Argv             []string
	Env              []string
	FirstUserMessage string
}

// FactoryOptions is what the pool hands to the factory. ResumeID is
// pulled from the session's agents.json by the pool. ProviderType /
// ProviderName identify which provider runtime instance to spawn
// against — empty ProviderName resolves to the per-type default whose
// name equals the type itself ("claude" / "codex" / "gemini"). Both
// are forwarded to the spawn logger so /tools/agents/providers can
// surface per-provider history without re-parsing files.
type FactoryOptions struct {
	// CallerUserID is the wick user whose message triggered this spawn.
	// Empty = no resolved caller (cron, system job, legacy session).
	CallerUserID    string
	SessionID       string
	AgentName       string
	ProviderType    string
	ProviderName    string
	Workspace       string
	ResumeID        string
	IdleTimeout     time.Duration
	KillAfterIdle   time.Duration
	TurnIdleTimeout time.Duration
	OnEvent         func(event.AgentEvent)
	// PresetName is the preset name from session meta. Factory resolves
	// the content from disk — pool passes the name so factory avoids a
	// redundant session.Load.
	PresetName string
	// SystemAddon is free-text prompt content appended AFTER the preset.
	// Carries per-session prompt text that has no named preset file — a
	// sub-agent role's system prompt, or a project's default addon.
	SystemAddon string
	// Origin is the session origin (e.g. "slack", "ui", "rest") written
	// into the spawn log so Recent Spawns can show the channel without a
	// registry lookup.
	Origin string
	// IsSubAgent selects the delegated-child immutable prompt instead of
	// the human-facing one. Set from the session's ParentSessionID — the
	// one property that makes a session a sub-agent — so a role or preset
	// cannot claim the wrong audience.
	IsSubAgent bool
	// Title / TitleCustom are the session's current title state, surfaced
	// in the "This session" system-prompt block so the agent knows
	// whether it still needs to set a title without a wick_session_info
	// round-trip. Snapshot at spawn time.
	Title       string
	TitleCustom bool
	// MaxTurns caps agentic turns on the spawn (--max-turns). Pulled from
	// the agent entry by the pool; 0 = no cap.
	MaxTurns int
	// ThinkingTokens is the resolved MAX_THINKING_TOKENS env value for the
	// spawn (claude). Pulled from the agent entry by the pool; empty = unset
	// (provider default, thinking on); "0" = disabled; "<n>" = budget.
	ThinkingTokens string
	// Effort is the requested reasoning effort ("" = none, "default", or
	// a native id); the agent resolves it against each spawn's model.
	Effort string
	// ModelID pins a model id on the spawn, scoped to the active provider
	// instance. Pulled from the agent entry by the pool; empty = that
	// provider's own default.
	ModelID string
	// OnFailover / OnTurnOK are the pool's failover hooks for this spawn
	// (failover.go), forwarded to provider.Options. The factory leaves
	// OnFailover off for a remote spawner.
	OnFailover func(provider.FailoverRequest) provider.FailoverVerdict
	OnTurnOK   func(sentAt time.Time)
	// FailoverMsgKey is the failover run this spawn re-sends a turn for
	// ("" = none); see provider.Options.FailoverMsgKey.
	FailoverMsgKey string
}

// queueEntry is one request waiting for a slot.
type queueEntry struct {
	sessionID string
	agentName string
	enqueued  time.Time
}

// runEntry tracks an active agent in the pool.
type runEntry struct {
	agent   *provider.Agent
	state   *state.Machine
	store   *store.Store
	buffer  *Buffer
	sessID  string
	agentNm string
	cwd     string // resolved workspace path (used by RouteByCWD)
	// provType / provName identify the resolved provider for this entry,
	// used to enforce the per-provider concurrency cap alongside the
	// global one. Set at spawn time from the session's agents.json.
	provType string
	provName string
	// pinnedModel is the model pin agents.json named at spawn, as stored
	// (before a foreign pin is dropped): maybeFollowDefault compares it
	// with agents.json to spot a process left on an older pin.
	pinnedModel string
	// effort is the reasoning effort agents.json named at spawn (as
	// requested, before resolution): maybeFollowDefault compares it with
	// agents.json so a pick made meanwhile respawns at the next turn.
	effort string
	// callerUserID is the wick user whose message caused this subprocess to
	// spawn. Its MCP credential is minted for that human, and the credential
	// is baked into the spawn argv — so it cannot change while the process
	// lives. When a DIFFERENT user sends into the same session, the process
	// must be replaced or the second user would act with the first user's
	// MCP identity. See Pool.callerChanged.
	//
	// Empty = spawned with no resolved caller (cron, system job, legacy
	// session); such a run is never recycled on caller grounds.
	callerUserID string
	// runAsUserID is who this process is shown as belonging to: the identity
	// its credential was minted for, else the caller, else the session
	// owner. Unlike callerUserID it is set when no human woke the spawn (a
	// delegation result, a schedule fire) — the minter still picked a person
	// then. Display only; respawn decisions stay on callerUserID.
	runAsUserID string
	// mcpToken is the per-session MCP credential handed to this spawn, kept
	// so it can be revoked the moment the subprocess dies instead of idling
	// until its TTL. Empty for spawns using the shared internal token, which
	// must never be revoked — it is per-boot and shared.
	mcpToken string
	// ctx is the spawn-time context (HTTP Send → pool.spawn). It
	// carries the zerolog logger the middleware attached, so async
	// post-spawn callbacks (onAgentExit, OnLifecycle) recover the
	// originating request_id via log.Ctx(ctx). The cancel signal
	// is intentionally NOT used to abort post-spawn work — only the
	// logger value is read.
	ctx context.Context

	// deadProbes counts consecutive ReconcileDead ticks where the entry
	// looked dead (idle + PID not alive). A zombie is only reaped after it
	// stays dead across reconcileDeadThreshold ticks, so a single transient
	// probe miss (e.g. OpenProcess momentarily failing) can never reap a
	// process that's actually alive. Reset to 0 the moment it probes alive.
	deadProbes int
}

// reconcileDeadThreshold is how many consecutive reconcile ticks an idle
// entry must probe dead before it's reaped. At the 3s tick cadence this is
// ~6s of sustained death — long enough to ride out a transient probe miss,
// short enough that a real zombie clears quickly.
const reconcileDeadThreshold = 2

// New returns an empty pool.
//
// MaxConcurrent <= 0 means UNLIMITED at the global scope (bounded only by
// per-provider caps and host resources). The config UI seeds a sane
// default of 2, but an operator may set 0 deliberately to lift the global
// ceiling — capacity math treats 0 as "no global cap".
// registerDrain declares the pool's in-flight turns to the drain tracker, so
// a graceful upgrade waits for them instead of the drain path having to know
// the pool exists. Same pattern for every background subsystem.
func (p *Pool) registerDrain() {
	// Resumable: a turn cut short is not lost work — the session is on disk
	// and the next message resumes it. But "not lost" is not "free": the
	// person waiting sees a reply stop mid-sentence, so the handover waits
	// for the pool to settle instead of running a clock against the work.
	// See HandoverBlockers for what counts as settled.
	upgrade.RegisterResumable("agent turns", p.HandoverBlockerCount, p.HandoverBlockers)
}

func New(cfg PoolConfig) *Pool {
	if cfg.MaxConcurrent < 0 {
		cfg.MaxConcurrent = 0 // normalise negatives to the unlimited sentinel
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = 120 * time.Second
	}
	p := &Pool{
		cfg:          cfg,
		active:       map[string]*runEntry{},
		spawningKeys: map[string]struct{}{},
		joinedSpawn:  map[string]string{},
		buffers:      map[string]*Buffer{},
		stopCh:       make(chan struct{}),
		providerMax:  providerMaxConcurrent,
	}
	if cfg.PreemptIdle {
		p.wg.Add(1)
		go p.preemptLoop()
	}
	// Always run the dead-process reaper, even without PreemptIdle — a
	// crashed / externally-killed subprocess that the reader never saw
	// EOF leaves a zombie slot that must be reclaimed regardless.
	p.wg.Add(1)
	go p.reconcileLoop()
	p.registerDrain()
	return p
}

// reconcileLoop periodically reaps active entries whose subprocess died
// without the reader detecting it. 3s cadence keeps the UI badge close
// to realtime — signal-0 probes are cheap. When a dead entry is reaped,
// Stop → exit hook → OnLifecycle broadcasts pool_stats, so the Process
// badge drops on its own without needing a manual refresh.
func (p *Pool) reconcileLoop() {
	defer p.wg.Done()
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-p.stopCh:
			return
		case <-t.C:
			p.mu.Lock()
			closed := p.closed
			empty := len(p.active) == 0
			queued := len(p.queue) > 0
			p.mu.Unlock()
			if closed {
				continue
			}
			if !empty {
				p.ReconcileDead()
			}
			// A spawn held back for memory has no slot release to wake
			// it — memory recovering is not an event. Re-offer the queue
			// here so it starts once the machine has room again.
			if queued {
				p.tryGrantQueue()
			}
		}
	}
}

// preemptLoop periodically re-tries preemption while the queue is
// non-empty. Send() fires preempt once at enqueue time, but the active
// session may still have been Working then — by the time it transitions
// to Idle there's no signal back into the pool. The loop closes that
// gap: every second it checks if a queued session is still waiting and
// any active session has gone idle, and if so kicks the longest-idle
// victim. Cheap (one mutex peek per tick) and only runs when the
// operator opted in via PreemptIdle.
func (p *Pool) preemptLoop() {
	defer p.wg.Done()
	t := time.NewTicker(1 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-p.stopCh:
			return
		case <-t.C:
			p.mu.Lock()
			busy := p.closed || len(p.queue) == 0 || len(p.spawningKeys) > 0
			p.mu.Unlock()
			if busy {
				continue
			}
			p.preemptIdleSlot()
		}
	}
}

// Send routes a user message into the right session. If a slot is
// free the agent is spawned and the message sent immediately; else
// the message is appended to the session's buffer and the request is
// queued. The on-disk session meta status is updated to reflect
// running/queued so UI listings stay correct.
// SessionExists reports whether sessionID already has on-disk state.
// Cheap stat — no JSON parse. Used by channels (Slack, Telegram) to decide
// whether the next inbound message starts a brand-new session and needs
// a one-time origin-context turn injected before the user message.
//
// Implements channels.SessionChecker.
func (p *Pool) SessionExists(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	_, err := os.Stat(p.cfg.Layout.SessionDir(sessionID))
	return err == nil
}

// AutoReplyOn reports the persisted Slack auto-reply flag (meta.json). It
// reads the session meta fresh so a restart picks up the last saved state.
// Missing session or read error → false (fail closed).
func (p *Pool) AutoReplyOn(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	sess, err := session.Load(p.cfg.Layout, sessionID)
	if err != nil {
		return false
	}
	return sess.Meta.AutoReply
}

// SetAutoReply persists the Slack auto-reply flag on the session meta. A
// missing session or save error is logged and swallowed — the in-memory
// fallback in the channel keeps the turn working even if persistence fails.
func (p *Pool) SetAutoReply(sessionID string, on bool) {
	if sessionID == "" {
		return
	}
	sess, err := session.Load(p.cfg.Layout, sessionID)
	if err != nil {
		log.Warn().Str("session", sessionID).Bool("on", on).Err(err).Msg("pool: set auto-reply — session load failed")
		return
	}
	if sess.Meta.AutoReply == on {
		return
	}
	sess.Meta.AutoReply = on
	if err := session.SaveMeta(p.cfg.Layout, sessionID, sess.Meta); err != nil {
		log.Warn().Str("session", sessionID).Bool("on", on).Err(err).Msg("pool: set auto-reply — save failed")
	}
}

// ThreadBinding reads the persisted chat-thread binding for a session.
// Loaded fresh so a restart — or a handover to another process — sees the
// last saved value rather than nothing.
func (p *Pool) ThreadBinding(sessionID string) (agentchannels.ThreadBinding, bool) {
	if sessionID == "" {
		return agentchannels.ThreadBinding{}, false
	}
	sess, err := session.Load(p.cfg.Layout, sessionID)
	if err != nil || sess.Meta.ChannelRef == nil {
		return agentchannels.ThreadBinding{}, false
	}
	r := sess.Meta.ChannelRef
	if r.ChatID == "" {
		return agentchannels.ThreadBinding{}, false
	}
	return agentchannels.ThreadBinding{
		Channel:    r.Channel,
		ChatID:     r.ChatID,
		ThreadID:   r.ThreadID,
		Instance:   r.Instance,
		LastSeenTS: r.LastSeenTS,
	}, true
}

// SetThreadBinding persists the binding on the session meta. Idempotent —
// an unchanged binding writes nothing. LastSeenTS only moves forward within
// the same thread; it changes once per Slack message that starts a turn.
func (p *Pool) SetThreadBinding(sessionID string, b agentchannels.ThreadBinding) {
	if sessionID == "" || b.ChatID == "" {
		return
	}
	lk, _ := p.bindingLocks.LoadOrStore(sessionID, &sync.Mutex{})
	mu := lk.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	sess, err := session.Load(p.cfg.Layout, sessionID)
	if err != nil {
		// The first message of a thread binds before Send creates the
		// session. Dropping it left the thread unbound for good, so a
		// later turn that thread never typed — a sub-agent's result
		// waking the leader — had nowhere to go. Hold it until the
		// session exists.
		if !storage.PathExists(p.cfg.Layout.SessionMeta(sessionID)) {
			if prev, ok := p.pendingBindings.Load(sessionID); ok {
				if pb := prev.(agentchannels.ThreadBinding); pb.ChatID == b.ChatID && pb.ThreadID == b.ThreadID &&
					!agentchannels.SlackTSAfter(b.LastSeenTS, pb.LastSeenTS) {
					b.LastSeenTS = pb.LastSeenTS
				}
			}
			p.pendingBindings.Store(sessionID, b)
			return
		}
		log.Warn().Str("session", sessionID).Err(err).Msg("pool: set thread binding — session load failed")
		return
	}
	p.pendingBindings.Delete(sessionID)
	cur := sess.Meta.ChannelRef
	// Within the same thread the seen ts never moves back: an empty or older
	// one keeps the stored value. A different thread starts unseen.
	if cur != nil && cur.ChatID == b.ChatID && cur.ThreadID == b.ThreadID &&
		!agentchannels.SlackTSAfter(b.LastSeenTS, cur.LastSeenTS) {
		b.LastSeenTS = cur.LastSeenTS
	}
	if cur != nil && cur.Channel == b.Channel && cur.ChatID == b.ChatID &&
		cur.ThreadID == b.ThreadID && cur.Instance == b.Instance && cur.LastSeenTS == b.LastSeenTS {
		return
	}
	sess.Meta.ChannelRef = &session.ChannelRef{
		Channel:    b.Channel,
		ChatID:     b.ChatID,
		ThreadID:   b.ThreadID,
		Instance:   b.Instance,
		LastSeenTS: b.LastSeenTS,
	}
	if err := session.SaveMeta(p.cfg.Layout, sessionID, sess.Meta); err != nil {
		log.Warn().Str("session", sessionID).Err(err).Msg("pool: set thread binding — save failed")
	}
}

func (p *Pool) Send(ctx context.Context, sessionID, agentName, source, role, text string) error {
	return p.send(ctx, sessionID, agentName, source, role, text, "", nil)
}

// SendWithProject is like Send but binds sessionID to the given project id
// when auto-creating the session. Pass an empty string for the default.
func (p *Pool) SendWithProject(ctx context.Context, sessionID, agentName, source, role, text, projectID string) error {
	return p.send(ctx, sessionID, agentName, source, role, text, projectID, nil)
}

// SendWithAttachments is Send with a list of user-uploaded files. The
// caller is responsible for materializing the files on disk under
// SessionDir/uploads/ — the pool only persists the metadata into
// conversation.jsonl and appends a small `[Attached files]` block to
// the text sent to the CLI subprocess so it can Read the paths.
func (p *Pool) SendWithAttachments(ctx context.Context, sessionID, agentName, source, role, text, projectID string, atts []store.Attachment) error {
	return p.send(ctx, sessionID, agentName, source, role, text, projectID, atts)
}

// resolveAgentName turns an empty agent name into the session's actual one:
// Meta.ActiveAgent, else the first entry on disk.
//
// Same rule switchProvider and session.ActiveRunTarget already use, so
// "no name given" resolves identically no matter which door the message came
// through — a sub-agent result, a channel, or a person in the composer.
//
// A name is returned unchanged, and a session with no entries keeps the empty
// name: the caller's spawn path creates the entry from its own defaults, and
// inventing a name here would pre-empt that with one nothing else knows.
func (p *Pool) resolveAgentName(sessionID, agentName string) string {
	if agentName != "" {
		return agentName
	}
	sess, err := session.Load(p.cfg.Layout, sessionID)
	if err != nil || len(sess.Agents) == 0 {
		return agentName
	}
	if active := sess.Meta.ActiveAgent; active != "" {
		for _, a := range sess.Agents {
			if a.Name == active {
				return active
			}
		}
	}
	return sess.Agents[0].Name
}

// runAsIdentity picks whose spawn this is for display: the identity the
// credential was minted for, then the message's caller, then the session
// owner. All three empty — an ownerless session no human woke — stays empty;
// there is nobody to name.
func runAsIdentity(minted, caller, owner string) string {
	for _, id := range []string{minted, caller, owner} {
		if id != "" {
			return id
		}
	}
	return ""
}

// callerChanged reports whether this message comes from a different user
// than the one the running subprocess was spawned for.
//
// Returns false whenever either side is unknown: a spawn with no recorded
// caller (cron, system job, legacy session) has no identity to conflict with,
// and a message with no resolved caller gives nothing to compare — recycling
// on a blank would kill a healthy process for no benefit.
func (p *Pool) callerChanged(ctx context.Context, entry *runEntry) bool {
	if entry == nil || entry.callerUserID == "" || p.cfg.CallerUserID == nil {
		return false
	}
	now := p.cfg.CallerUserID(ctx)
	return now != "" && now != entry.callerUserID
}

// callerRecycleWait caps how long a caller-change recycle waits for the
// running turn to end before it kills the process anyway.
var callerRecycleWait = 10 * time.Minute

// callerRecyclePoll is how often that wait looks at the turn again.
var callerRecyclePoll = 200 * time.Millisecond

// waitTurnForRecycle holds a caller-change recycle until the process at key
// finishes the turn it is on. Killing it mid-turn cut the reply short: the
// words streamed so far went out as the whole answer, and the new caller's
// turn, run in a fresh process, never wrote the rest. Returns once the
// process is idle, gone or replaced, ctx ends, or callerRecycleWait passed.
func (p *Pool) waitTurnForRecycle(ctx context.Context, key string, entry *runEntry) {
	if entry == nil || entry.state == nil || entry.state.Lifecycle() != state.LifecycleWorking {
		return
	}
	deadline := time.Now().Add(callerRecycleWait)
	tick := time.NewTicker(callerRecyclePoll)
	defer tick.Stop()
	for entry.state.Lifecycle() == state.LifecycleWorking {
		p.mu.Lock()
		cur := p.active[key]
		p.mu.Unlock()
		if cur != entry {
			return
		}
		if time.Now().After(deadline) {
			log.Ctx(ctx).Warn().Str("component", "pool").Str("session", entry.sessID).
				Dur("waited", callerRecycleWait).
				Msg("pool.send: caller changed and the running turn did not end in time; recycling it mid-turn")
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (p *Pool) send(ctx context.Context, sessionID, agentName, source, role, text, projectID string, atts []store.Attachment) error {
	// delivered: the message was written to the live process or buffered.
	delivered := false
	// An empty agent name means "whoever this session is talking to" — the
	// same thing a person typing in the composer means. Resolved to the
	// session's real agent before anything keys off it.
	//
	// Without this, a sub-agent's result (delivered with no agent name,
	// because nothing populates ParentAgent) keyed on sessionID+"" — which
	// matches no live agent, so it never reached the leader's running
	// process. It spawned a second, nameless track instead and every
	// name-keyed write after it landed on a row nobody reads.
	agentName = p.resolveAgentName(sessionID, agentName)
	if !MachineSource(source) && source != "failover" {
		p.mu.Lock()
		if p.keepTurn == nil {
			p.keepTurn = map[string]bool{}
		}
		p.keepTurn[sessionKey(sessionID, agentName)] = true
		p.mu.Unlock()
	}
	if p.cfg.OnSend != nil {
		done, err := p.cfg.OnSend(ctx, sessionID, role)
		if err != nil {
			return err
		}
		defer func() { done(delivered) }()
	}

	// Who is speaking, per the originating channel. Resolved once here so
	// the live and buffered paths below agree, and only for "user" turns:
	// a system context block or a sub-agent result has no human behind it,
	// and stamping one would put a person's name on a message they never
	// sent.
	//
	// A sub-agent's result travels on the ctx of the call that delegated
	// it, so that ctx still names the person who asked. Reading it here
	// would put their name on the result, and the leader would take wick's
	// report for that person's new message.
	var sender *store.Sender
	if role == "user" && source != SourceSubAgent && p.cfg.SenderFrom != nil {
		sender = p.cfg.SenderFrom(ctx)
	}
	// An actioncard click is marked by the postback endpoint on ctx, never
	// inferred from the text.
	var postback *store.Postback
	if role == "user" {
		postback = store.PostbackFrom(ctx)
	}
	// A web "Reply" is put on ctx by the send endpoint after it checked
	// the quoted turn; never inferred from the text.
	//
	// Both are bound to the session they were made for, so a ctx that
	// travels on (an @mention routed to a sub-agent or a teammate) carries
	// neither into the other session.
	var reply *store.ReplyTo
	var userTurnID string
	if role == "user" {
		reply = store.ReplyToFrom(ctx, sessionID)
		userTurnID = store.UserTurnIDFrom(ctx, sessionID)
	}
	// Read once per send so the live and buffered paths below agree even if
	// the operator changes the setting mid-flight.
	senderLevel := p.senderVisibility()

	// /compact aimed at a provider that cannot compact stops here.
	// Forwarding it would be worse than dropping it: a provider without
	// compaction reads the text as an ordinary message and the MODEL
	// answers "Context compacted." while the window keeps filling.
	// Answering in the transcript costs nothing and tells the truth.
	// No provider type opts out today — codex, the one that used to,
	// now compacts over the app-server RPC — so this guard is the seat
	// the next one takes; see provider.CanCompact.
	if role == "user" && isCompactCommand(text) && !p.providerCanCompact(sessionID, agentName) {
		p.recordCompactUnsupported(ctx, sessionID, agentName, source, text, sender)
		return nil
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return errors.New("pool closed")
	}
	key := sessionKey(sessionID, agentName)
	entry, alive := p.active[key]
	if p.refuseWhileDrainingLocked(entry, alive, source) {
		p.mu.Unlock()
		return ErrHandedOver
	}
	// A person messaging the session is the intervention the halt notice
	// asked for: they have seen it, and may well have fixed the cause. Give
	// the agent its full restart budget back rather than holding a
	// ten-minute-old crash streak against the first turn after the fix.
	if role == "user" {
		p.clearCrashesLocked(key)
	}
	p.mu.Unlock()

	// A live subprocess speaks with the MCP identity of whoever spawned it —
	// the credential sits in its argv and cannot be swapped in place. So when
	// a DIFFERENT user sends into the same session, reusing that process would
	// run their turn under the previous caller's identity. Recycle instead:
	// kill it here and let the spawn below mint a credential for this caller.
	//
	// Only when explicitly enabled, and only for role "user": a system or
	// sub-agent message is not a human taking over the conversation.
	recycle := func() bool {
		return alive && p.cfg.RespawnOnCallerChange && role == "user" && p.callerChanged(ctx, entry) &&
			(p.cfg.IdentityFixed == nil || !p.cfg.IdentityFixed(ctx, sessionID))
	}
	if recycle() && entry.state != nil && entry.state.Lifecycle() == state.LifecycleWorking {
		// Let the turn finish first, then look again: the process may
		// have exited or been replaced meanwhile.
		p.waitTurnForRecycle(ctx, key, entry)
		p.mu.Lock()
		entry, alive = p.active[key]
		p.mu.Unlock()
	}
	if recycle() {
		log.Ctx(ctx).Info().
			Str("component", "pool").
			Str("session", sessionID).
			Str("agent", agentName).
			Msg("pool.send: caller changed — respawning so the turn runs as the new user")
		// Kill synchronously so the slot is free before the spawn below;
		// onAgentExit revokes the outgoing caller's MCP token.
		//
		// If the kill fails the old process is still attached, and sending
		// into it would run this user's turn under the previous caller's MCP
		// identity — exactly what the recycle exists to prevent. Refuse the
		// message instead of silently misattributing it.
		if err := p.Kill(sessionID, agentName); err != nil {
			log.Ctx(ctx).Error().Err(err).
				Str("component", "pool").
				Str("session", sessionID).
				Str("agent", agentName).
				Msg("pool.send: caller-change respawn failed to stop the old process")
			return fmt.Errorf("session is running as another user and could not be recycled: %w", err)
		}
		alive = false
		entry = nil
	}

	// Per-person tool limits follow whoever sent this message.
	if role == "user" && p.cfg.TurnRole != nil {
		working := alive && entry != nil && entry.state != nil && entry.state.Lifecycle() == state.LifecycleWorking
		p.cfg.TurnRole(ctx, sessionID, sender, working)
	}

	// A session whose agent's default moved follows it, and one on a
	// failover stand-in goes back to its home (or up the home's chain),
	// before a new message, when that is usable again.
	// Re-read either way: a concurrent send may have switched, stopped or
	// spawned meanwhile, and a stale entry would write into a dead process.
	if role == "user" {
		p.maybeFollowDefault(ctx, sessionID, agentName)
		p.maybeReturnHome(sessionID, agentName)
		p.mu.Lock()
		entry, alive = p.active[key]
		p.mu.Unlock()
	}

	// The agent is being moved to another provider: the message waits in
	// the buffer and goes out after the turn it interrupted.
	if held, err := p.holdForFailover(key, sessionID, p.withTurnNote(sessionID, role, withSenderLine(augmentWithAttachments(store.PrependReplyQuote(text, reply), atts), sender, senderLevel))); held {
		if err != nil {
			return err
		}
		delivered = true
		p.persistBufferedTurn(sessionID, agentName, role, source, text, atts, sender, postback, reply, userTurnID)
		if role == "user" {
			p.setLabelIfEmpty(sessionID, text)
			p.notifyUserMessage(sessionID, agentName, source, text, sender)
		}
		return nil
	}

	turnPersisted := false
	userMsgNotified := false
	if alive {
		log.Ctx(ctx).Debug().
			Str("component", "pool").
			Str("session", sessionID).
			Str("agent", agentName).
			Str("role", role).
			Str("source", source).
			Int("text_len", len(text)).
			Int("attachments", len(atts)).
			Msg("pool.send: routing to live subprocess")
		// Active agent — append to conversation log + send straight.
		if entry.store != nil {
			_ = entry.store.AppendUserTurnWithReply(role, source, text, atts, sender, postback, reply, userTurnID)
			turnPersisted = true
		}
		if role == "user" {
			p.setLabelIfEmpty(sessionID, text)
			p.notifyUserMessage(sessionID, agentName, source, text, sender)
			userMsgNotified = true
		}
		err := entry.agent.Send(p.withTurnNote(sessionID, role, withSenderLine(augmentWithAttachments(store.PrependReplyQuote(text, reply), atts), sender, senderLevel)))
		delivered = err == nil
		// Nudge SSE so the Process panel's queued count updates in
		// realtime — a RespawnQueue (codex) Send while busy just appended
		// to the agent's pending queue, which fires no lifecycle event on
		// its own.
		p.notifyLifecycle(ctx, entry, sessionID, agentName)
		if err != nil && (err.Error() == "agent not running" || err.Error() == "agent stopped") {
			// Race: subprocess exited between the active-map lookup and
			// Send — onAgentExit hasn't released the slot yet. Evict the
			// stale entry and fall through to the buffer+spawn path so
			// the message isn't lost.
			log.Ctx(ctx).Warn().
				Str("component", "pool").
				Str("session", sessionID).
				Str("agent", agentName).
				Msg("pool.send: stale active entry (race), evicting and respawning")
			// Not when the entry is a spawn still in flight (published
			// before Start): evicting it would orphan the starting process
			// and drop the session's buffer. The message is buffered below
			// and endSpawn hands it over once the spawn is done.
			p.mu.Lock()
			_, spawning := p.spawningKeys[key]
			p.mu.Unlock()
			if !spawning {
				p.releaseSlotIf(key, entry.agent)
			}
			alive = false
		} else {
			return err
		}
	}
	log.Ctx(ctx).Debug().
		Str("component", "pool").
		Str("session", sessionID).
		Str("agent", agentName).
		Str("role", role).
		Str("source", source).
		Int("text_len", len(text)).
		Msg("pool.send: no live subprocess — buffer + spawn-or-queue")

	// Not active. Ensure the session exists on disk (channels like Slack
	// pass a thread_ts as the session ID; the session is never created
	// via the UI flow).
	if err := p.ensureSession(ctx, sessionID, source, projectID); err != nil {
		return err
	}
	// Set label before buf.Append so concurrent disk writes don't clobber PendingInput.
	if role == "user" {
		p.setLabelIfEmpty(sessionID, text)
	}

	// Buffer the message and either spawn (slot free) or queue (pool full).
	buf, err := p.bufferFor(sessionID)
	if err != nil {
		return err
	}
	// Buffer the agent-facing text (sender line prepended, attachment block
	// appended) so the first drain after spawn carries both the identity of
	// the sender and any file references. Storage gets the un-augmented text
	// plus the structured atts/sender.
	//
	// The sender line has to go into the buffer rather than being added at
	// drain time: a buffer can accumulate messages from several people
	// before the subprocess exists, and drain concatenates them into one
	// prompt. Stamping at drain would label every one of them with whoever
	// happened to send last.
	if err := buf.Append(p.withTurnNote(sessionID, role, withSenderLine(augmentWithAttachments(store.PrependReplyQuote(text, reply), atts), sender, senderLevel))); err != nil {
		return err
	}
	delivered = true
	// Persist the user turn to conversation.jsonl immediately so a page
	// refresh while the session is buffered (queued or mid-spawn) still
	// shows the messages — they previously only lived in PendingInput.
	// We build a transient Store because no entry.store exists yet.
	if !turnPersisted {
		p.persistBufferedTurn(sessionID, agentName, role, source, text, atts, sender, postback, reply, userTurnID)
	}
	if role == "user" && !userMsgNotified {
		p.notifyUserMessage(sessionID, agentName, source, text, sender)
	}

	// A non-user turn (e.g. the one-time origin-context block channels
	// inject before the first user message) must NOT spawn the agent on
	// its own. It is now buffered; the user turn that follows will spawn
	// and Drain picks up both as one combined prompt. Spawning here would
	// run the agent against just the context — it would reply "I don't
	// see a request" and then reply again when the real message lands
	// (two replies for one prompt). Channels always send the user turn
	// right after, so the buffered context is never stranded.
	//
	// Crash-recovery notices (source "recover") are the exception: the
	// agent just died and no user turn is coming — the notice IS the
	// prompt, and delivering it is what brings the agent back. Without
	// this carve-out the notice sits buffered until a human happens to
	// message the session, and auto-restart never fires.
	if role != "user" && source != "recover" {
		return nil
	}

	return p.spawnOrQueue(ctx, sessionID, agentName, source)
}

// spawnOrQueue starts sessionID's agent on what is buffered when a slot
// is free, and queues it otherwise. Caller already buffered the message.
func (p *Pool) spawnOrQueue(ctx context.Context, sessionID, agentName, source string) error {
	key := sessionKey(sessionID, agentName)
	// A failover or return-home is moving the agent right now: a spawn
	// here could read agents.json before the switch lands and start on the
	// instance being left. The message stays buffered; whoever ends the
	// move (Resend, endFailingOver, the return's own send) delivers it.
	// Every one of them clears foActive before calling here.
	p.foMu.Lock()
	moving := p.foActive[key]
	p.foMu.Unlock()
	if moving {
		return nil
	}
	// The previous build is still finishing this session's turn: the
	// message stays buffered and is delivered here once that turn ends.
	if p.cfg.PredecessorHolds != nil && p.cfg.PredecessorHolds(sessionID) {
		p.waitForPredecessor(sessionID, agentName, source)
		return p.markStatus(sessionID, session.StatusQueued)
	}
	// Resolve the provider for this session so the slot check can enforce
	// the per-provider cap alongside the global one.
	pType, pName := p.providerForSession(sessionID, agentName)

	p.mu.Lock()
	// If this session is already mid-spawn, the in-flight spawn's Drain
	// will pick up the buffered message — nothing more to do here.
	if _, spawning := p.spawningKeys[key]; spawning {
		p.joinedSpawn[key] = source
		p.mu.Unlock()
		return nil
	}
	// A process came up meanwhile (a concurrent send spawned it after
	// this caller saw none): hand it the buffer rather than spawning a
	// second one over it, which would orphan the first.
	if e, ok := p.active[key]; ok {
		p.mu.Unlock()
		buf, err := p.bufferFor(sessionID)
		if err != nil || buf.Len() == 0 {
			return err
		}
		text, err := buf.Drain()
		if err != nil || text == "" {
			return err
		}
		if err := e.agent.Send(text); err != nil {
			_ = buf.Prepend(text)
			return err
		}
		return nil
	}
	// Spawn only when both the global and per-provider caps allow it;
	// otherwise queue. spawningKeys counted in so concurrent Sends can't
	// each see a free slot.
	if p.slotFreeLocked(pType, pName) {
		p.spawningKeys[key] = struct{}{}
		p.mu.Unlock()
		// Tell viewers at once: the spawn below (credentials, idle-server
		// yield, the process start) can take a while, and until its own
		// "spawning" lands the chat would show nothing at all.
		p.announceLifecycle(ctx, sessionID, agentName, "spawning", pType, pName)
		// Admitted: idle warm omp/opencode servers that will not serve
		// this spawn give their memory back first (before the free-RAM
		// check, which they would otherwise fail). Only here — a send that
		// is queued or joins a spawn in flight starts nothing.
		yieldIdleServers(sessionID, pType, pName)
		err := p.spawn(ctx, sessionID, agentName, source)
		p.endSpawn(key, sessionID, agentName)
		return err
	}
	// Full — queue the request (dedup: one slot per session+agent; the
	// buffer carries any extra messages) and update session status.
	already := false
	for _, q := range p.queue {
		if q.sessionID == sessionID && q.agentName == agentName {
			already = true
			break
		}
	}
	if !already {
		p.queue = append(p.queue, queueEntry{sessionID, agentName, time.Now()})
	}
	p.mu.Unlock()
	if !already {
		p.waitChanged()
	}
	p.announceLifecycle(ctx, sessionID, agentName, "queued", pType, pName)
	if p.cfg.PreemptIdle {
		p.preemptIdleSlot()
	}
	return p.markStatus(sessionID, session.StatusQueued)
}

// announceLifecycle publishes a lifecycle edge that has no process behind
// it yet (queued, about to spawn), so an open chat shows the state the
// moment the message is accepted instead of after the process is up.
// Never call it with p.mu held: the listener may read the pool.
func (p *Pool) announceLifecycle(ctx context.Context, sessionID, agentName, lifecycle, pType, pName string) {
	if p.cfg.OnLifecycle == nil {
		return
	}
	p.cfg.OnLifecycle(LifecycleEvent{
		SessionID:    sessionID,
		AgentName:    agentName,
		Lifecycle:    lifecycle,
		Ctx:          ctx,
		At:           time.Now().UTC(),
		ProviderType: pType,
		ProviderName: pName,
	})
}

// predecessorPoll is how often a held session checks whether the draining
// predecessor finished its turn. A var for tests.
var predecessorPoll = 2 * time.Second

// waitForPredecessor delivers sessionID's buffered messages once the
// draining predecessor no longer runs its turn. One waiter per session+agent;
// later messages join the buffer it will drain.
func (p *Pool) waitForPredecessor(sessionID, agentName, source string) {
	key := sessionKey(sessionID, agentName)
	p.mu.Lock()
	if p.predWait == nil {
		p.predWait = map[string]bool{}
	}
	if p.predWait[key] {
		p.mu.Unlock()
		return
	}
	p.predWait[key] = true
	p.mu.Unlock()
	log.Info().Str("component", "pool").Str("session", sessionID).Str("agent", agentName).
		Msg("pool: previous build still runs this session's turn — message held until it ends")
	go func() {
		defer func() {
			p.mu.Lock()
			delete(p.predWait, key)
			p.mu.Unlock()
		}()
		t := time.NewTicker(predecessorPoll)
		defer t.Stop()
		for p.cfg.PredecessorHolds(sessionID) {
			select {
			case <-p.stopCh:
				return
			case <-t.C:
			}
		}
		p.mu.Lock()
		delete(p.predWait, key)
		p.mu.Unlock()
		log.Info().Str("component", "pool").Str("session", sessionID).Str("agent", agentName).
			Msg("pool: previous build finished this session's turn — delivering held message")
		if err := p.spawnOrQueue(context.Background(), sessionID, agentName, source); err != nil {
			log.Warn().Err(err).Str("component", "pool").Str("session", sessionID).
				Msg("pool: delivering held message failed")
		}
	}()
}

// persistBufferedTurn writes one user/system message to the session's
// conversation.jsonl from outside an active runEntry. The buffered path
// (subprocess not yet alive) used to skip this, which made messages
// disappear from the UI after a page refresh — they only lived in
// meta.PendingInput, which the conversation view doesn't read.
func (p *Pool) persistBufferedTurn(sessionID, agentName, role, source, text string, atts []store.Attachment, sender *store.Sender, postback *store.Postback, reply *store.ReplyTo, turnID string) {
	sto := store.New(store.Options{
		Layout:    p.cfg.Layout,
		SessionID: sessionID,
		AgentName: agentName,
	})
	_ = sto.AppendUserTurnWithReply(role, source, text, atts, sender, postback, reply, turnID)
}

// preemptIdleSlot picks the longest-idle active entry (Lifecycle == Idle,
// oldest LastActive) and asynchronously Stops its agent so the slot is
// reclaimed for a queued session. Returns true if a victim was kicked.
//
// No-op when nothing matches: every active agent mid-turn, a spawn is
// already in flight (slot lands soon anyway), or the pool is closed.
// Caller must NOT hold p.mu. The Stop is best-effort and idempotent —
// concurrent preempts that pick the same victim simply double-call Stop.
//
// The victim keeps its CLI session ID on disk; its next inbound message
// triggers a respawn with --resume so the conversation continues.
func (p *Pool) preemptIdleSlot() bool {
	p.mu.Lock()
	if p.closed || len(p.spawningKeys) > 0 {
		p.mu.Unlock()
		return false
	}
	var victim *runEntry
	var oldest time.Time
	for _, e := range p.active {
		if e.state == nil || e.state.Lifecycle() != state.LifecycleIdle {
			continue
		}
		t := e.state.LastActive()
		if victim == nil || t.Before(oldest) {
			victim = e
			oldest = t
		}
	}
	// Register the Stop goroutine while still holding the lock that guards
	// p.closed. Adding after the unlock leaves a window for Stop() to close
	// the pool and reach wg.Wait() in between, and sync.WaitGroup forbids an
	// Add racing a Wait already blocked at zero.
	if victim != nil {
		p.wg.Add(1)
	}
	p.mu.Unlock()
	if victim == nil {
		return false
	}
	log.Debug().Str("session", victim.sessID).Str("agent", victim.agentNm).
		Msg("pool: preempting idle slot for queued session")
	go func() {
		defer p.wg.Done()
		victim.agent.NoteStopCause("preempted for a queued session")
		_ = victim.agent.Stop()
	}()
	return true
}

// ReleaseDone stops sessionID's processes whose work is over, so their
// slots and memory return to the pool now instead of after the idle TTL.
// A process mid-turn, mid-spawn, holding queued messages or waiting on a
// background task is left alone (Agent.StopIfDone). The session keeps its
// CLI session ID and resumes via --resume on its next message. Returns
// how many processes were stopped. Stop blocks, so call it off any lock.
func (p *Pool) ReleaseDone(sessionID, cause string) int {
	prefix := sessionID + "::"
	p.mu.Lock()
	var entries []*runEntry
	for k, e := range p.active {
		if _, spawning := p.spawningKeys[k]; spawning || !strings.HasPrefix(k, prefix) || e.agent == nil {
			continue
		}
		entries = append(entries, e)
	}
	p.mu.Unlock()
	n := 0
	for _, e := range entries {
		if e.agent.StopIfDone(cause) {
			n++
		}
	}
	if n > 0 {
		log.Info().Str("component", "pool").Str("session", sessionID).Int("stopped", n).Str("cause", cause).
			Msg("pool: released finished session")
	}
	return n
}

// machineSources are the Send sources no person stands behind: wick
// itself sends them (see drainRefused) or a crash recovery does. "team"
// is left out on purpose: a teammate's task is released per agent
// (StopAfterTeamTask), so an agent can keep its process warm for them.
var machineSources = map[string]bool{
	"subagent": true, "schedule": true, "watch": true, "agent": true,
	"agentctl": true, "cli": true, "workflow": true, "recover": true,
}

// MachineSource reports whether a Send source is one no person typed and
// no teammate asked for (StopAfterMachineTurn). "failover" re-sends a turn
// whatever started it, so send leaves the turn's mark as it was for it.
func MachineSource(source string) bool {
	return machineSources[source]
}

// afterTurn runs when a session's turn ends (working → idle). A turn only
// machine sources fed releases the process right away when
// StopAfterMachineTurn says so; a person's turn idles as usual, and a
// teammate's is left to the team path (StopAfterTeamTask).
func (p *Pool) afterTurn(sessionID, agentName string) {
	key := sessionKey(sessionID, agentName)
	p.mu.Lock()
	keep := p.keepTurn[key]
	delete(p.keepTurn, key)
	closed := p.closed
	p.mu.Unlock()
	if keep || closed || p.cfg.StopAfterMachineTurn == nil || !p.cfg.StopAfterMachineTurn() {
		return
	}
	go p.releaseWhenSettled(sessionID, "machine turn done")
}

// releaseWhenSettled retries ReleaseDone briefly: the lifecycle flips to
// idle a moment before the agent itself is between turns. It gives up
// once the session is gone, a person sends into it, or ~10s pass (a
// process that took more work or launched a background task stays).
func (p *Pool) releaseWhenSettled(sessionID, cause string) {
	prefix := sessionID + "::"
	for range 40 {
		p.mu.Lock()
		alive, keep := false, false
		for k := range p.active {
			if strings.HasPrefix(k, prefix) {
				alive = true
				keep = keep || p.keepTurn[k]
			}
		}
		closed := p.closed
		p.mu.Unlock()
		if !alive || keep || closed {
			return
		}
		if p.ReleaseDone(sessionID, cause) > 0 {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// spawn allocates a slot, builds an agent via the factory, drains the
// buffer into one combined input, and starts it. Caller must NOT hold
// p.mu (we acquire and release it ourselves so the spawn can take
// time without blocking other Send calls).
// composeSystemAddon assembles the free-text prompt appended after the
// named preset: the session's project default first, then the session's
// own addon.
//
// That order is deliberate — the project addon is shared context ("this
// repo uses X"), while the session addon is the specific instruction (a
// sub-agent role's prompt). The specific one comes last so it can refine
// the general one rather than being buried by it.
//
// Resolved per spawn rather than copied at session creation, so editing a
// project's default reaches existing sessions on their next respawn.
func composeSystemAddon(layout config.Layout, sess session.Session) string {
	parts := make([]string, 0, 2)
	if sess.Meta.ProjectID != "" {
		if proj, err := project.Load(layout, sess.Meta.ProjectID); err == nil {
			if v := strings.TrimSpace(proj.Meta.Defaults.SystemAddon); v != "" {
				parts = append(parts, v)
			}
		}
	}
	if v := strings.TrimSpace(sess.Meta.SystemAddon); v != "" {
		parts = append(parts, v)
	}
	return strings.Join(parts, "\n\n")
}

func (p *Pool) spawn(ctx context.Context, sessionID, agentName, source string) (retErr error) {
	// A failover re-send this spawn delivers. Taken first, so a spawn that
	// fails at any step consumes it: the next message must not inherit the
	// run. startErr is a failure reported in-band (failSpawn, nil return).
	// providerFault tells the provider failing to build or start apart from
	// the pool, the session or the host failing around it: only the former
	// says anything about the target instance.
	resend := p.takeResend(sessionKey(sessionID, agentName))
	var startErr error
	providerFault := false
	if resend.msgKey != "" {
		defer func() {
			if cause := errors.Join(retErr, startErr); cause != nil {
				p.resendSpawnFailed(sessionID, agentName, resend, cause, providerFault)
			}
		}()
	}
	// Whose turn caused this process to exist. Baked into the MCP credential
	// below, and remembered on the entry so a later message from someone else
	// can be told apart.
	var callerUserID string
	if p.cfg.CallerUserID != nil {
		callerUserID = p.cfg.CallerUserID(ctx)
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return errors.New("pool closed")
	}
	p.mu.Unlock()
	sess, err := session.Load(p.cfg.Layout, sessionID)
	if err != nil {
		return err
	}
	// Ensure the agent entry exists in agents.json before reading it.
	// Channels like Slack auto-create sessions without going through the
	// UI flow that would call AddAgent, so agents.json stays [] and
	// CLISessionID is never written — breaking --resume on respawn.
	// An entry that exists but names NO provider needs the same treatment as
	// a missing one. Without this, a blank provider fell straight through to
	// factory.go's per-type default, silently landing the spawn on claude no
	// matter what the project asked for — and there was no way to tell that
	// from a deliberate choice.
	hasEntry := false
	blankProvider := false
	for _, a := range sess.Agents {
		if a.Name == agentName {
			hasEntry = true
			blankProvider = strings.TrimSpace(a.Provider) == ""
			break
		}
	}
	if !hasEntry || blankProvider {
		// Provider precedence: the session's project default → the global
		// default → (empty →) the per-type claude default in factory.go.
		// Channels create sessions without going through the UI's AddAgent,
		// so this is the only place a channel spawn picks up the project's
		// configured provider.
		//
		// Deliberately NOT parent-aware. A sub-agent's provider is resolved by
		// the delegation service before its entry is written (see
		// delegation.resolveChildTarget), so a child never arrives here with a
		// blank one; adding a second, subtly different chain here would be two
		// places to keep in step for a case that cannot happen.
		//
		// The project's model travels WITH its provider — a pin belongs to
		// the instance it was chosen on, so taking one without the other
		// resolves against the wrong model registry. The global default
		// contributes no model (it is a bare instance key).
		prov := p.cfg.DefaultProvider
		provModel := ""
		// A pin written before this agent name existed (session_init pins
		// before the first send, and channels and workflow nodes spawn
		// under different names) carries over to the new entry.
		pinned := false
		if !hasEntry {
			for _, a := range sess.Agents {
				if a.Pinned && strings.TrimSpace(a.Provider) != "" {
					prov, provModel, pinned = a.Provider, a.ModelID, true
					break
				}
			}
		}
		if !pinned && sess.Meta.ProjectID != "" {
			if proj, perr := project.Load(p.cfg.Layout, sess.Meta.ProjectID); perr == nil && proj.Meta.Defaults.Provider != "" {
				prov = proj.Meta.Defaults.Provider
				provModel = proj.Meta.Defaults.Model
			}
		}
		if hasEntry {
			// Repair in place: AddAgent refuses a duplicate name, and the
			// entry carries a resume id we must not discard.
			if err := session.SetAgentProvider(p.cfg.Layout, sessionID, agentName, prov); err != nil {
				return err
			}
		} else if err := session.AddAgent(p.cfg.Layout, sessionID, agentName, prov); err != nil {
			return err
		}
		// Only write the inherited pin when the entry has none of its own:
		// a session already pinned to a model keeps it, and an empty
		// provModel must not blank an existing pin.
		if provModel != "" {
			if err := session.SetModelIDIfEmpty(p.cfg.Layout, sessionID, agentName, provModel); err != nil {
				return err
			}
		}
		if pinned {
			if err := session.SetPinned(p.cfg.Layout, sessionID, agentName, true); err != nil {
				return err
			}
		}
		sess, err = session.Load(p.cfg.Layout, sessionID)
		if err != nil {
			return err
		}
		if !hasEntry && p.cfg.OnAgentAdded != nil {
			p.cfg.OnAgentAdded(sessionID)
		}
	}
	resumeID := ""
	maxTurns := 0
	thinkingTokens := ""
	effort := ""
	modelID := ""
	pinnedModel := ""
	pType := ""
	pName := ""
	for _, a := range sess.Agents {
		if a.Name == agentName {
			resumeID = a.CLISessionID
			maxTurns = a.MaxTurns
			thinkingTokens = a.ThinkingTokens
			effort = a.Effort
			modelID = a.ModelID
			pinnedModel = a.ModelID
			// A pin only means anything on the instance it was chosen on.
			// wick's ids are opaque ("m_…", or "<entry>@<vendorModel>") and a
			// CLI given one dies on `--model m_…`. This happens when a pin
			// outlives its instance — a session switched away from wick, or a
			// child that inherited its parent's wick pin before being
			// repointed. Dropped rather than carried, so the target resolves
			// its own default instead of failing to spawn.
			if dropForeignModelPin(a.Provider, modelID) {
				log.Warn().
					Str("session", sessionID).
					Str("provider", a.Provider).
					Str("model", modelID).
					Msg("agents.spawn: dropping a wick model pin that does not belong to this provider")
				modelID = ""
			}
			// Provider field is stored as "type/name" (e.g. "claude/work").
			// Fall back to bare type when no slash present.
			if idx := strings.Index(a.Provider, "/"); idx >= 0 {
				pType = a.Provider[:idx]
				pName = a.Provider[idx+1:]
			} else {
				pType = a.Provider
				pName = a.Provider
			}
			break
		}
	}

	cwd, err := p.resolveCwd(sess)
	if err != nil {
		return err
	}

	br, err := p.cfg.Factory.Build(FactoryOptions{
		CallerUserID:    callerUserID,
		SessionID:       sessionID,
		AgentName:       agentName,
		ProviderType:    pType,
		ProviderName:    pName,
		Workspace:       cwd,
		ResumeID:        resumeID,
		IdleTimeout:     p.cfg.IdleTimeout,
		KillAfterIdle:   p.cfg.KillAfterIdle,
		TurnIdleTimeout: p.cfg.TurnIdleTimeout,
		PresetName:      sess.Meta.Preset,
		SystemAddon:     composeSystemAddon(p.cfg.Layout, sess),
		Origin:          string(sess.Meta.Origin),
		IsSubAgent:      sess.Meta.ParentSessionID != "",
		Title:           sess.Meta.Label,
		TitleCustom:     sess.Meta.TitleCustom,
		MaxTurns:        maxTurns,
		ThinkingTokens:  thinkingTokens,
		Effort:          p.requestedEffort(ctx, sessionID, effort),
		ModelID:         modelID,
		OnFailover:      failoverHook(sess.Meta, p.decideFailover),
		FailoverMsgKey:  resend.msgKey,
		OnTurnOK: func(sentAt time.Time) {
			// Runs on its own goroutine and writes agents.json: join p.wg
			// (under the lock Stop sets p.closed under) so Stop waits for it.
			p.mu.Lock()
			if p.closed {
				p.mu.Unlock()
				return
			}
			p.wg.Add(1)
			p.mu.Unlock()
			defer p.wg.Done()
			p.turnOK(sessionID, agentName, pType+"/"+pName, sentAt)
		},
	})
	if err != nil {
		providerFault = true
		return err
	}
	a, st, sto := br.Agent, br.State, br.Store
	// Wire OnExit so the pool reclaims the slot.
	key := sessionKey(sessionID, agentName)
	entry := &runEntry{
		agent:       a,
		state:       st,
		store:       sto,
		sessID:      sessionID,
		agentNm:     agentName,
		cwd:         cwd,
		ctx:         ctx,
		provType:    pType,
		provName:    pName,
		pinnedModel: pinnedModel,
		effort:      effort,
		// Remember who this process speaks for, and with which credential,
		// so a later message from a DIFFERENT user can be detected (the MCP
		// identity is fixed in the argv) and so the credential dies with the
		// process instead of idling until its TTL.
		callerUserID: callerUserID,
		runAsUserID:  runAsIdentity(br.RunAsUserID, callerUserID, sess.Meta.UserID),
		mcpToken:     br.MCPToken,
	}
	// Spawn-local logger derived from the same ctx — consumers in the
	// rest of this function reuse it without redoing the With() chain.
	l := log.Ctx(ctx).With().
		Str("component", "pool").
		Str("session", sessionID).
		Str("agent", agentName).
		Logger()
	// Wire the state machine's lifecycle hook into the pool's
	// OnLifecycle callback so working↔idle transitions reach SSE the
	// same path as spawning/killed. BE becomes the source of truth;
	// the FE just listens to "lifecycle" events.
	st.SetLifecycleHook(func(from, to state.Lifecycle) {
		if p.cfg.OnLifecycle != nil {
			p.cfg.OnLifecycle(LifecycleEvent{
				SessionID:    sessionID,
				AgentName:    agentName,
				Lifecycle:    to.String(),
				Ctx:          ctx,
				PID:          a.PID(),
				At:           time.Now().UTC(),
				ProviderType: pType,
				ProviderName: pName,
			})
		}
		if from == state.LifecycleWorking && to == state.LifecycleIdle {
			p.afterTurn(sessionID, agentName)
		}
	})
	// Every spawn drains the session's buffer, so the buffer must exist for
	// every spawn — not only for sessions that entered through send().
	//
	// A bare p.buffers lookup here left entry.buffer nil for any session
	// that reached the queue WITHOUT a send: a leader woken by a
	// delegation result, a preempt-requeue. The nil then panicked in
	// Drain, and because queue grants spawn on a bare goroutine
	// (tryGrantQueue), that single nil took the whole process down.
	// Observed in the wild. bufferFor lazy-creates and, crucially, reads
	// any PendingInput persisted on disk — exactly what a wake-path spawn
	// should drain.
	buf, err := p.bufferFor(sessionID)
	if err != nil {
		return err
	}

	p.mu.Lock()
	if p.closed {
		// Stop raced ahead of us — bail before publishing the entry,
		// otherwise its later idle exit would call wg.Add after Stop's
		// wg.Wait has returned.
		p.mu.Unlock()
		return errors.New("pool closed")
	}
	entry.buffer = buf
	p.active[key] = entry
	p.mu.Unlock()

	// Drain the buffer into one combined input — design §5.1.1.
	combined, err := entry.buffer.Drain()
	if err != nil {
		return err
	}
	// Published and drained, not started: a message sent from here on is
	// endSpawn's to deliver (test seam).
	p.failoverStage("spawn-drained")

	if err := p.markStatus(sessionID, session.StatusRunning); err != nil {
		return err
	}
	st.MarkSpawning()
	l.Debug().
		Int("first_input_len", len(combined)).
		Msg("pool.spawn: starting subprocess")
	if err := a.Start(ctx); err != nil {
		l.Error().
			Err(err).
			Msg("pool.spawn: Start failed")
		// Return nil: the failure is now surfaced in-band (persisted system
		// error turn + broadcast Error/Done, and channels get it via the event
		// dispatch) exactly like a runtime error. Bubbling it as a Send error
		// too would make /send return 500 and pop a toast — a double report the
		// caller should not see. The Send "succeeds"; the session is already
		// back to idle.
		startErr = err
		providerFault = true
		p.failSpawn(ctx, key, sessionID, agentName, pType, pName, st, sto, err)
		return nil
	}
	l.Debug().
		Int("pid", a.PID()).
		Msg("pool.spawn: subprocess started")
	// Persist active agent so /api/sessions/{id}/meta returns it even
	// after the subprocess exits (idle session still shows provider label).
	label := pType
	if pName != "" && pName != pType {
		label = pName + " " + pType
	}
	if label == "" {
		label = agentName
	}
	_ = session.SetActiveAgent(p.cfg.Layout, sessionID, label)
	// Spawn metadata (pid + first user message) is only knowable here:
	// pid arrives from a.Start, first message from the buffer drain.
	if br.OnStarted != nil {
		br.OnStarted(SpawnStartMeta{
			PID:              a.PID(),
			Binary:           a.Binary(),
			Argv:             a.Argv(),
			Env:              a.Env(),
			FirstUserMessage: combined,
		})
	}
	if p.cfg.OnLifecycle != nil {
		p.cfg.OnLifecycle(LifecycleEvent{
			SessionID:    sessionID,
			AgentName:    agentName,
			Lifecycle:    "spawning",
			Ctx:          ctx,
			PID:          a.PID(),
			At:           time.Now().UTC(),
			ProviderType: pType,
			ProviderName: pName,
		})
	}
	if combined != "" {
		// User turns were already persisted to conversation.jsonl by
		// persistBufferedTurn on each Send; combined is just the CLI input.
		if err := a.Send(combined); err != nil {
			// Respawn-per-turn providers (codex, opencode, omp) defer the
			// real spawn to this first Send, so a refused spawn — binary
			// missing, no model — lands here, not at Start. Same teardown
			// and inline report as a failed Start; without it the session
			// sat "running" with no process and the error only reached the
			// HTTP caller, which the new-session composer swallowed.
			l.Error().Err(err).Msg("pool.spawn: first send failed")
			startErr = err
			providerFault = true
			p.failSpawn(ctx, key, sessionID, agentName, pType, pName, st, sto, err)
			return nil
		}
	}
	return nil
}

// failSpawn tears down a spawn that never produced a working process and
// reports why, inline. A failed start leaves the state machine at Spawning
// and the session marked Running: flip to Killed (broadcasts the
// lifecycle), revert status, release the slot, and let the queue move on.
// The failure becomes a system error turn (persisted + live via
// OnSpawnError) so it reads in the conversation instead of only as a
// request-level error.
func (p *Pool) failSpawn(ctx context.Context, key, sessionID, agentName, pType, pName string, st *state.Machine, sto *store.Store, err error) {
	label := pType
	if pName != "" && pName != pType {
		label = pName + " " + pType
	}
	if label == "" {
		label = agentName
	}
	msg := "Failed to start " + label + ": " + err.Error()
	if sto != nil {
		if perr := sto.AppendErrorTurn(msg); perr != nil {
			log.Ctx(ctx).Warn().Err(perr).Str("session", sessionID).Msg("pool.spawn: persist spawn-error turn failed")
		}
	}
	p.mu.Lock()
	if st != nil {
		st.MarkKilled()
	}
	p.mu.Unlock()
	_ = p.markStatus(sessionID, session.StatusIdle)
	p.releaseSlot(key)
	if p.cfg.OnSpawnError != nil {
		p.cfg.OnSpawnError(SpawnErrorEvent{
			SessionID:    sessionID,
			AgentName:    agentName,
			Ctx:          ctx,
			Message:      msg,
			Err:          err,
			ProviderType: pType,
			ProviderName: pName,
		})
	}
	p.tryGrantQueue()
}

// onAgentExit is the hook the factory wires for us. The pool marks
// the session idle, releases the slot, and tries to grant the slot to
// the next queued session.
//
// Order matters: markStatus must run BEFORE releaseSlot so that any
// caller observing Active==0 also sees the on-disk Status=idle. With
// the reverse order, a fast Send-after-Active==0 races the trailing
// meta.json write and can collide with its own meta writes on Windows
// (os.Rename to the same target from two goroutines).
//
// The whole body runs under p.wg so Stop() can wait for any tail
// work to finish before tearing down.
// mcpRevokeGrace is how long a dead spawn's MCP credential stays valid after
// its process is gone. Long enough to cover a call already in flight and a
// client reconnecting across a handover; far short of the token's own TTL.
const mcpRevokeGrace = 90 * time.Second

func (p *Pool) onAgentExit(sessionID, agentName string) {
	key := sessionKey(sessionID, agentName)
	p.mu.Lock()
	// Join p.wg only while the pool is open. An exit can fire at any moment,
	// including after Stop() has begun waiting, and sync.WaitGroup forbids an
	// Add that races a Wait already blocked at zero. Reading p.closed under
	// the same lock Stop() sets it under makes the two mutually exclusive:
	// either we register before Stop() looks, or we see it closed and stay
	// out. Staying out loses nothing — the body below still runs to release
	// the slot, and Stop() waits for that through its p.active poll rather
	// than through wg.
	if !p.closed {
		p.wg.Add(1)
		defer p.wg.Done()
	}
	entry, ok := p.active[key]
	if ok && entry.state != nil {
		// MarkKilled flips the state machine → its lifecycle hook
		// broadcasts the killed transition to SSE. Pool no longer
		// emits a duplicate OnLifecycle("killed") below to avoid the
		// FE receiving two killed events per exit.
		entry.state.MarkKilled()
	}
	p.mu.Unlock()
	// Recover the spawn-time ctx (carries request_id from the
	// originating HTTP middleware). Fall back to Background when the
	// entry was already released by a racing caller — rare and harmless,
	// the log line just won't have request_id.
	ctx := context.Background()
	if ok {
		ctx = entry.ctx
	}
	l := log.Ctx(ctx).With().
		Str("component", "pool").
		Str("session", sessionID).
		Str("agent", agentName).
		Logger()
	l.Debug().Msg("pool.exit: subprocess exited — releasing slot")
	// Revoke the dead spawn's per-session MCP credential rather than letting
	// it live out its TTL — but not this instant. "The subprocess exited" is
	// not the same as "nothing is using this token": a tool call can be in
	// flight on the loopback MCP server as the process goes, and a client
	// reconnecting across a handover presents the credential it was given at
	// spawn. Revoking on the exit itself turned both into `401 token
	// expired` mid-conversation, which reads as the agent losing its tools
	// for no reason anyone can see.
	//
	// The grace costs nothing real: a new spawn mints its own token, so this
	// one is not reused, and it still dies long before its 12h TTL.
	if ok && entry != nil && entry.mcpToken != "" && p.cfg.RevokeMCPToken != nil {
		tok := entry.mcpToken
		revoke := p.cfg.RevokeMCPToken
		time.AfterFunc(mcpRevokeGrace, func() { revoke(tok) })
		l.Debug().Dur("in", mcpRevokeGrace).Msg("pool.exit: per-session MCP token scheduled for revocation")
	}
	_ = p.markStatus(sessionID, session.StatusIdle)
	p.releaseSlot(key)
	p.tryGrantQueue()
}

// notifyLifecycle re-fires the OnLifecycle hook with the entry's current
// lifecycle. Used to nudge SSE (pool_stats rebuild) when something the
// state machine doesn't emit changes — e.g. a message queued onto a busy
// RespawnQueue agent. No-op when no hook or no state.
func (p *Pool) notifyLifecycle(ctx context.Context, entry *runEntry, sessionID, agentName string) {
	if p.cfg.OnLifecycle == nil || entry == nil || entry.state == nil {
		return
	}
	p.cfg.OnLifecycle(LifecycleEvent{
		SessionID:    sessionID,
		AgentName:    agentName,
		Lifecycle:    entry.state.Lifecycle().String(),
		Ctx:          ctx,
		PID:          entry.agent.PID(),
		At:           time.Now().UTC(),
		ProviderType: entry.provType,
		ProviderName: entry.provName,
	})
}

// notifyUserMessage fires the OnUserMessage hook so the SSE layer can push
// an injected user turn to connected web viewers. Skips web-sourced turns
// ("ui"): the composer already renders those optimistically, so echoing one
// back would double it. No-op when no hook or empty text.
func (p *Pool) notifyUserMessage(sessionID, agentName, source, text string, sender *store.Sender) {
	if p.cfg.OnUserMessage == nil {
		return
	}
	if source == "ui" || strings.TrimSpace(text) == "" {
		return
	}
	p.cfg.OnUserMessage(UserMessageEvent{
		SessionID: sessionID,
		AgentName: agentName,
		Source:    source,
		Text:      text,
		Sender:    sender,
	})
}

func (p *Pool) releaseSlot(key string) {
	p.mu.Lock()
	if e, ok := p.active[key]; ok {
		p.dropBufferLocked(e.sessID)
	}
	delete(p.active, key)
	p.mu.Unlock()
}

// releaseSlotIf is releaseSlot only while key's entry still holds agent:
// a caller holding a stale entry must not evict the process that
// replaced it.
func (p *Pool) releaseSlotIf(key string, agent *provider.Agent) {
	p.mu.Lock()
	if e, ok := p.active[key]; ok && e.agent == agent {
		p.dropBufferLocked(e.sessID)
		delete(p.active, key)
	}
	p.mu.Unlock()
}

// slotFreeLocked reports whether a new spawn for the given provider may
// proceed under both the global cap and that provider's per-instance cap.
// Caller MUST hold p.mu. spawningKeys count in so concurrent Sends can't
// each see a free slot. pType/pName "" skips the per-provider check
// (callers that don't know the provider yet — rare).
//
// Per-provider cap comes from provider.Find(type,name).MaxConcurrent;
// 0 = unlimited (the instance follows only the global cap).
func (p *Pool) slotFreeLocked(pType, pName string) bool {
	// A free slot says nothing about whether the machine can host what
	// would fill it: the caps count processes, this counts bytes. Checked
	// here rather than at the two call sites so a memory refusal queues
	// through exactly the same path as a slot refusal.
	if !p.memoryAdmitsNow() {
		return false
	}
	// Remaining != 0 means free: a positive count, or -1 for unlimited.
	if pType == "" {
		// Provider unknown — gate on the global cap only.
		return p.capacityLocked().Remaining != 0
	}
	return p.providerCapacityLocked(pType, pName).Remaining != 0
}

// providerForSession reads the session's agents.json and returns the
// resolved provider type/name for the agent. Empty strings when the
// session or agent can't be loaded — callers treat that as "global cap
// only". Mirrors the parse in spawn().
func (p *Pool) providerForSession(sessionID, agentName string) (pType, pName string) {
	sess, err := session.Load(p.cfg.Layout, sessionID)
	if err != nil {
		return "", ""
	}
	for _, a := range sess.Agents {
		if a.Name != agentName {
			continue
		}
		if idx := strings.Index(a.Provider, "/"); idx >= 0 {
			return a.Provider[:idx], a.Provider[idx+1:]
		}
		return a.Provider, a.Provider
	}
	return "", ""
}

// providerMaxConcurrent looks up the per-instance MaxConcurrent for a
// provider. Returns 0 (unlimited) when the instance can't be resolved.
func providerMaxConcurrent(pType, pName string) int {
	ins, err := provider.Find(provider.Type(pType), pName)
	if err != nil {
		return 0
	}
	return ins.MaxConcurrent
}

// tryGrantQueue pops the head of the queue and spawns it if a slot is
// free. Runs every time a slot is released. Skips work entirely if the
// pool is closed — Stop() relies on this so no fresh spawns sneak past
// the shutdown barrier.
func (p *Pool) tryGrantQueue() {
	p.mu.Lock()
	if p.closed || len(p.queue) == 0 {
		p.mu.Unlock()
		return
	}
	// Find the first queued entry whose provider still has a free slot
	// (global + per-provider). A head-of-line entry blocked by its
	// provider cap shouldn't starve a different provider behind it.
	idx := -1
	var qType, qName string
	for i, q := range p.queue {
		pType, pName := p.providerForSession(q.sessionID, q.agentName)
		if p.slotFreeLocked(pType, pName) {
			idx, qType, qName = i, pType, pName
			break
		}
	}
	if idx < 0 {
		p.mu.Unlock()
		return
	}
	q := p.queue[idx]
	p.queue = append(p.queue[:idx], p.queue[idx+1:]...)
	key := sessionKey(q.sessionID, q.agentName)
	p.spawningKeys[key] = struct{}{}
	p.wg.Add(1)
	p.mu.Unlock()
	p.waitChanged()
	// Background spawn — don't block whoever fired the exit hook.
	go func() {
		defer p.wg.Done()
		// The entry actually granted: idle warm servers that will not
		// serve it go first (as on the direct Send path).
		yieldIdleServers(q.sessionID, qType, qName)
		_ = p.spawn(context.Background(), q.sessionID, q.agentName, "queue")
		p.endSpawn(key, q.sessionID, q.agentName)
	}()
}

// endSpawn ends key's spawn and hands the process whatever was buffered
// after its drain. spawn drains once, right after publishing the entry,
// but stays "spawning" until Start returns; a message sent in between is
// buffered by a sender that sees the spawn in flight and leaves it to
// that drain, which already happened. Checked after spawningKeys is
// cleared, so every such message is in the buffer by then, and a later
// sender sees no spawn and delivers its own.
//
// A process that dies before Start returns has its exit handled while the
// spawn is still in flight, so the entry is gone by now. A send that
// joined the spawn meanwhile (a crash-recovery restart, a user turn) would
// then wait in the buffer for a drain that never comes; it gets its own
// spawn here instead.
func (p *Pool) endSpawn(key, sessionID, agentName string) {
	p.mu.Lock()
	delete(p.spawningKeys, key)
	joined, rejoin := p.joinedSpawn[key]
	delete(p.joinedSpawn, key)
	e, alive := p.active[key]
	closed := p.closed
	p.mu.Unlock()
	if !alive {
		if rejoin && !closed {
			if buf, err := p.bufferFor(sessionID); err == nil && buf.Len() > 0 {
				_ = p.spawnOrQueue(context.Background(), sessionID, agentName, joined)
			}
		}
		return
	}
	buf, err := p.bufferFor(sessionID)
	if err != nil || buf.Len() == 0 {
		return
	}
	if text, err := buf.Drain(); err == nil && text != "" {
		if err := e.agent.Send(text); err != nil {
			// Gone meanwhile: the next send or spawn drains it.
			_ = buf.Prepend(text)
		}
	}
}

// dropBufferLocked forgets sessionID's buffer when it is empty. One that
// still holds messages stays: they were sent meanwhile (held during a
// failover or a return, or buffered for a spawn) and the next spawn
// drains them from memory — re-reading PendingInput from meta.json is
// not safe, as another meta writer may have rewritten it since. Caller
// holds p.mu.
func (p *Pool) dropBufferLocked(sessionID string) {
	if b, ok := p.buffers[sessionID]; ok && b.retireIfEmpty() {
		delete(p.buffers, sessionID)
	}
}

// reviveBuffer is a retired buffer's way back: the session's live buffer
// when there is one, else old itself, registered again.
func (p *Pool) reviveBuffer(sessionID string, old *Buffer) *Buffer {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cur, ok := p.buffers[sessionID]; ok {
		return cur
	}
	old.mu.Lock()
	old.retired = false
	old.mu.Unlock()
	p.buffers[sessionID] = old
	return old
}

// bufferFor returns or lazy-creates the per-session Buffer.
func (p *Pool) bufferFor(sessionID string) (*Buffer, error) {
	p.mu.Lock()
	if b, ok := p.buffers[sessionID]; ok {
		p.mu.Unlock()
		return b, nil
	}
	p.mu.Unlock()
	buf, err := NewBuffer(p.cfg.Layout, sessionID)
	if err != nil {
		return nil, err
	}
	buf.revive = func(old *Buffer) *Buffer { return p.reviveBuffer(sessionID, old) }
	p.mu.Lock()
	if existing, ok := p.buffers[sessionID]; ok {
		// Race: another caller created one. Use theirs.
		p.mu.Unlock()
		return existing, nil
	}
	p.buffers[sessionID] = buf
	p.mu.Unlock()
	return buf, nil
}

// ensureSession creates the session directory + meta.json when the session
// does not yet exist. Called by Send for channels (e.g. Slack) that supply
// their own session ID (thread_ts) without going through the UI create flow.
// Concurrent calls for the same ID are safe — session.Create returns a
// benign "already exists" error that we suppress.

// SetMaxTurns persists the per-spawn turn cap on the session's agent
// entry (creating it if missing) so the next spawn passes --max-turns.
func (p *Pool) SetMaxTurns(sessionID, agentName string, maxTurns int) error {
	return session.SetMaxTurns(p.cfg.Layout, sessionID, agentName, maxTurns)
}

// SetEffort persists the picked reasoning effort on the agent entry. The
// running process keeps its effort until its turn ends; the next message
// respawns it with the new one (maybeFollowDefault), so no turn is cut.
func (p *Pool) SetEffort(sessionID, agentName, v string) error {
	return session.SetEffort(p.cfg.Layout, sessionID, agentName, v)
}

// requestedEffort is the effort a spawn asks for: the session's own pick,
// else the default its Team agent or project sets (provider.EffortInherited).
func (p *Pool) requestedEffort(ctx context.Context, sessionID, picked string) string {
	if picked != "" || provider.EffortInherited == nil {
		return picked
	}
	if e, ok := provider.EffortInherited(ctx, sessionID); ok {
		return e
	}
	return ""
}

// SetThinkingTokens persists the resolved MAX_THINKING_TOKENS env value on
// the session's agent entry (creating it if missing) so the next spawn
// applies it. Empty = unset (provider default); "0" = disabled; "<n>" =
// token budget.
func (p *Pool) SetThinkingTokens(sessionID, agentName, v string) error {
	return session.SetThinkingTokens(p.cfg.Layout, sessionID, agentName, v)
}

// SetNodeProvider repoints the session's agent entry at a workflow agent
// node's provider ("type/name") and model, so the next spawn resolves
// them; an agent a failover moved off that provider stays on its
// stand-in (session.SetNodeProvider). No-op when the entry does not
// exist — create it first (SetMaxTurns does).
func (p *Pool) SetNodeProvider(sessionID, agentName, providerKey, modelID string) error {
	return session.SetNodeProvider(p.cfg.Layout, sessionID, agentName, providerKey, modelID)
}

// PinSession pins sessionID's primary agent to providerKey + modelID
// (provider.PinSession): the agent's default no longer moves it until
// the pin is cleared. Takes effect at the next spawn.
func (p *Pool) PinSession(ctx context.Context, sessionID, providerKey, modelID string) (provider.PinResult, error) {
	return provider.PinSession(ctx, p.cfg.Layout, sessionID, "", providerKey, modelID, provider.SwitchOptions{Source: "workflow"})
}

// SetModelID pins a model id on the session's agent entry (creating it if
// missing) so the next spawn runs that model. Empty = unset (the
// provider's own default). Used by a workflow agent node with a model.
func (p *Pool) SetModelID(sessionID, agentName, modelID string) error {
	return session.SetModelID(p.cfg.Layout, sessionID, agentName, modelID)
}

// EnsureSession is the public wrapper for ensureSession. Workflow's
// session_init executor calls this to materialize the registry entry +
// sidebar row up-front, before any agent node actually dispatches a
// message. Idempotent — a second call for the same sessionID is a
// no-op (or backfills project binding).
func (p *Pool) EnsureSession(ctx context.Context, sessionID, source, projectID string) error {
	return p.ensureSession(ctx, sessionID, source, projectID)
}

// EnsureSessionOwner records userID against an existing session: it stamps
// UserID when the session has no owner yet, and adds them to Participants
// either way. No-op when the session does not exist.
//
// Owner is first-writer-wins — a later sender never takes the session over,
// because UserID decides whose identity a spawn runs as and handing that to
// whoever spoke last would silently move the whole conversation's access.
// Participants is additive instead: a Slack thread is genuinely multi-user,
// and someone who replied into it should find it under their own "Yours"
// without owning it.
//
// The OnSessionMeta callback at the end is load-bearing, not cosmetic. This
// writes to DISK, but the per-spawn MCP credential is minted from the IN-MEMORY
// registry (see SessionMCPToken). Without the refresh the registry keeps
// serving a session with no owner, so every later spawn falls back to the
// shared internal token and the agent runs as the synthetic admin — even though
// the owner was recorded correctly. That was the "wick_me says
// wick-agent-internal" bug, and it survived retries precisely because the disk
// was right and only the cache was wrong.
func (p *Pool) EnsureSessionOwner(ctx context.Context, sessionID, userID string) {
	if sessionID == "" || userID == "" {
		return
	}
	sess, err := session.Load(p.cfg.Layout, sessionID)
	if err != nil {
		return
	}
	changed := false
	if sess.Meta.UserID == "" {
		sess.Meta.UserID = userID
		changed = true
	}
	if sess.Meta.AddParticipant(userID) {
		changed = true
	}
	if !changed {
		return
	}
	if err := session.SaveMeta(p.cfg.Layout, sessionID, sess.Meta); err != nil {
		log.Warn().Err(err).
			Str("session", sessionID).
			Str("user_id", userID).
			Msg("pool: failed to persist session owner")
		return
	}
	if p.cfg.OnSessionMeta != nil {
		p.cfg.OnSessionMeta(sessionID)
	}
}

func (p *Pool) ensureSession(ctx context.Context, sessionID, source, projectID string) error {
	existing, err := session.Load(p.cfg.Layout, sessionID)
	if err == nil {
		// Backfill project only before a conversation exists; moving the
		// cwd after would orphan the resumable session (claude is per-cwd).
		if projectID != "" && existing.Meta.ProjectID == "" && !sessionHasCLISession(existing) {
			if swErr := session.SetProject(ctx, p.cfg.Layout, sessionID, projectID); swErr != nil {
				log.Warn().Str("session", sessionID).Str("project", projectID).Err(swErr).Msg("pool: backfill project failed")
			} else if updated, ldErr := session.Load(p.cfg.Layout, sessionID); ldErr == nil {
				if p.cfg.OnSessionCreated != nil {
					p.cfg.OnSessionCreated(updated)
				}
			}
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Stamp the caller as owner AT CREATE, not after.
	//
	// A channel resolves the sender before dispatching, but its
	// EnsureSessionOwner call cannot help on the first message of a new
	// thread: the session does not exist on disk yet, so that call no-ops
	// and the owner only lands from the SECOND message on — whoever sent
	// it. Meanwhile the first spawn (below, same Send) mints its MCP
	// credential from an ownerless session and falls back to the shared
	// internal token, i.e. the synthetic admin, for the whole life of that
	// process. Creating with the owner already set closes both.
	var ownerUserID string
	if p.cfg.CallerUserID != nil {
		ownerUserID = p.cfg.CallerUserID(ctx)
	}
	var tokenID, tokenName string
	if p.cfg.CallerToken != nil {
		tokenID, tokenName = p.cfg.CallerToken(ctx)
	}
	sess, cerr := session.Create(ctx, p.cfg.Layout, session.CreateOptions{
		ID:        sessionID,
		Origin:    session.Origin(source),
		ProjectID: projectID,
		UserID:    ownerUserID,
		TokenID:   tokenID,
		TokenName: tokenName,
	})
	// Suppress "already exists" — a concurrent call may have won the race.
	if cerr != nil && !errors.Is(cerr, os.ErrExist) {
		if cerr.Error() != fmt.Sprintf("session %q already exists", sessionID) {
			return cerr
		}
		return nil // race: other caller created it, that's fine
	}
	if v, ok := p.pendingBindings.LoadAndDelete(sessionID); ok {
		p.SetThreadBinding(sessionID, v.(agentchannels.ThreadBinding))
	}
	if p.cfg.OnSessionCreated != nil {
		p.cfg.OnSessionCreated(sess)
	}
	return nil
}

// resolveCwd determines the spawn cwd for a session. The fallback
// chain (agents-design.md §0.2 D4):
//
//  1. session.Meta.ProjectID — explicit binding
//  2. <BaseDir>/sessions/<id>/cwd/ — per-session temp dir
//
// A project is never mandatory at session create; unbound sessions get
// a stable per-session cwd. For a bound project the returned path is the
// project's resolved cwd (managed `files/` or custom path). The pool
// MkdirAll's managed paths so the spawn never fails on a missing
// directory; custom paths are assumed to exist (validated at project
// create time).
func (p *Pool) resolveCwd(sess session.Session) (string, error) {
	id := sess.Meta.ProjectID
	if id != "" && project.Exists(p.cfg.Layout, id) {
		path, err := project.ResolvePath(p.cfg.Layout, id)
		if err != nil {
			return "", fmt.Errorf("resolve project %q: %w", id, err)
		}
		if err := os.MkdirAll(path, 0o755); err != nil {
			return "", fmt.Errorf("ensure project path %q: %w", path, err)
		}
		return path, nil
	}
	fallback := filepath.Join(p.cfg.Layout.SessionDir(sess.ID), "cwd")
	if err := os.MkdirAll(fallback, 0o755); err != nil {
		return "", fmt.Errorf("ensure session fallback cwd %q: %w", fallback, err)
	}
	return fallback, nil
}

// setLabelIfEmpty writes the first user message as a sidebar label into
// meta.Label. No-op when a label is already set or when the title was
// explicitly chosen by a human / the agent (TitleCustom) — a custom
// title must never be clobbered by the auto-derived first message.
func (p *Pool) setLabelIfEmpty(sessionID, text string) {
	sess, err := session.Load(p.cfg.Layout, sessionID)
	if err != nil || sess.Meta.Label != "" || sess.Meta.TitleCustom {
		return
	}
	r := []rune(text)
	if len(r) > 60 {
		r = r[:60]
	}
	sess.Meta.Label = string(r)
	if err := session.SaveMeta(p.cfg.Layout, sessionID, sess.Meta); err != nil {
		return
	}
	// Refresh the registry + broadcast the new title over SSE so open
	// sidebars/lists pick it up live instead of on next page load.
	if p.cfg.OnSessionMeta != nil {
		p.cfg.OnSessionMeta(sessionID)
	}
	// This branch IS "the session just got its first user message" — the
	// label was empty until now — so it is where ticket auto-create gets
	// its one chance to read the opening text.
	if p.cfg.OnFirstUserMessage != nil {
		p.cfg.OnFirstUserMessage(sessionID, text)
	}
}

// markStatus updates session meta.Status + LastActive.
func (p *Pool) markStatus(sessionID string, status session.Status) error {
	sess, err := session.Load(p.cfg.Layout, sessionID)
	if err != nil {
		return err
	}
	if sess.Meta.Status == status {
		return nil
	}
	sess.Meta.Status = status
	sess.Meta.LastActive = time.Now().UTC()
	if err := session.SaveMeta(p.cfg.Layout, sessionID, sess.Meta); err != nil {
		return err
	}
	// Refresh the registry so its cached LastActive follows the disk. The
	// sidebar ages a session from that cache once the process leaves the
	// pool; without this it snapped back to the stale age (e.g. "4h") the
	// moment a turn ended. Every caller has already released p.mu.
	if p.cfg.OnSessionMeta != nil {
		p.cfg.OnSessionMeta(sessionID)
	}
	return nil
}

// Stop tears down all active agents and waits for trailing
// post-exit work (markStatus, queue drain). Used on graceful shutdown
// and by tests to flush goroutines before TempDir cleanup.
// Drain waits for every in-flight turn to finish on its own. Unlike Stop it
// never signals a running agent: a debug run that is eight minutes into its
// work keeps going and still posts its reply.
//
// This is the graceful-upgrade path. Deliberately it does NOT close the pool.
// The draining process still owns intake (channel listeners, cron) until it
// exits, so closing here would make it REFUSE the very messages it is still
// the only process listening for — a restart that answers "agent error"
// instead of working. Old work and any work that arrives mid-drain both finish
// on the old binary; the successor starts fresh once this returns.
//
// Returns the number of turns still active when it gave up — 0 means a clean
// drain. ctx bounds the wait: on a host with continuous traffic the pool may
// never reach zero, so the caller's timeout is what guarantees termination.
func (p *Pool) Drain(ctx context.Context) int {
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		p.mu.Lock()
		n := len(p.active)
		p.mu.Unlock()
		if n == 0 {
			return 0
		}
		select {
		case <-ctx.Done():
			p.mu.Lock()
			n = len(p.active)
			p.mu.Unlock()
			return n
		case <-tick.C:
		}
	}
}

// HandoverBlockers names the reasons a graceful handover must not complete
// yet. Empty means the pool has settled and the successor can take over.
//
// One kind of blocker, and it is not a clock running against the work:
//
//   - A turn is actually producing (lifecycle spawning or working). The
//     lifecycle is driven by normalised agent events, so this holds for every
//     provider — claude, codex, anything added later — without this code
//     knowing which one is running.
//     Except a ghost: a lifecycle stuck at spawning/working with no process
//     left behind it (see ghostTurn). Such an entry can never finish, so
//     waiting on it held a drain open forever — the old process never
//     exited and the successor never got the intake baton. It is logged
//     once, its dead process reaped through the normal exit path, and the
//     handover proceeds. Real work is still waited for however long it runs.
//   - Nothing else. The gap AFTER a turn ends — where a tool result, a queued
//     message or a sub-agent reply usually lands — is covered once, globally,
//     by the drain's settle window (upgrade.DrainQuiet), so it does not need
//     repeating per subsystem here.
//
// An idle subprocess is deliberately NOT a blocker. It holds no turn — it is
// waiting out its auto-kill countdown — and the next message spawns in the
// successor. Counting those is what forced the old fixed grace: len(active)
// stays non-zero for minutes after everybody has stopped talking, so waiting
// on it meant waiting on the idle TTL, and the only way out was a deadline
// that also cut live turns.
func (p *Pool) HandoverBlockers() []string {
	// Snapshot under p.mu, probe outside it. The probes go into the agent
	// (its own lock, which Start/respawn hold across a whole Spawn) and the
	// OS, so doing them under p.mu would stall the pool behind a slow spawn
	// — and a panic in any of them would leave p.mu held for good.
	type candidate struct {
		key string
		e   *runEntry
		lc  state.Lifecycle
		age time.Duration
	}
	var cands []candidate
	func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		for k, e := range p.active {
			if e == nil || e.state == nil {
				continue
			}
			lc := e.state.Lifecycle()
			if lc != state.LifecycleSpawning && lc != state.LifecycleWorking {
				continue
			}
			cands = append(cands, candidate{k, e, lc, time.Since(e.state.LastActive())})
		}
	}()

	type ghost struct {
		candidate
		pid int
	}
	var out []string
	var ghosts []ghost
	for _, c := range cands {
		pid, attached := turnProcess(c.e)
		if !ghostTurn(c.lc, pid, attached, transportEnded(c.e), c.age, processAlive) {
			out = append(out, c.e.sessID)
			continue
		}
		ghosts = append(ghosts, ghost{c, pid})
	}

	var reap []ghost
	func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.ghostWarned == nil {
			p.ghostWarned = make(map[string]bool)
		}
		for _, g := range ghosts {
			if p.ghostWarned[g.key] {
				continue
			}
			p.ghostWarned[g.key] = true
			log.Warn().Str("session", g.e.sessID).Str("agent", g.e.agentNm).
				Str("lifecycle", g.lc.String()).Int("pid", g.pid).
				Dur("since_last_active", g.age.Round(time.Second)).
				Msg("pool.handover: turn has no live process behind it — not holding the handover for it")
			// Only a pid we watched die is reaped. A turn with nothing
			// attached may still be inside Start (which holds the agent lock
			// across Spawn), and stopping it there races the spawn — skipping
			// it is enough for the drain; the UI keeps it until the exit path
			// runs.
			if g.pid > 0 && g.e.agent != nil {
				reap = append(reap, g)
			}
		}
		for k := range p.ghostWarned {
			if _, ok := p.active[k]; !ok {
				delete(p.ghostWarned, k)
			}
		}
	}()
	// Stop blocks up to the terminate grace and fires the exit hook, which
	// takes p.mu — so never under the lock, and never on the drain's
	// polling goroutine. The same path ReconcileDead uses for idle zombies.
	// The pid is read again first: a respawn may have attached a new process
	// since the probe, and that one is alive and must be left alone.
	for _, g := range reap {
		go func(g ghost) {
			if pid, _ := turnProcess(g.e); pid != g.pid || processAlive(pid) {
				return
			}
			g.e.agent.NoteStopCause("reaped: turn process already gone")
			_ = g.e.agent.Stop()
		}(g)
	}
	sort.Strings(out)
	return out
}

// ghostSpawnGrace is how long a spawning turn may go without any process
// attached before the handover stops waiting for it. The spawner is still
// resolving binaries / starting a server in that window, so a young one is
// real work; one this old with nothing behind it never got a process.
const ghostSpawnGrace = 2 * time.Minute

// ghostDeadGrace is how long a dead pid must have gone without an event
// before its turn counts as a ghost. A respawn swaps the agent's process
// only once the new one is spawned, so for that moment the entry still
// reports the previous, exited pid while its new turn is already starting.
// A fresh event means exactly that; only a quiet one is left behind.
const ghostDeadGrace = 30 * time.Second

// turnProcess and processAlive are the handover's liveness probes, as
// variables so tests can stand in for real subprocesses.
//
// turnProcess returns the entry's OS pid and whether any spawn is attached.
// An entry with no agent (only tests build those) reports attached with no
// pid — "cannot tell" — so it keeps counting.
var (
	turnProcess = func(e *runEntry) (pid int, attached bool) {
		if e.agent == nil {
			return 0, true
		}
		return e.agent.ProcessState()
	}
	// transportEnded reports a pid-less transport that has already said its
	// turn is over (opencode: the remote turn's done channel is closed).
	transportEnded = func(e *runEntry) bool {
		return e.agent != nil && e.agent.TransportEnded()
	}
	processAlive = processctl.ProcessAlive
)

// ghostTurn decides whether a spawning/working entry is a ghost: a
// lifecycle that says a turn is running with no process left that could
// ever finish it (a reader goroutine stuck on a pipe some orphan still
// holds, a missed exit). Pure, so the rules are testable without spawning.
//
//   - pid > 0 → ghost iff that process is gone AND no event arrived for
//     ghostDeadGrace (a respawn reports the old pid for a moment).
//     processctl.ProcessAlive treats EPERM as alive, so a pid we can't
//     signal still counts.
//   - attached with pid 0 → how opencode (shared server), omp RPC and the
//     in-process wick provider look while a turn is genuinely running;
//     there is no per-turn process to probe. A ghost only when the
//     transport itself says the turn ended (opencode: its remote turn's
//     done channel closed) — silence alone is not proof, a long tool call
//     is silent too, and real work is waited for however long it runs.
//   - nothing attached → ghost only once it is older than ghostSpawnGrace
//     since its last event, so a spawn still in progress is waited for.
func ghostTurn(lc state.Lifecycle, pid int, attached, ended bool, age time.Duration, alive func(int) bool) bool {
	if lc != state.LifecycleSpawning && lc != state.LifecycleWorking {
		return false
	}
	if pid > 0 {
		return age >= ghostDeadGrace && !alive(pid)
	}
	if attached {
		return ended
	}
	return age >= ghostSpawnGrace
}

// HandoverBlockerCount is HandoverBlockers as the count the drain tracker
// polls. Zero means settled.
func (p *Pool) HandoverBlockerCount() int { return len(p.HandoverBlockers()) }

// ActiveCount reports how many turns are running right now. Used by the
// drain path for progress logging.
func (p *Pool) ActiveCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.active)
}

// ActiveSessions lists the sessions with a turn in flight. Sorted so a drain
// log line is stable, and named rather than counted so an operator waiting on
// a long drain can see WHICH conversation is still working.
func (p *Pool) ActiveSessions() []string {
	p.mu.Lock()
	out := make([]string, 0, len(p.active))
	for id := range p.active {
		out = append(out, id)
	}
	p.mu.Unlock()
	sort.Strings(out)
	return out
}

func (p *Pool) Stop() {
	p.mu.Lock()
	alreadyClosed := p.closed
	p.closed = true
	entries := make([]*runEntry, 0, len(p.active))
	for _, e := range p.active {
		entries = append(entries, e)
	}
	p.mu.Unlock()
	if !alreadyClosed && p.stopCh != nil {
		close(p.stopCh)
	}
	for _, e := range entries {
		e.agent.NoteStopCause("pool shutdown")
		_ = e.agent.Stop()
	}
	p.wg.Wait()
	// wg only tracks background goroutines (tryGrantQueue, onAgentExit).
	// onAgentExit calls wg.Add *after* the agent reader goroutine fires,
	// so there is a window where wg reaches 0 before the last onAgentExit
	// has run releaseSlot. Poll until p.active is empty — each iteration
	// sleeps 1 ms; total wait is bounded by the number of exiting agents.
	for {
		p.mu.Lock()
		n := len(p.active)
		p.mu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
}

// Active returns the number of running agents.
func (p *Pool) Active() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.active)
}

// QueueLen returns the number of queued requests.
func (p *Pool) QueueLen() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.queue)
}

// MaxConcurrent surfaces the configured slot cap for the Backends UI.
// Read-only — change via PoolConfig at construction time.
func (p *Pool) MaxConcurrent() int {
	return p.cfg.MaxConcurrent
}

// QueueSnapshot returns a defensive copy of the current FIFO queue
// (oldest first). Used by the Backends UI to show what's waiting.
func (p *Pool) QueueSnapshot() []QueueEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]QueueEntry, len(p.queue))
	for i, q := range p.queue {
		out[i] = QueueEntry{
			SessionID: q.sessionID,
			AgentName: q.agentName,
			Enqueued:  q.enqueued,
		}
	}
	return out
}

// QueueEntry is the public snapshot view of one queued request.
type QueueEntry struct {
	SessionID string
	AgentName string
	Enqueued  time.Time
}

// ActiveSnapshot returns a defensive copy of every running agent in
// the pool. Used by the Backends UI to show what's eating each slot.
func (p *Pool) ActiveSnapshot() []ActiveEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]ActiveEntry, 0, len(p.active))
	for _, e := range p.active {
		entry := ActiveEntry{
			SessionID:    e.sessID,
			AgentName:    e.agentNm,
			ProviderType: e.provType,
			ProviderName: e.provName,
			CWD:          e.cwd,
			CallerUserID: e.runAsUserID,
		}
		if e.state != nil {
			entry.Lifecycle = e.state.Lifecycle().String()
			entry.Substate = e.state.Current().String()
			entry.LastActive = e.state.LastActive()
		}
		if e.agent != nil {
			entry.PID = e.agent.PID()
			entry.Queued = e.agent.QueuedCount()
			entry.Respawns = e.agent.Respawns()
			entry.InFlightEvents = e.agent.InFlightEvents()
			entry.PartialText = e.agent.PartialText()
		}
		out = append(out, entry)
	}
	return out
}

// IdleTimeout returns the configured idle timeout. UI consumers use
// it to render the auto-kill countdown alongside LastActive.
func (p *Pool) IdleTimeout() time.Duration { return p.cfg.IdleTimeout }

// ActiveEntry is the public snapshot view of one running agent.
// Lifecycle / Substate / PID / LastActive are populated when the
// pool can read them; older callers that only check SessionID + AgentName
// keep working.
type ActiveEntry struct {
	SessionID    string
	AgentName    string
	ProviderType string // resolved provider type (claude / codex / gemini)
	ProviderName string // instance name within that type
	CWD          string // resolved workspace path, used by RouteByCWD
	// CallerUserID is the wick user this subprocess actually runs AS — the
	// identity its MCP credential was minted for, baked into the argv and
	// fixed for the life of the process. Not the session owner: on a shared
	// session the two differ, and the spawn's reach follows this one.
	//
	// A spawn no human woke (a delegation result, a schedule fire) still
	// carries the owner its credential was minted for. Empty only when the
	// session has no owner either.
	CallerUserID   string
	PID            int
	Queued         int  // messages waiting after the current turn (RespawnQueue)
	Respawns       bool // one process per turn (codex): a dead PID between turns is normal, not a zombie
	Lifecycle      string
	Substate       string
	LastActive     time.Time
	InFlightEvents []store.TurnEvent
	// PartialText is the assistant text accumulated so far for the
	// in-flight turn (everything received via TextDelta but not yet
	// flushed by Done). Empty when no turn is mid-stream. Used by the
	// SSE snapshot so a refresh keeps the partial bubble visible.
	PartialText string
}

// Kill stops the running agent for sessionID+agentName. Idempotent if
// the agent is not currently active — returns nil in that case.
// The normal onAgentExit hook still fires, releasing the slot and
// draining the queue.
// CancelQueued drops a message queued behind sessionID's running remote
// turn (id from its remote_queue line) before it is sent; false when none
// of the session's agents holds it.
func (p *Pool) CancelQueued(sessionID, id string) bool {
	p.mu.Lock()
	prefix := sessionID + "::"
	var entries []*runEntry
	for k, e := range p.active {
		if strings.HasPrefix(k, prefix) {
			entries = append(entries, e)
		}
	}
	p.mu.Unlock()
	for _, e := range entries {
		if e.agent != nil && e.agent.CancelQueued(id) {
			return true
		}
	}
	return false
}

func (p *Pool) Kill(sessionID, agentName string) error {
	return p.KillBy(sessionID, agentName, "", "")
}

// KillBy is Kill with an author. The turn that gets cut short records who
// did it, so the transcript can say "stopped by <person>" instead of
// leaving the reader to guess between a person, the agent, and wick going
// down — which is the difference between "fine, that was me" and "why did
// my work vanish". Pass empty strings when nothing is known.
func (p *Pool) KillBy(sessionID, agentName, by, note string) error {
	// A failover between processes has nothing to stop yet: cancel its
	// re-send instead.
	p.cancelSessionFailovers(sessionID)
	p.mu.Lock()
	prefix := sessionID + "::"
	var entries []*runEntry
	for k, e := range p.active {
		if strings.HasPrefix(k, prefix) {
			entries = append(entries, e)
		}
	}
	p.mu.Unlock()
	for _, e := range entries {
		// Claim it BEFORE the stop: the interrupted turn is flushed inside
		// Stop, and a cause set afterwards would arrive to an empty room.
		if by != "" && e.store != nil {
			e.store.SetInterruptCause(by, note)
		}
		e.agent.NoteStopCause(killCause("Kill", by, note))
		if err := e.agent.Stop(); err != nil {
			log.Error().Str("session", e.sessID).Str("agent", e.agentNm).Err(err).Msg("pool.kill: agent.Stop failed")
			return err
		}
	}
	return nil
}

// PartialText returns the assistant text one agent has produced in its
// current, not-yet-flushed turn. Empty when the agent is not active or
// no turn is mid-stream.
//
// This is how partial work is captured before a kill: the last turn of
// an interrupted or turn-capped sub-agent never reaches Done, so it is
// never persisted by the normal path, and reading it here is the only
// way to hand it back to the leader instead of losing it.
func (p *Pool) PartialText(sessionID, agentName string) string {
	p.mu.Lock()
	e, ok := p.active[sessionID+"::"+agentName]
	p.mu.Unlock()
	if !ok || e.agent == nil {
		return ""
	}
	return e.agent.PartialText()
}

// ErrAgentNotActive means the requested sessionID+agentName had no live
// entry in the pool. Callers MUST treat this as a distinct outcome, not
// a failure: it covers "already finished", "never spawned", and "still
// queued". A queued sub-agent is cancelled by dropping it from the
// queue, not by killing a process that does not exist yet.
var ErrAgentNotActive = errors.New("agent not active in pool")

// ErrHandedOver refuses a message wick itself sends (a teammate's task, a
// sub-agent's result, a schedule, a CLI report…) to a process that has
// handed over to a new build and is only draining: the successor runs that
// session, so a turn here would run it twice.
var ErrHandedOver = errors.New("wick is handing over to a new build: this process takes no new turns; the message goes to the new process")

// drainRefused are the sources wick itself sends from. A draining process
// keeps channel intake (Slack, Telegram, …) until it exits, so those are
// not refused; these come from in-process paths that also run in the
// successor.
//
// "workflow" is not among them. A draining process hands its cron and
// trigger intake to the successor as soon as the drain starts, so a
// workflow turn that still arrives here belongs to a run already in flight
// in this process: refusing it fails that run mid-node, and a run kept
// alive by a long drain would fail on every agent node it reaches.
var drainRefused = map[string]bool{
	"team": true, "subagent": true, "schedule": true, "watch": true, "agent": true,
	"agentctl": true, "cli": true, "failover": true,
}

// drainingNow is upgrade.Draining; tests swap it.
var drainingNow = upgrade.Draining

// refuseWhileDrainingLocked: after the handover this process starts no
// turn wick sends itself (B5). Only a turn already running here may take
// more (a sub-agent's result into the turn that waits for it); an idle
// subprocess left over does not count, the successor owns that session
// now. p.mu is held.
func (p *Pool) refuseWhileDrainingLocked(entry *runEntry, alive bool, source string) bool {
	if !drainRefused[source] || !drainingNow() {
		return false
	}
	if alive && entry != nil && entry.state != nil {
		if lc := entry.state.Lifecycle(); lc == state.LifecycleWorking || lc == state.LifecycleSpawning {
			return false
		}
	}
	return true
}

// KillAgent stops exactly ONE agent inside a session, leaving its
// siblings running.
//
// Kill remains "stop the whole session" — cascade teardown and the
// existing /sessions/{id}/kill route depend on that semantic, so this is
// a new method rather than a fix to Kill's ignored agentName parameter.
//
// Returns ErrAgentNotActive when no live entry matches.
func (p *Pool) KillAgent(sessionID, agentName string) error {
	return p.KillAgentBy(sessionID, agentName, "", "")
}

// KillAgentBy is KillAgent with an author — see KillBy. The delegation
// paths use it so a sub-agent that was stopped by its parent says so,
// rather than looking like it died on its own.
func (p *Pool) KillAgentBy(sessionID, agentName, by, note string) error {
	canceled := p.cancelFailover(sessionKey(sessionID, agentName))
	p.mu.Lock()
	e, ok := p.active[sessionID+"::"+agentName]
	p.mu.Unlock()
	if !ok && canceled {
		return nil
	}
	// Stop() blocks for up to 5s waiting on the reader goroutine, so it
	// must never run while holding p.mu — Kill releases the lock first
	// for the same reason.
	if !ok {
		return ErrAgentNotActive
	}
	if by != "" && e.store != nil {
		e.store.SetInterruptCause(by, note)
	}
	e.agent.NoteStopCause(killCause("KillAgent", by, note))
	if err := e.agent.Stop(); err != nil {
		log.Error().Str("session", sessionID).Str("agent", agentName).Err(err).Msg("pool.killAgent: agent.Stop failed")
		return err
	}
	return nil
}

// killCause is the stop cause a Kill/KillAgent leaves on the agent.
func killCause(op, by, note string) string {
	c := op
	if by != "" {
		c += " by " + by
	}
	if note != "" {
		c += ": " + note
	}
	return c
}

// ReconcileDead scans active entries and Stops idle entries whose subprocess
// is no longer alive at the OS level — a crash or external kill that the
// reader loop never saw as stdout EOF (common on Windows, where killing a
// process does not reliably close its pipe). A process attached without an OS
// PID is not dead: omp RPC, opencode, and the in-process provider deliberately
// expose their turns that way. Stop() fires the exit hook, releasing the slot
// and draining the queue, so a zombie entry can't wedge the pool. Cheap
// signal-0 probe per PID; safe to call from request handlers (panel open) and
// a periodic ticker.
func (p *Pool) ReconcileDead() {
	p.mu.Lock()
	var dead []*runEntry
	for _, e := range p.active {
		if e.agent == nil {
			continue
		}
		lc := state.LifecycleIdle
		if e.state != nil {
			lc = e.state.Lifecycle()
		}
		pid, attached := e.agent.ProcessState()
		alive := pid != 0 && processctl.ProcessAlive(pid)
		reap, next := reapDecision(lc, pid, attached, alive, e.deadProbes)
		e.deadProbes = next
		if reap {
			dead = append(dead, e)
		}
	}
	p.mu.Unlock()
	for _, e := range dead {
		log.Warn().Str("session", e.sessID).Str("agent", e.agentNm).
			Int("pid", e.agent.PID()).Msg("pool.reconcile: subprocess dead, releasing slot")
		e.agent.NoteStopCause("reconcile: subprocess looked dead")
		_ = e.agent.Stop()
	}
}

// reapDecision is the pure core of ReconcileDead: given an entry's lifecycle,
// its process state, whether its PID is alive, and how many consecutive prior
// ticks it looked dead, it returns whether to reap now and the updated
// dead-probe counter. Kept pure (no pool state) so the safety rules can be
// unit-tested without spawning real processes.
//
// Rules, in order:
//   - working/spawning → NEVER reap (a long turn must not be pulled out
//     from under a running process); counter resets.
//   - pid-less attached transport → NEVER reap. Its provider owns a shared or
//     in-process server, so ProcessAlive has no meaningful target.
//   - alive → healthy (resident codex or any live idle process); reset.
//   - idle + no attachment + (no live process: pid 0 OR dead pid) → a slot
//     held with nothing running behind it. Increment; reap only after it
//     stays that way for reconcileDeadThreshold consecutive ticks, so a
//     single transient probe miss can't reap a process that is actually alive.
func reapDecision(lc state.Lifecycle, pid int, attached, alive bool, deadProbes int) (reap bool, nextProbes int) {
	if lc == state.LifecycleWorking || lc == state.LifecycleSpawning || (attached && pid == 0) {
		return false, 0
	}
	if alive {
		return false, 0
	}
	n := deadProbes + 1
	return n >= reconcileDeadThreshold, n
}

// Dequeue drops every queued request matching sessionID+agentName.
// Returns the number of removed entries — operators use this to
// cancel a session that has been waiting too long without ever
// getting a slot. Active spawns are NOT touched; use Kill for that.
func (p *Pool) Dequeue(sessionID, agentName string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.queue[:0]
	removed := 0
	for _, q := range p.queue {
		if q.sessionID == sessionID && q.agentName == agentName {
			removed++
			continue
		}
		out = append(out, q)
	}
	p.queue = out
	return removed
}

// DequeueSession drops every queued request for the session regardless
// of agent name, and clears its buffered/pending input so the session
// won't execute later (even across a restart). Returns the number of
// queue entries removed. Use this from the operator UI where the caller
// only knows the session id — Dequeue requires an exact agent match,
// which the UI often can't supply.
func (p *Pool) DequeueSession(sessionID string) int {
	p.cancelSessionFailovers(sessionID)
	p.mu.Lock()
	out := p.queue[:0]
	removed := 0
	for _, q := range p.queue {
		if q.sessionID == sessionID {
			removed++
			continue
		}
		out = append(out, q)
	}
	p.queue = out
	buf := p.buffers[sessionID]
	p.mu.Unlock()
	// Clear pending input so a freed slot / restart doesn't replay it.
	if buf != nil {
		_, _ = buf.Drain()
	} else if s, err := session.Load(p.cfg.Layout, sessionID); err == nil && len(s.Meta.PendingInput) > 0 {
		s.Meta.PendingInput = nil
		_ = session.SaveMeta(p.cfg.Layout, sessionID, s.Meta)
	}
	return removed
}

// HandleExit is the public hook the factory wires into agent.OnExit.
// It frees the pool slot when a process exit means the AGENT is done —
// but for respawn-mode providers (codex) one agent spans many short-lived
// processes, so a turn-boundary exit (ExitClean) or an internal respawn
// kill (ExitRespawn) must NOT release the slot. Only a terminal reason
// (idle TTL, Stop/Kill, crash) tears the runEntry down. Without this gate
// every codex turn-end deletes the entry, and the next Send sees "no live
// subprocess" and spawns a SECOND concurrent agent (the double-spawn bug).
//
// claude (append mode) keeps the 1-agent-1-process model: every exit is
// the agent dying, so all reasons release.
func (p *Pool) HandleExit(sessionID, agentName string, reason provider.ExitReason, reasonDetail string) {
	p.HandleExitTurnEnds(sessionID, agentName, reason, reasonDetail)
}

// HandleExitTurnEnds is HandleExit that also says whether the exit ends a
// turn (the caller then publishes its synthetic Done): false for the
// exit of a process a failover stopped. One decision, taken where the
// exit is handled, so the caller cannot read a failover flag that
// changed in between.
func (p *Pool) HandleExitTurnEnds(sessionID, agentName string, reason provider.ExitReason, reasonDetail string) bool {
	turnEnds, _ := p.HandleExitOutcome(sessionID, agentName, reason, reasonDetail)
	return turnEnds
}

// HandleExitOutcome is HandleExitTurnEnds that also says whether the exit
// restarted the agent, so a delegation waiting on its turn keeps waiting
// for the restarted process instead of closing on half a turn.
func (p *Pool) HandleExitOutcome(sessionID, agentName string, reason provider.ExitReason, reasonDetail string) (turnEnds, restarting bool) {
	// A failover stopped this process on purpose; its turn goes on
	// elsewhere, so there is nothing to heal, re-buffer or recover. A late
	// exit of it must not release the entry of its replacement.
	if retired, release := p.retiredExit(sessionKey(sessionID, agentName), true); retired {
		if release {
			p.onAgentExit(sessionID, agentName)
		}
		return false, false
	}
	return true, p.handleExit(sessionID, agentName, reason, reasonDetail)
}

// handleExit reports whether the agent was restarted (recoverFromExit).
func (p *Pool) handleExit(sessionID, agentName string, reason provider.ExitReason, reasonDetail string) bool {
	// ExitClean too: omp RPC / opencode report a missing resume as the
	// turn's own error and exit clean, so the flag, not stderr, says so.
	resumeLost := false
	if reason == provider.ExitError || reason == provider.ExitClean {
		resumeLost = p.healStaleResume(sessionID, agentName)
	}
	if reason == provider.ExitClean || reason == provider.ExitRespawn {
		p.mu.Lock()
		entry, ok := p.active[sessionKey(sessionID, agentName)]
		respawns := ok && entry.agent != nil && entry.agent.Respawns()
		p.mu.Unlock()
		if respawns {
			// Turn boundary, not agent death. Keep the slot; the agent
			// either respawns now (queued message) or idles until its TTL
			// fires ExitIdle, which DOES release. Nudge SSE so the panel's
			// lifecycle/queued counts stay live across the turn boundary.
			if ok {
				p.notifyLifecycle(entry.ctx, entry, sessionID, agentName)
			}
			return false
		}
	}
	// An idle kill of a process that was sent messages and never wrote a
	// line after them: the turn never started. The spawn already drained
	// them from the buffer, so without this they died with the process —
	// the person saw no reply and no event, and the next spawn ran without
	// them. Put them back BEFORE the slot is released, so the retry below
	// (or whichever spawn comes next) delivers them.
	var unanswered []string
	if reason == provider.ExitIdle {
		unanswered = p.rebufferUnanswered(sessionID, agentName)
		if len(unanswered) == 0 {
			// An idle reap of an agent that answered: whatever stalled
			// before is over, so a later stall gets its full retry budget.
			p.mu.Lock()
			delete(p.idleRetries, sessionKey(sessionID, agentName))
			p.mu.Unlock()
		}
	}
	p.onAgentExit(sessionID, agentName)
	if len(unanswered) > 0 {
		// After onAgentExit, so the retry competes for a free slot like any
		// other spawn and the notice is never written into the dead process.
		// Nothing else may ever wake the agent — the person asked once and
		// is waiting — so it is started again on its own, a bounded number
		// of times. Only when that is spent do the messages wait for the
		// next one, announced without spawning.
		if p.retryUnanswered(sessionID, agentName, len(unanswered)) {
			return true
		}
		why := p.idleGiveUp(sessionID, agentName)
		log.Warn().
			Str("component", "pool").
			Str("session", sessionID).
			Str("agent", agentName).
			Int("retries", maxIdleRetries).
			Int("messages", len(unanswered)).
			Str("reason", why).
			Msg("pool.exit: idle-killed again; automatic retries spent, messages wait for the next wake")
		p.markGaveUp(sessionID, why)
		p.noticeNotify(sessionID, agentName, unansweredNotice(len(unanswered)), errUnansweredRequeued)
	}
	// After the slot is released, decide whether this death deserves a
	// restart and tell the agent what happened. Ordered after
	// onAgentExit so the restart competes for a free slot like any other
	// spawn rather than racing the one it just vacated.
	if resumeLost && reason == provider.ExitError {
		// Not a crash: the provider no longer had the conversation and
		// healStaleResume already cleared the id and told the person.
		// Restart fresh with a notice that says so, instead of the crash
		// notice ("your conversation is intact") and without spending the
		// crash budget on it.
		return p.restartAfterResumeLost(sessionID, agentName)
	}
	return p.recoverFromExit(sessionID, agentName, reason, reasonDetail)
}

// restartAfterResumeLost starts the agent again after a --resume spawn
// died because the provider could not find the conversation. The id is
// already cleared, so this spawn is fresh; the notice tells the agent its
// memory is gone rather than intact.
func (p *Pool) restartAfterResumeLost(sessionID, agentName string) bool {
	log.Warn().
		Str("component", "pool").
		Str("session", sessionID).
		Str("agent", agentName).
		Msg("pool.recover: resume id not found by the provider; restarting fresh")
	p.notifySession(sessionID, agentName, ResumeLostAgentNotice)
	return true
}

// ResumeLostAgentNotice is what a freshly restarted agent reads after its
// earlier conversation could not be resumed.
const ResumeLostAgentNotice = "[system] Your earlier conversation in this session could not be resumed " +
	"(the provider no longer has it), so you were started fresh and do not remember earlier turns. " +
	"Nothing crashed in your work. If the person's last request is not in front of you, " +
	"say briefly that the earlier context was lost and ask them to resend it; do not guess what it was."

// recoverFromExit restarts an agent that died for no stated reason, and
// leaves the session an explanation either way.
//
// Detection already existed; what was missing was the response. From the
// session's point of view an unexplained death looked like the agent
// stopping mid-sentence — no message, no continuation, and the next user
// turn began with a fresh process that had no idea anything had gone
// wrong.
// reasonDetail is the exit's human sentence (ExitDetail.ReasonDetail);
// it names the cause in the notice so the agent can act on it — a
// host-OOM kill retried with a generic "carry on" would repeat the exact
// allocation that got it killed.
//
// Reports whether a restart was started.
func (p *Pool) recoverFromExit(sessionID, agentName string, reason provider.ExitReason, reasonDetail string) bool {
	key := sessionKey(sessionID, agentName)
	if reasonDetail == "" {
		reasonDetail = "unexpected exit"
	}

	// An explained exit clears the history: a clean stop today must not
	// eat into the restart budget of an unrelated crash next week.
	if reason != provider.ExitError && reason != provider.ExitOOM {
		p.mu.Lock()
		p.clearCrashesLocked(key)
		p.mu.Unlock()
		return false
	}

	l := log.With().
		Str("component", "pool").
		Str("session", sessionID).
		Str("agent", agentName).
		Logger()

	// A memory kill is never retried — the same work would hit the same
	// ceiling. The agent is told instead, with the numbers, so it can
	// propose a smaller approach.
	if reason == provider.ExitOOM {
		p.mu.Lock()
		p.clearCrashesLocked(key)
		p.mu.Unlock()
		l.Warn().Msg("pool.recover: agent stopped for memory; not restarting")
		// reasonDetail carries the measured peak and the ceiling it broke
		// (OOMDetail) — the agent needs the numbers to propose a smaller
		// approach.
		p.notifySession(sessionID, agentName, oomNotice(reasonDetail))
		return false
	}

	p.mu.Lock()
	attempt := p.noteCrashLocked(key, time.Now())
	p.mu.Unlock()

	if !ShouldRespawn(reason, attempt-1) {
		// The budget is spent. Announce it ONCE and, critically, announce
		// it without spawning: notifySession delivers through Send, and
		// Send starts the agent when it is not running. Used here that
		// turns "stop restarting" into another restart — the process dies
		// again, lands back in this branch, and announces again, forever.
		// A broken codex config.toml drove exactly that: 673 spawns in one
		// session, all of them logged as "giving up".
		p.mu.Lock()
		first := p.markHaltedLocked(key)
		p.mu.Unlock()
		if !first {
			l.Debug().Int("attempts", attempt).
				Msg("pool.recover: still crashing after giving up; no restart, no notice")
			return false
		}
		l.Error().Int("attempts", attempt).
			Msg("pool.recover: repeated unexplained exits; giving up")
		p.haltNotify(sessionID, agentName, haltNotice(reasonDetail, attempt))
		return false
	}

	l.Warn().Int("attempt", attempt).Msg("pool.recover: unexplained exit; restarting")
	// Sending a system turn both delivers the explanation AND triggers the
	// spawn: Send is the pool's one entry point for starting an agent, so
	// the restart goes through the same slot accounting, queueing, and
	// admission checks as any other. A separate spawn path here would be a
	// second way to start an agent, and the two would drift.
	p.notifySession(sessionID, agentName, crashNotice(reasonDetail, attempt))
	return true
}

// haltNotify tells the session that automatic restarts have stopped,
// WITHOUT starting a process to hear it.
//
// Source "recover-halt" rather than "recover" is the whole mechanism: only
// "recover" carries the carve-out in send() that lets a non-user turn spawn
// on its own. Any other source buffers — the notice is persisted to the
// transcript now and rides along as leading context on the next real
// message, whenever a human sends one.
//
// The buffer is invisible until then, so the same text also goes out over
// OnSpawnError, which the wiring publishes as an inline system-error turn
// AND dispatches to the originating channel. Without it a Slack thread whose
// agent just gave up would show nothing at all.
func (p *Pool) haltNotify(sessionID, agentName, msg string) {
	p.noticeNotify(sessionID, agentName, msg, errCrashLoopHalted)
}

// noticeNotify is haltNotify's delivery for any notice: persisted as a
// buffered system turn, and published inline + to the channel.
func (p *Pool) noticeNotify(sessionID, agentName, msg string, cause error) {
	if err := p.Send(context.Background(), sessionID, agentName, "recover-halt", "system", msg); err != nil {
		log.Warn().Err(err).
			Str("component", "pool").
			Str("session", sessionID).
			Msg("pool.recover: could not record the halt notice")
	}
	if p.cfg.OnSpawnError == nil {
		return
	}
	p.cfg.OnSpawnError(SpawnErrorEvent{
		SessionID: sessionID,
		AgentName: agentName,
		Ctx:       context.Background(),
		Message:   msg,
		Err:       cause,
	})
}

// rebufferUnanswered moves the messages an idle-killed process took and
// never answered back into the session buffer, in order. Returns them.
func (p *Pool) rebufferUnanswered(sessionID, agentName string) []string {
	p.mu.Lock()
	entry, ok := p.active[sessionKey(sessionID, agentName)]
	p.mu.Unlock()
	if !ok || entry.agent == nil {
		return nil
	}
	msgs := entry.agent.TakeUnanswered()
	if len(msgs) == 0 {
		return nil
	}
	buf, err := p.bufferFor(sessionID)
	if err != nil {
		log.Warn().Err(err).
			Str("component", "pool").
			Str("session", sessionID).
			Msg("pool.exit: could not re-buffer unanswered messages")
		return nil
	}
	for _, m := range msgs {
		if err := buf.Append(m); err != nil {
			log.Warn().Err(err).
				Str("component", "pool").
				Str("session", sessionID).
				Msg("pool.exit: could not re-buffer an unanswered message")
		}
	}
	log.Warn().
		Str("component", "pool").
		Str("session", sessionID).
		Str("agent", agentName).
		Int("messages", len(msgs)).
		Msg("pool.exit: idle-killed before answering; messages kept for the next spawn")
	return msgs
}

// unansweredNotice is the inline line for messages handed back to the
// buffer after an idle kill. Shown to the person and read by the agent on
// its next spawn.
func unansweredNotice(n int) string {
	what := "Your last message was"
	if n > 1 {
		what = fmt.Sprintf("Your last %d messages were", n)
	}
	return what + " not answered: the agent produced no output before the idle timeout and was stopped, " +
		"and the automatic retry did not get an answer either. " +
		"They are kept and will be delivered together with the next message (or sub-agent result) that wakes the agent."
}

// retryUnanswered starts the agent again after an idle kill handed its
// messages back, so they are delivered without anyone having to write
// again. Reports whether a retry was scheduled: false once maxIdleRetries
// is spent within respawnWindow, or when crash recovery already gave up
// on this agent (a process that cannot start would only loop).
//
// The retry is a "recover" system turn, like a crash restart: Send's one
// spawn path, so slot accounting and queueing apply, and the spawn drains
// the re-buffered messages together with the notice.
func (p *Pool) retryUnanswered(sessionID, agentName string, n int) bool {
	key := sessionKey(sessionID, agentName)
	p.mu.Lock()
	if st, ok := p.crashes[key]; ok && st.halted {
		p.mu.Unlock()
		return false
	}
	attempt := noteAttemptLocked(&p.idleRetries, key, time.Now())
	p.mu.Unlock()
	if attempt > maxIdleRetries {
		return false
	}
	delay := idleRetryBackoff[min(attempt, len(idleRetryBackoff))-1]
	log.Warn().
		Str("component", "pool").
		Str("session", sessionID).
		Str("agent", agentName).
		Int("attempt", attempt).
		Int("max_attempts", maxIdleRetries).
		Int("messages", n).
		Dur("delay", delay).
		Msg("pool.exit: idle-killed before answering; retrying automatically")
	msg := idleRetryNotice(n, attempt)
	p.markRestarting(sessionID, attempt)
	time.AfterFunc(delay, func() {
		select {
		case <-p.stopCh:
			return
		default:
		}
		// Something else woke the agent meanwhile (a new message): that
		// spawn already took the messages, so there is nothing to retry.
		p.mu.Lock()
		_, running := p.active[key]
		p.mu.Unlock()
		if running {
			return
		}
		p.notifySession(sessionID, agentName, msg)
	})
	return true
}

// idleGiveUp is why the idle retries of an agent stopped, for
// TakeGiveUp: its process was idle-killed mid-turn, so the window was
// the mid-turn one.
func (p *Pool) idleGiveUp(sessionID, agentName string) string {
	p.mu.Lock()
	st, ok := p.crashes[sessionKey(sessionID, agentName)]
	halted := ok && st.halted
	p.mu.Unlock()
	return idleGiveUpReason(maxIdleRetries, max(p.cfg.IdleTimeout, p.cfg.TurnIdleTimeout), halted)
}

// idleRetryNotice heads the retry turn: the person sees why the agent
// starts again, the agent that its previous process died silent.
func idleRetryNotice(n, attempt int) string {
	what := "Your last message was"
	if n > 1 {
		what = fmt.Sprintf("Your last %d messages were", n)
	}
	return fmt.Sprintf("[system] %s not answered: the agent produced no output before the idle timeout and was stopped. "+
		"Retrying automatically (attempt %d of %d); the messages are delivered again with this notice. "+
		"Your conversation is intact: check what was already done before continuing, do not start over.",
		what, attempt, maxIdleRetries)
}

// errUnansweredRequeued names the condition for SpawnErrorEvent consumers'
// logs. Nothing branches on it.
var errUnansweredRequeued = errors.New("agent idle-killed before answering; messages re-queued")

// errCrashLoopHalted names the condition for the logs of whoever consumes
// SpawnErrorEvent. Nothing branches on it.
var errCrashLoopHalted = errors.New("agent kept exiting immediately; automatic restarts stopped")

// notifySession delivers a system turn to the session, which also brings
// the agent back if it is not running. Best-effort: a failed notice must
// not itself become an error path.
func (p *Pool) notifySession(sessionID, agentName, msg string) {
	if err := p.Send(context.Background(), sessionID, agentName, "recover", "system", msg); err != nil {
		log.Warn().Err(err).
			Str("component", "pool").
			Str("session", sessionID).
			Msg("pool.recover: could not deliver the notice")
	}
}

// healStaleResume clears the CLI session id when a --resume spawn failed
// because the CLI couldn't find the conversation, so the next is fresh.
// Reports whether it cleared one.
func (p *Pool) healStaleResume(sessionID, agentName string) bool {
	p.mu.Lock()
	entry, ok := p.active[sessionKey(sessionID, agentName)]
	p.mu.Unlock()
	if !ok || entry.agent == nil {
		return false
	}
	// A turn that already reported the missing conversation in-band, or
	// a --resume spawn that died saying so on stderr.
	if !entry.agent.TakeResumeLost() {
		if entry.agent.SpawnResumeID() == "" {
			return false // fresh spawn — nothing stale to clear
		}
		if !provider.IsResumeNotFound(entry.agent.StderrTail()) {
			return false
		}
	}
	if err := session.SetCLISessionID(p.cfg.Layout, sessionID, agentName, ""); err != nil {
		log.Warn().Str("session", sessionID).Str("agent", agentName).Err(err).
			Msg("pool: failed clearing stale resume id")
		return false
	}
	log.Info().Str("session", sessionID).Str("agent", agentName).
		Msg("pool: cleared stale CLI resume id (No conversation found) — next spawn starts fresh")
	// Never a silent drop: the user reads that the conversation restarts.
	// Off the exit path: the entry is still being torn down here.
	go p.noticeNotify(sessionID, agentName, ResumeDroppedNotice, errResumeDropped)
	return true
}

// ResumeDroppedNotice is what the user reads when healStaleResume drops a
// resume id the provider could no longer find.
const ResumeDroppedNotice = "The provider could not find this session's earlier conversation, so the next message starts a fresh one. Earlier turns stay in this session's history, but the agent won't remember them."

var errResumeDropped = errors.New("resume id not found by the provider; cleared")

// sessionHasCLISession reports whether any agent already captured a CLI
// session id (i.e. a resumable conversation exists for this session).
func sessionHasCLISession(s session.Session) bool {
	for _, a := range s.Agents {
		if a.CLISessionID != "" {
			return true
		}
	}
	return false
}

// sessionKey is the canonical map key for an active agent.
func sessionKey(sessionID, agentName string) string {
	return sessionID + "::" + agentName
}

// SourceSubAgent marks a turn wick posts on a sub-agent's behalf (a
// delegation result waking its leader). No person sent it, so it never
// carries a sender line.
const SourceSubAgent = "subagent"

// withSenderLine stamps the `[from: …]` identity line on outbound text,
// except when the text is a bare slash command — those must reach the CLI
// with the slash first on the line or they stop being commands. See
// store.IsBareSlashCommand for why that exception is safe.
func withSenderLine(text string, sender *store.Sender, level string) string {
	if store.IsBareSlashCommand(text) {
		return text
	}
	return store.PrependSenderLine(text, sender, level)
}

// isCompactCommand recognises the message the composer's Compact action
// sends, and the same thing typed by hand. Only the bare command — a
// sentence that merely mentions /compact is a message like any other.
func isCompactCommand(text string) bool {
	return strings.EqualFold(strings.TrimSpace(text), "/compact")
}

// providerCanCompact reports whether this agent's provider can act on
// /compact. Unknown provider → true, so an unreadable session file
// cannot silently swallow a command that would have worked.
func (p *Pool) providerCanCompact(sessionID, agentName string) bool {
	key := p.agentProviderKey(sessionID, agentName)
	if key == "" {
		return true
	}
	typ, _ := provider.SplitInstanceKey(key)
	return provider.CanCompact(provider.Type(typ))
}

// agentProviderKey returns the "type/name" this agent runs on, falling
// back to the pool default when the session has no entry yet.
func (p *Pool) agentProviderKey(sessionID, agentName string) string {
	sess, err := session.Load(p.cfg.Layout, sessionID)
	if err == nil {
		for _, a := range sess.Agents {
			if a.Name == agentName && a.Provider != "" {
				return a.Provider
			}
		}
	}
	return p.cfg.DefaultProvider
}

// recordCompactUnsupported writes the exchange that did not happen: the
// command as the person typed it, then wick's own answer. Both are
// recorded so the transcript explains itself later — a /compact that
// simply vanished would look like a bug in the composer.
func (p *Pool) recordCompactUnsupported(ctx context.Context, sessionID, agentName, source, text string, sender *store.Sender) {
	now := time.Now().UTC()
	conv := p.cfg.Layout.SessionConversation(sessionID)
	_ = storage.AppendJSONL(conv, "wick-conv-v1", sessionID, store.ConversationTurn{
		TurnID:    fmt.Sprintf("%d", now.UnixNano()),
		Timestamp: now,
		Role:      "user",
		Source:    source,
		Agent:     agentName,
		Text:      text,
		Sender:    sender,
	})
	_ = storage.AppendJSONL(conv, "wick-conv-v1", sessionID, store.ConversationTurn{
		TurnID:    fmt.Sprintf("%d", now.UnixNano()+1),
		Timestamp: now,
		Role:      "system",
		Source:    source,
		Agent:     agentName,
		Text:      provider.CompactUnsupportedNote,
	})
	log.Ctx(ctx).Info().
		Str("component", "pool").
		Str("session", sessionID).
		Str("agent", agentName).
		Msg("pool.send: /compact not supported by this provider — answered without spawning")
	// Push the command itself to viewers the same way any injected user
	// turn is pushed. The note beside it is in the transcript; the web
	// composer also renders it immediately from its own copy of this
	// rule, so nobody is left watching a command that appears to have
	// gone nowhere.
	p.notifyUserMessage(sessionID, agentName, source, text, sender)
}

// yieldIdleServers stops idle warm provider servers (omp RPC / auth broker,
// opencode serve) that the spawn for sessionID on pType/pName will not
// use, so their memory goes to it. The session's own servers and, for
// omp/opencode, those of the instance it runs on are kept; a server with a
// turn running or queued is never stopped (provider.YieldIdleServers).
var yieldIdleServers = func(sessionID, pType, pName string) {
	instance := ""
	if pType == string(provider.TypeOMP) || pType == string(provider.TypeOpencode) {
		instance = pName
	}
	provider.YieldIdleServers(sessionID, instance)
}

// dropForeignModelPin reports whether a session's model pin is a wick
// registry id that the agent's provider cannot use, so the spawn must not
// carry it. Only wick's own provider reads those ids. A provider with a
// grouped picker (omp, opencode) pins "<path>@<model>" itself; that shape is
// kept and provider.ModelArgs resolves it, or drops it when it is not a real
// model of that provider.
func dropForeignModelPin(providerRef, modelID string) bool {
	if modelID == "" || strings.HasPrefix(providerRef, "wick") {
		return false
	}
	if !strings.ContainsRune(modelID, '@') && !strings.HasPrefix(modelID, "m_") {
		return false
	}
	typ, _, _ := strings.Cut(providerRef, "/")
	if _, ok := provider.ModelSetsFor(provider.Type(typ)); ok {
		_, _, grouped := provider.DecodePin(modelID)
		return !grouped
	}
	return true
}

// withTurnNote puts cfg.TurnNote's block in front of a user turn's
// agent-facing text. Other roles (context blocks, sub-agent results) go
// through untouched.
func (p *Pool) withTurnNote(sessionID, role, text string) string {
	if role != "user" || p.cfg.TurnNote == nil {
		return text
	}
	if note := p.cfg.TurnNote(sessionID); note != "" {
		return note + "\n\n" + text
	}
	return text
}
