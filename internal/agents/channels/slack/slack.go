// Package slack implements the Slack transport for the agents channel
// registry. See package channels for the shared interfaces (Channel,
// SessionChecker, SessionStartHook, …) — this package only adds the
// Slack-specific concrete type.
package slack

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog/log"
	slackgo "github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"

	"github.com/yogasw/wick/internal/agents/actioncard"
	agentchannels "github.com/yogasw/wick/internal/agents/channels"
	agentconfig "github.com/yogasw/wick/internal/agents/config"
	"github.com/yogasw/wick/internal/agents/event"
	"github.com/yogasw/wick/internal/agents/gate"
	"github.com/yogasw/wick/internal/agents/imagecard"
	"github.com/yogasw/wick/internal/agents/remote/slackremote"
	"github.com/yogasw/wick/internal/agents/store"
	"github.com/yogasw/wick/internal/pkg/slackmd"
	"github.com/yogasw/wick/internal/pkg/upgrade"
)

const (
	// maxSlackChunk is the safe upper bound for a single Slack message.
	// Slack hard limit is 4000 chars; we leave 200 chars headroom for
	// continuation markers.
	maxSlackChunk = 3800

	// reactions used for the agent lifecycle
	reactionQueued  = "hourglass_flowing_sand" // ⏳
	reactionBlocked = "no_entry_sign"          // 🚫
	reactionError   = "x"                      // ❌

	// reactionTrigger is the emoji that toggles a thread's auto-reply mode.
	// Putting 🤖 on a thread's parent (top) message makes every new reply in
	// that thread go to the agent without an @mention; removing it stops.
	// Slack delivers this as the bare emoji name (no colons). Threads are
	// still created only by @mention — the switch never boots a session.
	reactionTrigger = "robot_face" // 🤖

	// queueReactionDelay suppresses the ⏳ reaction when the pool dispatches
	// fast enough that the operator wouldn't see it anyway. Only sessions
	// that are still waiting after this delay get the queue indicator.
	queueReactionDelay = 3 * time.Second

	// statusAnimInterval drives the animated assistant banner. On each tick
	// the banner repaints with a (varied) phrase plus a cycling "." / ".." /
	// "..." suffix, so the operator sees the agent is alive even on a long
	// tool-use turn with no text deltas. It doubles as the keep-alive Slack
	// needs (it drops the status after ~2 minutes with no reply), so it is
	// kept well under that. ~1.5s is slow enough to avoid flicker / rate
	// limits while still feeling live. Adjustable.
	statusAnimInterval = 1500 * time.Millisecond

	// staleActivityAfter is how long a banner label may stand without a new
	// event before the keep-alive stops claiming that specific activity.
	//
	// The label is set from events and nothing clears it between them, so a
	// sub-agent that goes quiet mid-run — a long model call, a wedged tool, a
	// child that died without a Done — used to leave its last activity
	// asserted indefinitely. Past this point the banner falls back to a
	// neutral "still working" rather than naming work that may be over.
	//
	// Well above a normal tool call so ordinary gaps never trip it.
	staleActivityAfter = 90 * time.Second

	// streamEditInterval throttles the live message edit during a turn. Text
	// deltas accumulate in turn.buf; a ticker flushes the buffer with one
	// chat.update per interval (NOT one per delta), so the reply grows like
	// typing without tripping Slack's ~1/sec chat.update rate limit.
	// Adjustable — raise it if the bot runs across many busy channels.
	streamEditInterval = 1500 * time.Millisecond
)

// Footer (status field) state labels — the short word shown in the composer
// footer, with an animated dot suffix appended. Change these to rename the
// footer states. footerState() maps a detailed activity label to one of them.
const (
	footerThinking = "Thinking" // reasoning / streaming text
	footerWorking  = "Working"  // a tool is running
	footerIdle     = "Idle"     // no activity yet
)

// Back-compat aliases used elsewhere as the generic phase labels.
const (
	statusLabelThinking = footerThinking
	statusLabelWorking  = footerWorking
)

const (
	// subAgentArrow separates a relayed sub-agent's name from the activity it
	// is doing ("researcher → Reading store.go"). Declared once because the
	// label is written in one place and parsed back in another (footerState),
	// and a mismatch there silently degrades every child phase to "Working".
	subAgentArrow = " → "

	// traceMax caps how many recent activity lines the loading bubble keeps
	// (Slack rotates through them). bubbleLineMax clips each line so a long
	// command stays short and Slack accepts it.
	traceMax      = 5
	bubbleLineMax = 40
)

// turn holds the per-turn state for a Slack session (thread). A new turn
// is created each time the user sends a message to the thread. All fields
// are protected by Channel.mu.
//
// Key invariant: when handleMessage replaces an old turn with a new one,
// it carries over the accumulated text so TextDelta events that arrive
// between the old and new turn boundaries are not dropped.
type turn struct {
	channelID  string
	threadTS   string // native Slack thread_ts — used for replies/status (NOT the namespaced session key)
	msgTS      string // ts of the user message — used for reactions
	buf        strings.Builder
	hasStarted bool // true after first TextDelta (banner already set)
	// segStart is where the text after the turn's last tool call starts
	// in buf, lastSeg the latest non-empty text before it. The reply a
	// thread gets is that last text (replyText), not the narration the
	// agent wrote between tools.
	segStart int
	lastSeg  string
	// reopens counts the turns that reused this entry (reopenTurn): a
	// dropped in-between line checks it to see a later turn
	// (FollowDropped).
	reopens int
	// postedInThread is set when a tool call of the turn wrote into this
	// thread itself (a Slack send/update op naming its channel and
	// thread_ts). The agent delivered its answer that way, so a turn
	// closing on a tool or a bare [silent] posts nothing instead of the
	// narration it wrote before its last tools.
	postedInThread bool
	// postedTextInThread: one of those tool writes was a message (send
	// or update), not only a file. A person's turn that posted its answer
	// that way needs no closing line (emptyHumanReply).
	postedTextInThread bool
	// untyped is set when the running turn was not started by a message
	// in this thread: a teammate's task or result, a schedule, the web
	// UI (ensureTurn, reopenTurn). Nobody here waits on its narration,
	// so the thread gets only the text after its last tool call.
	untyped bool
	// human is set when a person's mention or DM in this thread started
	// the running turn (not a listen reply, a workflow brief or anything
	// untyped). Its reply always posts, [silent] stripped wherever it
	// sits, unless quiet: that person asked for no reply.
	human, quiet bool
	// answered is set once any reply of the agent reached the thread
	// since the person's message (a Done with text, or a message tool).
	// A later Done with nothing (a queued event's empty result) is not
	// that person's unanswered turn: no emptyHumanReply then.
	answered bool
	// emptyWhy is why the last Done had nothing to post (emptyReason),
	// logged when the thread settles (armEmptyReply).
	emptyWhy string
	// emptySilent: that empty Done closed on a [silent] marker, so the
	// agent chose silence for a person's turn (armEmptyReply nudges it).
	emptySilent bool
	// nudged is set once the turn was sent its one follow-up asking for
	// the answer it closed with [silent] instead (armEmptyReply). A second
	// empty Done then posts emptyNetLine.
	nudged bool
	// sendCtx is the context the person's message was sent to the pool
	// with (who, as which wick user), reused for that follow-up.
	sendCtx context.Context
	// running is true while this turn is still in flight. The turn ENTRY
	// outlives the turn itself — threadTS/msgTS stay readable for reactions,
	// approvals and the status heartbeat after the reply lands — so presence
	// in the turns map does not mean "still working". Set when the turn is
	// created, cleared on Done/Error.
	//
	// HasLiveTurn reads this: relaying a sub-agent's progress onto a thread
	// whose turn finished long ago would paint a banner nobody is waiting on.
	running bool
	// mentionFrom names who sent the mention (or workflow brief) this turn
	// is still answering. A listen reply that joins the turn before the
	// answer lands carries it in its note, so the agent does not read the
	// whole turn as one that only needs [silent] or a reaction.
	mentionFrom string
	// queueTimer fires after queueReactionDelay if the pool hasn't accepted
	// the message yet. Cancelled (and set to nil) on successful dispatch
	// so a fast-path send never flashes the ⏳ reaction.
	queueTimer *time.Timer
	// queueShown is set when queueTimer actually fired and added ⏳, so
	// downstream cleanup knows to remove it.
	queueShown bool
	// statusTicker re-asserts the loading bubble every statusAnimInterval
	// while the turn is running: it keeps the bubble alive (Slack drops the
	// status after a 2-minute timeout and on any posted reply) and re-sends
	// loading_messages so it never reverts to Slack's defaults. Stopped (and
	// set to nil) on Done/Error.
	statusTicker *time.Ticker
	statusStop   chan struct{}
	// statusLabel is the latest detailed activity, used for the footer state.
	statusLabel string
	// trace is the recent activity history shown (rotating) in the loading
	// bubble — most recent last, capped at traceMax. Each push appends the
	// latest activity line ("Thinking", "Bash: …", "Read: …").
	trace []string
	// dotPhase cycles 0→1→2→3 each animation tick for the footer's animated
	// "." / ".." / "..." suffix.
	dotPhase int
	// liveTS is the ts of the streaming reply message edited in place via
	// chat.update while the turn produces text. Empty until the first flush
	// posts it. Reset on Done so the next turn starts a fresh message.
	liveTS string
	// lastSent is the body text last written to the live message. The Done
	// reconcile compares the final text against it: equal → skip the update
	// entirely (0 API calls); different → one final chat.update.
	lastSent string
	// sourceNames is the Team roster the turn's source tags are named
	// from, resolved once per turn (sourceNamesSet) rather than on every
	// live edit. Cleared when the reply is settled.
	sourceNames    map[string]string
	sourceNamesSet bool
	// interim follows the turn's team_message calls: while it holds, the
	// live message is not edited and the Done decides whether the text
	// is the lead's in-between line (agentchannels.InterimTurn).
	interim agentchannels.InterimTurn
	// editTicker flushes turn.buf to the live message every streamEditInterval
	// while text is still streaming. Stopped (and set to nil) on Done/Error.
	editTicker *time.Ticker
	editStop   chan struct{}
	// approval tracking
	pendingApprovalID    string // gate request UUID while waiting for decision
	pendingApprovalMsgTS string // ts of the Slack approval message (for update)
	// detachedNoticeTS is the ts of the "leader stopped, sub-agents still
	// running" notice. Kept so the notice is posted ONCE and then edited in
	// place as survivors finish — a fresh message per change would bury the
	// thread under near-identical updates.
	detachedNoticeTS string
	// detachedNoticeText is the body last written to that notice, so an
	// unchanged survivor list costs no API call.
	detachedNoticeText string
	// lastActivity is when the banner label last changed. The keep-alive uses
	// it to age out a stale label: a sub-agent that goes quiet mid-run (a long
	// model call, a wedged tool) would otherwise leave "researcher → Working"
	// asserted forever, which reads as live work when nothing is moving.
	lastActivity time.Time
	// staleShown is set once the label has been aged out, so the downgrade is
	// painted once rather than on every tick.
	staleShown bool

	// Background sub-agent banner (see background.go). bgAgents is the last
	// reported set of this session's background sub-agents still queued or
	// running; bgCheckedAt is when that set was last confirmed, which the
	// banner ages against the same staleActivityAfter as a label.
	bgAgents     []agentchannels.DetachedSurvivor
	bgCheckedAt  time.Time
	bgRechecking bool
	// bgPaintedAt is when the background banner was last written; a set
	// of only teammates repaints on teammateKeepAlive, not every tick.
	bgPaintedAt time.Time
	// bgTicker keeps the banner alive once the leader's own turn has ended;
	// it never runs alongside statusTicker. Stopped (and set to nil) when the
	// set empties, a new turn takes over, or the turn is replaced.
	bgTicker *time.Ticker
	bgStop   chan struct{}
	bgDot    int
}

// carryOver copies in-flight streaming state from a superseded turn so a
// follow-up message arriving mid-turn continues the same live reply instead
// of orphaning it.
func (t *turn) carryOver(old *turn) {
	t.buf.WriteString(old.buf.String())
	t.hasStarted = old.hasStarted
	t.segStart, t.lastSeg = old.segStart, old.lastSeg
	t.postedInThread = old.postedInThread
	t.postedTextInThread = old.postedTextInThread
	// Keep pointing at the live message: dropping these makes finalizeReply
	// post a fresh message and strand the streamed one mid-word.
	t.liveTS = old.liveTS
	t.lastSent = old.lastSent
	// The hold goes with the text: the Done of this turn decides it.
	t.interim = old.interim
	// Background sub-agents outlive any one turn: the new turn inherits the
	// set so it can put the banner back when it ends, and the old turn's
	// keep-alive stops because this turn's own banner takes over.
	t.bgAgents = old.bgAgents
	t.bgCheckedAt = old.bgCheckedAt
	old.stopBackgroundBanner()
}

// Channel implements agentchannels.Channel for Slack, supporting both
// Socket Mode (default — no public URL required) and HTTP Event API
// (requires public URL).
//
// Lifecycle (per incoming message):
//  1. Parse event → extract channel_id, thread_ts, user_id, text
//  2. Access control check (everyone / users / groups)
//  3. Meta-command intercept (dashboard, reset, status, log, agent)
//  4. Dispatch to pool via sendFn
//  5. On agent events: update reactions + post chunked final reply
//
// Hot-reload: call Reload(ctx, newCfg, pubURL) to apply new credentials
// without restarting the server.
type Channel struct {
	sendFn      agentchannels.SendFunc
	ownerFn     func(ctx context.Context, sessionID, userID string)
	ownerUserID string // wick user who owns this channel row; empty = App Owner
	// deliveryFn records whether a turn's reply reached its Slack thread.
	// nil = not recorded (tests, installs without the agents UI).
	deliveryFn DeliveryFunc

	// identitySink persists the bot identity (id, display name, team) the
	// moment auth.test resolves it, so the next boot can label this
	// instance without asking Slack again. Guarded by cfgMu.
	identitySink func(botUserID, botName, teamName string)

	// identityToken is the bot token the cached identity belongs to. A
	// config reload that keeps the same token reuses the cache; a new
	// token means a (possibly) different bot, so the identity is
	// re-resolved. Guarded by cfgMu.
	identityToken string

	// sessionPrefix namespaces this instance's session keys so multiple
	// Slack bots (per-user owners, possibly across different workspaces)
	// never collide on a shared threadTS. Set by the registry/setup composer
	// to the instance key plus a separator (e.g. "slack:__owner__:" or
	// "slack:<wickUserID>:"). Empty for a lone unkeyed channel.
	//
	// Invariant: the value passed to sendFn and stored as the turns map key
	// is always sessionPrefix+threadTS; the bare threadTS is kept on each
	// turn for Slack API calls (replies, reactions, status). See sessionKey
	// and the turn.threadTS field.
	sessionPrefix string

	// dmMainFn, when set, names the session a DM from a wick user continues
	// (a Team agent's main chat); dmMain remembers which sessions those are
	// so their turn is let go once answered. See agent_dm.go.
	dmMainFn DMMainFn
	dmMain   sync.Map
	// dmThreadSeen is dmThreadKey → newest ts a main chat has read in that
	// DM thread (see dmThreadContext).
	dmThreadSeen sync.Map

	// personas is session key → Persona of the Instant agent answering it
	// (zero Persona = wick itself); customizeDenied is set once the token
	// proved to lack chat:write.customize. See instant.go.
	personas        sync.Map
	customizeDenied atomic.Bool
	// botAvatar caches this bot's own name and avatar (bot user id → [name, icon]).
	botAvatar sync.Map
	// mainThreads remembers, per session thread ("chat/ts"), the thread a
	// mirror thread links to ([chat, ts], empty when none): its access
	// cards go there.
	mainThreads sync.Map

	// eventsSeen is event subscription name → last receipt, for the
	// health matrix's "never received since boot" warning.
	eventsSeen sync.Map
	// promptsFn feeds assistant_thread_started (assistant_thread.go).
	promptsFn PromptsFn
	// matrixAPIURL points the matrix's auth.test at a stub in tests.
	matrixAPIURL string

	// bgKeepAlive / bgTick override teammateKeepAlive and the background
	// banner's tick (statusAnimInterval) — tests only. Guarded by mu.
	bgKeepAlive time.Duration
	bgTick      time.Duration

	cfgMu     sync.Mutex
	cfgCards  map[string]cfgCardRef // open Fill in cards by "session|instance"; guarded by cfgMu
	cfgClosed map[string]bool       // ts of Fill in cards already closed; guarded by cfgMu
	cfg       agentconfig.SlackChannelConfig
	pubURL    string
	api       *slackgo.Client
	socket    *socketmode.Client
	botUserID string // Slack user ID of the bot itself (U...), resolved via auth.test
	// threadStarters caches who opened each thread ("C…/ts" → U…), for
	// directListenReply.
	threadStarters sync.Map
	botUserName    string           // Slack handle of the bot (resp.User)
	teamName       string           // Workspace display name (resp.Team)
	teamDomain     string           // Workspace subdomain extracted from resp.URL
	connectorToken ConnectorTokenFn // optional; nil = no user-token DM support
	wickUserIDFn   WickUserIDFn     // optional; resolves Slack user ID → wick user ID

	// App-token rotation (rotate.go). rot, persistAppToken, loadAppToken,
	// pending, oauthURL, rotAliases and socketCancel are guarded by cfgMu;
	// rotMu makes the refresh single-flight; socketCycled marks a socket
	// run ended on purpose by cycleSocket.
	rotMu           sync.Mutex
	rot             rotationState
	persistAppToken PersistAppTokenFn
	loadAppToken    LoadAppTokenFn
	pending         *rotatedPair // rotated pair the store does not hold yet
	oauthURL        string       // oauth.v2.access base in tests; "" = slackOAuthURL
	rotAliases      map[string]string
	rotAliasOrder   []string
	socketCancel    context.CancelFunc
	socketCycled    atomic.Bool

	// botTurns counts recent bot-triggered turns per session (allowBotTurn).
	botTurnsMu sync.Mutex
	botTurns   map[string][]time.Time

	// userGroups caches usergroups.list (with members) for userGroupsTTL so
	// every mention does not ask Slack again (resolveUserGroups).
	userGroupsMu sync.Mutex
	userGroups   []slackgo.UserGroup
	userGroupsAt time.Time

	// users resolves a Slack sender's EMAIL to a wick user, and creates one
	// when auto-register is on. Email is the only field both sides agree on,
	// so it is the join key; wickUserIDFn above only covers senders who
	// already completed an OAuth connect. nil = identity mapping disabled,
	// which falls back to the channel-owner behaviour.
	users UserResolver

	mu    sync.Mutex
	turns map[string]*turn
	// liveLocks serialises, per session key, the live-message flush against
	// the Done reconcile (see liveLock). Guarded by mu; created lazily.
	liveLocks map[string]*sync.Mutex

	// autoReply is the set of namespaced session keys whose thread has the
	// 🤖 switch on its parent message. While a key is present, channel
	// replies in that thread are dispatched to the agent without requiring
	// an @mention (see handleMessage). Toggled by handleReactionAdded /
	// handleReactionRemoved. In-memory only — switches reset on restart;
	// re-react to re-arm. Guarded by mu.
	autoReply map[string]bool

	// listenWaits holds, per session key, the reply a listening thread is
	// waiting out its delay on (listen.go). Lazily created; guarded by mu.
	listenWaits map[string]*listenWait
	// listenPromptSeen: per session key, the LISTEN.md instructions its
	// process got in its system prompt (ListenPrompt).
	listenPromptMu   sync.Mutex
	listenPromptSeen map[string]string
	// listenDispatchHook replaces the turn a held reply starts (tests).
	listenDispatchHook func(sessionID string, ev *slackevents.MessageEvent, waited time.Duration, others bool)
	// heldFn records where a held reply stands for the web UI (SetHeldFn).
	heldFn HeldFn
	// replyHeldFn is told about a reply finalReply held: [silent] after
	// real text in a turn nobody typed (SetReplyHeldFn).
	replyHeldFn func(sessionID, text string)
	// emptyNetFn is told when a person's turn stayed empty even after its
	// [silent] follow-up and emptyNetLine was posted (SetEmptyNetFn).
	emptyNetFn func(sessionID, why string)
	// stopFn stops a session's running turn on a Stop button click
	// (SetStopFn, session_stop.go).
	stopFn StopFn
	// heardFn records each reply a listening thread hears (SetHeardFn).
	heardFn HeldFn
	// heardNames caches the display names heardName looked up (guarded by
	// userDisplayMu), apart from userDisplayCache: no wick mapping here.
	heardNames map[string]string
	// heardWick caches heardWickUser's answers, same guard.
	heardWick map[string]string
	// listenBotRuns counts, per session, the listening turns in a row that
	// only bot replies started (listenBotStreak), guarded by mu.
	listenBotRuns map[string]int
	// working is where each session's ⏳ sits while its turn runs.
	working map[string]workingMark

	// userTokenCache maps Slack user ID → resolved xoxp token.
	// Avoids repeated connectorToken lookups on every send call.
	userTokenMu    sync.RWMutex
	userTokenCache map[string]string

	// userDisplayCache maps Slack user ID → the resolved sender identity
	// carried with every inbound turn, so the agent always knows who spoke
	// (matters in multi-user threads, and for picking the right connector
	// when replying). Cached because resolving needs a users.info API call
	// per user; the directory rarely changes mid-session.
	//
	// Entries are handed out as copies — a caller that mutates its sender
	// must not reach back into the cache and rename the person for everyone.
	userDisplayMu    sync.RWMutex
	userDisplayCache map[string]*store.Sender

	// tokenRefreshFn rebuilds the full userID→token map from connector rows.
	// Wired at startup via SetTokenRefreshFn; triggered on-demand when a
	// lookup misses and on a 5-minute background ticker.
	tokenRefreshFn   func(ctx context.Context) map[string]string
	tokenRefreshedAt time.Time
	tokenRefreshMu   sync.Mutex

	approveFn agentchannels.ApproveFn
	// bgRecheck re-reads a session's live background sub-agents when the
	// banner has gone stale. Guarded by cfgMu. nil = no re-check.
	bgRecheck      agentchannels.BackgroundRecheckFn
	sessions       agentchannels.SessionChecker
	onSessionStart agentchannels.SessionStartHook

	// workflowEmit fires for every inbound Slack event the operator
	// might wire as a workflow trigger (messages, interactions, slash
	// commands, view submissions, …). nil when no workflow router is
	// attached; channel-only deployments leave it nil with no overhead.
	workflowEmit WorkflowEventSink
	// workflowWants says whether an enabled workflow listens to an event
	// (SetWorkflowWants); nil = no.
	workflowWants func(event string) bool

	// halted is set by Stop (the instance is being retired: switched
	// off, removed) and cleared only by Start; Reload and the watchdog
	// restart the run without touching it. Written under runMu so a Stop
	// racing a run beginning cannot end with a retired instance serving;
	// read lock-free by the webhook handler. The registry already routes
	// past a removed instance — this is the second line.
	halted atomic.Bool

	runMu     sync.Mutex
	runCancel context.CancelFunc
	runWg     runTracker
	runGen    uint64 // bumped per run, so a stale watchdog cannot restart a newer run

	// reloadMu serializes Reload: a config save and a health-check
	// Reconnect landing together each stopped and started the instance,
	// and the loser could leave it with no live socket at all.
	reloadMu sync.Mutex

	// socketState tracks the current Socket Mode connection lifecycle so
	// the integration test panel can report "subscribed / not subscribed"
	// without re-initiating a connection. Empty when not started or when
	// running in HTTP mode. Updated by handleSocketEvent.
	socketMu    sync.RWMutex
	socketState string // "", "starting", "connecting", "connected", "error", "disconnected"
	socketAt    time.Time

	// unboundWarned holds the sessions already reported as having nowhere to
	// deliver to, so ensureTurn — which runs on every streamed delta — says it
	// once per session instead of thousands of times. Cleared as soon as a
	// binding turns up, so a session that is fixed and later breaks again is
	// reported again. Zero value is usable; no constructor wiring needed.
	unboundWarned sync.Map
}

// New builds a Slack Channel from the operator-supplied config alone.
// All other dependencies are wired by *agentchannels.Registry via the
// corresponding Set* setters before Start.
func New(cfg agentconfig.SlackChannelConfig) *Channel {
	ch := &Channel{
		turns:            make(map[string]*turn),
		userTokenCache:   make(map[string]string),
		userDisplayCache: make(map[string]*store.Sender),
		autoReply:        make(map[string]bool),
	}
	ch.applyConfig(cfg, "")
	return ch
}

// NewWithOwner creates a Slack Channel tied to a specific wick user owner.
// ownerUserID="" means the App Owner's channel (user_id = NULL row).
func NewWithOwner(cfg agentconfig.SlackChannelConfig, ownerUserID string) *Channel {
	return NewWithOwnerCached(cfg, ownerUserID, "", "", "")
}

// NewWithOwnerCached is NewWithOwner with the bot identity already known
// — the values this instance cached in its channel row on a previous
// run. Seeded before the first applyConfig so boot costs no auth.test
// call: the identity is treated as valid for the token it was resolved
// with, and re-resolved as soon as that token changes (or on the next
// Socket Mode connect, which always re-asks).
func NewWithOwnerCached(cfg agentconfig.SlackChannelConfig, ownerUserID, botUserID, botName, teamName string) *Channel {
	ch := &Channel{
		turns:            make(map[string]*turn),
		userTokenCache:   make(map[string]string),
		userDisplayCache: make(map[string]*store.Sender),
		autoReply:        make(map[string]bool),
	}
	ch.ownerUserID = ownerUserID
	ch.SeedIdentity(botUserID, botName, teamName)
	if botUserID != "" {
		ch.identityToken = cfg.BotToken
	}
	ch.applyConfig(cfg, "")
	return ch
}

// SetSendFunc satisfies channels.SendFuncSetter.
func (s *Channel) SetSendFunc(fn agentchannels.SendFunc) { s.sendFn = fn }

// sendCtx returns a dispatch context stamped with this instance's
// configured project. All Slack instances share one SendFunc closure, so
// the closure cannot tell which bot a message came from — the instance
// has to say so itself. Reads cfg under cfgMu so a concurrent Reload
// (project changed in the UI) is picked up without a restart.
func (s *Channel) sendCtx(ctx context.Context) context.Context {
	return s.sendCtxAs(ctx, "")
}

// sendCtxAs is sendCtx plus the wick user this dispatch is on behalf of.
//
// The pool compares that id against the one baked into a running
// subprocess to decide reuse-vs-respawn. Passing "" keeps the old
// behaviour (callerless dispatch, always reuse), so only paths that have
// actually resolved a sender should supply one.
func (s *Channel) sendCtxAs(ctx context.Context, callerUserID string) context.Context {
	s.cfgMu.Lock()
	pid := s.cfg.ProjectID
	s.cfgMu.Unlock()
	ctx = agentchannels.WithChannelProject(ctx, pid)
	return agentchannels.WithCallerUserID(ctx, callerUserID)
}

