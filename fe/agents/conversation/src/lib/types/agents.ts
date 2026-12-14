import type { TraceDisplay } from "@wick-fe/common-ui";
import type { WatchStep } from "@wick-fe/common-ui/watch-steps";
export type AskOption = { label: string; value: string; description?: string };

export type AskField = {
  key: string;
  label?: string;
  help?: string;
  type: "rank" | "choice" | "multi" | "dropdown" | "text" | "secret" | "number" | string;
  required?: boolean;
  options?: AskOption[];
  allow_freeform?: boolean;
  placeholder?: string;
  value?: string;
};

export type AskRequest = {
  id: string;
  question?: string;
  options?: AskOption[];
  fields?: AskField[];
  allow_freeform?: boolean;
};

export type AskAnswer =
  | { id: string; value: string }
  | { id: string; text: string }
  | { id: string; values: Record<string, string> };

/** Tri-state for one configurable widget CSP directive. Mirrors
    config.Mode* in Go: block = 'none', list = the allowlist, all = any
    HTTPS host. An unknown value is treated as block. */
export type WidgetMode = "block" | "list" | "all";

/** The preset that decides the whole posture. Mirrors config.Preset* in
    Go: secure seals everything, unsecure opens everything, and only custom
    reads the per-directive fields. */
export type WidgetPreset = "secure" | "unsecure" | "custom";

/** HTML-artifact CSP policy as resolved by the backend. Directive fields
    are plain strings rather than WidgetMode because the wire value is
    operator-supplied and may be anything; the renderer narrows it.

    On a RESOLVED policy the preset has already been expanded, so every
    directive field states its real mode and `mode` is informational. */
export type WidgetPolicy = {
  mode?: string;
  frame_src?: string;
  img_src?: string;
  media_src?: string;
  connect_src?: string;
  /** External scripts only — the widget's own inline scripts always run. */
  script_src?: string;
  allow_popups?: boolean;
  /** Drops the sandbox flags an opened tab would inherit, so it gets a real
      origin instead of an opaque one. Implies allow_popups when rendered. */
  allow_popup_escape?: boolean;
  allowlist?: string[];
};

export type SessionListItem = {
  id: string;
  label: string;
  status: string;
  project_id: string;
  active_agent: string;
  created_at: string;
  last_active: string;
  lifecycle: string;
  pid?: number;
  /** How many people have spoken in this session. >1 = a shared thread
      (several Slack users replied into it), which the row marks. */
  participants?: number;
};

export type SessionMeta = {
  /** Another person's chat of a shared Team agent: readable, not changeable. */
  read_only?: boolean;
  /** The Team agent this web chat talks to; absent for any other session. */
  agent_id?: string;
  id: string;
  label: string;
  status: string;
  project_id: string;
  active_agent: string;
  title_custom: boolean;
  created_at: string;
  last_active: string;
  /** "type/name" provider key of the active agent — distinct from
      active_agent (the agent's own name, e.g. "main"). */
  provider?: string;
  /** Pinned model id on the active agent (wick only, currently). */
  model_id?: string;
  /** Resolved HTML-artifact CSP policy (global + this session's project
      override, already merged server-side). Absent on an older backend, in
      which case the SPA falls back to the fully-blocked policy. */
  widget?: WidgetPolicy;
};

export type TurnEvent = {
  /** Index id ("e0", "e1", …) — the key for fetching a spilled payload. */
  event_id?: string;
  type: string;
  tool_name?: string;
  tool_input?: string;
  tool_use_id?: string;
  is_error?: boolean;
  text?: string;
  /** RFC3339 — when this event arrived (tool_use) / when the tool
      finished (tool_result's end_at). Absent on older recorded traces. */
  at?: string;
  end_at?: string;
  /** true when the payload was too big for the trace index and lives in
      thinking/<turn_id>/<event_id>.json instead — text/tool_input are
      absent here and must be fetched on demand (store.TurnEventIndex). */
  large?: boolean;
  /** Payload size in bytes; set only alongside large. */
  size?: number;
  /** Render hint (event.Display). On a large row it is header-only — the
      body arrives with the payload. Absent on traces recorded before it. */
  display?: TraceDisplay;
};

/** thinking/<turn_id>/<event_id>.json — the spilled payload of one large
    trace event, served by GET /sessions/{id}/turns/{turn_id}/events/{event_id}
    (store.TurnEventPayload). */