// SetOwnerFn wires a function that stamps a wick user ID on a session.
func (s *Channel) SetOwnerFn(fn func(ctx context.Context, sessionID, userID string)) {
	s.ownerFn = fn
}

// SetSessionPrefix namespaces this instance's session keys. Called by the
// setup composer with the registry instance key + separator so two Slack
// bots never share a session/pool entry on a coincidentally-equal threadTS
// (e.g. the same timestamp produced in two different workspaces). Safe to
// call once before Start.
func (s *Channel) SetSessionPrefix(prefix string) {
	s.cfgMu.Lock()
	s.sessionPrefix = prefix
	s.cfgMu.Unlock()
}

// sessionKey returns the namespaced session key for a Slack thread:
// sessionPrefix + threadTS. This is the value handed to the pool and used
// as the turns map key, guaranteeing per-instance isolation.
func (s *Channel) sessionKey(threadTS string) string {
	s.cfgMu.Lock()
	p := s.sessionPrefix
	s.cfgMu.Unlock()
	return p + threadTS
}

// persistThreadBinding records where this session's replies belong, so a
// later turn can be delivered even if THIS process never sees the message
// that starts it. Cheap to call on every message: the store skips the write
// when nothing changed.
func (s *Channel) persistThreadBinding(sessionID, channelID, threadTS string) {
	s.persistThreadBindingSeen(sessionID, channelID, threadTS, "")
}

// persistThreadBindingSeen is persistThreadBinding that also records seenTS
// as the newest thread message the session has seen ("" keeps the stored
// one; the store never moves it back). It works before the session exists,
// so a brand-new thread starts with its first message already seen.
func (s *Channel) persistThreadBindingSeen(sessionID, channelID, threadTS, seenTS string) {
	if s.sessions == nil || sessionID == "" || channelID == "" {
		return
	}
	s.sessions.SetThreadBinding(sessionID, agentchannels.ThreadBinding{
		Channel:    "slack",
		ChatID:     channelID,
		ThreadID:   threadTS,
		Instance:   s.sessionPrefixSnapshot(),
		LastSeenTS: seenTS,
	})
}

func (s *Channel) sessionPrefixSnapshot() string {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return s.sessionPrefix
}

// ensureTurn returns the turn to deliver a session's output to, restoring it
// from the persisted binding when this process never registered one.
//
// The turns map is in-memory, and it is populated by the code path that
// RECEIVES a Slack message. Two turns therefore had nowhere to go and were
// dropped in silence: a reply typed in the WEB UI of a Slack-originated
// session after a restart, and a session created by a WORKFLOW whose turn was
// registered by a process that has since handed over. In both cases the agent
// answered and the answer never reached the thread.
//
// Returns nil when the session is not ours or has no binding — a UI-only
// session must not be answered into a Slack channel.
func (s *Channel) ensureTurn(sessionKey string) *turn {
	s.mu.Lock()
	if t := s.turns[sessionKey]; t != nil && t.channelID != "" {
		s.mu.Unlock()
		return t
	}
	s.mu.Unlock()

	if s.sessions == nil || !s.OwnsSession(sessionKey) {
		return nil
	}
	b, ok := s.sessions.ThreadBinding(sessionKey)
	if !ok || b.Channel != "slack" || b.ChatID == "" {
		s.warnUnbound(sessionKey)
		return nil
	}
	threadTS := b.ThreadID
	if threadTS == "" {
		// The key IS the prefix plus the thread ts, so the thread survives
		// even a binding written before ThreadID was recorded.
		threadTS = strings.TrimPrefix(sessionKey, s.sessionPrefixSnapshot())
	}
	if threadTS == "" {
		s.warnUnbound(sessionKey)
		return nil
	}
	s.unboundWarned.Delete(sessionKey)

	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.turns[sessionKey]; t != nil && t.channelID != "" {
		return t
	}
	t := &turn{
		channelID: b.ChatID, threadTS: threadTS,
		running: true, lastActivity: time.Now(), untyped: true,
	}
	s.turns[sessionKey] = t
	log.Info().Str("channel", "slack").Str("session", sessionKey).
		Str("slack_channel", b.ChatID).Str("thread_ts", threadTS).
		Msg("turn restored from the session's stored thread binding")
	return t
}

// warnUnbound reports, once per session, that a turn finished with nowhere to
// deliver it.
//
// ensureTurn returning nil is silent ABOVE this point on purpose: NotifyState
// runs for every session on every channel, so a web-only conversation would
// log on every turn it ever takes. Past the OwnsSession check the shape is
// different — the session key carries THIS instance's prefix, so its reply
// belongs in a Slack thread and a missing binding is a fault, not a normal
// session that simply lives elsewhere.
//
// It is a fault worth a line because the binding is only ever written by an
// inbound path (a message in the thread, or a workflow handing work to one).
// A session whose turns all arrive from a SCHEDULE never takes that path, so
// it can lose a reply every day and produce no error, no reaction and no log —
// the schedule still records "delivered". The only signal left was somebody
// eventually noticing the report never came.
func (s *Channel) warnUnbound(sessionKey string) {
	if _, seen := s.unboundWarned.LoadOrStore(sessionKey, struct{}{}); seen {
		return
	}
	log.Warn().Str("channel", "slack").Str("session", sessionKey).
		Msg("no thread binding for a session this instance owns — its reply is dropped; the binding is recorded when someone posts in the thread, so a schedule-only session never gets one")
}

// API returns the live Slack web-API client. Returns nil when the
// channel isn't configured yet — callers must nil-check before use.
// The workflow action subpackage (slack/workflow) uses this to invoke
// chat.postMessage, views.open, reactions.add, etc.
func (s *Channel) API() *slackgo.Client {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return s.api
}

// SetPublicURL satisfies channels.PublicURLSetter.
func (s *Channel) SetPublicURL(u string) {
	s.cfgMu.Lock()
	s.pubURL = u
	s.cfgMu.Unlock()
}

// SetApproveFn satisfies channels.ApproveFnSetter.
func (s *Channel) SetApproveFn(fn agentchannels.ApproveFn) {
	s.mu.Lock()
	s.approveFn = fn
	s.mu.Unlock()
}

// SetSessionChecker satisfies channels.SessionCheckerSetter.
func (s *Channel) SetSessionChecker(c agentchannels.SessionChecker) { s.sessions = c }

// SetSessionStartHook satisfies channels.SessionStartHookSetter.
func (s *Channel) SetSessionStartHook(fn agentchannels.SessionStartHook) {
	s.onSessionStart = fn
}

// SetTokenRefreshFn wires a function that rebuilds the full userID→token map.
// Called at startup and triggered on-demand when a lookup misses.
func (s *Channel) SetTokenRefreshFn(fn func(ctx context.Context) map[string]string) {
	s.cfgMu.Lock()
	s.tokenRefreshFn = fn
	s.cfgMu.Unlock()
}

// RefreshTokenMap rebuilds the userID→token map from connector rows.
// Debounced: skips if called within 60s of last refresh.
func (s *Channel) RefreshTokenMap(ctx context.Context) {
	s.tokenRefreshMu.Lock()
	defer s.tokenRefreshMu.Unlock()
	if time.Since(s.tokenRefreshedAt) < 60*time.Second {
		return
	}
	s.cfgMu.Lock()
	fn := s.tokenRefreshFn
	s.cfgMu.Unlock()
	if fn == nil {
		return
	}
	newMap := fn(ctx)
	s.userTokenMu.Lock()
	s.userTokenCache = newMap
	s.userTokenMu.Unlock()
	s.tokenRefreshedAt = time.Now()
	log.Info().Int("users", len(newMap)).Msg("slack: user token map refreshed")
}

// Serving reports whether the instance takes webhook events: false once
// stopped, until a run begins again. The fan-in dispatcher prefers a
// serving instance.
func (s *Channel) Serving() bool { return !s.halted.Load() }

// eventsRoute is the Slack Events API webhook route.
const eventsRoute = "POST /integrations/slack/events"

// VerifiesRoute satisfies channels.RequestVerifier: only the events route
// is signed by Slack; /send and the avatar route are not.
func (s *Channel) VerifiesRoute(path string) bool { return path == eventsRoute }

// VerifiesRequest satisfies channels.RequestVerifier: body is signed with
// this instance's signing secret. Lets the registry route a shared events
// route to the right bot instead of the first one mounted.
func (s *Channel) VerifiesRequest(h http.Header, body []byte) bool {
	s.cfgMu.Lock()
	secret := s.cfg.SigningSecret
	s.cfgMu.Unlock()
	return secret != "" && verifySlackSignature(h, body, secret) == nil
}

// HTTPHandlers satisfies channels.MultiHTTPHandlerProvider.
// Returns two routes:
//   - POST /integrations/slack/events — inbound Slack webhook
//   - POST /integrations/slack/send   — local agent proxy, no external auth
//
// OAuth routes (start/callback) have moved to the generic connector manager
// at /manager/connectors/slack/oauth/* and are no longer registered here.
func (s *Channel) HTTPHandlers() map[string]http.Handler {
	return map[string]http.Handler{
		eventsRoute:                     s.HTTPHandler(),
		"POST /integrations/slack/send": s.sendHandler(),
		"GET " + avatarPath + "{file}":  avatarHandler(),
	}
}

// applyConfig replaces cfg/pubURL/api/socket atomically.
// Also resolves the bot's own Slack user ID via auth.test so the footer
// can render as a proper @mention ("Sent using <@UBOT123>").
func (s *Channel) applyConfig(cfg agentconfig.SlackChannelConfig, pubURL string) {
	s.cfgMu.Lock()
	// sameLineage: the reload carries a token of the rotation lineage
	// already in use. When the store holds the very token in use, the
	// store wins (a refresh token, client ID or secret pasted since is
	// taken). When it holds an OLDER token this instance already rotated
	// away from (a failed or overwritten save), the newest pair in memory
	// is kept — the older refresh token is spent — and queued to be
	// written back.
	cur := s.cfg
	sameLineage := cfg.AppToken != "" && IsRotatingAppToken(cur.AppToken) &&
		s.tokenOriginLocked(cfg.AppToken) == s.tokenOriginLocked(cur.AppToken)
	storeIsOlder := sameLineage && cfg.AppToken != cur.AppToken
	credsChanged := false
	if storeIsOlder {
		cfg.AppToken = cur.AppToken
		cfg.AppRefreshToken = cur.AppRefreshToken
		cfg.AppTokenExpiresAt = cur.AppTokenExpiresAt
	} else if sameLineage {
		credsChanged = cfg.AppRefreshToken != cur.AppRefreshToken ||
			cfg.ClientID != cur.ClientID || cfg.ClientSecret != cur.ClientSecret
	}
	cachedFor := s.identityToken
	botUserID, botUserName := s.botUserID, s.botUserName
	teamName, teamDomain := s.teamName, s.teamDomain
	s.cfgMu.Unlock()

	api := newBotAPI(cfg.BotToken, cfg.AppToken)
	socket := newSocketClient(api)

	// The identity is CACHED — seeded from the channel row at boot and
	// re-persisted whenever auth.test resolves it. A bot's name changes
	// about never, so re-asking Slack on every applyConfig (boot + every
	// hot-reload of an unrelated setting) is a round trip for an answer we
	// already have. Only ask when nothing is cached or the token changed.
	if cfg.BotToken != "" && (botUserID == "" || cfg.BotToken != cachedFor) {
		if resp, err := api.AuthTest(); err == nil {
			botUserID = resp.UserID
			teamName = resp.Team
			teamDomain = extractTeamDomain(resp.URL)
			botUserName = resolveBotDisplayName(api, botUserID, resp.User)
		}
	}

	slackremote.NoteWickID(botUserID)

	s.cfgMu.Lock()
	s.cfg = cfg
	s.pubURL = pubURL
	s.api = api
	s.socket = socket
	s.botUserID = botUserID
	s.botUserName = botUserName
	s.teamName = teamName
	s.teamDomain = teamDomain
	s.identityToken = cfg.BotToken
	switch {
	case !sameLineage:
		// A different token: rotation state starts over from what the
		// row says (a fresh paste carries no expiry, so it is refreshed
		// at start).
		s.rot = rotationState{}
		s.pending = nil
		if t, err := time.Parse(time.RFC3339, cfg.AppTokenExpiresAt); err == nil && IsRotatingAppToken(cfg.AppToken) {
			s.rot.expiresAt = t
		}
	case storeIsOlder:
		if s.pending == nil {
			p := rotatedPair{access: cfg.AppToken, refresh: cfg.AppRefreshToken, expiresAt: s.rot.expiresAt}
			s.pending = &p
		}
	case credsChanged && !s.rot.persistFailed:
		// New credentials: the next refresh tries them, so the error
		// about the old ones no longer applies.
		s.rot.lastError = ""
	}
	sink := s.identitySink
	s.cfgMu.Unlock()

	if sink != nil && botUserID != "" {
		sink(botUserID, botUserName, teamName)
	}
}

// BotIdentity satisfies agentchannels.IdentityCache — the bot user id,
// display name, and workspace this instance currently knows.
func (s *Channel) BotIdentity() (string, string, string) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return s.botUserID, s.botUserName, s.teamName
}

// SeedIdentity hydrates the cached bot identity from persistent storage
// (the channel's config row) before the channel ever talks to Slack, so
// pickers and labels can name the bot at boot without an API call. A
// later auth.test overwrites it with the live answer.
func (s *Channel) SeedIdentity(botUserID, botName, teamName string) {
	if botUserID == "" && botName == "" {
		return
	}
	s.cfgMu.Lock()
	if s.botUserID == "" {
		s.botUserID = botUserID
	}
	if s.botUserName == "" {
		s.botUserName = botName
	}
	if s.teamName == "" {
		s.teamName = teamName
	}
	s.cfgMu.Unlock()
}

// SetIdentitySink registers the callback that persists a freshly
// resolved bot identity. Wired by the channel setup composer to the
// agent_channels row this instance was loaded from; nil in tests.
func (s *Channel) SetIdentitySink(fn func(botUserID, botName, teamName string)) {
	s.cfgMu.Lock()
	s.identitySink = fn
	s.cfgMu.Unlock()
}

// resolveBotDisplayName returns the human-readable name Slack shows in
// the mention picker for this bot. Tries users.info → Profile.RealName
// (the "Display Name" in app settings), then Profile.DisplayName, then
// falls back to the auth.test User slug. Best-effort: any error returns
// the fallback so the status panel still renders something.
func resolveBotDisplayName(api *slackgo.Client, userID, fallback string) string {
	if userID == "" {
		return fallback
	}
	u, err := api.GetUserInfo(userID)
	if err != nil || u == nil {
		return fallback
	}
	if n := strings.TrimSpace(u.Profile.RealName); n != "" {
		return n
	}
	if n := strings.TrimSpace(u.Profile.DisplayName); n != "" {
		return n
	}
	return fallback
}

// extractTeamDomain pulls "acme" out of "https://acme.slack.com/" so
// the status panel can show a clean subdomain instead of the full URL.
func extractTeamDomain(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	rawURL = strings.TrimPrefix(rawURL, "https://")
	rawURL = strings.TrimPrefix(rawURL, "http://")
	if i := strings.Index(rawURL, "."); i > 0 {
		return rawURL[:i]
	}
	return rawURL
}

// Name satisfies Channel.
func (s *Channel) Name() string { return "slack" }

// IsConfigured returns true when the config has the minimum required
// fields to start. Required fields by mode:
//   - socket: BotToken + AppToken
//   - http:   BotToken + SigningSecret
func (s *Channel) IsConfigured() bool {
	s.cfgMu.Lock()
	cfg := s.cfg
	s.cfgMu.Unlock()
	if cfg.BotToken == "" {
		return false
	}
	if cfg.Mode == "http" {
		return cfg.SigningSecret != ""
	}
	return cfg.AppToken != ""
}

// socketStartTimeout is how long a socket run may go without even reporting
// "connecting" before the watchdog restarts the instance. A var for tests.
var socketStartTimeout = 60 * time.Second

// Start begins listening for Slack events. Blocks until ctx is cancelled
// or Stop/Reload is called.
func (s *Channel) Start(ctx context.Context) error {
	// A draining process gave its channels to the successor: an instance
	// added or switched on here now would listen beside it.
	if upgrade.ChannelsReleased() {
		log.Info().Str("channel", "slack").Str("bot", s.logBot()).Msg("not started — channels handed to the new build")
		return nil
	}
	s.runMu.Lock()
	s.halted.Store(false)
	s.runMu.Unlock()
	runCtx, gen, done := s.beginRun(ctx)
	defer done()
	return s.serve(ctx, runCtx, gen)
}

// beginRun registers a run — its cancel func and its place in runWg — before
// any goroutine starts, so a Stop or Reload issued right after always sees
// (and waits for) the run it is replacing.
func (s *Channel) beginRun(ctx context.Context) (context.Context, uint64, func()) {
	runCtx, runCancel := context.WithCancel(ctx)
	s.runMu.Lock()
	s.runCancel = runCancel
	s.runGen++
	gen := s.runGen
	s.runWg.add()
	s.runMu.Unlock()
	return runCtx, gen, func() {
		runCancel()
		s.runWg.done()
	}
}

func (s *Channel) currentRun() uint64 {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	return s.runGen
}

// logBot names the instance in lifecycle logs: one process hosts a Slack
// instance per owner and per agent, and without it a socket that never
// connected could not be told apart from its neighbours.
func (s *Channel) logBot() string {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if s.botUserName != "" {
		return s.botUserName + " (" + s.botUserID + ")"
	}
	return s.botUserID
}

func (s *Channel) serve(ctx, runCtx context.Context, gen uint64) error {
	s.cfgMu.Lock()
	cfg := s.cfg
	socket := s.socket
	s.cfgMu.Unlock()
	sockToken := cfg.AppToken // app token the current socket client was built with

	if cfg.BotToken == "" {
		return fmt.Errorf("slack: bot token is required")
	}

	if cfg.Mode == "http" {
		if cfg.SigningSecret == "" {
			return fmt.Errorf("slack: signing secret is required for http mode")
		}
		log.Info().Str("channel", "slack").Str("bot", s.logBot()).Str("mode", "http").
			Msg("started — receiving events on POST /integrations/slack/events")
		<-runCtx.Done()
		return nil
	}

	if cfg.AppToken == "" {
		return fmt.Errorf("slack: app token (xapp-...) is required for socket mode")
	}

	s.setSocketState("starting")
	log.Info().Str("channel", "slack").Str("bot", s.logBot()).Str("mode", "socket").Msg("starting")
	// A cycle requested as the previous run ended must not make this run
	// treat its first real socket failure as a planned swap.
	s.socketCycled.Store(false)

	go s.watchStart(runCtx, gen)
	go s.watchConnected(runCtx, gen)

	// Events API events are handled by a worker off the socket loop, so a
	// handler stuck on a slow Slack call never stalls the connection.
	events, stopEvents := s.startEventWorker(ctx)
	defer stopEvents()

	// A rotating app token with no known expiry (freshly pasted) is
	// refreshed before connecting so its expiry becomes known; then the
	// scheduler keeps it fresh. A failure is recorded and the current
	// token is still tried.
	rotating := IsRotatingAppToken(cfg.AppToken)
	if rotating {
		startFailed := false
		if exp := s.AppTokenRotation().ExpiresAt; exp.IsZero() || time.Until(exp) < rotateLead {
			_, rerr := s.refreshAppToken(runCtx, cfg.AppToken)
			startFailed = rerr != nil
			if runCtx.Err() != nil {
				return nil
			}
			s.cfgMu.Lock()
			socket = newSocketClient(s.api)
			s.socket = socket
			sockToken = s.cfg.AppToken
			s.cfgMu.Unlock()
		}
		// Waited for on the way out, so a Reload never overlaps the
		// previous run's scheduler.
		rotDone := make(chan struct{})
		go func() {
			defer close(rotDone)
			defer agentchannels.RecoverPanic("slack", "app token rotation")
			s.rotateLoop(runCtx, startFailed)
		}()
		defer func() { <-rotDone }()
	}

	// slack-go reconnects on its own after a dropped connection, but gives
	// up for good on a fatal one (invalid_auth, token_revoked, a 404 from
	// apps.connections.open). Without this loop the bot then stays offline
	// until its settings are saved again; with it, a fresh client retries
	// with backoff, so the bot comes back once the cause is fixed.
	retry := socketRetryMin
	fatalRefreshed := false
	for {
		started := time.Now()
		sockCtx, sockCancel := context.WithCancel(runCtx)
		s.cfgMu.Lock()
		s.socketCancel = sockCancel
		s.cfgMu.Unlock()
		err := s.runSocket(ctx, sockCtx, socket, events)
		sockCancel()
		s.cfgMu.Lock()
		s.socketCancel = nil
		s.cfgMu.Unlock()
		if runCtx.Err() != nil {
			return nil
		}
		if s.socketCycled.Swap(false) {
			// Ended on purpose after a token refresh: reconnect now.
			s.cfgMu.Lock()
			socket = newSocketClient(s.api)
			s.socket = socket
			sockToken = s.cfg.AppToken
			s.cfgMu.Unlock()
			continue
		}
		state := "disconnected"
		if isFatalSocketErr(err) {
			state = "error"
		}
		s.setSocketState(state)
		if time.Since(started) > socketRetryMax {
			retry = socketRetryMin
			fatalRefreshed = false
		}
		// An auth error on a rotating token most likely means it expired:
		// refresh once and reconnect at once, before falling back to the
		// normal backoff.
		if rotating && !fatalRefreshed && isAuthErr(err) {
			fatalRefreshed = true
			// Single-flight on the token this socket used: when the
			// scheduler already replaced it, this only reconnects.
			if _, rerr := s.refreshAppToken(runCtx, sockToken); rerr == nil {
				log.Warn().Str("channel", "slack").Str("bot", s.logBot()).Err(err).
					Msg("socket auth error, app token refreshed, reconnecting")
				s.cfgMu.Lock()
				socket = newSocketClient(s.api)
				s.socket = socket
				sockToken = s.cfg.AppToken
				s.cfgMu.Unlock()
				continue
			}
			if runCtx.Err() != nil {
				return nil
			}
		}
		log.Error().Str("channel", "slack").Str("bot", s.logBot()).Err(err).Dur("retry_in", retry).
			Msg("socket run stopped, reconnecting")

		t := time.NewTimer(retry)
		select {
		case <-runCtx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
		retry = min(retry*2, socketRetryMax)

		s.cfgMu.Lock()
		socket = newSocketClient(s.api)
		s.socket = socket
		sockToken = s.cfg.AppToken
		s.cfgMu.Unlock()
	}
}

// runSocket runs one socket client until it stops for good, handling its
// events meanwhile. Events still buffered when it stops are handled too,
// so a request Slack already delivered is not dropped.
func (s *Channel) runSocket(ctx, runCtx context.Context, socket *socketmode.Client, events chan<- slackevents.EventsAPIEvent) error {
	done := make(chan error, 1)
	go func() { done <- socketRunner(runCtx, socket) }()
	for {
		select {
		case <-runCtx.Done():
			if s.socketCycled.Load() {
				// Cycled after a token refresh while the bot keeps
				// running: let the old runner close, dropping what it
				// still delivers (see drainSocket).
				s.drainSocket(socket, done)
			}
			return nil
		case err := <-done:
			for {
				select {
				case evt := <-socket.Events:
					s.dispatchSocketEvent(ctx, evt, events)
				default:
					return err
				}
			}
		case evt, ok := <-socket.Events:
			if !ok {
				return <-done
			}
			s.dispatchSocketEvent(ctx, evt, events)
		}
	}
}

// socketDrainTimeout bounds how long a cycled socket may take to close.
var socketDrainTimeout = 10 * time.Second

// drainSocket waits (bounded) for a cancelled runner to stop, reading its
// Events so it is never stuck sending one. Those events are dropped, not
// handled: the old client's context is already cancelled, so its response
// sender is gone and an ack through it never reaches Slack. Unacked, Slack
// redelivers them on the new connection, where they are handled (and
// acked) exactly once.
func (s *Channel) drainSocket(socket *socketmode.Client, done <-chan error) {
	t := time.NewTimer(socketDrainTimeout)
	defer t.Stop()
	dropped := 0
	defer func() {
		if dropped > 0 {
			log.Info().Str("channel", "slack").Str("bot", s.logBot()).Int("events", dropped).
				Msg("cycled socket: left unacked events for Slack to redeliver")
		}
	}()
	for {
		select {
		case <-done:
			return
		case _, ok := <-socket.Events:
			if !ok {
				return
			}
			dropped++
		case <-t.C:
			return
		}
	}
}

// socketRetryMin / socketRetryMax bound the wait before a stopped socket is
// replaced; the wait doubles per failure and resets after a run that lasted.
// Vars for tests, as are socketRunner and newSocketClient.
var (
	socketRetryMin  = 5 * time.Second
	socketRetryMax  = 5 * time.Minute
	socketRunner    = func(ctx context.Context, c *socketmode.Client) error { return c.RunContext(ctx) }
	newSocketClient = func(api *slackgo.Client) *socketmode.Client { return socketmode.New(api) }
)

// isFatalSocketErr reports a credential problem: retrying still helps once
// the token is fixed, but the status should say error, not just offline.
func isFatalSocketErr(err error) bool {
	if err == nil {
		return false
	}
	switch err.Error() {
	case "invalid_auth", "account_inactive", "not_authed", "token_revoked", "token_expired":
		return true
	}
	var code slackgo.StatusCodeError
	return errors.As(err, &code) && code.Code == http.StatusNotFound
}

// watchStart restarts the instance when its socket run never got as far as
// "connecting": the bot then sits silently offline — no events, no reactions
// — until somebody happens to save its settings again.
func (s *Channel) watchStart(runCtx context.Context, gen uint64) {
	t := time.NewTimer(socketStartTimeout)
	defer t.Stop()
	select {
	case <-runCtx.Done():
		return
	case <-t.C:
	}
	if state, _ := s.SocketState(); state != "starting" || s.currentRun() != gen {
		return
	}
	log.Warn().Str("channel", "slack").Str("bot", s.logBot()).Dur("after", socketStartTimeout).
		Msg("socket never started connecting, restarting")
	s.cfgMu.Lock()
	cfg, pubURL := s.cfg, s.pubURL
	s.cfgMu.Unlock()
	go s.Reload(context.Background(), cfg, pubURL)
}

// Stop signals the current Start() to exit gracefully and retires the
// instance: its webhook handler drops events until Start is called again.
func (s *Channel) Stop() {
	s.runMu.Lock()
	s.halted.Store(true)
	s.runMu.Unlock()
	s.stopRun()
}

// stopRun ends the current run without retiring the instance — what
// Reload needs, so webhooks keep being served across a config reload.
func (s *Channel) stopRun() {
	s.runMu.Lock()
	cancel := s.runCancel
	s.runMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.setSocketState("disconnected")
}

// SocketState returns the current Socket Mode lifecycle state and when
// it was last updated. Empty state means the channel is in HTTP mode
// or has not started yet. Used by the integration test panel to report
// "subscribed / not subscribed" without re-initiating a connection.
func (s *Channel) SocketState() (string, time.Time) {
	s.socketMu.RLock()
	defer s.socketMu.RUnlock()
	return s.socketState, s.socketAt
}

func (s *Channel) setSocketState(state string) {
	s.socketMu.Lock()
	s.socketState = state
	s.socketAt = time.Now()
	s.socketMu.Unlock()
}

// refreshBotUserID re-resolves the bot's Slack user ID via auth.test and
// persists it onto the channel. Called on every successful Socket Mode
// connect so a transient AuthTest failure at applyConfig time gets
// repaired the moment we have a healthy session. No-op on http mode
// (where applyConfig's one-shot resolution is the only attempt).
func (s *Channel) refreshBotUserID(ctx context.Context) {
	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil {
		return
	}
	resp, err := api.AuthTestContext(ctx)
	if err != nil {
		log.Warn().Err(err).Str("channel", "slack").Msg("authtest after connect failed")
		return
	}
	displayName := resolveBotDisplayName(api, resp.UserID, resp.User)
	s.cfgMu.Lock()
	prev := s.botUserID
	s.botUserID = resp.UserID
	s.botUserName = displayName
	s.teamName = resp.Team
	s.teamDomain = extractTeamDomain(resp.URL)
	sink := s.identitySink
	s.cfgMu.Unlock()
	if sink != nil && resp.UserID != "" {
		sink(resp.UserID, displayName, resp.Team)
	}
	if prev != resp.UserID {
		log.Info().Str("channel", "slack").Str("bot_user_id", resp.UserID).Str("prev", prev).Msg("bot user id refreshed on connect")
	}
}

// BotUserID returns this instance's resolved bot Slack user ID (U...),
// or "" if auth.test hasn't succeeded yet. Exposed so the connector
// "Sent using @bot" footer can name the bot of the instance that OWNS a
// session — regardless of which connector instance does the actual send.
func (s *Channel) BotUserID() string {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return s.botUserID
}

// BotUserName returns this instance's bot handle (auth.test's resp.User,
// resolved to a display name), or "" before auth.test has succeeded.
// Used to label which bot a picker entry / workflow event came from when
// several Slack instances share one workspace.
func (s *Channel) BotUserName() string {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return s.botUserName
}

// OwnsSession reports whether sessionID belongs to this instance.
//
// The App Owner instance's prefix is the bare "slack-", which is ALSO a
// prefix of every per-user session ("slack-<uuid>-<ts>"). A plain
// HasPrefix would make the App Owner instance claim per-user sessions and
// stamp the wrong bot. So the App Owner case additionally requires that the
// remainder carry no further "-" segment: a Slack thread_ts is digits + ".",
// never "-", so "slack-<ts>" has none while "slack-<uuid>-<ts>" does.
// Per-user prefixes already end in "-<uuid>-" and are unambiguous.
func (s *Channel) OwnsSession(sessionID string) bool {
	s.cfgMu.Lock()
	p := s.sessionPrefix
	s.cfgMu.Unlock()
	if p == "" || !strings.HasPrefix(sessionID, p) {
		return false
	}
	rest := sessionID[len(p):]
	// App Owner prefix ("<channel>-") owns only sessions whose remainder is a
	// bare transport key with no extra "-" (which would mark a per-user id).
	if strings.Count(p, "-") == 1 {
		return !strings.Contains(rest, "-")
	}
	return true
}

// OnDetachedSurvivors satisfies channels.DetachedNoticeReceiver.
//
// Killing a leader deliberately spares its detached async sub-agents, but from
// the thread that reads as the agent stopping while work silently continues.
// This posts one notice saying what is still running, then EDITS that same
// message as the list changes — so a long-running child produces a single
// message that stays accurate, not a stream of near-identical ones.
//
// An empty survivor list rewrites the notice to say the work is done rather
// than deleting it: the thread should keep a record that work outlived the
// leader at all.
func (s *Channel) OnDetachedSurvivors(sessionKey string, survivors []agentchannels.DetachedSurvivor) {
	body := detachedNoticeBody(survivors)

	s.mu.Lock()
	t := s.turns[sessionKey]
	if t == nil {
		// No thread was ever opened for this session on this instance, so there
		// is nowhere to post. Another channel (or the web UI) owns it.
		s.mu.Unlock()
		return
	}
	// Nothing new to say — skip the API call entirely.
	if t.detachedNoticeText == body {
		s.mu.Unlock()
		return
	}
	channelID, threadTS, noticeTS := t.channelID, t.threadTS, t.detachedNoticeTS
	t.detachedNoticeText = body
	s.mu.Unlock()

	if channelID == "" || body == "" {
		return
	}

	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil {
		return
	}

	// First notice for this session → post and remember its ts. Afterwards →
	// edit that message so the thread keeps exactly one.
	if noticeTS == "" {
		var newTS string
		s.withBackoff(func() error {
			_, ts, err := api.PostMessage(
				channelID,
				slackgo.MsgOptionText(body, false),
				slackgo.MsgOptionTS(threadTS),
			)
			if err == nil {
				newTS = ts
			}
			return err
		})
		if newTS == "" {
			return
		}
		s.mu.Lock()
		if cur := s.turns[sessionKey]; cur != nil {
			cur.detachedNoticeTS = newTS
		}
		s.mu.Unlock()
		return
	}

	s.withBackoff(func() error {
		_, _, _, err := api.UpdateMessage(
			channelID, noticeTS,
			slackgo.MsgOptionText(body, false),
		)
		return err
	})
}

// detachedNoticeBody renders the survivor list as one short thread message.
func detachedNoticeBody(survivors []agentchannels.DetachedSurvivor) string {
	if len(survivors) == 0 {
		return "Agent stopped. Its background sub-agents have finished."
	}
	names := make([]string, 0, len(survivors))
	for _, sv := range survivors {
		switch {
		case sv.Handle != "" && sv.ProfileKey != "":
			names = append(names, fmt.Sprintf("%s (%s)", sv.Handle, sv.ProfileKey))
		case sv.Handle != "":
			names = append(names, sv.Handle)
		case sv.ProfileKey != "":
			names = append(names, sv.ProfileKey)
		}
	}
	if len(names) == 0 {
		names = append(names, "unnamed")
	}
	noun := "sub-agent"
	if len(names) > 1 {
		noun = "sub-agents"
	}
	return fmt.Sprintf(
		"Agent stopped, but %d background %s %s still running: %s.\nProgress continues below; results arrive when each finishes.",
		len(names), noun, pluralIsAre(len(names)), strings.Join(names, ", "),
	)
}

func pluralIsAre(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

// HasLiveTurn satisfies channels.LiveTurnReporter — reports whether this
// channel is currently rendering a status banner for sessionID. The sub-agent
// relay uses it to pick which ancestor thread a child's progress belongs on.
//
// Tests the turn's running flag, not merely its presence: a finished turn keeps
// its entry so threadTS/msgTS stay available to reactions and approvals, and
// treating that as live would relay a child's progress onto a thread whose
// conversation ended.
func (s *Channel) HasLiveTurn(sessionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.turns[sessionID]
	return t != nil && t.running
}

// Status satisfies channels.StatusReporter — returns identity + transport
// state for the admin UI panel under the Test Integration button.
func (s *Channel) Status() []agentchannels.StatusField {
	s.cfgMu.Lock()
	cfg := s.cfg
	botID := s.botUserID
	botName := s.botUserName
	teamName := s.teamName
	teamDomain := s.teamDomain
	pubURL := s.pubURL
	s.cfgMu.Unlock()

	mode := cfg.Mode
	if mode == "" {
		mode = "socket"
	}
	out := []agentchannels.StatusField{
		{Label: "Mode", Value: mode},
	}

	if mode == "socket" {
		state, at := s.SocketState()
		switch state {
		case "connected":
			out = append(out, agentchannels.StatusField{
				Label: "Subscribe",
				Value: fmt.Sprintf("connected (%s ago)", time.Since(at).Round(time.Second)),
				OK:    true,
			})
		case "starting", "connecting":
			out = append(out, agentchannels.StatusField{Label: "Subscribe", Value: "connecting…", Warn: true})
		case "error", "disconnected":
			out = append(out, agentchannels.StatusField{Label: "Subscribe", Value: state, Warn: true})
		default:
			out = append(out, agentchannels.StatusField{Label: "Subscribe", Value: "not started", Warn: true})
		}
	} else {
		// http mode
		pubURL = s.baseURL()
		if pubURL == "" {
			out = append(out, agentchannels.StatusField{Label: "Webhook", Value: "app URL not configured", Warn: true})
		} else {
			out = append(out, agentchannels.StatusField{
				Label: "Webhook",
				Value: pubURL + "/integrations/slack/events",
				OK:    true,
			})
		}
	}

	if botID != "" {
		val := botID
		if botName != "" {
			val = botName + " (" + botID + ")"
		}
		out = append(out, agentchannels.StatusField{Label: "Bot", Value: val, OK: true})
	} else {
		out = append(out, agentchannels.StatusField{Label: "Bot", Value: "unknown — auth.test pending", Warn: true})
	}

	if teamName != "" {
		val := teamName
		if teamDomain != "" {
			val = teamName + " (" + teamDomain + ".slack.com)"
		}
		out = append(out, agentchannels.StatusField{Label: "Workspace", Value: val, OK: true})
	}
	return out
}

// Reconnect re-establishes the Socket Mode connection when the current
// state is not connecting/connected. No-op when already connecting or
// connected (anti-duplicate-subscribe guard). HTTP mode is a no-op.
// Runs Reload in a goroutine so callers (health probe, test panel) do
// not block on the reconnect handshake.
func (s *Channel) Reconnect(ctx context.Context) {
	s.cfgMu.Lock()
	cfg := s.cfg
	pubURL := s.pubURL
	s.cfgMu.Unlock()
	if cfg.Mode == "http" {
		return
	}
	state, _ := s.SocketState()
	if state == "starting" || state == "connecting" || state == "connected" {
		return
	}
	go s.Reload(ctx, cfg, pubURL)
}

// Reload stops the current connection, applies new credentials, and
// restarts if the new config is valid.
func (s *Channel) Reload(ctx context.Context, cfg agentconfig.SlackChannelConfig, pubURL string) {
	// The restarted run outlives the call: a settings save passes its HTTP
	// request's context, which ends with the response and took the socket
	// (and its watchdog) down with it — the bot then sat on "connecting…"
	// for good. Stop / StopAll still end it.
	ctx = context.WithoutCancel(ctx)
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	s.stopRun()
	if !waitRuns(&s.runWg, reloadWaitTimeout) {
		// The old run is cancelled but stuck (a handler or a dial); it ends
		// on its own once unblocked. Waiting for it kept the bot offline.
		log.Warn().Str("channel", "slack").Str("bot", s.logBot()).Dur("waited", reloadWaitTimeout).
			Msg("reload: previous run still stopping, starting the new one anyway")
	}

	s.applyConfig(cfg, pubURL)

	// A retired instance (Stop: switched off, removed) takes the new
	// config but does not come back to life — a hot-reload or watchdog
	// restart landing after the switch-off must not reopen its socket.
	if s.halted.Load() {
		log.Info().Str("channel", "slack").Str("bot", s.logBot()).Msg("reload: instance stopped, not restarting")
		return
	}

	if !s.IsConfigured() {
		log.Info().Str("channel", "slack").Str("bot", s.logBot()).Msg("reload: not configured, staying stopped")
		return
	}

	log.Info().Str("channel", "slack").Str("bot", s.logBot()).Msg("reload: restarting with new config")
	// Registered before the goroutine, so the next Reload (which waits on
	// reloadMu) stops this run rather than the one before it.
	runCtx, gen, done := s.beginRun(ctx)
	go func() {
		defer done()
		defer agentchannels.RecoverPanic("slack", "reload")
		if err := s.serve(ctx, runCtx, gen); err != nil {
			log.Error().Str("channel", "slack").Str("bot", s.logBot()).Err(err).Msg("slack channel stopped after reload")
		}
	}()
}

// socketAckTimeout bounds one ack. slack-go queues acks on a small buffered
// channel its runner drains; once that runner has stopped (a socket that
// died, its buffered events still handled) a full queue would block an
// unbounded Ack forever — and with it serve, Reload and hot-reload.
var socketAckTimeout = 2 * time.Second

// ack answers a socket request on the client currently in use; serve swaps
// the client when it reconnects, so it is read under cfgMu.
func (s *Channel) ack(evt socketmode.Event) { s.ackWith(evt, nil) }

// ackWith answers a socket request with a payload (nil = empty ack).
func (s *Channel) ackWith(evt socketmode.Event, payload any) {
	s.cfgMu.Lock()
	socket := s.socket
	s.cfgMu.Unlock()
	if socket != nil && evt.Request != nil {
		ctx, cancel := context.WithTimeout(context.Background(), socketAckTimeout)
		defer cancel()
		if err := socket.AckCtx(ctx, evt.Request.EnvelopeID, payload); err != nil {
			log.Warn().Str("channel", "slack").Str("bot", s.logBot()).Err(err).Msg("socket ack not queued")
		}
	}
}

func (s *Channel) handleSocketEvent(ctx context.Context, evt socketmode.Event) {
	defer agentchannels.RecoverPanic("slack", "socket event")
	switch evt.Type {
	case socketmode.EventTypeEventsAPI:
		s.ack(evt)
		apiEvent, ok := evt.Data.(slackevents.EventsAPIEvent)
		if !ok {
			return
		}
		s.handleEventsAPI(ctx, apiEvent)
	case socketmode.EventTypeInteractive:
		cb, ok := evt.Data.(slackgo.InteractionCallback)
		if !ok {
			s.ack(evt)
			return
		}
		// Most interactions ack empty; an access-request submit answers in
		// the ack itself (a validation error, or "saving…" in place of the
		// modal) so the approver is never left looking at nothing.
		s.ackWith(evt, accessSubmitAck(cb))
		go s.handleInteraction(ctx, cb)
	case socketmode.EventTypeSlashCommand:
		// Slash commands need an immediate ack so the user doesn't see
		// "operation_timeout" in Slack. Pass-through response goes via
		// the response_url which the workflow can post to via the
		// slack.respond_url action.
		cmd, ok := evt.Data.(slackgo.SlashCommand)
		if !ok {
			s.ack(evt)
			return
		}
		s.ack(evt)
		go s.handleSlashCommand(ctx, cmd)
	case socketmode.EventTypeConnecting:
		s.setSocketState("connecting")
		log.Debug().Str("channel", "slack").Str("bot", s.logBot()).Msg("connecting")
	case socketmode.EventTypeConnected:
		s.setSocketState("connected")
		log.Info().Str("channel", "slack").Str("bot", s.logBot()).Msg("connected")
		go s.refreshBotUserID(ctx)
	case socketmode.EventTypeConnectionError:
		s.setSocketState("error")
		log.Warn().Str("channel", "slack").Str("bot", s.logBot()).Msg("connection error, will retry")

	case socketmode.EventTypeDisconnect:
		// Slack asked us to reconnect (it rotates connections); the client
		// opens a new one right away.
		s.setSocketState("connecting")
		log.Info().Str("channel", "slack").Str("bot", s.logBot()).Msg("disconnect requested, reconnecting")
	case socketmode.EventTypeInvalidAuth:
		s.setSocketState("error")
		log.Warn().Str("channel", "slack").Str("bot", s.logBot()).Msg("invalid auth")
	}
}

// handleSlashCommand fires the workflow trigger for a slash command,
// unless the bot's Shortcuts setting maps it to a built-in action.
func (s *Channel) handleSlashCommand(ctx context.Context, cmd slackgo.SlashCommand) {
	defer agentchannels.RecoverPanic("slack", "slash command")
	// A command mapped in the bot's Shortcuts setting is handled here
	// (session_secret.go) instead of firing a workflow.
	if s.handleSecretShortcut(ctx, cmd.Command, cmd.TriggerID, cmd.UserID, cmd.ChannelID, "") {
		return
	}
	s.emitWorkflow(ctx, "command", map[string]any{
		"user":         cmd.UserID,
		"command":      cmd.Command,
		"text":         cmd.Text,
		"channel_id":   cmd.ChannelID,
		"team_id":      cmd.TeamID,
		"trigger_id":   cmd.TriggerID,
		"response_url": cmd.ResponseURL,
	})
}

func (s *Channel) handleEventsAPI(ctx context.Context, outer slackevents.EventsAPIEvent) {
	defer agentchannels.RecoverPanic("slack", "events api")
	switch outer.Type {
	case slackevents.CallbackEvent:
		chType := ""
		// remoteOwned: a Slack remote agent's reply (or late reply) in its
		// turn's thread. It belongs to that turn, never to an agent here
		// as a new message.
		remoteOwned := false
		if m, ok := outer.InnerEvent.Data.(*slackevents.MessageEvent); ok {
			chType = m.ChannelType
			remoteOwned = routeToRemoteTurns(m)
		}
		s.observeEvent(observedEventName(outer.InnerEvent.Type, chType))
		switch ev := outer.InnerEvent.Data.(type) {
		case *slackevents.AppMentionEvent:
			// Another app mentioning the agent: handleMessage decides via
			// BotsMode whether it may run (default: ignored). Bot mentions
			// never reach the app_mention workflow surface, as before.
			if ev.BotID != "" {
				if slackremote.Shared.Owns(slackremote.Message{
					Channel: ev.Channel, TS: ev.TimeStamp, ThreadTS: ev.ThreadTimeStamp, User: ev.User, BotID: ev.BotID,
				}) {
					return
				}
				s.handleMessage(ctx, &slackevents.MessageEvent{
					Type:            ev.Type,
					User:            ev.User,
					BotID:           ev.BotID,
					Text:            stripBotMention(ev.Text),
					TimeStamp:       ev.TimeStamp,
					ThreadTimeStamp: ev.ThreadTimeStamp,
					Channel:         ev.Channel,
					ChannelType:     "channel",
				}, ev.Files)
				return
			}
			cleanText := stripBotMention(ev.Text)
			// Workflow surface first — emit the typed app_mention event
			// before the legacy session dispatch so workflows can route
			// mentions independently of the agent session machinery.
			s.emitWorkflow(ctx, "app_mention", map[string]any{
				"user":       ev.User,
				"text":       cleanText,
				"channel_id": ev.Channel,
				"thread":     threadKey(ev.ThreadTimeStamp, ev.TimeStamp),
				"ts":         ev.TimeStamp,
				"event_key":  slackEventKey(ev.Channel, ev.TimeStamp),
			})
			// ev.Files carries any images/attachments posted with the mention.
			// MessageEvent has no Files field, so pass them alongside — without
			// this the agent never learns the user attached anything.
			s.handleMessage(ctx, &slackevents.MessageEvent{
				Type:            ev.Type,
				User:            ev.User,
				Text:            cleanText,
				TimeStamp:       ev.TimeStamp,
				ThreadTimeStamp: ev.ThreadTimeStamp,
				Channel:         ev.Channel,
				ChannelType:     "channel",
			}, ev.Files)
		case *slackevents.MessageEvent:
			// Messages posted by OTHER apps are a legitimate workflow trigger.
			// An intake form that files every request as a bot message is
			// exactly the pattern channel triggers exist for, and dropping bot
			// messages outright made those workflows silently never fire — the
			// trigger looked healthy and nothing ever ran.
			//
			// So: surface them on the WORKFLOW side only. Agent-session
			// dispatch further down stays human-only, so a bot still cannot
			// open a conversation with the agent.
			//
			// Loop guard: skip whatever THIS instance posted, so a workflow
			// that answers in the channel it watches cannot re-trigger itself.
			// Bot messages carry no user id, so the bot handle is checked too.
			if ev.BotID != "" || ev.SubType == "bot_message" {
				if s.postedByThisInstance(ev) {
					return
				}
				botPayload := map[string]any{
					"user":         ev.User,
					"text":         ev.Text,
					"channel_id":   ev.Channel,
					"channel_type": ev.ChannelType,
					"thread":       threadKey(ev.ThreadTimeStamp, ev.TimeStamp),
					"ts":           ev.TimeStamp,
					"is_dm":        ev.ChannelType == "im" || ev.ChannelType == "mpim",
					"event_key":    slackEventKey(ev.Channel, ev.TimeStamp),
					"is_bot":       true,
					"bot_id":       ev.BotID,
					"bot_username": ev.Username,
				}
				// Notification bots (ticket resolved/closed, status
				// changes) often post an empty text with the content in
				// legacy attachments; expose it so a trigger can match it.
				if ev.Message != nil {
					if at := attachmentsText(ev.Message.Attachments); at != "" {
						botPayload["attachments_text"] = at
					}
				}
				s.emitWorkflow(ctx, "message", botPayload)
				if ev.ThreadTimeStamp == "" || ev.ThreadTimeStamp == ev.TimeStamp {
					s.emitWorkflow(ctx, "thread_started", botPayload)
				}
				// A DM from a whitelisted bot reaches the agent here. In a
				// channel only the app_mention path dispatches a bot, and
				// the 🤖 auto-reply switch never does (bot loop guard).
				if ev.ChannelType == "im" || ev.ChannelType == "mpim" {
					s.handleMessage(ctx, ev, nil)
					return
				}
				// Another bot replying in a listening thread goes through
				// listen like a person's reply: it is often part of the
				// information (a form, a status) or an answer meant for this
				// agent without a mention, so the agent hears it and decides.
				// queueListenMessage caps turns that only bots start; an
				// ignored bot or a bare notification never gets that far.
				if ev.ThreadTimeStamp != "" && ev.ThreadTimeStamp != ev.TimeStamp {
					sid := s.sessionKey(ev.ThreadTimeStamp)
					if s.listening(sid, ev.Channel) {
						var files []slackgo.File
						if ev.Message != nil {
							files = ev.Message.Files
						}
						if !listenIgnoresBot(s.snapshot(), ev, files) {
							s.queueListenMessage(ctx, sid, ev, files)
						}
					}
				}
				return
			}
			// SubType "file_share" carries attachments with no real text —
			// let it through (with its files) instead of dropping it. Other
			// subtypes (edits, joins, …) are still ignored.
			if ev.SubType != "" && ev.SubType != "file_share" {
				return
			}
			// Workflow surface gets every non-bot message regardless of
			// channel type — operators can scope via channel_id /
			// channel_type match keys. Agent session dispatch below
			// stays DM-only to preserve existing UX.
			msgPayload := map[string]any{
				"user":         ev.User,
				"text":         ev.Text,
				"channel_id":   ev.Channel,
				"channel_type": ev.ChannelType,
				"thread":       threadKey(ev.ThreadTimeStamp, ev.TimeStamp),
				"ts":           ev.TimeStamp,
				"is_dm":        ev.ChannelType == "im" || ev.ChannelType == "mpim",
				"event_key":    slackEventKey(ev.Channel, ev.TimeStamp),
			}
			s.emitWorkflow(ctx, "message", msgPayload)
			// "approve" typed under an open access card does nothing:
			// tell the person (only them) to use the button.
			go s.nudgeTypedApprove(context.WithoutCancel(ctx), ev.Channel, ev.ThreadTimeStamp, ev.TimeStamp, ev.User, ev.Text)
			// A top-level post (no parent thread_ts, or thread_ts == its own
			// ts) STARTS a thread. Fire the separate thread_started event so
			// workflows can trigger on new threads only, not replies. Same
			// payload shape as message; shares this single Slack message
			// source (Slack has no distinct "thread started" webhook).
			if ev.ThreadTimeStamp == "" || ev.ThreadTimeStamp == ev.TimeStamp {
				s.emitWorkflow(ctx, "thread_started", msgPayload)
			}
			// Agent session dispatch is DM-only by default. The one
			// exception is a channel thread whose parent carries the 🤖
			// auto-reply switch: there, plain replies (no @mention) are
			// dispatched to the thread's existing session.
			//
			// Mentions in a channel ALSO arrive as a MessageEvent (in addition
			// to the AppMentionEvent that already dispatched them). On an
			// auto-reply thread that MessageEvent would otherwise pass the gate
			// below and dispatch the SAME message a second time — so skip any
			// channel message that mentions the bot; AppMentionEvent owns it.
			if remoteOwned {
				return
			}
			if ev.ChannelType != "im" && ev.ChannelType != "mpim" {
				if s.mentionsBot(ev.Text) {
					return
				}
				sid := s.sessionKey(threadKey(ev.ThreadTimeStamp, ev.TimeStamp))
				if !s.listening(sid, ev.Channel) {
					return
				}
				// A listening thread: a bare "stop" is acted on at once (in
				// handleMessage, after the access checks, quietly for a
				// sender outside them); anything else waits out the delay.
				var files []slackgo.File
				if ev.Message != nil {
					files = ev.Message.Files
				}
				if isStopCommand(ev.Text) {
					s.dispatchListen(sid, ev, files, listenSettings{}, 0, false, false)
				} else {
					s.queueListenMessage(ctx, sid, ev, files)
				}
				return
			}
			// MessageEvent stashes a file_share's files under .Message
			// (slackevents only populates the top-level Files field on
			// app_mention, not plain messages).
			var files []slackgo.File
			if ev.Message != nil {
				files = ev.Message.Files
			}
			s.handleMessage(ctx, ev, files)
		case *slackevents.AppHomeOpenedEvent:
			s.emitWorkflow(ctx, "app_home_opened", map[string]any{
				"user": ev.User,
				"tab":  ev.Tab,
			})
		case *slackevents.AssistantThreadStartedEvent:
			s.handleAssistantThreadStarted(ctx, ev)
		case *AgentSessionStoppedEvent:
			s.handleAgentSessionStopped(ctx, ev)
		case *slackevents.ReactionAddedEvent:
			slackremote.Shared.DispatchReaction(ev.Item.Channel, ev.Item.Timestamp, ev.User, ev.Reaction, true)
			go s.emitReactionWorkflow(context.WithoutCancel(ctx), "reaction", ev.User, ev.ItemUser, ev.Reaction, ev.Item.Channel, ev.Item.Timestamp, true)
			s.handleReactionAdded(ctx, ev)
		case *slackevents.ReactionRemovedEvent:
			slackremote.Shared.DispatchReaction(ev.Item.Channel, ev.Item.Timestamp, ev.User, ev.Reaction, false)
			go s.emitReactionWorkflow(context.WithoutCancel(ctx), "reaction_removed", ev.User, ev.ItemUser, ev.Reaction, ev.Item.Channel, ev.Item.Timestamp, false)
			s.handleReactionRemoved(ev)
		}
	}
}

// slackEventKey identifies a physical Slack event independently of WHICH
// bot received it: (channel, message ts) is unique per message
// workspace-wide.
//
// Needed because a channel message is delivered to every app that is a
// member of the channel, and one process runs one Slack instance per
// owning user — so the same human message reaches the workflow router
// once per bot. The router collapses deliveries sharing this key
// (Router.firstDelivery), which also absorbs Slack's own webhook
// retries. Slack's per-delivery event_id is deliberately NOT used: each
// app gets a different one for the same message, so it cannot collapse
// them.
//
// Empty when either part is missing — the router treats a blank key as
// "not deduplicable" and lets the event through.
func slackEventKey(channelID, ts string) string {
	if channelID == "" || ts == "" {
		return ""
	}
	return channelID + "/" + ts
}

// threadKey returns the conversation thread key: parent thread_ts when
// the message is a reply, otherwise the message's own ts (which is how
// new threads boot — replying to a top-level message uses that ts).
func threadKey(threadTS, msgTS string) string {
	if threadTS != "" {
		return threadTS
	}
	return msgTS
}

// autoReplyOn reports whether the named session's thread has the 🤖
// auto-reply switch on. sessionID is the namespaced session key (which, for
// the app-owner channel, equals the on-disk session ID). The in-memory map
// is a fast cache; on a miss (e.g. right after a restart) it falls back to
// the persisted flag in the session meta so the switch survives restart.
func (s *Channel) autoReplyOn(sessionID string) bool {
	s.mu.Lock()
	on, cached := s.autoReply[sessionID]
	s.mu.Unlock()
	if cached {
		return on
	}
	if s.sessions == nil {
		return false
	}
	on = s.sessions.AutoReplyOn(sessionID)
	if on {
		// Warm the cache so repeated replies don't re-read meta.json.
		s.mu.Lock()
		s.autoReply[sessionID] = true
		s.mu.Unlock()
	}
	return on
}

// setAutoReply flips the auto-reply switch for a session: it updates the
// in-memory cache and persists the flag to the session meta so it survives
// a wick restart. sessionID is the namespaced session key.
func (s *Channel) setAutoReply(sessionID string, on bool) {
	s.mu.Lock()
	if on {
		s.autoReply[sessionID] = true
	} else {
		delete(s.autoReply, sessionID)
	}
	s.mu.Unlock()
	if s.sessions != nil {
		s.sessions.SetAutoReply(sessionID, on)
	}
}

// handleReactionAdded turns a thread's auto-reply switch ON when the 🤖
// emoji lands on the thread's parent message. The reaction itself is never
// dispatched as a turn — it only arms future replies. Every guard that
// fails is a silent no-op: a reaction is ambient, not a command, so an
// off-target 🤖 should not nag the reactor.
//
// Guards: feature enabled · emoji is the trigger · reactor is not the bot ·
// the channel is in ReactionChannels · the reacted item is a thread parent ·
// the thread already has a session · the reactor passes access control.
func (s *Channel) handleReactionAdded(ctx context.Context, ev *slackevents.ReactionAddedEvent) {
	l := log.With().Str("channel", "slack").Str("emoji", ev.Reaction).
		Str("user", ev.User).Str("slack_channel", ev.Item.Channel).
		Str("item_ts", ev.Item.Timestamp).Logger()
	l.Debug().Msg("reaction_added received")

	if ev.Reaction != reactionTrigger {
		l.Debug().Str("want", reactionTrigger).Msg("reaction: ignored — not the trigger emoji")
		return
	}
	cfg := s.snapshot()
	if !cfg.ReactionTriggerEnabled {
		l.Debug().Msg("reaction: ignored — reaction_trigger_enabled is off")
		return
	}
	if s.isBotUser(ev.User) {
		l.Debug().Msg("reaction: ignored — reactor is the bot itself")
		return
	}
	channelID := ev.Item.Channel
	if channelID == "" || !reactionChannelAllowed(cfg, channelID) {
		l.Debug().Str("mode", cfg.ReactionChannelsMode).Msg("reaction: ignored — channel not allowed by ReactionChannels(Mode)")
		return
	}

	// Resolve the thread the reacted message belongs to. The switch lives on
	// the parent only: if the 🤖 is on a reply bubble, ignore it.
	parentTS, isParent := s.reactionThreadParent(channelID, ev.Item.Timestamp)
	if !isParent {
		l.Debug().Str("parent_ts", parentTS).Msg("reaction: ignored — reacted message is not a thread parent (or history lookup failed)")
		return
	}
	sessionID := s.sessionKey(parentTS)

	// Reply-only: the switch governs an existing thread, never boots one.
	if !s.sessionOnDisk(sessionID) {
		l.Debug().Str("session", sessionID).Msg("reaction: ignored — no existing session for this thread (reply-only)")
		return
	}

	// Re-check access: only reactors who could trigger a message may arm
	// the thread for everyone.
	groupIDs, err := s.resolveUserGroups(ev.User)
	if err != nil {
		l.Warn().Err(err).Msg("reaction: resolve groups failed; treating as empty")
	}
	if ok, reason := s.allowedCfg(cfg, ev.User, groupIDs, channelID); !ok {
		l.Debug().Str("reason", reason).Msg("reaction: ignored — reactor failed access control")
		return
	}

	// A thread already listening: the reactor clicked the bot's own 🤖
	// (Slack adds theirs beside it, it cannot take the bot's away). Read it
	// as the toggle it looks like — stop, and the bot takes its 🤖 down.
	if s.listening(sessionID, channelID) {
		s.ListenOff(sessionID, channelID, parentTS, "🤖 clicked by "+ev.User, false)
		return
	}
	s.setAutoReply(sessionID, true)
	if ls, ok := s.listenStore(); ok {
		ls.SetListenThread(sessionID, agentchannels.ListenThread{})
	}
	// Arming a thread is the moment its replies start coming from automation
	// rather than from someone typing, so record where they belong while the
	// event still carries the channel. Without this the switch can be on for
	// a thread whose binding is never written, which is precisely the thread
	// whose answers nobody is waiting at the keyboard to miss.
	s.persistThreadBinding(sessionID, channelID, parentTS)
	l.Info().Str("thread_ts", parentTS).Str("session", sessionID).Msg("auto-reply switch ON")
	_ = ctx
}

// reactionChannelAllowed reports whether the 🤖 switch is honoured in
// channelID. Mode "all" accepts any channel the bot is in; "whitelist" (the
// default) accepts only the channels in ReactionChannels. An empty/unknown
// mode is treated as whitelist so a misconfigured row fails closed.
func reactionChannelAllowed(cfg agentconfig.SlackChannelConfig, channelID string) bool {
	if cfg.ReactionChannelsMode == "all" {
		return true
	}
	return pickerHas(cfg.ReactionChannels, channelID)
}

// handleReactionRemoved turns a thread's auto-reply switch OFF when the 🤖
// emoji is removed from its parent. A turn already in flight is NOT aborted —
// removing the switch only stops the next reply from being picked up. Cheap
// guards only (emoji + bot); the rest is a map delete that is harmless when
// the key is absent, so no API round-trip is needed here.
func (s *Channel) handleReactionRemoved(ev *slackevents.ReactionRemovedEvent) {
	if ev.Reaction != reactionTrigger || s.isBotUser(ev.User) {
		return
	}
	parentTS := ev.Item.Timestamp
	if parentTS == "" {
		return
	}
	sessionID := s.sessionKey(parentTS)
	if !s.listening(sessionID, ev.Item.Channel) {
		return
	}
	// Off, and the bot's own 🤖 goes too: otherwise the thread still shows
	// the marker while nothing answers, and only the bot could remove it.
	s.ListenOff(sessionID, ev.Item.Channel, parentTS, "🤖 removed by "+ev.User, false)
}

// isBotUser reports whether userID is this channel's own bot, so a reaction
// the bot itself places (or any other event it originates) never triggers
// the switch.
// postedByThisInstance reports whether this Slack instance itself posted the
// message. Used as the loop guard when bot messages are surfaced to workflows:
// a third-party app's post is a valid trigger, our own reply never is.
//
// Bot messages arrive with no user id in some shapes, so the bot handle is
// compared as well — auth.test gives us both.
func (s *Channel) postedByThisInstance(ev *slackevents.MessageEvent) bool {
	if ev == nil {
		return false
	}
	if s.isBotUser(ev.User) {
		return true
	}
	s.cfgMu.Lock()
	name := s.botUserName
	s.cfgMu.Unlock()
	return name != "" && ev.Username != "" && strings.EqualFold(ev.Username, name)
}

func (s *Channel) isBotUser(userID string) bool {
	s.cfgMu.Lock()
	botID := s.botUserID
	s.cfgMu.Unlock()
	return userID != "" && userID == botID
}

// reactionThreadParent resolves the reacted message's owning thread root and
// reports whether the reacted message IS that root. The switch only lives on
// the parent, so a 🤖 on a reply bubble returns isParent=false.
//
// It fetches the single message at itemTS via conversations.history. A
// top-level message has an empty thread_ts (or one equal to its own ts); a
// reply carries its parent's thread_ts. On any API failure we conservatively
// treat the item as a non-parent (isParent=false) so we never arm the wrong
// thread.
func (s *Channel) reactionThreadParent(channelID, itemTS string) (parentTS string, isParent bool) {
	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil || channelID == "" || itemTS == "" {
		return "", false
	}
	// Latest+Inclusive+Limit:1 fetches exactly the message at itemTS. Setting
	// Oldest==Latest is unreliable (Slack can return an empty window), so we
	// bound only the top and take the first row.
	resp, err := api.GetConversationHistory(&slackgo.GetConversationHistoryParameters{
		ChannelID: channelID,
		Latest:    itemTS,
		Inclusive: true,
		Limit:     1,
	})
	if err != nil || resp == nil || len(resp.Messages) == 0 {
		log.Warn().Str("channel", "slack").Str("slack_channel", channelID).Str("ts", itemTS).
			Int("messages", func() int {
				if resp == nil {
					return -1
				}
				return len(resp.Messages)
			}()).
			Err(err).Msg("reaction: conversations.history returned nothing — cannot resolve parent")
		return "", false
	}
	m := resp.Messages[0]
	log.Debug().Str("channel", "slack").Str("slack_channel", channelID).Str("item_ts", itemTS).
		Str("msg_ts", m.Timestamp).Str("thread_ts", m.ThreadTimestamp).
		Msg("reaction: resolved reacted message")
	// A parent has no thread_ts, or a thread_ts that equals its own ts.
	if m.ThreadTimestamp == "" || m.ThreadTimestamp == itemTS {
		return itemTS, true
	}
	return m.ThreadTimestamp, false
}

// pingFallbackText stands in for an empty mention/ping so the agent
// greets the user instead of reacting to an empty turn.
const pingFallbackText = "(The user greeted you with no message — greet them briefly and ask how you can help.)"

// threadPingText stands in for an empty mention in a thread that already
// holds messages: the mention points at the thread, not a greeting.
const threadPingText = "(The user mentioned you with no message in a thread that already has messages — read the thread above, work out what they need from you and act on it; do not just greet.)"

// listenEmptyText stands in for a heard reply that carries no text.
const listenEmptyText = "(No text: only a bot card or attachments.)"

// normalizeUserText returns a usable prompt: the user's text, or the
// ping fallback when they sent nothing but a bare mention.
func normalizeUserText(text string) string {
	if strings.TrimSpace(text) == "" {
		return pingFallbackText
	}
	return text
}

// resolveSender turns a Slack user ID into the sender identity carried with
// every inbound turn, cached per user. On a cache miss it calls users.info;
// when that fails the sender still carries the ID, so the agent knows the
// turns came from different people even if it cannot name them.
//
// Cached because users.info sits in a low rate-limit tier and the workspace
// directory barely changes within a session, while a busy thread would
// otherwise call it on every single message.
//
// This used to build a "Name (@handle, U…): " string prepended to the message
// text. That put the identity inside the turn — persisted into
// conversation.jsonl, rendered raw in the web UI, and indistinguishable from
// something the user typed, so anyone could open a message with a matching
// prefix and impersonate a colleague. The identity is structured data now:
// the pool writes it as a `[wick-sender …]` line the user cannot forge, and
// the UI renders it as a chip beside the untouched message.
func (s *Channel) resolveSender(userID string) *store.Sender {
	if userID == "" {
		return nil
	}
	s.userDisplayMu.RLock()
	cached, ok := s.userDisplayCache[userID]
	s.userDisplayMu.RUnlock()
	if ok {
		clone := *cached
		return &clone
	}

	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()

	sender := &store.Sender{ID: userID, Channel: "slack"}
	if api != nil {
		if u, err := api.GetUserInfo(userID); err == nil && u != nil {
			sender.Handle = u.Name
			sender.Name = u.RealName
			if sender.Name == "" {
				sender.Name = u.Name
			}
		} else if err != nil {
			log.Debug().Str("channel", "slack").Str("user", userID).Err(err).
				Msg("resolveSender: users.info failed; sender carries the ID only")
		}
	}
	// The wick account this Slack user maps to, when identity mapping is on.
	// Distinct from the ID above: it is what the turn RUNS as, while the
	// Slack fields are who the agent is talking to. They differ for a Slack
	// user with no wick account, whose turns run as the channel owner.
	if wickID, ok, _ := s.resolveSessionOwner(userID); ok {
		sender.WickUserID = wickID
	}

	s.userDisplayMu.Lock()
	s.userDisplayCache[userID] = sender
	s.userDisplayMu.Unlock()
	clone := *sender
	return &clone
}

// formatAttachments renders a Slack message's files as a text block appended
// to the user turn, so the agent knows what was attached and has a permalink
// to fetch each file via the slack connector. The bytes are NOT downloaded —
// only the metadata + link are surfaced. Returns "" when there are no files.
//
// Each line carries: title/name, pretty type, human size, and the best
// available link (permalink for in-Slack view; url_private as a fallback the
// connector can GET with the bot token).
func formatAttachments(files []slackgo.File) string {
	if len(files) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n[Attached files — fetch via the slack connector (files.info / the link) if you need the contents]")
	for _, f := range files {
		name := f.Title
		if name == "" {
			name = f.Name
		}
		link := f.Permalink
		if link == "" {
			link = f.URLPrivate
		}
		b.WriteString("\n- ")
		b.WriteString(name)
		if f.PrettyType != "" {
			b.WriteString(" (")
			b.WriteString(f.PrettyType)
			b.WriteString(")")
		}
		if f.Size > 0 {
			b.WriteString(" · ")
			b.WriteString(humanSize(int64(f.Size)))
		}
		if link != "" {
			b.WriteString(" · ")
			b.WriteString(link)
		}
	}
	return b.String()
}

// humanSize formats a byte count as a compact human-readable string.
func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%dB", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%cB", float64(n)/float64(div), "KMGTPE"[exp])
}