export type TurnEventPayload = {
  event_id: string;
  type: string;
  text?: string;
  tool_input?: string;
  /** true when the stored payload was capped by traceEventMaxBytes. */
  truncated?: boolean;
  display?: TraceDisplay;
};

export type Attachment = {
  name: string;
  stored_name: string;
  url: string;
  mime: string;
  size: number;
};

export type Artifact = {
  name: string;
  path: string;
  url: string;
  download_url: string;
  kind: "image" | "pdf" | "html" | "markdown" | "text" | "file";
  mime?: string;
  size?: number;
};

// Sender is who a user turn came from, resolved by the channel from its
// transport envelope. Mirrors agentstore.Sender.
export type Sender = {
  id: string;
  name?: string;
  handle?: string;
  // "slack" | "telegram" | "rest" | "ui"
  channel: string;
  wick_user_id?: string;
  /** Opens the original message on its platform (Slack). Absent on turns
      saved before it was recorded. */
  permalink?: string;
};

/** Whether an assistant reply reached the channel thread it answers.
    Mirrors agentstore.Delivery. */
export type Delivery = {
  channel: string;
  status: "sending" | "sent" | "failed";
  /** The posted reply (its first message when split). */
  permalink?: string;
  /** Slack's short reason: channel_not_found, rate_limited, timeout, … */
  error?: string;
  at?: string;
};

export type ConversationTurn = {
  turn_id: string;
  role: string;
  agent: string;
  provider: string;
  text: string;
  // Origin of a user turn: "ui" (web composer), "slack", "telegram",
  // "schedule", … Absent/"ui" → no source badge. Persisted server-side
  // (agentstore.ConversationTurn.Source) and carried on live user_message
  // events. Used to badge messages that didn't come from this web session.
  source?: string;
  // Who sent a user turn, as the originating channel resolved it from its
  // own transport envelope — never parsed out of `text`, so a message body
  // claiming to be someone else cannot change it. Absent on turns with no
  // human behind them (scheduled runs, system messages) and on turns written
  // before this field existed.
  sender?: Sender;
  // RFC3339 string from history payload (Go struct `json:"ts"`). Live turns
  // built client-side only set `timestamp` (epoch ms) — read either.
  ts?: string;
  timestamp: number;
  truncated: boolean;
  interrupted: boolean;
  /** Who cut the turn short: "user" | "agent" | "wick" | "unknown" (mid-turn stop
      nothing claimed — an external kill, a crash, the host out of memory). */
  interrupted_by?: string;
  /** One sentence naming who, and what they did. Absent when unknown. */
  interrupted_note?: string;
  has_trace: boolean;
  /** tool_use events in the trace; absent on turns written before it existed. */
  tool_calls?: number;
  events: TurnEvent[];
  attachments: Attachment[];
  has_artifact?: boolean;
  artifacts?: Artifact[];
  // system turn only — a provider/runtime error, rendered as a failure.
  is_error?: boolean;
  /** assistant turn of a remote agent — how it ended: "ended without
      marker", "follow-up", "late reply" (remote.Note*). */
  remote_note?: string;
  /** the turn this one stands in for — a remote's late reply replacing
      its timeout (store.ConversationTurn.Replaces). */
  replaces?: string;
  /** client-side only (foldReplaced): how long after the replaced turn
      this reply was kept, in ms. */
  late_ms?: number;
  /** assistant turn — its reply's delivery to Slack, when posted there. */
  delivery?: Delivery;
  /** system turn only — "provider_switch", "interrupted", "compaction", …
      Tags a structured notice so it renders as itself instead of a plain
      grey line. */
  kind?: string;
  /** system turn only — the numbers behind `kind`, kept as data rather
      than baked into the text (compaction: trigger, pre/post tokens). */
  extras?: Record<string, string>;
  /** assistant turn of a Team agent's session — who spoke, set by the
      server. via "mention" = answering a teammate's message. */
  speaker?: TurnSpeaker;
  /** user turn made by clicking an actioncard button — set ONLY by the
      server's postback endpoint, never parsed out of text. */
  postback?: CardPostback;
  /** user turn answering an earlier bubble (a web "Reply"). Author and
      excerpt are built by the server from the quoted turn. */
  reply_to?: ReplyTo;
};

export type ReplyTo = { turn_id: string; role?: string; author?: string; excerpt?: string };