// stripBotMention removes the leading <@BOTID> mention Slack prepends to app_mention text.
func stripBotMention(text string) string {
	if !strings.HasPrefix(text, "<@") {
		return text
	}
	if idx := strings.Index(text, ">"); idx != -1 {
		return strings.TrimSpace(text[idx+1:])
	}
	return text
}

// mentionsBot reports whether text contains an @mention of this bot
// (<@BOTID>). A channel message that mentions the bot also arrives as an
// AppMentionEvent, so on an auto-reply thread the duplicate MessageEvent must
// be skipped to avoid dispatching the same message twice. Returns false when
// the bot's own user ID isn't resolved yet (fail open — the auto-reply gate
// still applies), so a brief post-connect window can't drop a real reply.
func (s *Channel) mentionsBot(text string) bool {
	s.cfgMu.Lock()
	botID := s.botUserID
	s.cfgMu.Unlock()
	if botID == "" {
		return false
	}
	return strings.Contains(text, "<@"+botID+">")
}

// HTTPHandler returns the webhook handler. Verifies HMAC-SHA256 + handles
// url_verification challenge synchronously; everything else dispatched async.
func (s *Channel) HTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.halted.Load() {
			// Stopped (switched off): acknowledge so Slack does not
			// retry, and drop the event — this bot is not serving.
			w.Header().Set("X-Wick-Ignored", "instance stopped")
			w.WriteHeader(http.StatusOK)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}

		s.cfgMu.Lock()
		signingSecret := s.cfg.SigningSecret
		s.cfgMu.Unlock()

		if signingSecret == "" {
			http.Error(w, "webhook not configured", http.StatusServiceUnavailable)
			return
		}

		if err := verifySlackSignature(r.Header, body, signingSecret); err != nil {
			log.Warn().Str("channel", "slack").Err(err).Msg("webhook: signature invalid")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		apiEvent, err := slackevents.ParseEvent(json.RawMessage(body), slackevents.OptionNoVerifyToken())
		if err != nil {
			http.Error(w, "parse error", http.StatusBadRequest)
			return
		}

		if apiEvent.Type == slackevents.URLVerification {
			var cr struct {
				Challenge string `json:"challenge"`
			}
			if err := json.Unmarshal(body, &cr); err != nil {
				http.Error(w, "parse error", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"challenge": cr.Challenge})
			return
		}

		w.WriteHeader(http.StatusOK)
		go s.handleEventsAPI(context.Background(), apiEvent)
	})
}

// routeToRemoteTurns hands a message event to the turns of Slack remote
// agents waiting in that thread — the shared listener of plan 6.2c, so a
// remote agent opens no connection of its own. True when the message is
// such a remote's own, in a thread its turns use: the caller then leaves
// it alone.
func routeToRemoteTurns(ev *slackevents.MessageEvent) bool {
	var edited *slackremote.Message
	if ev.Message != nil {
		edited = &slackremote.Message{
			TS: ev.Message.Timestamp, ThreadTS: ev.Message.ThreadTimestamp,
			User: ev.Message.User, BotID: ev.Message.BotID, Text: ev.Message.Text,
		}
		if ev.Message.Edited != nil {
			edited.EditedTS = ev.Message.Edited.Timestamp
		}
	}
	if ev.SubType == "message_deleted" && ev.PreviousMessage != nil {
		edited = &slackremote.Message{
			TS: ev.DeletedTimeStamp, ThreadTS: ev.PreviousMessage.ThreadTimestamp,
			User: ev.PreviousMessage.User, BotID: ev.PreviousMessage.BotID,
		}
	}
	m, ok := slackremote.FromEvent(ev.Channel, ev.SubType, ev.TimeStamp, ev.ThreadTimeStamp, ev.User, ev.BotID, ev.Text, edited)
	if !ok {
		return false
	}
	if slackremote.Shared.Waiting() > 0 {
		slackremote.Shared.Dispatch(m)
	}
	return slackremote.Shared.Owns(m)
}

// verifySlackSignature validates the HMAC-SHA256 signature Slack attaches
// to every webhook delivery.
func verifySlackSignature(h http.Header, body []byte, signingSecret string) error {
	timestamp := h.Get("X-Slack-Request-Timestamp")
	if timestamp == "" {
		return fmt.Errorf("missing X-Slack-Request-Timestamp header")
	}
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid timestamp: %w", err)
	}
	if math.Abs(float64(time.Now().Unix()-ts)) > 300 {
		return fmt.Errorf("timestamp too old")
	}
	sig := h.Get("X-Slack-Signature")
	if sig == "" {
		return fmt.Errorf("missing X-Slack-Signature header")
	}
	mac := hmac.New(sha256.New, []byte(signingSecret))
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(body)
	expected := "v0=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expected), []byte(sig)) {
		return fmt.Errorf("signature mismatch")
	}
	return nil
}

func (s *Channel) snapshot() agentconfig.SlackChannelConfig {
	s.cfgMu.Lock()
	c := s.cfg
	s.cfgMu.Unlock()
	return c
}

// notReadyReply is what a sender sees when the instance has no pool
// dispatch wired yet.
const notReadyReply = "Agent is not ready, try again in a moment."