export type TurnSpeaker = {
  agent_id: string;
  handle: string;
  via: "direct" | "mention" | "group" | string;
  /** Ticket sessions: whom the agent works for, and the labels a viewer
      who does not have it needs ("Captain · @hana"). */
  owner_id?: string;
  owner_handle?: string;
  name?: string;
};

export type CardPostback = { card_id: string; value: string; label: string };

/** Server-computed state of one actioncard id across the whole thread. */
export type CardState = {
  /** The assistant turn holding the card's newest version. */
  turn_id: string;
  locked?: boolean;
  postback?: CardPostback;
  postback_turn_id?: string;
};

export type ApprovalRequest = {
  id: string;
  agent_name: string;
  tool: string;
  work_dir: string;
  cmd: string;
  match_key: string;
  // Seconds left before the daemon blocks this command on its own.
  // Absent or 0 when the approval timeout is switched off: the prompt
  // then stays open while a tab is watching the session, so there is no
  // deadline to count down to.
  expires_in_sec?: number;
};

export type ApprovedItem = {
  match_key: string;
  scope: "session" | "always";
};

export type ApprovalDecision =
  | "approve_once"
  | "approve_session"
  | "approve_always"
  // Refuse and end the agent's turn.
  | "block"
  // Refuse this one command but keep the turn alive, handing the agent
  // a reason so it can take a different route. Requires a reason.
  | "guide";

export type ApprovalsResponse = {
  pending: ApprovalRequest[];
  session_approved: ApprovedItem[];
  always_approved: ApprovedItem[];
};

/* Both shapes now live with the shared file browser that consumes them —
   re-exported here so the shell's many call sites keep their import. */
export type { SessionFileEntry } from "@wick-fe/common-ui";

/* Mirror of @wick-fe/common-ui's ComposerCommand (kept local to avoid a
   type-only import through the common-ui barrel). Structurally identical, so a
   ComposerCommand[] built here is assignable to the shared Composer's prop. */
export type ComposerCommand = {
  value: string;
  label: string;
  hint?: string;
  category?: string;
  run?: () => void;
};

export type ProcessInfo = {
  session_id: string;
  agent_name: string;
  provider: string;
  pid: number;
  queued: number;
  lifecycle: string;
  substate?: string;
  alive: boolean;
  // "process" = a real running/queued slot (counts, renders a card).
  // "idle" = no process at all; row carries only the provider/agent name
  // for the composer toolbar and must NOT be counted or shown as a card.
  // Optional for backward compat with older payloads (treated as process).
  kind?: "process" | "idle";
};

// SubAgentStatus mirrors entity.DelegationStatuses in Go exactly. The two
// lists are compared by a Go test, so adding a status on one side without
// the other fails the build rather than silently rendering an unknown
// status as blank.
export type SubAgentStatus =
  | "queued"
  | "running"
  | "done"
  | "failed"
  | "interrupted"
  | "stopped_max_turns"
  | "stopped_budget";

// SubAgentItem is one row in the Sub-agents rail panel — a single
// delegation from this conversation to another agent profile.
export type SubAgentItem = {
  delegation_id: string;
  child_session_id: string;
  profile_key: string;
  /** Address inside the delegation tree — what an @mention resolves to.
      Absent on rows written before handles existed. */
  handle?: string;
  // label is the delegated task, truncated server-side.
  label: string;
  /** The first leg's task (truncated). A continue reframes `label` with a
      resume preamble; this keeps what the sub-agent was asked to do.
      Absent on rows from before it existed. */
  title?: string;
  /** How many times the row was continued. */
  resumes?: number;
  /** turns_used when the current leg started. */
  leg_base_turns?: number;
  status: SubAgentStatus;
  // lifecycle comes from the live pool snapshot; "" when the sub-agent
  // has no running process (queued, or already finished).
  lifecycle: string;
  depth: number;
  turns_used: number;
  max_turns: number;
  /** What this run put on the wire, as the delegation recorded it. 0
      means the provider never reported usage — never "free", which is
      why the inspector says "not reported" instead of showing a zero. */
  input_tokens?: number;
  output_tokens?: number;
  tokens_used?: number;
  /** This delegation's own token cap; 0 = uncapped by the delegation
      (the per-tree budget still applies), so the panel shows a bare
      count rather than a ratio. */
  max_tokens?: number;
  result?: string;
  started_at?: string;
  /** Set once the delegation reaches a terminal status; absent while it
      is queued or running. Which one is present decides whether the row
      reads "running 4m" or "4m ago". */
  ended_at?: string;
  /** 1-based place in this conversation's waiting line; absent or 0 once
      the sub-agent is running. Computed server-side so the panel never
      infers ordering from timestamps it may have received out of order. */
  queue_position?: number;
  /** The sub-agent's answer as typed fields. `structured: false` means it
      never called report_result and this was reconstructed from its
      closing message — the findings were never actually asserted. */
  envelope?: SubAgentEnvelope;
};