func (s *Channel) handleMessage(ctx context.Context, ev *slackevents.MessageEvent, files []slackgo.File) {
	threadTS := ev.ThreadTimeStamp
	if threadTS == "" {
		threadTS = ev.TimeStamp
	}

	log.Info().Str("channel", "slack").
		Str("slack_channel", ev.Channel).
		Str("channel_type", ev.ChannelType).
		Str("user", ev.User).
		Str("thread_ts", threadTS).
		Str("msg_ts", ev.TimeStamp).
		Int("text_len", len(ev.Text)).
		Msg("incoming message")

	cfg := s.snapshot()
	fromBot := isFromBot(ev)
	if fromBot {
		// Bots are refused silently: no 🚫 and no DM, so two apps can never
		// argue with each other through access-denied notices.
		if ok, reason := s.allowedBotCfg(cfg, ev, ev.Channel); !ok {
			log.Debug().Str("channel", "slack").Str("user", ev.User).Str("bot_id", ev.BotID).
				Str("slack_channel", ev.Channel).Str("reason", reason).Msg("bot message ignored")
			return
		}
		if !s.allowBotTurn(s.sessionKey(threadTS), time.Now()) {
			return
		}
	} else if ok, reason, groupIDs := s.allowedSender(cfg, ev.User, ev.Channel); !ok {
		// A reply in a listening thread was not addressed to the bot: a
		// sender outside the allowlist is simply not answered, without the
		// 🚫 and DM a direct request gets.
		if _, listen := listenTurnFrom(ctx); listen {
			log.Info().Str("channel", "slack").Str("user", ev.User).Str("reason", reason).
				Msg("listen: sender not allowed; not answered")
			return
		}
		log.Warn().Str("channel", "slack").
			Str("user", ev.User).
			Str("slack_channel", ev.Channel).
			Str("channel_type", ev.ChannelType).
			Strs("groups", groupIDs).
			Str("reason", reason).
			Msg("access denied, ignoring message")
		s.setReaction(reactionBlocked, ev.Channel, ev.TimeStamp, "")
		s.notifyAccessDenied(ctx, ev.User, ev.Channel, reason)
		return
	}
	log.Info().Str("channel", "slack").
		Str("user", ev.User).
		Str("slack_channel", ev.Channel).
		Str("channel_type", ev.ChannelType).
		Msg("access allowed")

	// Identity gate. A Slack-started session belongs to the wick user behind
	// the sender, and that owner decides which connectors the agent may
	// reach — so a sender we cannot map has to be refused BEFORE a spawn,
	// not after. Running the turn anyway would execute it under the channel
	// owner's access, which is exactly the confusion this prevents.
	// A whitelisted bot has no wick account behind it, so it is not
	// mapped: its turns run as the channel owner (see callerUserID below).
	if !fromBot {
		if msg := s.checkSenderIdentity(ev.User); msg == identitySilentDrop {
			log.Debug().Str("channel", "slack").
				Str("user", ev.User).
				Str("slack_channel", ev.Channel).
				Msg("sender has no email (bot/app), ignoring message")
			return
		} else if msg != "" {
			log.Warn().Str("channel", "slack").
				Str("user", ev.User).
				Str("slack_channel", ev.Channel).
				Msg("identity unresolved, refusing message")
			s.setReaction(reactionBlocked, ev.Channel, ev.TimeStamp, "")
			s.postReply(ev.Channel, threadTS, msg)
			return
		}
	}

	meta := slackMeta(ev.Text)
	if meta.IsMeta {
		// A DM continues the sender's main chat, so its session is that
		// chat, not one named after the thread: a link built on the thread
		// name opens "session not found".
		sessionID := s.sessionKey(threadTS)
		if id := s.dmMainSession(ev); id != "" {
			sessionID = id
		}
		s.handleMetaCmd(ctx, meta, ev.Channel, threadTS, sessionID)
		return
	}

	// An instance that was never handed the pool dispatch has nowhere to
	// send the turn. Say so in the thread instead of dereferencing nil —
	// a panic here would take the whole daemon down with this one bot.
	if s.sendFn == nil {
		log.Error().Str("channel", "slack").Str("slack_channel", ev.Channel).
			Msg("slack channel not wired to the agent pool; dropping message")
		s.setReaction(reactionError, ev.Channel, ev.TimeStamp, "")
		s.postReply(ev.Channel, threadTS, notReadyReply)
		return
	}

	// Namespace the session by instance so two bots (possibly in different
	// workspaces) never collide on an equal threadTS. The bare threadTS is
	// kept on the turn for Slack API calls.
	sessionID := s.sessionKey(threadTS)
	dmMain := false
	if id := s.dmMainSession(ev); id != "" {
		sessionID, dmMain = id, true
	}

	// Listen mode, on a channel thread reply: a bare "stop" (with or without
	// the mention) switches it off without the model; a turn that is not
	// the listen path itself (a mention) answers now, so a reply held for
	// the delay would only repeat it.
	listenT, isListen := listenTurnFrom(ctx)
	// listeningThread: a mention in a thread the agent listens to. Such a
	// turn always reads the thread back (threadCatchUpOn), so the replies
	// it heard but never answered — a held one included — are not lost.
	listeningThread := false
	if !dmMain && ev.ChannelType != "im" && ev.ChannelType != "mpim" && ev.TimeStamp != threadTS {
		listening := s.listening(sessionID, ev.Channel)
		if isStopCommand(ev.Text) && listening {
			s.ListenOff(sessionID, ev.Channel, threadTS, "stop word from "+ev.User, false)
			s.postReply(ev.Channel, threadTS, "Oke, aku berhenti mendengarkan thread ini. Pasang 🤖 lagi atau minta aku listen kalau perlu.")
			return
		}
		if !isListen {
			listeningThread = listening
			s.mergeListenWait(sessionID)
		}
	}

	// An Instant agent riding this bot answers when the channel is bound to
	// it, the mention names it, or it already owns the thread.
	var persona Persona
	routedText := ev.Text
	if !dmMain {
		persona, routedText = s.routePersona(ev.Channel, sessionID, ev.Text, s.sessionOnDisk(sessionID))
	}

	mentionFrom := ""
	if !isListen {
		if mentionFrom = s.heardName(ev.User); mentionFrom == "" {
			mentionFrom = "someone"
		}
	}
	s.mu.Lock()
	old := s.turns[sessionID]
	t := &turn{
		channelID: ev.Channel, threadTS: threadTS, msgTS: ev.TimeStamp,
		running: true, lastActivity: time.Now(), mentionFrom: mentionFrom,
	}
	t.human = personTurn(isListen, listenT)
	t.quiet = t.human && asksQuiet(routedText)
	if old != nil {
		t.carryOver(old)
		if mentionFrom == "" && old.running {
			t.mentionFrom = old.mentionFrom
		}
		if old.running && old.human {
			// A listen reply joining a person's turn: that person still
			// waits on the answer.
			t.human, t.quiet = true, old.quiet || t.quiet
		}
		listenT.pendingMention = t.mentionFrom
		// A new turn supersedes the old one: stop its status heartbeat so the
		// goroutine doesn't outlive the turn it was refreshing.
		s.stopStatusAnimation(old)
	}
	s.turns[sessionID] = t
	s.mu.Unlock()
	if old != nil {
		// The reply streaming so far sits ABOVE this message. Take it down so
		// the answer continues below it, as in the web chat.
		s.moveLiveBelow(sessionID)
	}
	// A main chat is shared with the web app; binding it to this thread
	// would send the web's answers here too.
	//
	// The waking message becomes the newest one seen; what the thread said
	// since the PREVIOUS one is read back below as the catch-up block.
	prevSeen := ""
	if !dmMain {
		prevSeen = s.lastSeenTS(sessionID, ev.Channel, threadTS)
		seen := ""
		if agentchannels.SlackTSAfter(ev.TimeStamp, prevSeen) {
			seen = ev.TimeStamp
		}
		s.persistThreadBindingSeen(sessionID, ev.Channel, threadTS, seen)
	}

	// Set the status (with our loading_messages) BEFORE spawning the agent —
	// Slack's guidance is to set status immediately when a message arrives,
	// and the loading_messages override only takes effect if it lands before
	// Slack paints its own default loading bubble. startStatusAnimation paints
	// the first frame synchronously and starts the dot-animation ticker.
	s.startStatusAnimation(sessionID)

	if old != nil {
		if old.queueTimer != nil {
			old.queueTimer.Stop()
		}
		if old.msgTS != "" && old.queueShown {
			s.cfgMu.Lock()
			api := s.api
			s.cfgMu.Unlock()
			_ = api.RemoveReaction(reactionQueued, slackgo.ItemRef{Channel: old.channelID, Timestamp: old.msgTS})
		}
	}

	// Defer the ⏳ reaction: only show it when the pool is genuinely slow
	// to dispatch (>3s). Fast-path turns never flash the queue emoji.
	chID := ev.Channel
	msgTS := ev.TimeStamp
	t.queueTimer = time.AfterFunc(queueReactionDelay, func() {
		s.mu.Lock()
		cur := s.turns[sessionID]
		// Only mark/show if this turn is still current.
		stillCurrent := cur != nil && cur.msgTS == msgTS
		if stillCurrent {
			cur.queueShown = true
		}
		s.mu.Unlock()
		if !stillCurrent {
			return
		}
		s.setReaction(reactionQueued, chID, msgTS, "")
	})

	userText := normalizeUserText(routedText)
	if isListen && strings.TrimSpace(routedText) == "" {
		// A heard reply with no text (a bot card, a bare file) is not a
		// greeting to answer.
		userText = listenEmptyText
	}
	// Who spoke — essential in multi-user threads and for matching the sender
	// to a connector (bot vs the user's SSO-connected account) when replying.
	// Travels on the send context rather than inside userText: the pool turns
	// it into a `[wick-sender …]` line for the agent and persists it as
	// structured fields, so the message the user typed stays untouched in
	// storage and in the web UI.
	sender := s.resolveSender(ev.User)
	// The link back to this very message, so the web UI can jump to the
	// Slack thread it came from. Fetched once here and stored with the turn
	// rather than on every render; no link when Slack will not give one.
	if sender != nil {
		sender.Permalink = s.messagePermalink(ev.Channel, ev.TimeStamp)
	}
	// Append an attachment manifest so the agent knows the user posted files
	// (images, PDFs, …) and has a permalink to fetch each one — the bytes
	// themselves aren't downloaded here. Empty when the message had no files.
	userText += formatAttachments(files)
	// Resolve + stamp the session owner BEFORE any sendFn, not after.
	//
	// sendFn is what triggers a spawn, and a spawn mints its MCP credential
	// from the session's UserID at that moment (ClaudeFactory.mcpTokenFor).
	// Stamping afterwards means the FIRST spawn of a new thread races the
	// stamp: when the spawn wins, it falls back to the shared internal token
	// — a synthetic ADMIN with no tag filter — and because the token is baked
	// into the process argv it keeps that identity for the whole life of the
	// agent. Disk and registry being correct moments later cannot fix it.
	// That race is why the wrong identity looked intermittent: consistent
	// within a thread, different between threads.
	//
	// Runs on EVERY message, not just the first: EnsureSessionOwner no-ops
	// once an owner exists, so the repeat is idempotent and it also backfills
	// threads created before per-user identity shipped.
	callerUserID := ""
	// A bot is never resolved (that could auto-register it as a wick user):
	// it falls through to the channel owner, or is refused when there is none.
	wickUserID, resolved, lookupFailed := "", false, false
	if !fromBot {
		wickUserID, resolved, lookupFailed = s.resolveSessionOwner(ev.User)
	}
	if lookupFailed {
		// The gate above passed, but users.info failed on this second
		// lookup: the sender is unknown again, and falling back to the
		// channel owner would run the turn with someone else's access.
		log.Warn().Str("channel", "slack").
			Str("user", ev.User).
			Str("session", sessionID).
			Msg("users.info failed, refusing message instead of running as the channel owner")
		s.cancelQueueTimer(sessionID, ev.Channel, ev.TimeStamp)
		s.setReaction(reactionBlocked, ev.Channel, ev.TimeStamp, "")
		s.postReply(ev.Channel, threadTS, identityLookupFailedMessage)
		return
	}
	if resolved {
		callerUserID = wickUserID
	} else if s.ownerUserID != "" {
		callerUserID = s.ownerUserID
	}
	if callerUserID == "" {
		// Nothing resolved the sender and there is no channel owner to fall
		// back on (the App Owner instance carries an empty ownerUserID).
		// Spawning now would run the turn as the synthetic admin with MORE
		// access than the sender has — identity failing open. Refuse instead.
		log.Warn().Str("channel", "slack").
			Str("user", ev.User).
			Str("session", sessionID).
			Msg("no session owner resolved, refusing message")
		s.cancelQueueTimer(sessionID, ev.Channel, ev.TimeStamp)
		s.setReaction(reactionBlocked, ev.Channel, ev.TimeStamp, "")
		s.postReply(ev.Channel, threadTS,
			":warning: I could not work out which wick account to act as, so I did not run this. Try again in a moment; if it keeps happening, ask an admin to check the Slack app's `users:read.email` scope.")
		return
	}
	if s.ownerFn != nil {
		s.ownerFn(context.Background(), sessionID, callerUserID)
	}
	// The Instant agent's project carries the turn, so the session is born
	// as that agent's (and is found again by it — sticky per thread).
	baseCtx := agentchannels.WithProjectOverride(s.sendCtxAs(context.Background(), callerUserID), persona.ProjectID)
	isNewSession := !s.sessionOnDisk(sessionID)
	if isNewSession {
		ctxText := s.buildSessionContext(ev, threadTS)
		if ctxText != "" {
			if err := s.sendFn(baseCtx, sessionID, "main", "slack", "system", ctxText); err != nil {
				log.Warn().Str("channel", "slack").Str("session", sessionID).Err(err).Msg("inject session context failed")
			}
		}
		if hook := s.onSessionStart; hook != nil {
			hook(sessionID, "slack", ctxText)
		}
		// A new session woken inside an existing thread (a reset, a provider
		// failover) has never seen it: open with what was said so far, or an
		// empty mention reads as a greeting.
		// DMs included: a reply in a DM thread under a bot post (a report,
		// a scheduled result) is meaningless without that post.
		if !dmMain && ev.TimeStamp != threadTS {
			if block := s.threadHistory(sessionID, ev.Channel, threadTS, ev.TimeStamp); block != "" {
				if userText == pingFallbackText {
					userText = threadPingText
				}
				userText = block + "\n\n" + userText
			}
		}
	} else if isListen && !dmMain {
		// A listening turn always reads the thread, up to now: what was said
		// before the reply AND during its delay (someone else's answer is
		// exactly what the agent must see). The reply itself is the turn's
		// own text, so it is left out of the block.
		now := slackTSNow()
		if block := s.threadCatchUpUntil(sessionID, ev.Channel, threadTS, ev.TimeStamp, prevSeen, now); block != "" {
			userText = block + "\n\n" + userText
		}
		s.persistThreadBindingSeen(sessionID, ev.Channel, threadTS, now)
	} else if !dmMain && ev.ChannelType != "im" && ev.TimeStamp != threadTS && threadCatchUpOn(cfg.ThreadCatchUpEnabled, listeningThread) {
		// An existing thread session only wakes on a mention or the 🤖
		// switch: open the turn with what people said in between. A new
		// session gets buildSessionContext instead (thread metadata, not
		// its messages) and no catch-up.
		if block := s.threadCatchUp(sessionID, ev.Channel, threadTS, ev.TimeStamp, prevSeen); block != "" {
			if userText == pingFallbackText {
				userText = threadPingText
			}
			userText = block + "\n\n" + userText
		}
	}
	// A main chat answers every DM thread of its sender, so a reply in one
	// of them arrives without the post it answers. Open with that thread.
	if dmMain && ev.TimeStamp != threadTS {
		if block := s.dmThreadContext(sessionID, ev.Channel, threadTS, ev.TimeStamp); block != "" {
			if userText == pingFallbackText {
				userText = threadPingText
			}
			userText = block + "\n\n" + userText
		}
	}
	if isListen {
		userText = listenNote(listenT) + "\n\n" + userText
	}

	userCtx := agentchannels.WithSender(baseCtx, sender)
	s.mu.Lock()
	if s.turns[sessionID] == t {
		t.sendCtx = userCtx
	}
	s.mu.Unlock()
	if err := s.sendFn(userCtx, sessionID, "main", "slack", "user", userText); err != nil {
		log.Error().Str("channel", "slack").Str("session", sessionID).Err(err).Msg("pool send failed")
		s.cancelQueueTimer(sessionID, ev.Channel, ev.TimeStamp)
		s.setReaction(reactionError, ev.Channel, ev.TimeStamp, "")
		s.postReply(ev.Channel, threadTS, "Agent error: could not queue message. Check the dashboard for details.")
		return
	}
	// Arm auto-reply for a brand-new CHANNEL thread, after the send has
	// created the session on disk so the persisted flag sticks. The agent
	// marks the parent with 🤖; every later reply is then answered without a
	// mention. The marker doubles as the on/off switch — remove it to stop,
	// re-add to resume (handleReactionRemoved / handleReactionAdded). DMs are
	// already always-on, so they get neither the switch nor the marker.
	if isNewSession && ev.ChannelType == "channel" && cfg.ReactionTriggerEnabled && reactionChannelAllowed(cfg, ev.Channel) && !listenManual(cfg, ev.Channel) {
		s.setAutoReply(sessionID, true)
		// threadTS is the parent message for a new thread; mark it.
		s.setReaction(reactionTrigger, ev.Channel, threadTS, "")
		log.Info().Str("channel", "slack").Str("slack_channel", ev.Channel).
			Str("thread_ts", threadTS).Str("session", sessionID).
			Msg("auto-reply armed on new thread (🤖 marker posted)")
	}
	// Message accepted by the pool: cancel pending queue timer (and remove
	// ⏳ if it had already fired), then surface the "thinking" banner so
	// the operator sees a working signal even while the agent is still
	// thinking. No "running" emoji — agent status lives in Wick's web UI
	// and the assistant thread banner.
	s.cancelQueueTimer(sessionID, ev.Channel, ev.TimeStamp)
	// Banner animation was already started above (before sendFn) so the
	// loading_messages override lands before Slack's default bubble. Nothing
	// to do here.
}

// paintBubble updates the two independent slots (proven to render separately):
//   - footer (status field)      = coarse state + animated dots, e.g. "Working.."
//   - bubble (loading_messages[]) = recent activity trace, clipped per line;
//     Slack rotates through the entries.
func (s *Channel) paintBubble(channelID, threadTS, label string, trace []string, dot int) {
	if channelID == "" {
		return
	}
	footerLoadingText := footerState(label) + strings.Repeat(".", dot%4)
	s.setAssistantStatusWithLoading(channelID, threadTS, footerLoadingText, bubbleLoadingMessages(trace))
}

// bubbleLoadingMessages returns the recent trace (last traceMax) as the
// loading_messages array — one entry per activity line, which Slack rotates
// through in the bubble. Each entry is clipped to bubbleLineMax. Falls back to
// "Thinking" when empty.
func bubbleLoadingMessages(trace []string) []string {
	if len(trace) == 0 {
		return []string{footerThinking}
	}
	out := make([]string, 0, len(trace))
	for _, line := range trace {
		if r := []rune(line); len(r) > bubbleLineMax {
			line = strings.TrimSpace(string(r[:bubbleLineMax])) + "…"
		}
		out = append(out, line)
	}
	return out
}

// footerState maps a detailed activity label to a short footer state:
// empty → Idle; "Thinking" → Thinking; anything else (a tool line) → Working.
func footerState(label string) string {
	switch label {
	case "":
		return footerIdle
	case footerThinking:
		return footerThinking
	}
	// A relayed sub-agent label carries a "<name> → " prefix, so an exact match
	// misses it and every child phase collapses to "Working" — including the
	// one that is actually thinking. Read the activity after the arrow.
	if _, activity, ok := strings.Cut(label, subAgentArrow); ok {
		if activity == footerThinking {
			return footerThinking
		}
		return footerWorking
	}
	return footerWorking
}

// staleLabel downgrades a label whose activity nothing has refreshed.
//
// The specific activity is dropped — it may well be over — but a relayed
// sub-agent's NAME is kept, because "who is still out there" remains true and
// is the part an operator reads a delegated run by. A leader's own stale label
// has no name to keep and becomes the plain working state.
func staleLabel(label string) string {
	if name, _, ok := strings.Cut(label, subAgentArrow); ok && name != "" {
		return name + subAgentArrow + statusLabelWorking
	}
	return statusLabelWorking
}

// setStatusLabel updates the phase shown in the loading bubble for sessionKey
// and repaints immediately on a real change so a phase switch is visible
// without waiting for the next ticker tick. Starts the keep-alive animation
// lazily if it is not already running.
func (s *Channel) setStatusLabel(sessionKey, label string) {
	s.mu.Lock()
	t := s.turns[sessionKey]
	if t == nil {
		s.mu.Unlock()
		return
	}
	changed := t.statusLabel != label
	t.statusLabel = label
	// Stamp every set, not only a change: repeated identical events (a child
	// looping the same tool) are still proof of life, and treating them as
	// silence would age out a label that is genuinely current.
	t.lastActivity = time.Now()
	t.staleShown = false
	// Append to the rotating trace on a real change (skip consecutive dups),
	// keeping only the last traceMax entries.
	if changed && label != "" && (len(t.trace) == 0 || t.trace[len(t.trace)-1] != label) {
		t.trace = append(t.trace, label)
		if len(t.trace) > traceMax {
			t.trace = t.trace[len(t.trace)-traceMax:]
		}
	}
	channelID, threadTS, dot := t.channelID, t.threadTS, t.dotPhase
	traceCopy := append([]string(nil), t.trace...)
	running := t.statusTicker != nil
	s.mu.Unlock()

	if changed {
		s.paintBubble(channelID, threadTS, label, traceCopy, dot)
	}
	if !running {
		s.startStatusAnimation(sessionKey)
	}
}

// startStatusAnimation launches a goroutine that re-asserts the loading
// bubble every statusAnimInterval while sessionID's turn is still current.
// It is the keep-alive (Slack drops the status after ~2 minutes) and re-sends
// loading_messages so the bubble never reverts to Slack's defaults. No-op if
// already running. Stopped by stopStatusAnimation (Done/Error) or when the
// turn is replaced/removed.
func (s *Channel) startStatusAnimation(sessionID string) {
	s.mu.Lock()
	t := s.turns[sessionID]
	if t == nil || t.statusTicker != nil {
		s.mu.Unlock()
		return
	}
	// Never restart the keep-alive for a turn that already ended. Done/Error
	// stop the ticker, but a later event on the same session — a relayed
	// sub-agent still working, a late tool result — would otherwise revive it
	// with nothing left to stop it again, leaving the banner pinging forever.
	if !t.running {
		s.mu.Unlock()
		return
	}
	if t.statusLabel == "" {
		t.statusLabel = statusLabelThinking
	}
	ticker := time.NewTicker(statusAnimInterval)
	stop := make(chan struct{})
	t.statusTicker = ticker
	t.statusStop = stop
	channelID := t.channelID
	threadTS := t.threadTS
	firstLabel := t.statusLabel
	firstDot := t.dotPhase
	firstTrace := append([]string(nil), t.trace...)
	s.mu.Unlock()

	// Paint immediately so the bubble appears without waiting a full interval.
	s.paintBubble(channelID, threadTS, firstLabel, firstTrace, firstDot)

	go func() {
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				// Only repaint while this turn is still current; a replaced
				// turn cancels via stopStatusAnimation, but guard anyway.
				s.mu.Lock()
				cur := s.turns[sessionID]
				stillCurrent := cur != nil && cur.statusStop == stop
				var label string
				var dot int
				var traceCopy []string
				if stillCurrent {
					cur.dotPhase++
					// Age out a label nothing has refreshed. Without this the
					// last event's activity is re-asserted forever, so a child
					// that goes quiet still reads as actively working on it.
					if !cur.lastActivity.IsZero() && time.Since(cur.lastActivity) > staleActivityAfter {
						if !cur.staleShown {
							cur.staleShown = true
							cur.statusLabel = staleLabel(cur.statusLabel)
							cur.trace = append(cur.trace, cur.statusLabel)
							if len(cur.trace) > traceMax {
								cur.trace = cur.trace[len(cur.trace)-traceMax:]
							}
						}
					}
					label = cur.statusLabel
					dot = cur.dotPhase
					traceCopy = append([]string(nil), cur.trace...)
				}
				s.mu.Unlock()
				if !stillCurrent {
					return
				}
				s.paintBubble(channelID, threadTS, label, traceCopy, dot)
			}
		}
	}()
}

// stopStatusAnimation halts the banner-animation goroutine for the turn, if
// any. Safe to call when no animation is running.
func (s *Channel) stopStatusAnimation(t *turn) {
	if t == nil || t.statusTicker == nil {
		return
	}
	t.statusTicker.Stop()
	close(t.statusStop)
	t.statusTicker = nil
	t.statusStop = nil
}

// liveStreamText: a turn's text is live-edited into the thread while it
// streams. Off: the narration an agent writes between tool calls reached
// the thread as the reply (the harness's own "say in a few words what you
// are doing" nudges made it common), so the thread gets the turn's last
// text once, at Done. Tests of the live-edit path switch it on.
var liveStreamText = false

// cutSegment closes the text written since the last tool call: a
// non-empty one becomes lastSeg. Caller holds s.mu.
func (t *turn) cutSegment() {
	if seg := t.buf.String()[t.segStart:]; !blankSegment(seg) {
		t.lastSeg = seg
	}
	t.segStart = t.buf.Len()
}

// replyText is the turn's reply: the text after its last tool call, or
// the last non-empty text before it when the turn ended on a tool and
// did not already post into the thread through a tool (postedInThread).
// An untyped turn has no fallback: its earlier text is narration.
// Caller holds s.mu.
func (t *turn) replyText() string {
	if seg := t.buf.String()[t.segStart:]; !blankSegment(seg) {
		return seg
	}
	if t.postedInThread || t.untyped {
		return ""
	}
	return t.lastSeg
}

// closingReply is what a turn that is not a person's own would post: the
// text after its last tool call, else the last text before it (unless a
// tool already wrote into the thread). Unlike replyText it ignores
// untyped, so the held check sees the report an untyped turn wrote
// before its last tools. Caller holds s.mu.
func (t *turn) closingReply() string {
	if seg := t.buf.String()[t.segStart:]; !blankSegment(seg) {
		return seg
	}
	if t.postedInThread {
		return ""
	}
	return t.lastSeg
}

// finalReply decides what the turn posts at its Done and what it holds.
//
// The registry already dropped a turn that OPENS with [silent], unless a
// person started it (HumanTurn). Here:
//   - a person's turn posts its reply, markers stripped, unless that
//     person asked for no reply and the agent wrote [silent] anywhere;
//     one that ends with nothing to show returns emptyHumanReply (never
//     posted: the Done keeps the thread working, armEmptyReply), only
//     while nothing of the agent reached the thread since that
//     person's message (answered);
//   - any other turn that wrote [silent] after real text is ambiguous: a
//     report (not a one-line narration) is held, neither posted nor
//     lost, and a narration closing on [silent] posts nothing (6a14faef);
//   - everything else is replyText, as before.
//
// Caller holds s.mu.
func (t *turn) finalReply() (text, held string) {
	// The text after the last tool is checked on its own too: the buffer
	// joins it to the text before with no line break ("…done.[silent]").
	full := t.buf.String()
	marked := hasSilentMarker(full) || hasSilentMarker(full[t.segStart:])
	if t.human {
		if t.quiet && marked {
			return "", ""
		}
		text := t.replyText()
		if strings.TrimSpace(stripSilentMarker(text)) == "" && !t.postedTextInThread && !t.quiet && t.running && !t.answered {
			t.emptyWhy = emptyReason(full, marked)
			t.emptySilent = marked
			return emptyHumanReply, ""
		}
		return text, ""
	}
	if !marked {
		return t.replyText(), ""
	}
	if c := strings.TrimSpace(stripSilentMarker(t.closingReply())); c != "" && !isNarration(c) {
		return "", c
	}
	return "", ""
}

// HumanTurn reports whether sessionKey's running turn answers a person
// who wrote in the thread, and whether that person asked for no reply.
// The registry reads it before taking a leading [silent] as silent.
func (s *Channel) HumanTurn(sessionKey string) (human, quiet bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.turns[sessionKey]
	if t == nil || !t.running {
		return false, false
	}
	return t.human, t.quiet
}

// personTurn reports whether a message starts a person's turn: a
// mention or DM, a reply in a thread set to auto-reply, or a direct
// listen reply (directListenReply) — all answered as a mention, never
// [silent]. Any other listen reply is not.
func personTurn(isListen bool, lt listenTurn) bool { return !isListen || lt.auto || lt.direct }

// quietAsk matches a person asking the agent not to answer in the thread.
var quietAsk = regexp.MustCompile(`(?i)silent|diam aja|jangan (di)?balas|(ga|gak|nggak|ngga|tidak|tak) (usah|perlu) (di)?balas|don'?t reply|no reply`)

// asksQuiet reports whether a person's message asks for no reply.
func asksQuiet(text string) bool { return quietAsk.MatchString(text) }

// hasSilentMarker reports whether text uses the [silent] marker anywhere
// stripSilentMarker would take it out.
func hasSilentMarker(text string) bool { return stripSilentMarker(text) != text }

// narrationMaxLen is the longest single line still read as narration.
const narrationMaxLen = 160

// isNarration reports whether seg reads as an in-between line rather
// than an answer: one short line. Several lines or a long line is an
// answer, whatever tools ran after it.
func isNarration(seg string) bool {
	seg = strings.TrimSpace(stripSilentMarker(seg))
	return !strings.Contains(seg, "\n") && utf8.RuneCountInString(seg) <= narrationMaxLen
}

// threadWriteOp matches a tool input that writes a Slack message: the
// connector's send/update/upload ops or a raw chat.postMessage/update.
var threadWriteOp = regexp.MustCompile(`(send_message|update_message|upload_file|chat\.postMessage|chat\.update)`)

// threadTextOp is the part of threadWriteOp that writes a message, not a file.
var threadTextOp = regexp.MustCompile(`(send_message|update_message|chat\.postMessage|chat\.update)`)

// emptyHumanReply marks a person's turn that ended with nothing to show
// (only [silent], or narration before its last tools) and did not answer
// through a tool message. It is never posted: the thread keeps reading as
// working for emptyReplyWait, since the real answer often follows (a
// resumed process closes a queued event's turn first), then the working
// marks just come off. The session keeps the details.
const emptyHumanReply = "\x00empty-reply"

// emptyReason says, for the log, why a person's turn ended with nothing
// to post: what the turn's buffer closed on.
func emptyReason(full string, marked bool) string {
	switch {
	case strings.TrimSpace(full) == "":
		return "no text at all (an empty result, e.g. a queued event's turn)"
	case marked && strings.TrimSpace(stripSilentMarker(full)) == "":
		return "only a [silent] marker"
	case marked:
		return "[silent] after its text"
	default:
		return "text only before its last tool call (narration, not an answer)"
	}
}

// emptyReplyWait is how long the thread keeps reading as working after
// a person's turn ended with nothing (armEmptyReply).
var emptyReplyWait = 60 * time.Second

// emptyNetLine is posted when a person's turn closed on [silent], was
// asked once more for its answer (nudgeText) and still gave nothing: the
// person learns the message was handled, the notifier (SetEmptyNetFn)
// learns someone must look.
const emptyNetLine = "Sudah diproses, tapi balasannya kosong. Detailnya ada di sesi."

// nudgeText is the one follow-up a person's turn gets when it closed on
// [silent]: a direct question is never answered with silence.
func nudgeText(from string) string {
	if from == "" {
		from = "someone"
	}
	return "You were mentioned with a direct question from " + from + " in this Slack thread; [silent] does not apply to this turn. " +
		"Answer it now, or write one line saying why you cannot."
}

// armEmptyReply settles a person's turn that ended with nothing once
// emptyReplyWait has passed. A later answer (a turn of the same process,
// a message tool) or a new message that took the turn settles it first;
// a turn still running then is waited out again, since its own Done may
// answer. Otherwise:
//   - a turn that closed on [silent] and was not nudged yet gets one
//     follow-up turn in the same session (nudgeText), the thread still
//     working;
//   - a nudged turn that is still empty posts emptyNetLine and tells the
//     empty-net notifier;
//   - anything else (no text at all, narration only) settles quietly:
//     the status line and ⏳ come off, nothing is posted.
func (s *Channel) armEmptyReply(sessionKey string, t *turn, wait time.Duration) {
	time.AfterFunc(wait, func() {
		s.mu.Lock()
		if s.turns[sessionKey] != t || t.answered || t.postedTextInThread {
			s.mu.Unlock()
			return
		}
		if t.running {
			s.mu.Unlock()
			s.armEmptyReply(sessionKey, t, wait)
			return
		}
		channelID, threadTS, why := t.channelID, t.threadTS, t.emptyWhy
		if t.emptySilent && !t.nudged && t.sendCtx != nil && s.sendFn != nil {
			t.nudged = true
			t.running = true
			t.lastActivity = time.Now()
			ctx, from, send := t.sendCtx, t.mentionFrom, s.sendFn
			s.mu.Unlock()
			log.Warn().Str("channel", "slack").Str("session", sessionKey).
				Str("slack_channel", channelID).Str("thread_ts", threadTS).Str("why", why).
				Msg("slack: person's turn closed on [silent]; asking the agent once more for its answer")
			s.startStatusAnimation(sessionKey)
			if err := send(ctx, sessionKey, "main", "slack", "user", nudgeText(from)); err != nil {
				log.Error().Str("channel", "slack").Str("session", sessionKey).Err(err).Msg("slack: [silent] follow-up could not be sent")
				s.mu.Lock()
				if s.turns[sessionKey] == t {
					t.running = false
					s.stopStatusAnimation(t)
				}
				s.mu.Unlock()
				s.armEmptyReply(sessionKey, t, 0)
			}
			return
		}
		t.answered = true
		net := t.nudged
		netFn := s.emptyNetFn
		s.mu.Unlock()
		s.setAssistantStatus(channelID, threadTS, "")
		s.clearWorking(sessionKey)
		if net {
			log.Warn().Str("channel", "slack").Str("session", sessionKey).
				Str("slack_channel", channelID).Str("thread_ts", threadTS).Str("why", why).
				Msg("slack: person's turn stayed empty after the [silent] follow-up; net line posted")
			s.postReply(channelID, threadTS, emptyNetLine)
			if netFn != nil {
				go netFn(sessionKey, why)
			}
			return
		}
		log.Warn().Str("channel", "slack").Str("session", sessionKey).
			Str("slack_channel", channelID).Str("thread_ts", threadTS).Str("why", why).
			Dur("waited", wait).Msg("slack: person's turn ended with no reply and nothing followed; nothing posted, working marks cleared")
	})
}