/** The compact incident header the rail shows above the agent list.
    Absent for a conversation with no investigation, which is most. */
export type IncidentSummary = {
  status: string;
  iteration: number;
  summary: string;
  stop_reason?: string;
  evidence_count: number;
};

export type SubAgentEvidence = {
  kind: string;
  source: string;
  excerpt: string;
};

export type SubAgentEnvelope = {
  summary: string;
  findings?: string[];
  evidence?: SubAgentEvidence[];
  confidence: string;
  needs_followup?: boolean;
  structured: boolean;
};

export type { FileContent } from "@wick-fe/common-ui";

export type AgentEvent = {
  session_id?: string;
  agent_name?: string;
  type: string;
  data?: string;
  tool_name?: string;
  tool_input?: string;
  tool_use_id?: string;
  is_error?: boolean;
  pid?: number;
  lifecycle?: string;
  at?: number;
  end_at?: number;
  /** How full the context window was for the request this event came
      from — a MID-TURN reading, so the meter can move while a long turn
      runs. Absent means this event said nothing about the window (most
      do), never that the window is empty. Only providers that report it
      per request send it; codex reads its level once per turn and sends
      none. */
  context_used?: number;
};

export type SSEStatus = "connecting" | "connected" | "error";

export type ThreadBlock =
  | { kind: "thinking"; text: string }
  /* Narration the model streamed BEFORE a tool call — shown in position
     between tool cards. The full reply (all segments) is still the turn
     body; these are positional context only. */
  | { kind: "text"; text: string }
  | { kind: "raw"; text: string }
  | {
      kind: "tool";
      toolUseId: string;
      toolName: string;
      toolInput: string;
      // The tool_use's own arguments were spilled (TurnEvent.large on the
      // tool_use row): toolInput is empty until the sidecar payload —
      // keyed by the tool_use's OWN event_id — is fetched on expand.
      toolInputLarge?: boolean;
      toolInputSize?: number;
      toolInputEventId?: string;
      result?: string;
      // Whether a tool_result EVENT was paired to this call. This — not the
      // presence of result text — is what says the call finished: a large
      // (spilled) result has hasResult:true with result undefined until its
      // payload is fetched on demand. Absent on live-built blocks, where
      // result-text presence remains the signal.
      hasResult?: boolean;
      // The paired result was spilled to a sidecar file (TurnEvent.large):
      // fetch it lazily via resultEventId when the user expands the card.
      resultLarge?: boolean;
      resultSize?: number;
      resultEventId?: string;
      isError?: boolean;
      // event.Display of the call input / the result, when the trace has
      // one; ToolCard classifies the raw text itself otherwise.
      inputDisplay?: TraceDisplay;
      resultDisplay?: TraceDisplay;
      startedAt?: number;
      endedAt?: number;
      // Set from a `connector_run` SSE event while the underlying connector run
      // is in flight, so a running wick_execute tool call can show a Cancel
      // button (needs connectorId + runId for the cancel route). Cleared when the
      // run finishes.
      runId?: string;
      connectorId?: string;
    };

export type LiveTurn = { text: string; blocks: ThreadBlock[] };

export type TypingState = { active: boolean; substate?: string; toolName?: string };

export type WsField = {
  key: string;
  label?: string;
  type: "text" | "password" | "dropdown" | string;
  required?: boolean;
  secret?: boolean;
  set?: boolean;
  placeholder?: string;
  options?: string[];
  value?: string;
  help?: string;
  /** The agent may not set it; a human can, here. */
  locked?: boolean;
  /** Section title; the card draws a heading where it changes. */
  group?: string;
};

export type WsInstance = {
  id: string;
  label?: string;
  status: string;
  fields?: WsField[];
  /** User-set expiry (RFC3339). Absent = deleted once the session sits idle. */
  expires_at?: string;
  /** Custom idle window in seconds; absent = the default few minutes. */
  idle_after_sec?: number;
};