// postsToThread reports whether a tool input writes a message into the
// thread channelID/threadTS. A read of the same thread names both too,
// so the op must be a write.
func postsToThread(input, channelID, threadTS string) bool {
	if channelID == "" || threadTS == "" {
		return false
	}
	return strings.Contains(input, channelID) && strings.Contains(input, threadTS) && threadWriteOp.MatchString(input)
}

// blankSegment reports whether seg has nothing a reader would see once
// posted. A closing segment that is only a [silent] marker is blank: the
// turn opened with real text, so the registry let it through, and taking
// the marker as the reply stripped it to nothing and posted no answer.
func blankSegment(seg string) bool {
	return strings.TrimSpace(stripSilentMarker(seg)) == ""
}

// resetText empties the turn's text and its segments. Caller holds s.mu.
func (t *turn) resetText() {
	t.buf.Reset()
	t.segStart, t.lastSeg = 0, ""
	t.postedInThread, t.postedTextInThread = false, false
}

// startEditTicker launches a goroutine that flushes the accumulated text
// buffer to the live Slack message every streamEditInterval, so the reply
// grows in place (chat.update) rather than appearing once at the end. It is
// a no-op if a ticker is already running for the turn. Mirrors
// startStatusAnimation: the same mu guard and stillCurrent check, stopped by
// stopEditTicker on Done/Error or when the turn is replaced.
func (s *Channel) startEditTicker(sessionKey string) {
	s.mu.Lock()
	t := s.turns[sessionKey]
	if t == nil || t.editTicker != nil {
		s.mu.Unlock()
		return
	}
	ticker := time.NewTicker(streamEditInterval)
	stop := make(chan struct{})
	t.editTicker = ticker
	t.editStop = stop
	s.mu.Unlock()

	go func() {
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				s.mu.Lock()
				cur := s.turns[sessionKey]
				stillCurrent := cur != nil && cur.editStop == stop
				s.mu.Unlock()
				if !stillCurrent {
					return
				}
				s.flushLiveMessage(sessionKey)
			}
		}
	}()
}

// stopEditTicker halts the live-edit goroutine for the turn, if any. Safe to
// call when no ticker is running.
func (s *Channel) stopEditTicker(t *turn) {
	if t == nil || t.editTicker == nil {
		return
	}
	t.editTicker.Stop()
	close(t.editStop)
	t.editTicker = nil
	t.editStop = nil
}

// silentMarkerPrefix matches a leading [silent] marker, tolerating leading
// whitespace and any case — the same shape the web UI strips for display.
var silentMarkerPrefix = regexp.MustCompile(`(?i)^\s*\[silent\]\s*`)

// silentMarkerLine matches a [silent] marker that OPENS A LINE further down the
// reply, which is exactly where the leaked ones sit: the agent writes a
// preamble, runs its tools, then opens its closing paragraph with the marker.
// Only spaces/tabs are allowed before it so the paragraph break ahead of it
// survives, and a marker mid-sentence is left alone — that one is the agent
// talking ABOUT the marker, not using it.
var silentMarkerLine = regexp.MustCompile(`(?im)^[ \t]*[*_~]*\[silent\][*_~]*[ \t]*`)

// silentMarkerEmph matches an emphasized marker (**[silent]**, _[silent]_)
// anywhere: nobody bolds a word they are only talking about.
var silentMarkerEmph = regexp.MustCompile(`(?i)[ \t]*[*_~]+\[silent\][*_~]+`)

// stripSilentMarker removes [silent] markers from reply text.
//
// The marker is plumbing: it tells wick to keep a turn off channels, and is
// never meant to be read by a human. The registry normally suppresses such a
// turn entirely, so text reaching Slack with the marker still attached means
// the suppression did not apply to it — most often because the agent opened
// with a preamble and put the marker on a later line, so the prefix test the
// suppression relies on did not match. That case is the common one, so
// stripping only the very start of the reply is not enough: the marker has to
// go wherever it opens a line.
//
// Whatever the reason, showing "[silent]" to the operator is never right, so
// this strips it at the two points where reply text is actually posted. The web
// UI does the same for the conversation view; this keeps Slack consistent with
// it rather than inventing separate rules for the two surfaces.
func stripSilentMarker(text string) string {
	out := silentMarkerPrefix.ReplaceAllString(text, "")
	out = silentMarkerLine.ReplaceAllString(out, "")
	return silentMarkerEmph.ReplaceAllString(out, "")
}

// flushLiveMessage posts (first call) or edits (subsequent calls) the live
// streaming reply for sessionKey from the current contents of turn.buf. It
// shows only the first chunk while streaming — overflow is reconciled into
// continuation replies at Done. No-op when the buffer is unchanged since the
// last flush, empty, or the turn is gone.
func (s *Channel) flushLiveMessage(sessionKey string) {
	lk := s.liveLock(sessionKey)
	lk.Lock()
	defer lk.Unlock()

	s.mu.Lock()
	t := s.turns[sessionKey]
	if t == nil {
		s.mu.Unlock()
		return
	}
	if t.interim.Holding() {
		// The turn delegated: its text waits for the Done.
		s.mu.Unlock()
		return
	}
	raw := t.buf.String()
	if !liveStreamText {
		raw = t.replyText()
	}
	channelID := t.channelID
	threadTS := t.threadTS
	liveTS := t.liveTS
	lastSent := t.lastSent
	s.mu.Unlock()
	// Outside s.mu: naming the sources reads the Team roster. A tag or an
	// options line still streaming in is held back until it closes.
	body := agentchannels.TrimOpenOptionsLine(agentchannels.TrimOpenSourceTag(s.rewriteSources(sessionKey, dropReactLine(stripSilentMarker(raw)))))

	if body == "" || body == lastSent || reactPending(body) {
		return
	}
	// While streaming, only the first chunk is shown in the live message;
	// any overflow lands as continuation replies during the Done reconcile.
	shown := replyChunks(body)[0]

	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil {
		return
	}

	if liveTS == "" {
		var newTS string
		s.withBackoff(func() error {
			ts, err := s.postThread(api, channelID, threadTS, replyMsgOptions(shown, false)...)
			if err == nil {
				newTS = ts
			}
			return err
		})
		if newTS == "" {
			return // post failed; retry on next tick
		}
		s.mu.Lock()
		if cur := s.turns[sessionKey]; cur != nil {
			cur.liveTS = newTS
			cur.lastSent = shown
		}
		s.mu.Unlock()
		return
	}

	s.withBackoff(func() error {
		_, _, _, err := api.UpdateMessage(
			channelID, liveTS,
			replyMsgOptions(shown, slackmd.NeedsBlock(lastSent))...,
		)
		return err
	})
	s.mu.Lock()
	if cur := s.turns[sessionKey]; cur != nil {
		cur.lastSent = shown
	}
	s.mu.Unlock()
}

// liveLock returns the session's live-reply lock. flushLiveMessage holds it
// across its post, and the Done reconcile takes it before reading liveTS:
// without it a flush still waiting on chat.postMessage when the turn ends
// leaves liveTS empty, so finalizeReply posts the reply a second time and the
// thread shows it twice, a fraction of a second apart.
func (s *Channel) liveLock(sessionKey string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.liveLocks == nil {
		s.liveLocks = make(map[string]*sync.Mutex)
	}
	lk := s.liveLocks[sessionKey]
	if lk == nil {
		lk = &sync.Mutex{}
		s.liveLocks[sessionKey] = lk
	}
	return lk
}

// cancelQueueTimer stops the pending queue-reaction timer for the named
// turn. sessionID is the namespaced session key (turns map key); channelID
// and msgTS are native Slack identifiers for the reaction removal. If the
// timer already fired and the ⏳ reaction was added, it is removed too.
// Returns true when the reaction was visible at call time.
func (s *Channel) cancelQueueTimer(sessionID, channelID, msgTS string) bool {
	s.mu.Lock()
	t := s.turns[sessionID]
	var wasShown bool
	if t != nil {
		if t.queueTimer != nil {
			t.queueTimer.Stop()
			t.queueTimer = nil
		}
		wasShown = t.queueShown
		t.queueShown = false
	}
	s.mu.Unlock()
	if !wasShown {
		return false
	}
	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil {
		return wasShown
	}
	_ = api.RemoveReaction(reactionQueued, slackgo.ItemRef{Channel: channelID, Timestamp: msgTS})
	return wasShown
}

// NotifyState updates reaction + posts reply for the latest turn of sessionKey.
// sessionKey is the namespaced session key (turns map key); replies and the
// status banner use the turn's native threadTS, never the namespaced key.
func (s *Channel) NotifyState(sessionKey, state, text string) {
	// Restore the thread from the session's stored binding when this process
	// has no turn for it, or the reply is dropped without a trace.
	s.ensureTurn(sessionKey)
	// Wait out a live flush still in flight so its message ts is recorded
	// before the reconcile below decides between updating it and posting.
	if state == "done" {
		lk := s.liveLock(sessionKey)
		lk.Lock()
		defer lk.Unlock()
	}
	s.mu.Lock()
	t := s.turns[sessionKey]
	var channelID, threadTS, msgTS, liveTS, lastSent string
	if t != nil {
		channelID = t.channelID
		threadTS = t.threadTS
		msgTS = t.msgTS
		liveTS = t.liveTS
		lastSent = t.lastSent
	}
	s.mu.Unlock()
	if channelID == "" {
		return
	}

	switch state {
	case "running":
		// No-op for the banner: the animation ticker owns the status text and
		// the phase label is set from OnAgentEvent. Kept as a state for callers
		// but there is nothing extra to paint here.
	case "done":
		s.setAssistantStatus(channelID, threadTS, "")
		s.finalizeReply(sessionKey, channelID, threadTS, text, liveTS, lastSent)
	case "blocked":
		s.setReaction(reactionBlocked, channelID, msgTS, "")
		s.setAssistantStatus(channelID, threadTS, "")
		// The raw source tags never reach the thread, whatever the state.
		note := s.rewriteSources(sessionKey, text)
		s.clearSourceNames(sessionKey)
		if note == "" {
			note = "Agent turn completed with blocked commands. See the dashboard for details."
		} else {
			note += "\n\n_Some commands were blocked — see the dashboard for details._"
		}
		s.postChunked(channelID, threadTS, note)
	case "error":
		s.setReaction(reactionError, channelID, msgTS, "")
		s.setAssistantStatus(channelID, threadTS, "")
		if !isDirectChannel(channelID) {
			// A channel thread is the requester's (often a client case):
			// the agent's error stays on the dashboard, the thread gets
			// the ❌ on the message that started the turn.
			log.Warn().Str("channel", "slack").Str("session", sessionKey).Str("error", text).
				Msg("agent error not posted to the channel thread; see the session")
			return
		}
		msg := "Agent error."
		if text != "" {
			msg = fmt.Sprintf("Agent error: %s", text)
		}
		s.postReply(channelID, threadTS, msg+"\n\nSee the dashboard for details.")
	}
}

// finalizeReply settles the turn's reply at Done. It reconciles the live
// streaming message (if one was posted) against the final text:
//   - No live message (turn finished before the first edit tick) → post the
//     whole text fresh via postChunked, identical to the old behaviour.
//   - Live message exists and the final text fits one chunk → update it only
//     when the body changed since the last flush (text == lastSent → skip,
//     0 API calls).
//   - Live message exists but the final text overflows one chunk → update the
//     live message to the first chunk and post the remainder as continuation
//     replies.
//
// liveTS/lastSent are passed by the caller (read under mu); the turn's live
// state is cleared afterwards so a follow-up turn on the same session starts
// a fresh message.
func (s *Channel) finalizeReply(sessionKey, channelID, threadTS, text, liveTS, lastSent string) {
	// Strip before the reconcile so every branch below (fresh post, update,
	// continuation chunks) works from the same clean text, and so the
	// text == lastSent comparison matches what flushLiveMessage actually sent.
	text = stripSilentMarker(text)
	if name, ts, rest, ok := reactMarker(text); ok {
		if rest == "" && ts == "" {
			s.reactInsteadOfReply(sessionKey, channelID, threadTS, liveTS, name)
			return
		}
		// The marker opens a longer reply (or names its own target): react,
		// then post the rest as usual. The live message carries that rest.
		s.reactTo(sessionKey, channelID, threadTS, "", ts, name)
		text = rest
	}
	// Source tags become plain "(from Name)"; the raw tag never reaches
	// the thread.
	text = s.rewriteSources(sessionKey, text)
	// Action cards go out as Block Kit messages after the text; the text
	// keeps a one-line pointer where each fence was.
	text, cards := actioncard.Split(text, cardPointer)
	if len(cards) > 0 {
		defer s.postCards(channelID, threadTS, sessionKey, cards)
	}
	// Images (imagecard fences, markdown image lines) go out as image
	// blocks right after the text, before any card.
	text, images := imagecard.Split(text)
	if len(images) > 0 {
		defer s.postImages(channelID, threadTS, images)
		if text == "" && liveTS != "" {
			// The reply was only images: the live message still shows
			// the raw fence streamed so far, so drop it.
			s.deleteMessage(channelID, liveTS)
		}
	}
	defer func() {
		s.mu.Lock()
		if cur := s.turns[sessionKey]; cur != nil {
			cur.liveTS = ""
			cur.lastSent = ""
			cur.sourceNames, cur.sourceNamesSet = nil, false
		}
		s.mu.Unlock()
	}()

	plan := reconcilePlan(text, liveTS, lastSent)
	if text == "" {
		return
	}
	// Record the outcome for the web UI. Posting itself is unchanged: the
	// same calls, retries and give-ups as before, only their result is kept.
	turnID := s.reportDelivery(sessionKey, "", store.Delivery{Status: store.DeliverySending})
	var firstTS string
	var failed error
	note := func(ts string, err error) {
		if firstTS == "" {
			firstTS = ts
		}
		if err != nil && failed == nil {
			failed = err
		}
	}
	defer func() { s.finishDelivery(sessionKey, turnID, channelID, firstTS, failed) }()

	if plan.postFresh {
		// postChunked, with each chunk's result kept.
		for _, chunk := range replyChunks(text) {
			note(s.postReplyTS(channelID, threadTS, chunk))
		}
		return
	}

	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil {
		note("", errSlackNotConnected)
		return
	}

	// The live message already carries the reply's opening.
	firstTS = liveTS
	if plan.update {
		note("", s.withBackoffErr(func() error {
			_, _, _, err := api.UpdateMessage(
				channelID, liveTS,
				replyMsgOptions(plan.first, slackmd.NeedsBlock(lastSent))...,
			)
			return err
		}))
	}
	for _, chunk := range plan.continuations {
		note(s.postReplyTS(channelID, threadTS, chunk))
	}
}

// moveLiveBelow deletes the live reply of a turn a follow-up message just took
// over, so the next flush posts the text gathered so far as a new message
// below the follow-up instead of editing the one above it. The buffer is kept:
// nothing is lost, only moved. When the delete is refused the old message is
// left as it is (no longer edited) and the text still continues below.
func (s *Channel) moveLiveBelow(sessionKey string) {
	lk := s.liveLock(sessionKey)
	lk.Lock()
	defer lk.Unlock()
	s.mu.Lock()
	var channelID, liveTS string
	if t := s.turns[sessionKey]; t != nil {
		channelID, liveTS = t.channelID, t.liveTS
	}
	s.mu.Unlock()
	if liveTS == "" {
		return
	}
	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil {
		return
	}
	if err := s.withBackoffErr(func() error {
		_, _, err := api.DeleteMessage(channelID, liveTS)
		return err
	}); err != nil {
		// The old message stays as it is, frozen; the answer goes on below
		// the follow-up. Editing it in place would leave it looking stuck.
		log.Warn().Err(err).Str("channel", "slack").Str("session", sessionKey).
			Msg("could not delete the live reply for a follow-up; leaving it and continuing below")
	}
	restart := false
	s.mu.Lock()
	if cur := s.turns[sessionKey]; cur != nil && cur.liveTS == liveTS {
		cur.liveTS, cur.lastSent = "", ""
		restart = cur.hasStarted
	}
	s.mu.Unlock()
	if restart && liveStreamText {
		// The takeover stopped the old turn's ticker, and hasStarted is
		// carried, so nothing else would re-post the text.
		s.startEditTicker(sessionKey)
	}
}

// dropLiveReply removes the live message of a turn whose text was the
// lead's in-between line (InterimTurn.Final). Text written before the
// team_message call was usually flushed already, maybe cut mid-sentence:
// the bot's own message is deleted, and when that fails it is updated to
// text, the turn's whole held text, so it is never left truncated.
func (s *Channel) dropLiveReply(sessionKey, text string) {
	lk := s.liveLock(sessionKey)
	lk.Lock()
	defer lk.Unlock()
	s.mu.Lock()
	t := s.turns[sessionKey]
	var channelID, liveTS, lastSent string
	if t != nil {
		channelID, liveTS, lastSent = t.channelID, t.liveTS, t.lastSent
	}
	s.mu.Unlock()
	if liveTS == "" {
		return
	}
	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil {
		return
	}
	err := s.withBackoffErr(func() error {
		_, _, err := api.DeleteMessage(channelID, liveTS)
		return err
	})
	if err == nil {
		s.mu.Lock()
		if cur := s.turns[sessionKey]; cur != nil && cur.liveTS == liveTS {
			cur.liveTS, cur.lastSent = "", ""
		}
		s.mu.Unlock()
		return
	}
	body := s.rewriteSources(sessionKey, dropReactLine(stripSilentMarker(text)))
	if body == "" || body == lastSent {
		return
	}
	shown := replyChunks(body)[0]
	s.withBackoff(func() error {
		_, _, _, err := api.UpdateMessage(channelID, liveTS, replyMsgOptions(shown, slackmd.NeedsBlock(lastSent))...)
		return err
	})
	s.mu.Lock()
	if cur := s.turns[sessionKey]; cur != nil && cur.liveTS == liveTS {
		cur.lastSent = shown
	}
	s.mu.Unlock()
}

// replyPlan is the decision finalizeReply executes: whether to post the whole
// text fresh (no live message), update the live message to first, and which
// overflow chunks to post as continuation replies. Pure so it can be tested
// without the Slack client.
type replyPlan struct {
	postFresh     bool     // post the whole text via postChunked (no live msg)
	update        bool     // chat.update the live message to first
	first         string   // first chunk shown in the live message
	continuations []string // overflow chunks posted as follow-up replies
}

// reconcilePlan computes how to settle a finished turn given the final text,
// the live message ts (empty = never posted), and the body last flushed to it.
//   - text == ""        → nothing.
//   - liveTS == ""      → postFresh (identical to the pre-streaming behaviour).
//   - first == lastSent → skip the update (0 calls); still post any overflow.
//   - otherwise         → update to first + post overflow as continuations.
func reconcilePlan(text, liveTS, lastSent string) replyPlan {
	if text == "" {
		return replyPlan{}
	}
	if liveTS == "" {
		return replyPlan{postFresh: true}
	}
	chunks := replyChunks(text)
	return replyPlan{
		update:        chunks[0] != lastSent,
		first:         chunks[0],
		continuations: chunks[1:],
	}
}

// setAssistantStatus updates the Slack AI thread status banner via
// assistant.threads.setStatus. status="" clears the banner. Errors are
// logged at debug only — the workspace may not have Slack AI enabled
// or the bot may lack the assistant:write/chat:write scope; reaction
// emojis remain as the primary progress signal.
func (s *Channel) setAssistantStatus(channelID, threadTS, status string) {
	s.setAssistantStatusWithLoading(channelID, threadTS, status, nil)
}

// setAssistantStatusWithLoading is setAssistantStatus plus an optional
// loading_messages list. Slack rotates loading_messages in the thread's
// loading bubble; passing our own list replaces Slack's built-in defaults
// ("Reviewing findings…", "Processing…", …). It must be sent on EVERY status
// update — omitting it on a later call lets Slack fall back to its defaults,
// so the custom bubble would flash for one interval and then revert.
func (s *Channel) setAssistantStatusWithLoading(channelID, threadTS, status string, loadingMessages []string) {
	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil || channelID == "" || threadTS == "" {
		return
	}
	err := api.SetAssistantThreadsStatus(slackgo.AssistantThreadsSetStatusParameters{
		ChannelID:       channelID,
		ThreadTS:        threadTS,
		Status:          status,
		LoadingMessages: loadingMessages,
	})
	if err != nil {
		log.Info().Str("channel", "slack").Str("slack_channel", channelID).Str("thread_ts", threadTS).Str("status", status).Err(err).Msg("assistant.threads.setStatus failed")
	}
}

// reopenTurn marks a finished turn entry as running again when the session
// starts a new turn nobody typed in the thread: a teammate's result waking
// the lead, a workflow re-run, a schedule, a reply from the web UI. Only an
// inbound Slack message (or SendToThreadSession) creates a fresh entry, so
// without this the entry stays at running=false from the previous Done and
// startStatusAnimation refuses to paint: the agent works for minutes and the
// thread shows no thinking banner at all.
//
// Called only for a turn's activity events, never for Done/Error or a relayed
// sub-agent's status, so a turn that really ended is not revived by them.
func (s *Channel) reopenTurn(sessionKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.turns[sessionKey]
	if t == nil || t.running || t.channelID == "" {
		return
	}
	t.running = true
	t.reopens++
	t.untyped = true
	t.human, t.quiet = false, false
	t.lastActivity = time.Now()
	t.staleShown = false
	t.statusLabel = ""
	t.trace = nil
	// This turn's banner owns the thread now; the background one comes back
	// at its Done (startBackgroundBanner) if anything is still out there.
	t.stopBackgroundBanner()
}

// OnAgentEvent satisfies channels.AgentEventReceiver.
func (s *Channel) OnAgentEvent(sessionKey string, ev event.AgentEvent) {
	// Progress relayed from a sub-agent: paint whose work it is and stop. Only
	// status events are ever relayed (the registry filters), so there is no
	// text to buffer and no turn lifecycle to advance here — the leader's own
	// turn still owns Done/Error. Falling through would let a child's
	// ToolResult reset the banner to the leader's generic "Working", dropping
	// the attribution the operator needs to read a delegated run.
	if ev.SubAgent != "" {
		s.setStatusLabel(sessionKey, subAgentStatusLabel(ev))
		return
	}
	if ev.Type == event.Done || ev.Type == event.Error {
		// Keep a main chat's turn while sub-agents still work in the
		// background: their result wakes the leader in a turn nobody typed
		// here, and its answer belongs in this DM. The Done of a turn with
		// nothing left in the background releases it.
		if _, ok := s.dmMain.Load(sessionKey); ok && !s.hasBackgroundAgents(sessionKey) {
			defer s.releaseDMTurn(sessionKey)
		}
	}
	// Same reason as NotifyState: without a turn every case below is a no-op,
	// so a turn this process did not receive would stream into nothing.
	s.ensureTurn(sessionKey)
	switch ev.Type {
	case event.TextDelta, event.Thinking, event.ToolUse, event.ToolResult:
		s.reopenTurn(sessionKey)
	}

	switch ev.Type {
	case event.TextDelta:
		var notifyRunning bool
		s.mu.Lock()
		t := s.turns[sessionKey]
		if t == nil {
			s.mu.Unlock()
			return
		}
		t.buf.WriteString(ev.Text)
		if !t.hasStarted {
			t.hasStarted = true
			notifyRunning = true
		}
		s.mu.Unlock()
		if notifyRunning {
			s.NotifyState(sessionKey, "running", "")
			// Begin live-editing the reply: post once now, then chat.update
			// every streamEditInterval as more text streams in.
			if liveStreamText {
				s.startEditTicker(sessionKey)
			}
		}
		// Streaming text → "Thinking" phase. setStatusLabel only repaints on a
		// real change, so this is cheap on every delta.
		s.setStatusLabel(sessionKey, statusLabelThinking)

	case event.TextReplace:
		// The reply so far was taken back (a Stop hook refused the text
		// the turn ended on): only what follows is posted. A tool post
		// into the thread already made stays counted.
		s.mu.Lock()
		t := s.turns[sessionKey]
		if t == nil {
			s.mu.Unlock()
			return
		}
		posted, postedText := t.postedInThread, t.postedTextInThread
		t.resetText()
		t.postedInThread, t.postedTextInThread = posted, postedText
		t.buf.WriteString(ev.Text)
		live := t.liveTS != ""
		s.mu.Unlock()
		if live {
			s.dropLiveReply(sessionKey, ev.Text)
		}

	case event.Thinking:
		// Reasoning delta → "Thinking" phase (animated banner shows the dots).
		s.setStatusLabel(sessionKey, statusLabelThinking)

	case event.ToolUse:
		// A tool is starting → show what it's doing ("Running: npm test",
		// "Reading slack.go", …). The label is held until the next phase; the
		// animation ticker supplies the moving dots and the keep-alive.
		s.setStatusLabel(sessionKey, toolStatusLabel(ev.ToolName, ev.ToolInput))
		// A team_message send holds the turn's text until the Done; the
		// switch is read here, outside s.mu (cached by the server).
		hide := agentchannels.IsTeamSend(ev.ToolName, ev.ToolInput) && agentchannels.HidesInterim(sessionKey)
		s.mu.Lock()
		if t := s.turns[sessionKey]; t != nil {
			t.interim.Tool(ev.ToolName, ev.ToolInput, ev.ToolUseID, hide)
			t.cutSegment()
			if postsToThread(ev.ToolInput, t.channelID, t.threadTS) {
				t.postedInThread = true
				if threadTextOp.MatchString(ev.ToolInput) {
					t.postedTextInThread = true
				}
			}
		}
		s.mu.Unlock()

	case event.ToolResult:
		// Tool finished → back to the generic working phase while the agent
		// decides the next step.
		s.setStatusLabel(sessionKey, statusLabelWorking)
		s.mu.Lock()
		if t := s.turns[sessionKey]; t != nil {
			t.interim.Result(ev.ToolName, ev.ToolUseID, ev.Text)
		}
		s.mu.Unlock()

	case event.Warning:
		// A failover took the turn elsewhere: the failed provider's text
		// leaves the thread, its live message too (dropLiveReply). The
		// next provider's reply starts a live message of its own.
		if !ev.FailedOver {
			return
		}
		s.mu.Lock()
		t := s.turns[sessionKey]
		if t == nil {
			s.mu.Unlock()
			return
		}
		s.stopEditTicker(t)
		t.resetText()
		t.hasStarted = false
		s.mu.Unlock()
		s.dropLiveReply(sessionKey, "")

	case event.Notice:
		// wick's own notice about the session, not part of the reply.
		// Posted as its own small message, not folded into the reply
		// buffer: the turn's text belongs to the agent. A compaction
		// boundary is deliberately not posted (see SystemNoticeText).
		if text, ok := agentchannels.SystemNoticeText(ev); ok {
			// wick's notice can quote a teammate's reply: plain text,
			// never a <!channel> or <@U…> ping or a link.
			s.postSystemNotice(sessionKey, escapeMrkdwn(text))
		}

	case event.Done:
		var text string
		hasError := ev.ErrorMsg != ""
		s.mu.Lock()
		t := s.turns[sessionKey]
		if t == nil {
			s.mu.Unlock()
			return
		}
		s.stopStatusAnimation(t)
		s.stopEditTicker(t)
		keepWorking := false
		defer func() {
			if !keepWorking {
				s.clearWorking(sessionKey)
			}
		}()
		text = t.buf.String()
		var held string
		if !liveStreamText {
			text, held = t.finalReply()
		}
		// An empty Done is often not the end of the answer: a resumed
		// process closes a queued event's turn first and the real reply
		// follows seconds later. Wait before saying "empty", and only if
		// nothing reached the thread meanwhile (armEmptyReply).
		deferEmpty := text == emptyHumanReply
		why := t.emptyWhy
		if deferEmpty {
			text = ""
		}
		if strings.TrimSpace(text) != "" || t.postedTextInThread {
			t.answered = true
		}
		heldFn := s.replyHeldFn
		t.resetText()
		t.hasStarted = false
		t.running = false
		interim := t.interim
		t.interim = agentchannels.InterimTurn{}
		channelID, threadTS := t.channelID, t.threadTS
		s.mu.Unlock()
		if deferEmpty {
			// Still reads as working (⏳ and the status line) while the
			// answer may follow; armEmptyReply settles it either way.
			keepWorking = true
			log.Info().Str("channel", "slack").Str("session", sessionKey).
				Str("slack_channel", channelID).Str("thread_ts", threadTS).Str("why", why).
				Dur("wait", emptyReplyWait).Msg("slack: person's turn ended with nothing to post; thread stays working while an answer may follow")
			s.setAssistantStatus(channelID, threadTS, statusLabelThinking)
			if _, dm := s.dmMain.Load(sessionKey); !dm {
				s.persistThreadBinding(sessionKey, channelID, threadTS)
			}
			s.armEmptyReply(sessionKey, t, emptyReplyWait)
			return
		}
		if held != "" {
			// Neither posted nor dropped unseen: the session records it
			// and someone decides (finalReply).
			log.Warn().Str("channel", "slack").Str("session", sessionKey).
				Int("len", len(held)).Msg("slack: reply held, [silent] after text in a turn nobody typed")
			if heldFn != nil {
				go heldFn(sessionKey, held)
			}
		}
		// The lead's in-between line while a teammate of the turn still
		// works stays out of the thread: the banner says who works, the
		// answer comes in a later turn. A live message that showed part
		// of the line goes too (dropLiveReply).
		if !hasError {
			if _, dropped := interim.Final(text); dropped {
				s.dropLiveReply(sessionKey, text)
				s.followDropped(sessionKey, t, interim.Tasks(), text)
				text = ""
			}
		} else if interim.Holding() && strings.TrimSpace(text) != "" {
			// A turn that failed while holding posts its text, as a
			// live message would have shown it, then the error.
			s.NotifyState(sessionKey, "done", text)
		}
		// Bind again now that the session surely exists: a thread whose
		// only message created the session was never bound, so the next
		// turn it did not type (a sub-agent's result waking the leader)
		// found no thread once this instance lost its turn. A main chat
		// stays unbound on purpose, see handleMessage.
		if _, dm := s.dmMain.Load(sessionKey); !dm {
			s.persistThreadBinding(sessionKey, channelID, threadTS)
		}

		state := "done"
		if hasError {
			state = "error"
			text = ev.ErrorMsg
		}
		s.NotifyState(sessionKey, state, text)
		// The reply cleared the banner; background sub-agents still working
		// get it back so the thread does not read as finished.
		s.startBackgroundBanner(sessionKey)

	case event.Error:
		defer s.clearWorking(sessionKey)
		s.mu.Lock()
		t := s.turns[sessionKey]
		held := false
		if t != nil {
			s.stopStatusAnimation(t)
			s.stopEditTicker(t)
			t.running = false
			held = t.interim.Holding()
			t.interim = agentchannels.InterimTurn{}
			if !held {
				// The failed turn's text is not posted by a later Done.
				t.resetText()
				t.hasStarted = false
			}
		}
		s.mu.Unlock()
		if t == nil {
			return
		}
		if held {
			// The held text shows before the error, as the live message
			// would have shown it.
			s.flushLiveMessage(sessionKey)
		}
		msg := ev.ErrorMsg
		if msg == "" {
			msg = ev.Text
		}
		s.NotifyState(sessionKey, "error", msg)
		s.startBackgroundBanner(sessionKey)
	}
}

// rewriteSources turns the reply's [from:@handle] tags into plain
// " (from Name)", names escaped for mrkdwn so one cannot ping or link,
// and a question's "[options: …]" line into plain "Options: A / B".
// The roster is read once per turn and kept on it: live edits rewrite
// the same growing text every streamEditInterval.
func (s *Channel) rewriteSources(sessionKey, text string) string {
	text = agentchannels.RewriteOptionsLine(text)
	if !strings.Contains(text, "[from:") {
		return text
	}
	s.mu.Lock()
	var names map[string]string
	set := false
	if t := s.turns[sessionKey]; t != nil {
		names, set = t.sourceNames, t.sourceNamesSet
	}
	s.mu.Unlock()
	if !set {
		names = agentchannels.SourceNamesFor(sessionKey)
		s.mu.Lock()
		if t := s.turns[sessionKey]; t != nil {
			t.sourceNames, t.sourceNamesSet = names, true
		}
		s.mu.Unlock()
	}
	return agentchannels.RewriteSourceTagsWith(text, names, escapeMrkdwn)
}

// clearSourceNames drops the turn's cached roster once its reply is out.
func (s *Channel) clearSourceNames(sessionKey string) {
	s.mu.Lock()
	if t := s.turns[sessionKey]; t != nil {
		t.sourceNames, t.sourceNamesSet = nil, false
	}
	s.mu.Unlock()
}

// escapeMrkdwn escapes the three characters Slack reads as control
// sequences (<!channel>, <@U…>, <url|label>).
func escapeMrkdwn(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// postSystemNotice posts a session-level notice from wick into the thread
// the session is bound to.
//
// It goes out as a muted context block, the same weight the web UI gives
// these: visible, but plainly not the agent talking. And it is posted the
// moment the event arrives instead of being folded into the reply buffer,
// because these events mark a POINT in the session; a marker delivered
// after the answer it preceded no longer marks anything.
//
// Posting does cost the loading bubble (Slack clears the status on any
// message in the thread), but the status ticker re-asserts it within a
// tick while the turn is still running, so a mid-turn notice does not
// leave the thread looking finished.
//
// No turn, no thread, no API: a session this instance never opened a
// thread for belongs to another channel or to the web UI, and has nowhere
// here to put the line.
func (s *Channel) postSystemNotice(sessionKey, text string) {
	if text == "" {
		return
	}
	s.mu.Lock()
	t := s.turns[sessionKey]
	var channelID, threadTS string
	if t != nil {
		channelID, threadTS = t.channelID, t.threadTS
	}
	s.mu.Unlock()
	if channelID == "" || threadTS == "" {
		return
	}

	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil {
		return
	}

	blocks := []slackgo.Block{
		slackgo.NewContextBlock("", slackgo.NewTextBlockObject(
			slackgo.MarkdownType, text, false, false)),
	}
	s.withBackoff(func() error {
		_, err := s.postThread(api, channelID, threadTS, slackgo.MsgOptionBlocks(blocks...))
		return err
	})
}

// ArmAutoReply turns the 🤖 auto-reply switch ON for the thread whose parent
// message is threadTS, and posts the 🤖 marker so a human can still toggle it
// off by removing the emoji.
//
// This exists because the reaction path cannot arm a thread for an automation:
// handleReactionAdded drops reactions from a bot user (isBotUser) and from any
// reactor outside the access-control allowlist, so a workflow that just created
// a Slack-thread session had no way to make that thread live without a human
// clicking the emoji. The workflow send_message action calls this when
// auto_reply is set.
//
// Reply-only is preserved deliberately: with no session on disk there is
// nothing to arm, and the caller is told so instead of the request being
// dropped silently.
func (s *Channel) ArmAutoReply(channelID, threadTS string) error {
	if channelID == "" || threadTS == "" {
		return fmt.Errorf("channel and thread ts are required")
	}
	sessionID := s.sessionKey(threadTS)
	if !s.sessionOnDisk(sessionID) {
		return fmt.Errorf("no session on disk for %s", sessionID)
	}
	s.setAutoReply(sessionID, true)
	s.setReaction(reactionTrigger, channelID, threadTS, "")
	log.Info().Str("channel", "slack").Str("slack_channel", channelID).
		Str("thread_ts", threadTS).Str("session", sessionID).
		Msg("auto-reply armed by workflow (🤖 marker posted)")
	return nil
}

// SendToThreadSession injects text into the agent session bound to a Slack
// thread, as if a human had posted it in that thread. It exists for the
// workflow path: a `channel` node can post a card and then hand the work to
// the agent WITHOUT the agent living inside the workflow — an agent node runs
// `claude --print` in a throwaway process, so its reasoning is invisible in
// Slack and it holds no MCP. Routing the work through the thread session
// instead means the turn behaves exactly like a mention: the banner animates,
// tool activity streams into the loading bubble, and the reply lands in the
// thread. Long turns (a full debug run is minutes) stay observable.
//
// The turn entry is registered BEFORE sendFn because that entry is the only
// thing that maps sessionKey → (channel, thread) for NotifyState /
// OnAgentEvent; without it, the agent's output has nowhere to go and is
// silently dropped.
//
// The session runs as the instance owner (ownerUserID), not as whoever
// triggered the workflow: there is no Slack sender to map here, and failing
// open onto the synthetic admin token would hand the agent more access than
// anyone asked for. An instance with no owner therefore refuses.
//
// requireExisting makes a thread with no session on disk an error
// ("session <id> not found") instead of a reason to create one: a caller
// that means to continue a known conversation must not silently start an
// empty one when that session is gone. Checked before anything is
// registered, painted or sent, so a refusal leaves no trace in Slack.
//
// Returns the session key it sent to and whether that session was new.
func (s *Channel) SendToThreadSession(ctx context.Context, channelID, threadTS, text string, armAutoReply, requireExisting bool) (string, bool, error) {
	if channelID == "" || threadTS == "" {
		return "", false, fmt.Errorf("channel and thread ts are required")
	}
	if strings.TrimSpace(text) == "" {
		return "", false, fmt.Errorf("text is required")
	}
	if s.sendFn == nil {
		return "", false, fmt.Errorf("slack channel not wired to the agent pool")
	}
	callerUserID := s.ownerUserID
	if callerUserID == "" {
		return "", false, fmt.Errorf("this slack instance has no owning wick user; cannot start a session on its behalf")
	}
	sessionID := s.sessionKey(threadTS)
	if requireExisting && !s.sessionOnDisk(sessionID) {
		return sessionID, false, fmt.Errorf("session %s not found", sessionID)
	}

	s.mu.Lock()
	old := s.turns[sessionID]
	// A listen reply heard before this brief is answered joins the turn;
	// mentionFrom makes its note say the brief still has to be done.
	t := &turn{
		channelID: channelID, threadTS: threadTS, msgTS: threadTS,
		running: true, lastActivity: time.Now(), mentionFrom: "a workflow",
	}
	if old != nil {
		t.carryOver(old)
		s.stopStatusAnimation(old)
	}
	s.turns[sessionID] = t
	s.mu.Unlock()
	s.persistThreadBinding(sessionID, channelID, threadTS)

	// Paint the banner before the spawn, same ordering rationale as
	// handleMessage: Slack only honours our loading_messages override if it
	// lands before it paints its own default bubble.
	s.startStatusAnimation(sessionID)

	isNewSession := !s.sessionOnDisk(sessionID)
	if isNewSession {
		if ctxText := s.buildWorkflowSessionContext(channelID, threadTS); ctxText != "" {
			if err := s.sendFn(s.sendCtxAs(context.Background(), callerUserID), sessionID, "main", "slack", "system", ctxText); err != nil {
				log.Warn().Str("channel", "slack").Str("session", sessionID).Err(err).
					Msg("inject workflow session context failed")
			}
		}
	}
	if s.ownerFn != nil {
		s.ownerFn(context.Background(), sessionID, callerUserID)
	}

	if err := s.sendFn(s.sendCtxAs(context.Background(), callerUserID), sessionID, "main", "slack", "user", normalizeUserText(text)); err != nil {
		s.mu.Lock()
		if cur := s.turns[sessionID]; cur == t {
			cur.running = false
			s.stopStatusAnimation(cur)
		}
		s.mu.Unlock()
		s.setAssistantStatus(channelID, threadTS, "")
		return sessionID, isNewSession, fmt.Errorf("pool send failed: %w", err)
	}

	if armAutoReply {
		// The session exists on disk now (sendFn created it), so the flag
		// persists. 🤖 doubles as the on/off switch for later replies.
		s.setAutoReply(sessionID, true)
		s.setReaction(reactionTrigger, channelID, threadTS, "")
	}
	log.Info().Str("channel", "slack").Str("slack_channel", channelID).
		Str("thread_ts", threadTS).Str("session", sessionID).
		Bool("new_session", isNewSession).Bool("auto_reply", armAutoReply).
		Int("text_len", len(text)).
		Msg("workflow injected message into slack thread session")
	return sessionID, isNewSession, nil
}

// ArmThreadSession readies a thread's session without running a turn: the
// thread is bound, text is kept as a note the agent reads with the first
// message someone posts there, and 🤖 auto-reply is switched on so that
// message reaches the session without a mention. For a thread that may
// never need the agent (a card mirroring work done elsewhere), so an
// unused one costs no turn.
func (s *Channel) ArmThreadSession(ctx context.Context, channelID, threadTS, text string) (string, bool, error) {
	if channelID == "" || threadTS == "" {
		return "", false, fmt.Errorf("channel and thread ts are required")
	}
	if strings.TrimSpace(text) == "" {
		return "", false, fmt.Errorf("text is required")
	}
	if s.sendFn == nil {
		return "", false, fmt.Errorf("slack channel not wired to the agent pool")
	}
	callerUserID := s.ownerUserID
	if callerUserID == "" {
		return "", false, fmt.Errorf("this slack instance has no owning wick user; cannot start a session on its behalf")
	}
	sessionID := s.sessionKey(threadTS)
	s.persistThreadBinding(sessionID, channelID, threadTS)
	isNewSession := !s.sessionOnDisk(sessionID)
	note := normalizeUserText(text)
	if isNewSession {
		if ctxText := s.buildWorkflowSessionContext(channelID, threadTS); ctxText != "" {
			note = ctxText + "\n\n" + note
		}
	}
	// A non-user message is held for the next user turn and spawns
	// nothing on its own (pool.send).
	if err := s.sendFn(s.sendCtxAs(context.Background(), callerUserID), sessionID, "main", "slack", "system", note); err != nil {
		return sessionID, isNewSession, fmt.Errorf("pool send failed: %w", err)
	}
	if s.ownerFn != nil {
		s.ownerFn(context.Background(), sessionID, callerUserID)
	}
	s.setAutoReply(sessionID, true)
	s.setReaction(reactionTrigger, channelID, threadTS, "")
	log.Info().Str("channel", "slack").Str("slack_channel", channelID).
		Str("thread_ts", threadTS).Str("session", sessionID).
		Bool("new_session", isNewSession).
		Msg("workflow armed slack thread session without a turn")
	return sessionID, isNewSession, nil
}

// buildWorkflowSessionContext is buildSessionContext's sibling for the
// workflow path, where there is no sender to describe — only the thread the
// agent is about to work in. Kept deliberately small: the workflow's own
// message carries the task, this just tells the agent where it is.
func (s *Channel) buildWorkflowSessionContext(channelID, threadTS string) string {
	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil {
		return ""
	}
	channelName := channelID
	if info, err := api.GetConversationInfo(&slackgo.GetConversationInfoInput{ChannelID: channelID}); err == nil && info != nil && info.Name != "" {
		channelName = info.Name
	}
	permalink := ""
	if pl, err := api.GetPermalink(&slackgo.PermalinkParameters{Channel: channelID, Ts: threadTS}); err == nil {
		permalink = pl
	}
	lines := []string{
		"[Slack thread context — injected by wick (workflow)]",
		fmt.Sprintf("Channel: #%s [%s]", channelName, channelID),
		"Thread: " + threadTS,
	}
	if permalink != "" {
		lines = append(lines, "Link: "+permalink)
	}
	lines = append(lines,
		"Started by a wick workflow, not by a person. Reply in this thread; your"+
			" reply is posted there automatically.")
	return strings.Join(lines, "\n")
}

func (s *Channel) sessionOnDisk(sessionID string) bool {
	if s.sessions == nil {
		return false
	}
	return s.sessions.SessionExists(sessionID)
}

func (s *Channel) buildSessionContext(ev *slackevents.MessageEvent, threadTS string) string {
	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil {
		return ""
	}

	// Resolve channel info.
	channelName := ev.Channel
	if info, err := api.GetConversationInfo(&slackgo.GetConversationInfoInput{ChannelID: ev.Channel}); err == nil && info != nil {
		if info.Name != "" {
			channelName = info.Name
		}
	}

	// Resolve user info.
	userHandle := ev.User
	userReal := ""
	teamName := ""
	if u, err := api.GetUserInfo(ev.User); err == nil && u != nil {
		if u.Name != "" {
			userHandle = u.Name
		}
		userReal = u.RealName
	}
	if team, err := api.GetTeamInfo(); err == nil && team != nil {
		teamName = team.Name
	}

	permalink := ""
	if pl, err := api.GetPermalink(&slackgo.PermalinkParameters{Channel: ev.Channel, Ts: threadTS}); err == nil {
		permalink = pl
	}

	// Pre-resolve the DM channel so Claude can send DMs without an extra API call.
	// 3-second timeout; failure is non-fatal — section is omitted.
	dmChannelID := ""
	dmCtx, dmCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer dmCancel()
	if ch, _, _, err := api.OpenConversationContext(dmCtx, &slackgo.OpenConversationParameters{
		Users:    []string{ev.User},
		ReturnIM: true,
	}); err == nil && ch != nil {
		dmChannelID = ch.ID
	} else if err != nil {
		log.Warn().Str("channel", "slack").Str("user", ev.User).Err(err).
			Msg("buildSessionContext: conversations.open failed; omitting DM channel ID")
	}

	// Check if the mentioning user has a connector user token configured.
	// If yes, DMs sent via the proxy will automatically appear as from them.
	// s.cfgMu.Lock()
	// connTokFn := s.connectorToken
	// s.cfgMu.Unlock()
	// hasUserToken := false
	// if connTokFn != nil {
	// 	tok := s.resolveUserToken(dmCtx, ev.User, connTokFn)
	// 	hasUserToken = tok != ""
	// }

	// Fetch first 50 workspace members for a username→user_id directory.
	// 3-second timeout; failure is non-fatal — section is omitted.
	var memberEntries []string
	membersCtx, membersCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer membersCancel()
	if members, err := api.GetUsersContext(membersCtx, slackgo.GetUsersOptionLimit(50)); err == nil {
		for _, m := range members {
			if m.Deleted || m.IsBot {
				continue
			}
			memberEntries = append(memberEntries, fmt.Sprintf("@%s (%s)", m.Name, m.ID))
		}
	} else {
		log.Warn().Str("channel", "slack").Err(err).
			Msg("buildSessionContext: users.list failed; omitting member directory")
	}

	lines := []string{"[Slack thread context — injected by wick]"}
	if teamName != "" {
		lines = append(lines, "Workspace: "+teamName)
	}
	lines = append(lines,
		fmt.Sprintf("Channel: #%s [%s]", channelName, ev.Channel),
		fmt.Sprintf("User: @%s (%s) [%s]", userHandle, userReal, ev.User),
	)
	if dmChannelID != "" {
		lines = append(lines, "DM channel: "+dmChannelID)
	}
	lines = append(lines, "Thread: "+threadTS)
	if permalink != "" {
		lines = append(lines, "Link: "+permalink)
	}

	if len(memberEntries) > 0 {
		lines = append(lines, "")
		lines = append(lines, fmt.Sprintf("Workspace members (first %d): %s", len(memberEntries), strings.Join(memberEntries, " | ")))
	}

	// lines = append(lines, "")
	// lines = append(lines, "IMPORTANT: To send Slack messages, use wick proxy only — do NOT use Slack MCP tools.")

	// // Shared curl base — always include X-Wick-Session-User so the proxy
	// // can auto-inject sender_user_id without Claude needing to specify it.
	// // When re-enabling with multiple Slack bots configured, ALSO send
	// // -H "X-Wick-Session-Id: <sessionID>" so the registry fan-in dispatcher
	// // (Channel.OwnsRequest) routes the proxy call to THIS bot and not a
	// // sibling instance sharing the /integrations/slack/send route.
	// curlBase := fmt.Sprintf(
	// 	`curl -s -X POST "http://localhost:$WICK_PORT/integrations/slack/send" -H "Content-Type: application/json" -H "X-Wick-Session-User: %s"`,
	// 	ev.User,
	// )

	// if hasUserToken {
	// 	lines = append(lines, fmt.Sprintf("Your user token is configured — messages will appear as from @%s.", userHandle))
	// 	lines = append(lines, "To send to any channel or thread (appears from you):")
	// 	lines = append(lines, fmt.Sprintf(`  %s -d '{"channel_id":"CHANNEL_ID","text":"YOUR MESSAGE"}'`, curlBase))
	// 	lines = append(lines, "To DM another user (appears from you):")
	// 	lines = append(lines, fmt.Sprintf(`  %s -d '{"target_user_id":"THEIR_USER_ID","text":"YOUR MESSAGE"}'`, curlBase))
	// 	lines = append(lines, "  Replace THEIR_USER_ID with the ID from the member directory above.")
	// 	lines = append(lines, "If DM fails with open_dm_failed/missing_scope: post to the original channel thread instead:")
	// 	lines = append(lines, fmt.Sprintf(`  %s -d '{"channel_id":"%s","text":"<@THEIR_USER_ID> YOUR MESSAGE"}'`, curlBase, ev.Channel))
	// } else {
	// 	lines = append(lines, "To send to any channel or thread (appears from bot):")
	// 	lines = append(lines, fmt.Sprintf(`  %s -d '{"channel_id":"CHANNEL_ID","text":"YOUR MESSAGE"}'`, curlBase))
	// 	lines = append(lines, "To DM another user (appears from bot):")
	// 	lines = append(lines, fmt.Sprintf(`  %s -d '{"target_user_id":"THEIR_USER_ID","text":"YOUR MESSAGE"}'`, curlBase))
	// 	lines = append(lines, "If DM fails: post to original channel thread with mention instead:")
	// 	lines = append(lines, fmt.Sprintf(`  %s -d '{"channel_id":"%s","text":"<@THEIR_USER_ID> YOUR MESSAGE"}'`, curlBase, ev.Channel))
	// }

	return strings.Join(lines, "\n")
}

// CanAnswerApproval satisfies channels.ApprovalResponder: this channel
// can answer for a session it is currently driving, since that is exactly
// when OnApprovalRequest renders the approve/block buttons into the
// thread. Without this the gate would see no browser tab, judge the
// session unattended, and revoke the buttons before anyone pressed them.
func (s *Channel) CanAnswerApproval(sessionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turns[sessionID] != nil
}

// OnApprovalRequest satisfies channels.ApprovalReceiver.
func (s *Channel) OnApprovalRequest(sessionID string, req gate.ApprovalRequest) {
	s.mu.Lock()
	t := s.turns[sessionID]
	if t == nil {
		s.mu.Unlock()
		return
	}
	t.pendingApprovalID = req.ID
	channelID := t.channelID
	threadTS := t.threadTS
	s.mu.Unlock()

	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil {
		return
	}

	val := func(decision string) string {
		return decision + "|" + req.ID + "|" + sessionID + "|" + req.MatchKey
	}

	cmd := req.Cmd
	if len(cmd) > 200 {
		cmd = cmd[:200] + "…"
	}

	blocks := []slackgo.Block{
		slackgo.NewHeaderBlock(slackgo.NewTextBlockObject("plain_text", "⚠️ Command Approval Required", false, false)),
		slackgo.NewSectionBlock(
			slackgo.NewTextBlockObject("mrkdwn",
				fmt.Sprintf("*Tool:* `%s`\n*Command:* `%s`\n*Directory:* `%s`",
					req.Tool, cmd, req.WorkDir), false, false),
			nil, nil),
		slackgo.NewActionBlock("gate_approval",
			slackgo.NewButtonBlockElement("gate_approve_once", val(gate.DecisionApproveOnce),
				slackgo.NewTextBlockObject("plain_text", "Allow Once", false, false)),
			slackgo.NewButtonBlockElement("gate_approve_session", val(gate.DecisionApproveSession),
				slackgo.NewTextBlockObject("plain_text", "Allow Session", false, false)),
			slackgo.NewButtonBlockElement("gate_approve_all", val(gate.DecisionApproveAll),
				slackgo.NewTextBlockObject("plain_text", "Allow All (Session)", false, false)).WithStyle(slackgo.StylePrimary),
			slackgo.NewButtonBlockElement("gate_block", val(gate.DecisionBlock),
				slackgo.NewTextBlockObject("plain_text", "Block", false, false)).WithStyle(slackgo.StyleDanger),
		),
	}

	_, approvalTS, err := api.PostMessage(channelID,
		slackgo.MsgOptionBlocks(blocks...),
		slackgo.MsgOptionTS(threadTS),
	)
	if err != nil {
		log.Warn().Str("channel", "slack").Err(err).Msg("post approval blocks failed")
		return
	}
	s.mu.Lock()
	if t2 := s.turns[sessionID]; t2 != nil {
		t2.pendingApprovalMsgTS = approvalTS
	}
	s.mu.Unlock()
}

// OnApprovalResolved satisfies channels.ApprovalReceiver. Decision /
// expiry / revoke all funnel here — in every case we delete the prompt
// so the thread stays clean (no permanent "Approved" / "Blocked" /
// "Expired" residue).
func (s *Channel) OnApprovalResolved(sessionID, requestID, decision string) {
	_ = decision
	s.mu.Lock()
	t := s.turns[sessionID]
	if t == nil || t.pendingApprovalID != requestID {
		s.mu.Unlock()
		return
	}
	channelID := t.channelID
	approvalMsgTS := t.pendingApprovalMsgTS
	t.pendingApprovalID = ""
	t.pendingApprovalMsgTS = ""
	s.mu.Unlock()

	if approvalMsgTS == "" {
		return
	}
	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil {
		return
	}

	_, _, err := api.DeleteMessage(channelID, approvalMsgTS)
	if err != nil {
		log.Debug().Str("channel", "slack").Err(err).Msg("delete approval message failed")
	}
}

func (s *Channel) handleInteraction(ctx context.Context, cb slackgo.InteractionCallback) {
	defer agentchannels.RecoverPanic("slack", "interaction")
	// Workflow surface first — emit a typed event for every interaction
	// type so workflows can route by callback_id / action_id without
	// caring about the gate-approval channel-side hijack below.
	s.emitInteractionWorkflow(ctx, cb)

	if cb.Type == slackgo.InteractionTypeViewSubmission &&
		(cb.View.CallbackID == accessDecideCallback || cb.View.CallbackID == accessDenyCallback) {
		s.handleAccessSubmit(ctx, cb)
		return
	}
	// Session secrets (session_secret.go): the modal's save, and a message
	// shortcut mapped to it in the bot's Shortcuts setting.
	if cb.Type == slackgo.InteractionTypeViewSubmission && cb.View.CallbackID == secretCallback {
		s.handleSecretSubmit(ctx, cb)
		return
	}
	if cb.Type == slackgo.InteractionTypeViewSubmission && cb.View.CallbackID == cfgSaveCallback {
		s.handleConfigSubmit(ctx, cb)
		return
	}
	if cb.Type == slackgo.InteractionTypeMessageAction &&
		s.handleSecretShortcut(ctx, cb.CallbackID, cb.TriggerID, cb.User.ID, cb.Channel.ID, threadOf(cb)) {
		return
	}
	if len(cb.ActionCallback.BlockActions) == 0 {
		return
	}
	action := cb.ActionCallback.BlockActions[0]
	if cb.View.ID != "" && (strings.HasPrefix(action.BlockID, accessItemBlockPfx) || action.BlockID == accessAllBlock) {
		s.handleAccessPick(ctx, cb)
		return
	}
	if action.BlockID == accessBlockID {
		s.handleAccessClick(ctx, cb, action)
		return
	}
	if action.BlockID == cfgCardBlockID && action.ActionID == cfgFillAction {
		s.handleConfigFill(ctx, cb, action)
		return
	}
	if action.BlockID == cfgCardBlockID && action.ActionID == cfgCancelAction {
		s.handleConfigCancel(ctx, cb, action)
		return
	}
	if action.BlockID == cardBlockID {
		s.handleCardClick(ctx, cb, action)
		return
	}
	if action.BlockID != "gate_approval" {
		return
	}
	parts := strings.SplitN(action.Value, "|", 4)
	if len(parts) != 4 {
		return
	}
	decision, requestID, sessionID, matchKey := parts[0], parts[1], parts[2], parts[3]

	cfg := s.snapshot()
	if !s.approverAllowed(cfg, cb.User.ID) {
		// Thread the ephemeral under the native thread_ts, not the namespaced
		// session key. Fall back to the click's own message ts if the turn is
		// gone (session expired between prompt and click).
		s.mu.Lock()
		threadTS := cb.Message.Timestamp
		if t := s.turns[sessionID]; t != nil && t.threadTS != "" {
			threadTS = t.threadTS
		}
		s.mu.Unlock()
		s.cfgMu.Lock()
		api := s.api
		s.cfgMu.Unlock()
		if api != nil {
			_, err := api.PostEphemeral(cb.Channel.ID, cb.User.ID,
				slackgo.MsgOptionText("Not authorized to approve this action.", false),
				slackgo.MsgOptionTS(threadTS),
			)
			if err != nil {
				log.Debug().Str("channel", "slack").Err(err).Msg("post unauthorized ephemeral failed")
			}
		}
		log.Info().Str("channel", "slack").Str("user", cb.User.ID).Msg("approval denied: not in approver set")
		return
	}

	s.mu.Lock()
	fn := s.approveFn
	s.mu.Unlock()
	if fn == nil {
		return
	}
	if err := fn(sessionID, requestID, decision, matchKey); err != nil {
		log.Warn().Str("channel", "slack").Err(err).Msg("gate approval resolve failed")
	}
}

// approverAllowed decides whether userID may resolve a gate button.
//   - trigger_users (default): anyone who passes the normal access checks
//     (users + groups whitelists); channel check is skipped because the
//     approver may be clicking from a different surface than the trigger.
//   - admins: workspace admins / owners (via users.info).
//   - custom: GateApproverUsers list OR a user group in GateApproverGroups.
func (s *Channel) approverAllowed(cfg agentconfig.SlackChannelConfig, userID string) bool {
	// Gates are human-only: a bot let in through BotsMode may trigger a
	// turn but never approves one, and neither does this instance's bot.
	if s.isBotUser(userID) || pickerHas(cfg.AllowedBots, userID) {
		return false
	}
	switch cfg.GateApprovers {
	case "trigger_users", "":
		groupIDs, _ := s.resolveUserGroups(userID)
		ok, _ := s.allowedCfg(cfg, userID, groupIDs, "")
		return ok
	case "admins":
		s.cfgMu.Lock()
		api := s.api
		s.cfgMu.Unlock()
		if api == nil {
			return false
		}
		info, err := api.GetUserInfo(userID)
		if err != nil {
			log.Debug().Str("channel", "slack").Err(err).Msg("users.info failed during approver check")
			return false
		}
		return !info.IsBot && (info.IsAdmin || info.IsOwner || info.IsPrimaryOwner)
	case "custom":
		if pickerHas(cfg.GateApproverUsers, userID) {
			return true
		}
		groupIDs, _ := s.resolveUserGroups(userID)
		for _, g := range groupIDs {
			if pickerHas(cfg.GateApproverGroups, g) {
				return true
			}
		}
		return false
	}
	return false
}

func (s *Channel) setReaction(newReaction, channelID, msgTS, oldReaction string) {
	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	ref := slackgo.ItemRef{Channel: channelID, Timestamp: msgTS}
	if oldReaction != "" {
		s.withBackoff(func() error {
			return api.RemoveReaction(oldReaction, ref)
		})
	}
	if newReaction == "" {
		return
	}
	s.withBackoff(func() error {
		return api.AddReaction(newReaction, ref)
	})
}

func (s *Channel) postChunked(channelID, threadTS, text string) {
	chunks := replyChunks(text)
	for _, chunk := range chunks {
		s.postReply(channelID, threadTS, chunk)
	}
}

func chunkText(s string, max int) []string {
	if len(s) <= max {
		return []string{s}
	}
	var chunks []string
	for len(s) > max {
		cut := chunkCut(s, max)
		if c := strings.TrimRight(s[:cut], " \n"); c != "" {
			chunks = append(chunks, c)
		}
		s = s[cut:]
	}
	if s != "" {
		chunks = append(chunks, s)
	}
	return chunks
}

// chunkCut picks where to split s (len > max) so the first chunk fits in max
// without breaking a pattern the channel can't render half of. Priority:
//  1. never inside a protected span (Slack `<...>` link, ``` fence) — cut
//     before the span so it moves whole to the next chunk;
//  2. blank line (the author's own paragraph break);
//  3. newline;
//  4. space;
//  5. hard cut at the limit (unbreakable run longer than max).
//
// Boundary candidates only count within the trailing quarter of the limit so
// a lone early newline can't produce a degenerate tiny chunk.
func chunkCut(s string, max int) int {
	limit := max
	for _, sp := range protectedSpans(s) {
		if sp[0] >= limit {
			break
		}
		if sp[1] > limit && sp[0] > 0 {
			limit = sp[0]
			break
		}
	}
	window := limit - limit/4
	if idx := strings.LastIndex(s[:limit], "\n\n"); idx >= window {
		return idx + 2
	}
	if idx := strings.LastIndex(s[:limit], "\n"); idx >= window {
		return idx + 1
	}
	if idx := strings.LastIndex(s[:limit], " "); idx >= window {
		return idx + 1
	}
	return limit
}

// protectedSpans returns [start,end) ranges that must not be cut: Slack
// mrkdwn links/mentions `<...>` (the label may contain spaces, so the whole
// bracket is atomic) and ``` fenced code blocks (a split fence breaks
// rendering in both halves). Spans are ascending and non-overlapping. An
// unclosed fence protects through end-of-string; a bare `<` that doesn't
// look like a link is ignored.
func protectedSpans(s string) [][2]int {
	var spans [][2]int
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], "```") {
			end := strings.Index(s[i+3:], "```")
			if end < 0 {
				spans = append(spans, [2]int{i, len(s)})
				break
			}
			spans = append(spans, [2]int{i, i + 3 + end + 3})
			i = i + 3 + end + 3
			continue
		}
		if s[i] == '<' {
			if rel := strings.IndexByte(s[i:], '>'); rel > 0 {
				body := s[i+1 : i+rel]
				if strings.Contains(body, "://") || strings.HasPrefix(body, "mailto:") ||
					strings.HasPrefix(body, "#") || strings.HasPrefix(body, "@") {
					spans = append(spans, [2]int{i, i + rel + 1})
					i += rel + 1
					continue
				}
			}
		}
		i++
	}
	return spans
}