// WsTombstone is a connector auto-deleted when the session went idle — shown as
// a "deleted, re-create" notice. Carries no config (that's gone with it).
export type WsTombstone = {
  label: string;
  base_key: string;
  deleted_at: string;
  reason?: string;
};

export type WsBase = {
  base_key: string;
  label?: string;
};

export type Schedule = {
  id: string;
  session_id: string;
  created_by: string;
  /* Identity — whose access the fires actually use. created_by only says HOW
     the row was made ("ai"/"user"), never as whom it runs. effective_run_as
     empty means the fire is attached to nobody and falls back to wick's
     internal principal, which carries no access tags.

     The API also returns owner_user_id; it is left out here until something
     reads it, so the type stays a description of what this SPA uses rather
     than a copy of the payload. */
  run_as_user_id?: string;
  effective_run_as?: string;
  effective_run_as_name?: string;
  kind: string; // once | recurring
  run_at: string; // RFC3339 — next fire
  status: string; // pending | active | done | cancelled | failed
  message: string;
  run_count: number;
  paused?: boolean;
  interval_ms?: number;
  cron?: string;
  max_runs?: number;
  ends_at?: string;
  last_run_at?: string;
  last_error?: string;

  /* Scope. "existing" delivers into session_id; "new" / "template" run in
     project_id and resolve the target session at each fire. */
  session_mode: "existing" | "new" | "template";
  project_id?: string;
  project_name?: string;
  session_template?: string;
  last_session_id?: string;
  last_session_label?: string;
  source_session_id?: string;
  /* Fires triggered by Run now — separate from run_count, which is what
     max_runs caps. */
  manual_runs?: number;
  /* Zone a cron expression is matched in (the server's); cron rows only. */
  cron_timezone?: string;
  /* "message" (default) or "watch" — a poller that notifies once on match.
     last_result is the watch's latest run: matched | pending | error. */
  type?: "message" | "watch";
  step_count?: number;
  /* A watch's steps, shown one line each on its row. */
  steps?: WatchStep[];
  last_result?: string;
  /* Watch: "stop" (default) or "continue" (keeps running, notifies on new
     data); notified counts continue notices; no_timeout = no time limit. */
  on_match?: "stop" | "continue";
  notified?: number;
  no_timeout?: boolean;
};

/* The panel's "Test first" result: one dry run of unsaved watch steps. Only
   the fields the panel shows; the full record is on the Scheduled page. */
export type WatchDryRun = {
  result: string;
  reason?: string;
  error?: string;
  duration_ms?: number;
  steps?: { name: string; kind: string; ok: boolean; decision?: string; error?: string; output?: string }[];
};

export type ProviderModelOption = {
  id: string;
  label: string;
  default: boolean;
  desc?: string;
  /** True for a live model set: an expandable picker row (4th level) resolved
      by `id`; the vendor filter stays server-side. */
  live?: boolean;
  /** Vendor-declared capabilities (raw); present on live-discovery rows. */
  caps?: import("@wick-fe/common-ui").ModelCaps;
};

export type ProviderOption = {
  type: string;
  name: string;
  version: string;
  /** false when the CLI binary is not on this host; pickers hide it. */
  ready?: boolean;
  usesAIRouter?: boolean;
  /** Only populated for wick instances with >1 enabled model — the composer
      picker adds a 3rd "model" level only when there's a real choice. */
  models?: ProviderModelOption[];
  /** Capability-chip prefs (wick-scoped, ride on the wick option row). */
  show_capabilities?: boolean;
  capability_display_mode?: string;
};

export type ProjectOption = {
  id: string;
  name: string;
  path: string;
  managed: boolean;
  pinned: boolean;
  defaultProvider?: string;
  /** Model pinned on defaultProvider, in that instance's own id space (for
      wick, "<entryID>@<vendorModelID>"). Only meaningful together with
      defaultProvider — a model id does not resolve on its own. */
  defaultModel?: string;
  /** Whether this project has a ticket board. Ticket affordances outside
      the board itself (a chat's jump-to-ticket entry) key off this, so a
      project without one shows none of them. */
  ticketEnabled?: boolean;
  /** Someone else owns it; the caller sees it through a tag or sharing. */
  shared?: boolean;
  owner_name?: string;
  /** Returned only because it was asked for by id (`include`) and the
      caller cannot open it: shown to name a saved choice, never offered. */
  no_access?: boolean;
  /** The caller owns it (or it is ownerless and they are an admin), so
      Project settings — and the delete inside — are theirs to open. */
  can_manage?: boolean;
};