// toolStatusLabel turns a ToolUse event into a banner phase like
// "Running: npm test", "Reading slack.go", or "Searching". It maps the tool
// name to a verb and pulls one identifying field out of the JSON tool input
// (command / file_path / pattern / …) as a short summary. The animated banner
// appends the cycling dot suffix; this returns the label only (no trailing
// dots). Falls back to a generic per-tool verb when the input is missing or
// unparseable, and to "Working" for unknown tools. Pure — unit-tested.
func toolStatusLabel(toolName, toolInput string) string {
	const maxSummary = 100

	var args map[string]any
	if toolInput != "" {
		_ = json.Unmarshal([]byte(toolInput), &args)
	}
	str := func(key string) string {
		if v, ok := args[key].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	// Collapse whitespace/newlines, strip characters Slack rejects in the
	// assistant status field (it returns invalid_arguments for quotes and
	// other shell punctuation), and clip so a multi-line command stays a
	// single short banner line.
	summarize := func(v string) string {
		v = strings.Map(func(r rune) rune {
			switch r {
			case '"', '`', '\'', '$', ';', '\\', '\n', '\t', '\r':
				return ' '
			}
			return r
		}, v)
		v = strings.Join(strings.Fields(v), " ")
		if r := []rune(v); len(r) > maxSummary {
			v = strings.TrimSpace(string(r[:maxSummary])) + "…"
		}
		return v
	}
	base := func(p string) string {
		p = strings.TrimRight(p, "/\\")
		if i := strings.LastIndexAny(p, "/\\"); i >= 0 {
			return p[i+1:]
		}
		return p
	}
	withSummary := func(verb, raw string) string {
		if v := summarize(raw); v != "" {
			return verb + ": " + v
		}
		return verb
	}

	// first returns the first non-empty field among keys: providers name
	// the same argument differently (claude file_path, omp/codex path,
	// opencode filePath; codex cmd).
	first := func(keys ...string) string {
		for _, k := range keys {
			if v := str(k); v != "" {
				return v
			}
		}
		return ""
	}
	fileVerb := func(verb string) string {
		if f := base(first("file_path", "path", "filePath", "notebook_path")); f != "" {
			return verb + " " + f
		}
		return verb
	}

	// Claude-only names first, then the provider-neutral family, so omp's
	// "write", codex's "exec_command" and opencode's "edit" read the same
	// as claude's Write / Bash / Edit.
	switch toolName {
	case "Task", "Agent", "task":
		return withSummary("Delegating", first("description", "prompt"))
	case "TodoWrite", "todo", "todowrite", "update_plan":
		return "Updating plan"
	case "":
		return statusLabelWorking
	}
	switch event.ToolFamily(toolName) {
	case event.ToolBash:
		cmd := first("command", "cmd")
		if cmd == "" {
			if argv, ok := args["command"].([]any); ok {
				parts := make([]string, 0, len(argv))
				for _, a := range argv {
					if s, ok := a.(string); ok {
						parts = append(parts, s)
					}
				}
				cmd = strings.Join(parts, " ")
			}
		}
		return withSummary("Running", cmd)
	case event.ToolRead:
		return fileVerb("Reading")
	case event.ToolWrite, event.ToolEdit:
		return fileVerb("Editing")
	case event.ToolPatch:
		return "Editing"
	case event.ToolGrep:
		return withSummary("Searching", first("pattern", "query", "regex"))
	case event.ToolGlob:
		return withSummary("Finding files", first("pattern", "glob", "path"))
	case event.ToolFetch:
		return withSummary("Fetching", first("url"))
	case event.ToolWebSearch:
		return withSummary("Searching the web", first("query", "q"))
	}
	// Unknown/MCP tool — show its name so the operator still sees activity.
	return "Running " + toolName
}

// subAgentStatusLabel renders a relayed sub-agent event as one banner line,
// prefixed with the child's name so a delegated run reads as "who is doing
// what" rather than as the leader's own activity: "researcher → Reading
// store.go".
//
// A relayed ToolResult becomes the child's generic working state, not the
// leader's: the child finished a step and is deciding its next one, while the
// leader is still blocked waiting for it.
func subAgentStatusLabel(ev event.AgentEvent) string {
	var activity string
	switch ev.Type {
	case event.ToolUse:
		activity = toolStatusLabel(ev.ToolName, ev.ToolInput)
	case event.Thinking:
		activity = statusLabelThinking
	default:
		activity = statusLabelWorking
	}
	return ev.SubAgent + subAgentArrow + activity
}

func (s *Channel) withBackoff(fn func() error) {
	_ = s.withBackoffErr(fn)
}

// withBackoffErr is withBackoff that also hands back how the call ended: nil
// once it succeeded, else the last error. Retries are unchanged.
func (s *Channel) withBackoffErr(fn func() error) error {
	const maxRetries = 5
	var err error
	for attempt := 0; attempt < maxRetries; attempt++ {
		err = fn()
		if err == nil {
			return nil
		}
		if !isRateLimit(err) {
			log.Warn().Str("channel", "slack").Err(err).Msg("slack api call failed")
			return err
		}
		wait := time.Duration(math.Pow(2, float64(attempt))) * time.Second
		if wait > 32*time.Second {
			wait = 32 * time.Second
		}
		log.Warn().Str("channel", "slack").Dur("wait", wait).Msg("rate limited, backing off")
		time.Sleep(wait)
	}
	log.Error().Str("channel", "slack").Msg("slack api call failed after max retries")
	return err
}

func isRateLimit(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "rate_limited") ||
		strings.Contains(err.Error(), "ratelimited")
}

// allowedCfg ANDs three per-list whitelist checks. Modes other than
// "whitelist" (default "all") short-circuit that list to pass.
// channelID may be empty for callers that don't have a channel context
// (e.g. approver checks); the channels list is then skipped.
// allowedCfg combines per-list checks. Semantics:
//   - if BOTH users and groups whitelists are active → OR (match either)
//   - if only ONE is active → it gates alone
//   - if NEITHER is active → pass
//   - channels whitelist is AND'd on top (independent dimension)
//
// allowedCfg reports whether the user may trigger the agent, plus a short
// machine reason ("identity" / "channels") when denied. reason is "" when
// allowed. Used to tailor the access-denied DM.
func (s *Channel) allowedCfg(cfg agentconfig.SlackChannelConfig, userID string, groupIDs []string, channelID string) (bool, string) {
	usersActive := cfg.UsersMode == "whitelist"
	groupsActive := cfg.GroupsMode == "whitelist"

	identityOK := true
	switch {
	case usersActive && groupsActive:
		userMatch := pickerHas(cfg.AllowedUsers, userID)
		groupMatch := false
		for _, gid := range groupIDs {
			if pickerHas(cfg.AllowedGroups, gid) {
				groupMatch = true
				break
			}
		}
		identityOK = userMatch || groupMatch
	case usersActive:
		identityOK = pickerHas(cfg.AllowedUsers, userID)
	case groupsActive:
		identityOK = false
		for _, gid := range groupIDs {
			if pickerHas(cfg.AllowedGroups, gid) {
				identityOK = true
				break
			}
		}
	}

	if !identityOK {
		log.Debug().Str("channel", "slack").Str("reject", "identity").
			Str("user", userID).Strs("groups", groupIDs).
			Bool("users_active", usersActive).Bool("groups_active", groupsActive).
			Msg("denied by identity whitelists")
		return false, "identity"
	}
	if channelID != "" && cfg.ChannelsMode == "whitelist" && !pickerHas(cfg.AllowedChannels, channelID) {
		log.Debug().Str("channel", "slack").Str("reject", "channels").Str("slack_channel", channelID).Msg("denied by channels whitelist")
		return false, "channels"
	}
	return true, ""
}

// allowedSender resolves the sender's user groups and runs allowedCfg. The
// groups are returned for logging.
func (s *Channel) allowedSender(cfg agentconfig.SlackChannelConfig, userID, channelID string) (bool, string, []string) {
	groupIDs, err := s.resolveUserGroups(userID)
	if err != nil {
		log.Warn().Str("channel", "slack").Str("user", userID).Err(err).Msg("resolve groups failed; falling back to empty")
	}
	ok, reason := s.allowedCfg(cfg, userID, groupIDs, channelID)
	return ok, reason, groupIDs
}

// notifyAccessDenied DMs the user who was blocked, explaining why, so the
// 🚫 reaction on their message isn't a silent dead-end. Best-effort: any
// API failure is logged and swallowed (the reaction already conveys the
// block). reason comes from allowedCfg ("identity" / "channels").
func (s *Channel) notifyAccessDenied(ctx context.Context, userID, channelID, reason string) {
	if userID == "" {
		return
	}
	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil {
		return
	}

	var msg string
	switch reason {
	case "channels":
		msg = "🚫 I can't run in this channel — it isn't on the allow-list for this workspace. " +
			"Ask an admin to add it, or message me in an approved channel."
	default: // "identity"
		msg = "🚫 You're not on the allow-list to use this assistant in this workspace. " +
			"Ask an admin to grant you (or one of your user groups) access."
	}

	dmCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ch, _, _, err := api.OpenConversationContext(dmCtx, &slackgo.OpenConversationParameters{
		Users:    []string{userID},
		ReturnIM: true,
	})
	if err != nil || ch == nil {
		log.Warn().Str("channel", "slack").Str("user", userID).Err(err).
			Msg("access-denied DM: conversations.open failed")
		return
	}
	if _, _, err := api.PostMessageContext(dmCtx, ch.ID, slackgo.MsgOptionText(msg, false)); err != nil {
		log.Warn().Str("channel", "slack").Str("user", userID).Err(err).
			Msg("access-denied DM: postMessage failed")
	}
}

// pickerHas reports whether jsonList (a JSON array of {id,name} entries
// as written by the picker widget) contains id. Empty / malformed lists
// return false. A bare-string list (legacy kvlist) is also accepted by
// falling back to substring scan over the raw bytes.
func pickerHas(jsonList, id string) bool {
	if jsonList == "" || id == "" {
		return false
	}
	var rows []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(jsonList), &rows); err == nil {
		for _, r := range rows {
			if r.ID == id {
				return true
			}
		}
		return false
	}
	for _, entry := range strings.FieldsFunc(jsonList, func(r rune) bool {
		return r == '\n' || r == ',' || r == ' '
	}) {
		if strings.TrimSpace(entry) == id {
			return true
		}
	}
	return false
}

// userGroupsTTL is how long a user group membership snapshot is reused. A
// person added to a group in Slack passes the groups whitelist once it runs
// out — no restart needed.
const userGroupsTTL = time.Minute

// resolveUserGroups returns the IDs of the user groups userID belongs to,
// read from usergroups.list (needs usergroups:read) and cached for
// userGroupsTTL.
func (s *Channel) resolveUserGroups(userID string) ([]string, error) {
	groups, err := s.userGroupMembers()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, g := range groups {
		for _, uid := range g.Users {
			if uid == userID {
				out = append(out, g.ID)
				break
			}
		}
	}
	return out, nil
}

// userGroupMembers is usergroups.list with members, served from the cache
// while it is younger than userGroupsTTL.
func (s *Channel) userGroupMembers() ([]slackgo.UserGroup, error) {
	s.userGroupsMu.Lock()
	defer s.userGroupsMu.Unlock()
	if !s.userGroupsAt.IsZero() && time.Since(s.userGroupsAt) < userGroupsTTL {
		return s.userGroups, nil
	}
	s.cfgMu.Lock()
	api := s.api
	s.cfgMu.Unlock()
	if api == nil {
		return nil, errors.New("slack client not ready")
	}
	groups, err := api.GetUserGroups(slackgo.GetUserGroupsOptionIncludeUsers(true))
	if err != nil {
		return nil, err
	}
	s.userGroups, s.userGroupsAt = groups, time.Now()
	return groups, nil
}

// metaHelpText is the reply to !help. Each command must be the whole message,
// except !agent and !log, which take an argument. English, like every other
// meta-command reply: this text comes from wick, not from the agent, so the
// agent's persona or reply language never applies to it.
const metaHelpText = "*Commands* (exact match, starting with `!`):\n" +
	"• `!link` / `!dashboard`: link to this session\n" +
	"• `!status`: session status\n" +
	"• `!reset`: start a fresh context\n" +
	"• `!log <N>`: last N gate log lines\n" +
	"• `!agent <name>`: switch agent\n" +
	"• `!help`: this list\n" +
	"Any other message, including one that only starts with these words, goes to the agent as usual."

// slackMeta is ParseMeta for Slack, where a command must start with "!". A "/"
// is Slack's own slash-command syntax and never reaches the bot as a message,
// and one prefix everywhere keeps what counts as a command exact.
func slackMeta(text string) agentchannels.MetaResult {
	if !strings.HasPrefix(strings.TrimSpace(text), "!") {
		return agentchannels.MetaResult{}
	}
	return agentchannels.ParseMeta(text)
}

func (s *Channel) handleMetaCmd(_ context.Context, meta agentchannels.MetaResult, channelID, threadTS, sessionID string) {
	// sessionID is the namespaced on-disk session id (or the main chat a DM
	// continues), not the bare threadTS — the folder the pool actually wrote.
	switch meta.Cmd {
	case "dashboard", "link":
		url := s.dashboardURL(sessionID)
		s.postReply(channelID, threadTS, fmt.Sprintf("Dashboard: %s", url))
	case "help":
		s.postReply(channelID, threadTS, metaHelpText)
	case "status":
		s.postReply(channelID, threadTS, "_Use the dashboard to view real-time agent status._\n"+s.dashboardURL(sessionID))
	case "reset":
		s.postReply(channelID, threadTS, "_Reset acknowledged. The next message will start a fresh context._")
	case "agent":
		if meta.Arg == "" {
			s.postReply(channelID, threadTS, "_Usage: `!agent <name>`_")
			return
		}
		s.postReply(channelID, threadTS, fmt.Sprintf("_Switching to agent `%s` is not yet wired. Coming soon._", meta.Arg))
	case "log":
		s.postReply(channelID, threadTS, "_Command log: see the dashboard for full details._\n"+s.dashboardURL(sessionID))
	}
}

// appURL is the app's own configured address (the app_url setting), set once
// at boot. It is THE base for every link a bot posts: one value for the whole
// instance, not one per channel row.
var appURL = func() string { return "" }

// teamSessionPath resolves a session to its page in the Team app, relative to
// the app URL ("/tools/agents/team/<handle>…"), or "" when the session belongs
// to no Team agent. The Team wiring lives outside this package, so it is
// injected at boot (SetTeamSessionPath); unset, every link is the sessions page.
var teamSessionPath = func(string) string { return "" }

// SetTeamSessionPath installs the resolver for a Team agent session's page.
func SetTeamSessionPath(f func(sessionID string) string) {
	if f != nil {
		teamSessionPath = f
	}
}

// SetAppURL installs the resolver for the app URL.
func SetAppURL(f func() string) {
	if f != nil {
		appURL = f
	}
}

// baseURL is the address links are built on: the app URL, and only when that
// is unset the channel row's own public_url (the older per-bot setting).
func (s *Channel) baseURL() string {
	if b := strings.TrimRight(strings.TrimSpace(appURL()), "/"); b != "" {
		return b
	}
	s.cfgMu.Lock()
	pubURL := s.pubURL
	s.cfgMu.Unlock()
	return strings.TrimRight(strings.TrimSpace(pubURL), "/")
}

// dashboardURL is the session's page as a Slack link (<url|label>), so it is
// one click rather than a pasted address. A Team agent's conversation opens in
// the Team app, where its owner chats with it; any other session opens the
// sessions page.
func (s *Channel) dashboardURL(sessionID string) string {
	// A command is answered before any session exists: in a thread whose
	// first message is "!link" there is nothing to open yet, and a link would
	// land on "session not found".
	if s.sessions != nil && !s.sessions.SessionExists(sessionID) {
		return "No session in this thread yet. Send a message first, then type `!link` again."
	}
	base := s.baseURL()
	if base == "" {
		return "The dashboard address is not set yet (Settings › app_url)."
	}
	if p := teamSessionPath(sessionID); p != "" {
		return fmt.Sprintf("<%s%s|Open this chat in Team>", base, p)
	}
	return fmt.Sprintf("<%s/tools/agents/sessions/%s|Open session in the dashboard>", base, url.PathEscape(sessionID))
}

// isDirectChannel reports whether channelID is a direct message with the
// bot (a "D…" id), not a channel or a group conversation.
func isDirectChannel(channelID string) bool {
	return strings.HasPrefix(channelID, "D")
}

// followDropped posts a dropped in-between line later when the teammates
// it waited on settle without waking the session (FollowDropped): the
// person who wrote gets that line rather than nothing. A later turn of
// the session (a new entry, or this one reopened or running) cancels it.
func (s *Channel) followDropped(sessionKey string, t *turn, tasks []string, text string) {
	s.mu.Lock()
	reopens := t.reopens
	s.mu.Unlock()
	moved := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		cur := s.turns[sessionKey]
		return cur != t || cur.running || cur.reopens != reopens
	}
	agentchannels.FollowDropped(sessionKey, tasks, text, moved, func(text string) {
		log.Info().Str("channel", "slack").Str("session", sessionKey).
			Msg("slack: teammates settled without waking the lead; posting its held in-between line")
		s.NotifyState(sessionKey, "done", text)
	})
}