/** One column on a project's board. Statuses are per project: a team names
    its own stages. `key` is what a ticket stores and what MCP accepts;
    `label` is display only. Exactly one status is `terminal` — the stage
    auto-resolve moves finished work to. */
export type TicketStatus = {
  key: string;
  label?: string;
  terminal?: boolean;
};

/** One custom field definition in a project's ticket schema. */
export type TicketField = {
  key: string;
  label: string;
  type: "text" | "select";
  options?: string[];
  required?: boolean;
  /** Show this field's value on the board card. Off by default — the full
      set is always on the ticket's own page. */
  show_on_card?: boolean;
};

/** One custom action button. On a ticket's page a click POSTs that ticket
    to `url` (a ticket.action event, e.g. "Sync to Notion"); in the ticket
    list's toolbar it POSTs the list's filter and the tickets it selects (a
    ticket.board_action event, e.g. "Pull my tickets from Notion"). */
export type TicketButton = {
  id?: string; // minted server-side on first save
  label: string;
  url: string;
  /** Where it is drawn. Absent = "ticket". */
  placement?: "ticket" | "board";
};

/** One rule deciding when a new session gets a ticket on its own. Rules
    are tried in order and the FIRST match wins, so a disabled narrow rule
    above a broad one carves an exception out of it. */
export type AutoCreateRule = {
  /** "ui" | "slack" | "telegram" | "rest" | "*" */
  origin: string;
  /** "" (any) | "dm" | "channel" | "thread" — channel origins only. */
  channel_kind?: string;
  /** "" | "contains:<text>" | "regex:<expr>", tested against the first message. */
  match?: string;
  /** Title template; "{message}" and "{origin}" are substituted. */
  title?: string;
  enabled: boolean;
};

/** A project's ticket-mode configuration (zero value = feature off). */
export type TicketConfig = {
  enabled?: boolean;
  fields?: TicketField[];
  followup_after_sec?: number;
  followup_prompt?: string;
  auto_resolve_after_sec?: number;
  auto_create?: AutoCreateRule[];
  /** Board columns, in order. Empty means the built-in set. */
  statuses?: TicketStatus[];
  /** The integrations half, of which this SPA only reads the buttons —
      webhook rows and the API toggle are edited in project settings. */
  integrations?: { buttons?: TicketButton[] };
};

/** One card on the project ticket board. A card is a TICKET, not a
    session: a ticket holds the work, and several sessions can hang off it. */
export type TicketCard = {
  id: string; // short quotable code, e.g. "T-4F2A"
  /** The project the card belongs to. Set by the combined Team board,
      where one id can exist in two projects; absent on a single board. */
  project_id?: string;
  title: string;
  status: string;
  /** The first of `assignees` — what a card has room to draw. */
  assignee?: string;
  /** Everyone the ticket is on. Absent on an older server, where `assignee`
      is the whole answer. */
  assignees?: string[];
  fields?: Record<string, string>;
  /** The ticket's sessions, listed on the card so one can be dragged to
      another ticket without opening anything. */
  session_rows?: TicketSessionRow[];
  /** The ticket's room, when it has one (its session is not among
      session_rows, though `sessions` counts it). */
  room?: TicketCardRoom;
  sessions: number;
  notes: number;
  open_tasks: number;
  updated_at: string;
  created_at: string;
  stale: boolean;
};

/** A ticket room as a board card shows it. */
export type TicketCardRoom = {
  session_id: string;
  members: TicketCardRoomAgent[];
};

/** One room member on a card; `kind` "project_default" is the project's
    own prompt (no agent, no owner). */
export type TicketCardRoomAgent = {
  kind: "agent" | "project_default";
  agent_id?: string;
  handle: string;
  name: string;
  owner_id?: string;
  owner_handle?: string;
  avatar?: { kind?: string; shape?: string; color?: string; expression?: string; image?: unknown };
};

/** GET /api/projects/{id}/tickets response. */
export type TicketBoard = {
  config: TicketConfig;
  tickets: TicketCard[];
  /** Chats in this project that belong to no ticket — the board's left
      rail, and the drag source for attaching one. One page at a time, or
      empty when the rail is collapsed: these are payload caps, not display
      filters, so a big project stays cheap to poll. */
  untracked: TicketSessionRow[];
  /** How many untracked chats exist, however few were sent. */
  untracked_total?: number;
  /** Cursor for the page after `untracked`, absent when nothing follows.
      Opaque — handed back as `untrackedAfter`, never built client-side. */
  untracked_next?: string;
  statuses: TicketStatus[];
  users?: Record<string, string>;
  me?: string;
};

/** One session listed inside a ticket's detail view. */
export type TicketSessionRow = {
  id: string;
  label: string;
  status?: string;
  lifecycle?: string;
  last_active?: string;
  /** A Team group chat discussing the ticket: 👥 and its member chips. */
  group?: {
    name: string;
    owner_id?: string;
    owner_handle?: string;
    members: { id: string; handle: string; name: string; avatar?: { kind?: string; shape?: string; color?: string; expression?: string; image?: string } }[];
  };
};

/** The full ticket, as stored. */
export type Ticket = {
  id: string;
  project_id: string;
  title: string;
  /** Markdown description. */
  body?: string;
  status: string;
  /** The first of `assignees`. */
  assignee?: string;
  assignees?: string[];
  fields?: Record<string, string>;
  sessions?: string[];
  created_at: string;
  updated_at: string;
};

/** GET /api/tickets/{ticketID} response. */
export type TicketDetail = {
  /** The ticket's room, when it has one (its session is not in `sessions`). */
  room?: TicketCardRoom;
  ticket: Ticket;
  config: TicketConfig;
  sessions: TicketSessionRow[];
  notes: Note[];
  statuses: TicketStatus[];
  users?: Record<string, string>;
  me?: string;
};

/** One markdown note on a ticket or a session. */
export type Note = {
  id: string;
  body: string;
  /** Who the note was written for — a label, not an access rule. The agent
      reads every audience; `hidden` is what keeps one away from it. */
  audience: "ai" | "human" | "both";
  checkable?: boolean;
  done?: boolean;
  /** Hidden notes never reach the agent. Still listed here, blurred. */
  hidden?: boolean;
  author?: string;
  created_at: string;
  updated_at: string;
};

/** Per-user saved board filter for one project. */
export type TicketFilter = {
  statuses?: string[];
  /** The old single pick ("" = all, "me", or a user id). Read only: a
      filter saved before multi-select is migrated into `assignees`. */
  assignee?: string;
  /** The people ticked: user ids, "me" and "none" (no assignee). A ticket
      shows when ANY of its assignees is ticked; empty/absent = everyone. */
  assignees?: string[];
  view_mode?: string; // "list" | "card"
  /** Adds the untracked chats to the board — and only then does the server
      send that list, which is what keeps a project with hundreds of loose
      chats cheap to poll. Off by default; its count arrives regardless, so
      the switch can name what turning it on would cost. */
  show_untracked?: boolean;
};

/** GET /api/notes response. `ticket` is present when the scope resolved to
    a ticket, so the caller can name it without a second fetch. */
export type NotesResponse = {
  notes: Note[];
  users?: Record<string, string>;
  me?: string;
  /** `body` is the ticket's description — the request the notes answer. */
  ticket?: { id: string; title: string; status: string; body?: string; fields?: Record<string, string> | null };
  /** The project's ticket field definitions — labels, types and options for
      the values in `ticket.fields`, so the rail can show and edit them. */
  ticket_fields?: TicketField[];
  /** The project's custom buttons placed on a ticket ("Sync from Notion").
      Id and label only — the click goes through /actions/{id}, which looks
      the URL up server-side. */
  ticket_buttons?: { id: string; label: string }[];
  /** Whether the project runs tickets at all. Absent on an older server,
      which is why it is optional rather than defaulted to false: the rail
      hides its Ticket tab on an explicit `false` and shows it otherwise. */
  ticket_enabled?: boolean;
  /** An ordinary ticket session's owner (id, and person handle): its home
      agent answers them only, so other viewers see whose it is. */
  session_owner?: string;
  session_owner_handle?: string;
  /** The rail's Session tab (every session read through session_id): where
      it lives and who started it. Absent on an older server. */
  session_info?: {
    started_by?: string;
    started_by_name?: string;
    project_id?: string;
    project_name?: string;
    origin?: string;
    created_at?: string;
  };
  /** Humans who wrote in the session, most messages first. */
  session_people?: SessionPerson[];
  /** Other people's agents that answered, counted over the whole history
      (the rail only holds the pages it loaded). Absent on an older server. */
  session_agents?: ServerSessionAgent[];
  /** The ticket's project board columns, so the rail's status select offers
      the same choices as the board. */
  statuses?: TicketStatus[];
};

export type ServerSessionAgent = {
  agent_id: string;
  handle?: string;
  name?: string;
  owner_id: string;
  owner_handle?: string;
  via?: string;
  replies: number;
};

export type SessionPerson = {
  id: string;
  name?: string;
  handle?: string;
  channel?: string;
  messages: number;
  owner?: boolean;
};

/** One message between two agents inside a delegation tree. */
export type AgentMessageItem = {
  id: string;
  from_handle: string;
  to_handle: string;
  body: string;
  kind: "ask" | "tell" | "reply";
  /** Set when wick promoted a closing turn into an answer nobody wrote. */
  auto_reply?: boolean;
  created_at: string;
};

/** One A2A task this session sent to a Team agent (GET
    /api/sessions/{id}/team-tasks). */
export type TeamTaskItem = {
  task_id: string;
  context_id: string;
  to_agent_id: string;
  to_handle: string;
  to_name: string;
  title: string;
  state: string;
  turns: number;
  max_turns: number;
  started_at: string;
  updated_at: string;
  /** How long ago it was sent, rounded ("3m"). */
  age?: string;
  /** First line of the reply, question or reason. */
  summary?: string;
  /** The reply, question or reason itself, capped. */
  reply?: string;
  /** The choices a question offers (its "[options: …]" line), shown as
      quick answers; absent when it offers none. */
  options?: string[];
  /** The teammate's chat the task runs in ("" = its main chat). */
  chat_id?: string;
  /** input_required that no turn of this chat is handling: it waits
      for the person. */
  needs_you?: boolean;
  /** Failed because wick restarted while the teammate was working on
      it; sending it again is safe. */
  interrupted?: boolean;
  /** "user": the person sent it with an @mention in this chat, so only
      they answer or cancel it and its question always needs them. */
  origin?: "user";
  /** When the teammate last asked a question (input_required); absent
      until it asks, and on a task recorded before the server kept it. */
  asked_at?: string;
  /** When the task ended (replied, failed, declined or canceled); absent
      until then, and on an older task, where updated_at stands in. */
  ended_at?: string;
  /** Messages in the task's thread (brief, replies, questions, answers;
      capped at 50); absent on a task recorded before the server kept a
      thread, where turns stands in. */
  message_count?: number;
  /** What the teammate's turn is doing right now, one plain line (the
      sentence before its newest tool call, or "Running <tool>…"); only
      while the task works, pushed on the team_task event, never stored. */
  progress?: string;
  /** The teammate is being restarted after an idle kill: retry
      restart_attempt of restart_max. The task stays working. Read live
      from the pool, never stored. */
  restart_attempt?: number;
  restart_max?: number;
  /** The teammate waits for a free slot (1 = next). */
  queue_pos?: number;
  /** Place in the line of the teammate's chat (TurnGate, 1 = next). */
  gate_pos?: number;
  /** restart_attempt / queue_pos in one plain line, for the details. */
  wait_note?: string;
  /** The batch (group_id) the task is in. */
  group?: string;
  /** "Summarize now" on its batch would hand the agent something now:
      the server's truth (a holding batch with a reply in and a member
      still working), so it survives a remount or a reload. */
  summarizable?: boolean;
  /** The task this one was sent again for (Retry / Reassign). */
  retry_of?: string;
  /** The task the person sent again for this one, how and to whom;
      absent until it was retried or reassigned. */
  replaced_by?: string;
  replaced_how?: "retry" | "reassign";
  replaced_to_handle?: string;
  replaced_to_name?: string;
};

/** One message of a Team task's thread, as the Hub logged it
    (GET /api/sessions/{id}/team-tasks/{task}/thread): the brief, the
    teammate's replies and questions, and each answer. */
export type TeamThreadEntry = {
  /** captain = the agent that sent the task, user = the person in this
      chat, teammate = the agent it went to. */
  role: "captain" | "user" | "teammate";
  /** The agent that wrote it; absent for the person. */
  handle?: string;
  name?: string;
  text: string;
  at: string;
};
