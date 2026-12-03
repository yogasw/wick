import { Effect } from "effect";
import { apiGetE, apiPostE, apiPatchE, apiPutE, apiDeleteE, WickClientLayer, runPromiseUnwrapped, type APIError } from "@wick-fe/common-api";
import type { HttpClient } from "@effect/platform";
import type { AgentFeatures } from "../agentMode.js";
import { invalidateProjectOptions } from "./projectOptionsCache.js";

/* The Agents app API (api_team.go). Every route is scoped to the
   caller as owner server-side, so nothing here passes a user id. */

/** team.Avatar: kind "" = classic, "blob" = blob mascot (+ expression). */
/** Host access of a Team agent, unlocked only on a wick admin's turn. */
export type AdminAccess = "off" | "admin" | "full_host";

export type AgentAvatarSpec = {
  kind?: string;
  shape: string;
  color: string;
  expression?: string;
  /** Per-event pose overrides (Settings › Avatar, events.ts); absent = defaults. */
  events?: Record<string, { state?: string; expression?: string; off?: boolean }>;
  /** kind "image": the crop of the stored picture (team.AvatarImage). */
  image?: { v: string; aspect: number; fit: string; x: number; y: number; zoom: number; crop?: string; src?: string };
};

export type ConnectorGrant = {
  connector_id: string;
  /** Empty = every account the owner sees; "" inside = the instance/bot. */
  accounts: string[];
  /** "off" overrides a Platform/System tier default downwards. */
  level: "all" | "read" | "pick" | "off";
  ops: string[];
  /** Lent from the owner: a person chatting who cannot reach the connector
      runs it as the owner; whoever can keeps their own identity. */
  lend?: boolean;
};

/** One of an agent's non-main chats as its roster row tells it. */
export type WorkingSession = {
  id: string;
  label: string;
  /** Who it works for: "you" (a chat the person opened in the app), the
      agent whose Team task runs in it ("Captain"), or "" for anything
      else. */
  trigger: string;
  /** Where a chat with no trigger came from ("Slack", "A2A", "Schedule",
      "API", "Telegram"); absent when unknown or trigger is set. */
  source?: string;
  /** Turn start while running; last activity once finished. */
  since?: string;
  /** The tool the running turn waits on; absent while it thinks. */
  action?: string;
};

export type AgentItem = {
  id: string;
  handle: string;
  is_captain: boolean;
  project_id: string;
  name: string;
  /** Short label people know the agent by ("The Critic"); "" = none. */
  tagline?: string;
  icon: string;
  description: string;
  system_prompt: string;
  provider: string;
  model: string;
  /** Default reasoning effort on provider + model ("" = model default). */
  effort?: string;
  preset: string;
  features: AgentFeatures;
  avatar: AgentAvatarSpec;
  allowed_connectors: ConnectorGrant[] | null;
  include_new_connectors: boolean;
  /** "owner" = All (every connector the session's identity has, write included);
      older servers omit it, which reads as "choose". */
  access_mode?: "choose" | "owner" | "roles";
  /** Whose access a turn runs with; rows older than the field read "caller". */
  run_as?: "caller" | "owner";
  disabled: boolean;
  /** Mention tab: who may hand this agent a turn ("all" | "captain" |
      "list" | "off"), the allow list for "list", and its agent-to-agent
      turn cap (1–10, default applied). Older servers omit them. */
  mention_from?: MentionFrom;
  mention_allow?: string[];
  max_hops?: number;
  /** Agents that may message ANY session of this agent with chat= (a
      validator correcting its Slack threads). Older servers omit it. */
  reach_allow?: string[];
  /** Spawns carry the global system prompt instead of the Team one
      (on for agents converted from a project). */
  use_global_prompt?: boolean;
  /** The agent's project is its own (Team tag); only then does
      show_in_projects apply. Older servers omit both. */
  own_project?: boolean;
  /** The project is listed in the sidebar's Projects too. */
  show_in_projects?: boolean;
  /** Whether the chat may pick another provider/model (server applies
      the default: Captain on, others off). */
  allow_provider_switch?: boolean;
  /** "Keep every chat on the default provider" (default off): chats are
      held to the default, hand picks included, except one on a failover
      stand-in. Older servers omit it. */
  force_default_provider?: boolean;
  /** "Show teammates in channels" (default on). Older servers omit it. */
  channel_show_teammates?: boolean;
  /** "Hide in-between messages in channels" (default on). Older servers omit it. */
  channel_hide_interim?: boolean;
  /** "Stop after answering a teammate" (default on). Older servers omit it. */
  stop_after_team_task?: boolean;
  /** "Manage other agents" (agents.* ops), default applied: on for the
      Captain, off for the rest. Older servers omit it. */
  manage_agents?: boolean;
  /** What the Captain may do to this agent. Older servers omit it. */
  captain_can?: CaptainCan;
  /** The Captain's auto-approve rule, read on the Captain only. Older
      servers omit it. */
  captain_policy?: CaptainPolicy;
  /** What the agent may do on the host when a wick admin asks. Only a
      wick admin can change it. Older servers omit it (= off). */
  admin_access?: AdminAccess;
  /** Tools & features: native tools on, Bash commands that run unasked,
      and whether the provider is held to them. Skills tab: skills off.
      Older servers omit them. */
  allowed_native_tools?: string[];
  bash_rules?: BashRule[];
  native_tools_enforced?: boolean;
  disabled_skills?: string[];
  /** Prompt chips of the agent view (Slack) and an empty chat; max 4. */
  suggested_prompts?: SuggestedPrompt[];
  main_session_id: string;
  last_active: string | null;
  /** Newest last_active of all the agent's chats (main and side chats);
      dozing reads it, order/time/preview stay on last_active. */
  last_any_active?: string | null;
  last_preview: string;
  /** last_preview is a [silent] reply (marker stripped); shown dimmed. */
  last_silent?: boolean;
  status: string;
  /** Main chat moved since the owner last opened it (markAgentRead). */
  unread?: boolean;
  /** How many messages arrived unread, for the roster's green pill; omitted
      by servers that only flag unread. */
  unread_count?: number;
  /** Main chat waits on the owner: an ask_user question or an approval. */
  needs_attention?: boolean;
  /** What needs_attention waits on, e.g. "Butuh input: …"; shown in amber
      ahead of last_preview. */
  attention_preview?: string;
  /** Tool the running turn is on ("Bash", "query_range"); "" otherwise. */
  current_action?: string;
  /** The running turn's newest tool failed (the avatar's short sad pose). */
  tool_error?: boolean;
  /** Handles of the main chat's background sub-agents still queued or
      running. Independent of status: the agent's own turn may be over. */
  subagents_working?: string[];
  /** The side chat those sub-agents run from (most recently active when
      several); absent when the main chat has some working. */
  subagents_session?: string;
  /** The chat the Team task behind replying_to runs in; absent when it is
      the main chat or not one the viewer can open. */
  replying_session?: string;
  /** That chat's last activity. */
  subagents_active?: string | null;
  /** Handles of the teammates the main chat's open Team tasks
      (team_message / @mention) wait on. Independent of status. */
  team_waiting?: string[];
  /** Who the agent works on a Team task for ("Captain", "you"), in any of
      its chats; absent when none. */
  replying_to?: string;
  /** The agent's other chats (not its main chat) running a turn now — a
      Team task Captain sent, a chat the person opened — oldest turn first,
      so a click on the row keeps opening the same one; absent when none. */
  working_sessions?: WorkingSession[];
  /** The newest of those chats that finished within the hour: the row's
      subtle "Last: …" line. */
  last_session?: WorkingSession;
  /** The question an open Team task of the agent puts to its sender; the
      server also sends it as attention_preview ("Asks Captain: …"). */
  team_asks?: { to: string; question: string };
  /** Everything else on the same project: other agents (any owner) and
      web/channel conversations. */
  shared_with?: number;
  /** How many people the owner shared this agent with by hand: the
      header's "Shared with N". Absent (0) when not shared and on a
      recipient's row. */
  share_count?: number;
  /** "viewer" = another owner shared this agent with the user: chat and
      info only (agentSharing.ts); absent for the user's own agents. */
  role?: "viewer";
  /** The owner who shared it (role "viewer"). */
  shared_by?: string;
  shared_by_id?: string;
  /** "" = an agent wick runs itself, "a2a-remote" = another system's A2A
      agent (then `remote` holds its card and settings), "slack-remote" =
      an agent reached through Slack (then `slack_remote`). */
  kind?: "" | "a2a-remote" | "slack-remote" | "plugin-remote";
  remote?: RemoteAgentInfo;
  slack_remote?: SlackRemoteInfo;
};

/* A2A remote agents (api_team_a2a_remote.go). The auth secret goes out
   on writes only; no response ever carries it back (auth_set). */

export type RemoteAuthType = "none" | "bearer" | "api_key";
export type RemoteAuthReq = { type: RemoteAuthType; header?: string; secret?: string };
/** Legacy "Who may use it"; "mention" = the Mention tab decides (read only). */
export type RemoteUsage = "only_me" | "me_and_my_agents" | "mention";

export type RemoteSkill = { id: string; name: string; description?: string; examples?: string[] };

export type RemoteCard = {
  name: string;
  description: string;
  version: string;
  streaming: boolean;
  icon_url?: string;
  /** card.provider.organization */
  provider?: string;
  skills: RemoteSkill[] | null;
  endpoint: string;
  transport: string;
};

/** Per chat, only on GET …/a2a-remote?session_id=. */
export type RemoteState = {
  context_id?: string;
  task_id?: string;
  /** The remote waits on an answer: the next message continues its task. */
  input_required?: boolean;
  last_state?: string;
  updated_at: string;
};

export type RemoteAgentInfo = {
  card_url: string;
  host: string;
  card: RemoteCard;
  auth_type: RemoteAuthType;
  auth_header?: string;
  auth_set: boolean;
  timeout_sec: number;
  max_response_bytes: number;
  usage: RemoteUsage;
  refreshed_at: string;
  session?: RemoteState;
};

export type RemoteResolved = { card_url: string; host: string; card: RemoteCard; suggested_handle: string };

/** Always 200: ok false carries the failing step in state and error. */
export type RemoteTestResult = { ok: boolean; state: string; card_ms: number; latency_ms: number; reply: string; error: string };

export type RemoteCreate = {
  url: string;
  auth?: RemoteAuthReq;
  handle?: string;
  tagline?: string;
  avatar?: AgentAvatarSpec;
  timeout_sec?: number;
  max_response_bytes?: number;
  usage?: RemoteUsage;
};

export type RemoteUpdate = Partial<{ timeout_sec: number; max_response_bytes: number; usage: RemoteUsage; auth: RemoteAuthReq }>;

export type AgentWrite = Partial<{
  handle: string;
  name: string;
  tagline: string;
  icon: string;
  description: string;
  system_prompt: string;
  provider: string;
  model: string;
  /** Default reasoning effort on provider + model ("" = model default). */
  effort: string;
  /** Create only: the new project's preset. */
  preset: string;
  project_id: string;
  avatar: AgentAvatarSpec;
  features: AgentFeatures;
  allowed_connectors: ConnectorGrant[];
  include_new_connectors: boolean;
  access_mode: "choose" | "owner" | "roles";
  run_as: "caller" | "owner";
  disabled: boolean;
  allow_provider_switch: boolean;
  force_default_provider: boolean;
  channel_show_teammates: boolean;
  channel_hide_interim: boolean;
  stop_after_team_task: boolean;
  is_captain: boolean;
  /** Create only, with project_id: make that project this agent's own. */
  convert: boolean;
  use_global_prompt: boolean;
  /** Keep the agent's own project in the sidebar's Projects list too. */
  show_in_projects: boolean;
  mention_from: MentionFrom;
  mention_allow: string[];
  max_hops: number;
  reach_allow: string[];
  manage_agents: boolean;
  captain_can: CaptainCan;
  captain_policy: CaptainPolicy;
  admin_access: AdminAccess;
  allowed_native_tools: string[];
  bash_rules: BashRule[];
  disabled_skills: string[];
  suggested_prompts: SuggestedPrompt[];
}>;

/** team.BashRule: a command glob and where its path arguments may point
    ("{project}", an absolute path, or "" = the project folder). */
export type BashRule = { pattern: string; scope: string };

/** One skill the agent's spawns see (GET …/skills). */
export type AgentSkill = {
  name: string;
  description: string;
  source: "local" | "global" | "builtin";
  /** A local skill hiding a global/built-in one of the same name. */
  overrides?: "global" | "builtin";
  /** The hidden entry ("local wins"). */
  shadowed?: boolean;
  /** Cannot be switched off. */
  required?: boolean;
  disabled: boolean;
  /** A global skill: hideable per agent and movable into its project. */
  hideable?: boolean;
  /** Loads recorded for this agent (skill usage ledger, all time). */
  uses?: number;
  last_used?: string;
  never_used?: boolean;
};

/** GET …/skills and POST …/skills/move. */
export type AgentSkillsView = { items: AgentSkill[] | null; local_dir: string; mode?: "all" | "selected"; hidden?: string[] };

/** team.CaptainCan: what the Captain may do to one agent. Access is only
    ever a proposal the owner approves, even when on. */
export type CaptainCan = { persona: boolean; access: boolean; routines: boolean };

/** team.CaptainPolicy: which of the Captain's access proposals skip the
    owner's card, and whether it may organize the Team-sidebar folders
    (no_folders = not). Set on the Captain. */
export type AutoApprove = "off" | "created" | "all";
export type CaptainPolicy = { auto_approve: AutoApprove; no_folders?: boolean };

/** One row of Settings › Access › History. */
export type AccessHistoryItem = {
  id: string;
  /** A person's name, or "@handle" for an agent. */
  actor: string;
  status: "applied" | "declined" | "pending" | string;
  diff: string[];
  decided_by?: string;
  at: string;
};

export type MentionFrom = "all" | "captain" | "list" | "off";

export type AgentConnector = {
  id: string;
  key: string;
  label: string;
  description: string;
  accounts: { id: string; display_name: string }[] | null;
  ops: { key: string; name: string; destructive: boolean }[] | null;
  /** Access list: "platform", "system" or "" (Connectors). */
  tier?: "platform" | "system" | "";
  /** A wick MCP tool entry (id "tool:<name>"): on/off only. */
  tool?: boolean;
};

export type AgentSessionItem = {
  id: string;
  label: string;
  last_active: string | null;
  agent_main: boolean;
  status: string;
  /** Pool state of the chat's process ("working", "idle", …), "" when none. */
  lifecycle?: string;
  /** People who have spoken in it; >1 draws the shared marker. */
  participants?: number;
  /** Who the chat belongs to; mine = the caller. */
  owner_user_id?: string;
  owner_name?: string;
  mine?: boolean;
  /** The ticket a Captain chat started in Team › Tickets works on. */
  ticket_id?: string;
  ticket_project_id?: string;
  ticket_project_name?: string;
};

/** GET …/sessions?scope=all: every chat of a shared agent (owner's and each
    recipient's). shared = the drawer offers You | All. */
export type AgentSessionsAll = { shared: boolean; sessions: AgentSessionItem[] | null };

const enc = encodeURIComponent;

export const resolveRemoteCard = (base: string, url: string, auth?: RemoteAuthReq) =>
  apiPostE<RemoteResolved>(`${base}/api/team/a2a-remote/resolve`, auth ? { url, auth } : { url });

/** By url (wizard) or agent_id (Settings; no auth = the stored one). */
export const testRemoteAgent = (base: string, body: { url?: string; agent_id?: string; auth?: RemoteAuthReq }) =>
  apiPostE<RemoteTestResult>(`${base}/api/team/a2a-remote/test`, body);

export const createRemoteAgent = (base: string, body: RemoteCreate) =>
  apiPostE<AgentItem>(`${base}/api/team/a2a-remote`, body);

export const getRemoteAgent = (base: string, id: string, sessionId?: string) =>
  apiGetE<RemoteAgentInfo>(`${base}/api/team/agents/${enc(id)}/a2a-remote${sessionId ? `?session_id=${enc(sessionId)}` : ""}`);

export const updateRemoteAgent = (base: string, id: string, body: RemoteUpdate) =>
  apiPatchE<RemoteAgentInfo>(`${base}/api/team/agents/${enc(id)}/a2a-remote`, body);

/** Re-reads the card: skills, version and streaming change; handle and avatar stay. */
export const refreshRemoteCard = (base: string, id: string) =>
  apiPostE<RemoteAgentInfo>(`${base}/api/team/agents/${enc(id)}/a2a-remote/refresh-card`, {});

/* Slack remote agents (api_team_slack_remote.go): wick posts the turn to
   a DM, channel or thread and reads the reply back. No token is ever in a
   response; identity "user" needs an account the caller connected. */

export type SlackIdentity = "bot" | "user";
export type SlackTarget = "dm" | "channel" | "thread";
export type SlackListen = "target" | "anyone";

export type SlackRemoteConfig = {
  connector_id: string;
  identity: SlackIdentity;
  account_id?: string;
  target: SlackTarget;
  channel?: string;
  /** DM: the user or bot user id. */
  user?: string;
  /** Channel: who is @-mentioned when a chat opens its thread. */
  mention_id?: string;
  thread_ts?: string;
  /** UI label ("#ops", "@helper"). */
  target_name?: string;
  listen: SlackListen;
  /** END RESPONSE marker; unset = on. */
  marker?: boolean;
  /** Start every turn with @target; unset = on. */
  mention_target?: boolean;
  /** 0 = the server default (20 s / 180 s), at most 900. */
  idle_sec?: number;
  max_sec?: number;
  /** Longest wait between two thread reads; 0 = the default backoff. */
  poll_sec?: number;
  /** Seconds late replies are still passed on; 0 = default, -1 = off. */
  grace_sec?: number;
  usage?: RemoteUsage;
};

export type SlackRemoteInfo = SlackRemoteConfig & {
  updated_at: string;
  marker: boolean;
  mention_target: boolean;
  idle_sec_effective: number;
  max_sec_effective: number;
  listen_effective: string;
  usage_effective: string;
  warning: string;
  session?: { channel?: string; thread_ts?: string; last_ts?: string; updated_at: string };
};

export type SlackTestState = "replied" | "no_reply" | "send_failed" | "auth_failed";
export type SlackTestResult = { ok: boolean; state: SlackTestState | string; latency_ms: number; reply?: string; error?: string };

export type SlackIdentities = { bot: boolean; accounts: { id: string; display_name: string }[] | null };

export type SlackRemoteCreate = SlackRemoteConfig & { name?: string; handle?: string; tagline?: string };

/** Only the caller's own OAuth accounts on that connector. */
export const getSlackIdentities = (base: string, connectorId: string) =>
  apiGetE<SlackIdentities>(`${base}/api/team/slack-remote/identities?connector_id=${enc(connectorId)}`);

/** One pickable Slack user, bot or channel from the target search. */
export type SlackDirEntry = {
  id: string;
  name: string;
  real_name?: string;
  display_name?: string;
  avatar?: string;
  is_bot?: boolean;
  is_private?: boolean;
};
export type SlackDirectory = { entries: SlackDirEntry[] | null; error?: string; missing_scope?: boolean };

/** Users+bots or channels whose names contain q, for a person to pick
    from; the server caches each workspace listing for a few minutes. */
export const searchSlackDirectory = (
  base: string,
  p: { connectorId: string; identity: SlackIdentity; accountId: string; kind: "users" | "channels"; q: string },
) =>
  apiGetE<SlackDirectory>(
    `${base}/api/team/slack-remote/directory?connector_id=${enc(p.connectorId)}&identity=${enc(p.identity)}&account_id=${enc(p.accountId)}&kind=${p.kind}&q=${enc(p.q)}`,
  );

/** By config (wizard) or agent_id (Settings). Posts a real "ping". */
export const testSlackRemote = (base: string, body: SlackRemoteConfig | { agent_id: string }) =>
  apiPostE<SlackTestResult>(`${base}/api/team/slack-remote/test`, body);

export const createSlackRemote = (base: string, body: SlackRemoteCreate) =>
  apiPostE<AgentItem>(`${base}/api/team/slack-remote`, body);

export const getSlackRemote = (base: string, id: string) =>
  apiGetE<SlackRemoteInfo>(`${base}/api/team/agents/${enc(id)}/slack-remote`);

/** RemoteRecheck is a remote turn's reply read again (remote.Recheck): the
    reply as it is now, whether the remote still works or finished, and —
    once settled — whether it was kept in place of the timed-out turn and
    to which asking agent it was forwarded. */
export type RemoteRecheck = {
  text: string;
  busy: boolean;
  done: boolean;
  label?: string;
  replaced?: boolean;
  forwarded_to?: string;
};

/** Reads the session's last remote turn again; posts nothing to the
    remote. A settled reply replaces the timeout and goes to the asker. */
export const recheckRemote = (base: string, id: string, sessionId: string) =>
  apiPostE<RemoteRecheck>(`${base}/api/team/agents/${enc(id)}/remote/recheck?session_id=${enc(sessionId)}`, {});

/** cancelRemoteQueued drops a message still queued behind a remote agent's
    running turn, so it is never sent. */
export const cancelRemoteQueued = (base: string, id: string, sessionId: string, queueId: string) =>
  apiPostE<{ cancelled: boolean }>(`${base}/api/team/agents/${enc(id)}/remote/queue/${enc(queueId)}/cancel?session_id=${enc(sessionId)}`, {});


/** Sent fields overwrite, the rest stay. */
export const updateSlackRemote = (base: string, id: string, body: Partial<SlackRemoteConfig>) =>
  apiPatchE<SlackRemoteInfo>(`${base}/api/team/agents/${enc(id)}/slack-remote`, body);

export const listAgents = (base: string) =>
  apiGetE<{ agents: AgentItem[] | null; captain_id: string }>(`${base}/api/team/agents`);

/** The read-only roster (?ensure=0): never creates the Captain, so a chat
    reading it for its `@` menu cannot trigger Team-app side effects. */
export const listAgentRoster = (base: string) =>
  apiGetE<{ agents: AgentItem[] | null; captain_id: string }>(`${base}/api/team/agents?ensure=0`);

/* Agent create, edit and delete add, rename or remove the agent's own
   project, so each drops the cached project options. */
const dropsProjectOptions = Effect.tap(() => invalidateProjectOptions());

export const createAgent = (base: string, body: AgentWrite) =>
  apiPostE<AgentItem>(`${base}/api/team/agents`, body).pipe(dropsProjectOptions);

/** getAgent is one agent as the Settings drawer edits it: features
    resolved against the owner's connector catalog and old access switches
    migrated. The roster skips that work, so its features are the stored
    switches. */
export const getAgent = (base: string, id: string) =>
  apiGetE<AgentItem>(`${base}/api/team/agents/${enc(id)}`);

export const updateAgent = (base: string, id: string, body: AgentWrite) =>
  apiPatchE<AgentItem>(`${base}/api/team/agents/${enc(id)}`, body).pipe(dropsProjectOptions);

/** makeCaptain moves the Captain role to agent id (one transaction
    server-side); previous_id is the agent that held it, "" if none. */
export const makeCaptain = (base: string, id: string) =>
  apiPostE<{ agent: AgentItem; previous_id: string }>(`${base}/api/team/agents/${enc(id)}/captain`, {});

/** The agent's latest 20 access changes, newest first. */
export const getAccessHistory = (base: string, id: string) =>
  apiGetE<{ items: AccessHistoryItem[] | null }>(`${base}/api/team/agents/${enc(id)}/access-history`);

/** The skills the agent's spawns see: project-local, global, built-in. */
export const getAgentSkills = (base: string, id: string) =>
  apiGetE<AgentSkillsView>(`${base}/api/team/agents/${enc(id)}/skills`);

/** "Move to this agent": copies a global skill into the agent's project
    and hides the global one for it (the global copy stays). */
export const moveAgentSkill = (base: string, id: string, name: string) =>
  apiPostE<AgentSkillsView>(`${base}/api/team/agents/${enc(id)}/skills/move`, { name });

/** chats="delete" takes the agent's own project with it (chats, files,
    memory); "keep" leaves it as an ordinary project in the sidebar. */
export const deleteAgent = (base: string, id: string, chats: "delete" | "keep") =>
  apiDeleteE<unknown>(`${base}/api/team/agents/${enc(id)}?chats=${chats}`).pipe(dropsProjectOptions);

/** The persona half an agent reads from its project (same fields
    teamAgentToItem fills from project meta), for the Settings project
    switch and the wizard's "existing project" pick. */
export type ProjectPersona = {
  name: string; description: string; system_prompt: string; provider: string; model: string;
};

export const getProjectPersona = (base: string, projectId: string) =>
  apiGetE<{ name?: string; description?: string; system_addon?: string; default_provider?: string; default_model?: string }>(
    `${base}/api/projects/${enc(projectId)}`,
  ).pipe(
    Effect.map((r): ProjectPersona => ({
      name: r.name ?? "", description: r.description ?? "", system_prompt: r.system_addon ?? "",
      provider: r.default_provider ?? "", model: r.default_model ?? "",
    })),
  );

export const listAgentConnectors = (base: string) =>
  apiGetE<AgentConnector[] | null>(`${base}/api/team/agents/connectors`);

/** openAgentChat returns the agent's main session (created on first use),
    or a fresh side conversation when fresh=true. */
export const openAgentChat = (base: string, id: string, fresh = false) =>
  apiPostE<{ session_id: string }>(`${base}/api/team/agents/${enc(id)}/chat`, fresh ? { new: true } : {});

/** markAgentRead clears the unread mark: the owner opened the chat. */
export const markAgentRead = (base: string, id: string) =>
  apiPostE<{ status: string; last_read_at: string }>(`${base}/api/team/agents/${enc(id)}/read`, {});

export const listAgentSessions = (base: string, id: string) =>
  apiGetE<AgentSessionItem[] | null>(`${base}/api/team/agents/${enc(id)}/sessions`);

/** listAgentSessionsAll is the Chats drawer's read: the caller's chats and,
    when the agent is shared, everyone else's it is shared with. */
export const listAgentSessionsAll = (base: string, id: string) =>
  apiGetE<AgentSessionsAll>(`${base}/api/team/agents/${enc(id)}/sessions?scope=all`);

/** setAgentMainChat makes sessionId the agent's main chat — where @mentions,
    schedules to "Main chat" and opening the agent land. The old main stays
    as an ordinary chat. */
export const setAgentMainChat = (base: string, id: string, sessionId: string) =>
  apiPostE<{ session_id: string }>(`${base}/api/team/agents/${enc(id)}/main`, { session_id: sessionId });

/** The editable Team settings, one key per entry of the server's
    team.SettingFields. A new setting is added here, to TEAM_SETTING_KEYS,
    and to the tab that shows it (teamSettingsTabs.ts). */
export type TeamSettingValues = {
  /** Team instructions: markdown for every agent in the caller's Team. */
  prompt: string;
  /** "Open Team when I open Agents". */
  open_team: boolean;
  /** "Idle animations": idle avatars fidget now and then. */
  idle_animations: boolean;
  /** Projects on the Team Tickets page, in the order picked. GET lists
      only the ones the caller can open with ticket mode on; [] = none
      picked yet. Not in TEAM_SETTING_KEYS: an array does not diff with
      !==, so the Tickets tab saves it itself. */
  ticket_projects?: string[];
};
export const TEAM_SETTING_KEYS: (keyof TeamSettingValues)[] = ["prompt", "open_team", "idle_animations"];

/** The caller's own Team settings (GET/PUT /api/team/settings): the
    values plus read-only hints for drawing them. */
export type TeamSettings = TeamSettingValues & {
  max_prompt_bytes: number;
  /** Admins only: the page that edits the operator prompt of all users. */
  operator_prompt_href?: string;
};

/** A PUT names any subset; the server refuses unknown keys. */
export type TeamSettingsWrite = Partial<TeamSettingValues>;

export const getTeamSettings = (base: string) => apiGetE<TeamSettings>(`${base}/api/team/settings`);

export const saveTeamSettings = (base: string, body: TeamSettingsWrite) =>
  apiPutE<TeamSettings>(`${base}/api/team/settings`, body);

/* ── Group chats (team_group.go) ─────────────────────────────────── */

export type GroupMember = {
  id: string;
  handle: string;
  name: string;
  avatar: AgentAvatarSpec;
  is_captain: boolean;
  disabled: boolean;
  max_hops: number;
  /** The member's backing chat for this group; absent until it spoke. */
  session_id?: string;
  /** It has a turn running in this group right now. */
  working?: boolean;
};

export type GroupItem = {
  id: string;
  name: string;
  members: GroupMember[];
  default_responder: "captain" | "first";
  /** Handle a message with no @ goes to now. */
  responder: string;
  /** 0 = none; only ever lower than members_max_hops. */
  max_hops_override: number;
  members_max_hops: number;
  /** The cap in force. */
  max_hops: number;
  last_active: string | null;
  last_preview: string;
  /** See AgentItem.last_silent. */
  last_silent?: boolean;
  unread: boolean;
  /** See AgentItem.unread_count. */
  unread_count?: number;
};

export type GroupWrite = Partial<{
  name: string;
  members: string[];
  default_responder: "captain" | "first";
  max_hops_override: number;
}>;

export type GroupTurn = {
  turn_id?: string;
  ts: string;
  role: "user" | "assistant" | "system";
  text: string;
  kind?: string;
  extras?: Record<string, string>;
  is_error?: boolean;
  sender?: { name?: string } | null;
  /** session_id: the member's backing session the turn ran in (via "group"). */
  /** owner_id: whom the agent works for, in a ticket room (several
      people's "captain" share one thread there). */
  speaker?: { agent_id: string; handle?: string; via: string; session_id?: string; owner_id?: string } | null;
};

/** team.Folders as GET/PUT /api/team/folders answer it: the viewer's
    folders in sidebar order, where each agent sits (agent id → folder id),
    and for a shared agent the viewer has not filed, the name of the folder
    its owner keeps it in. */
export type TeamFolder = { id: string; name: string; collapsed?: boolean };
export type TeamFolders = { folders: TeamFolder[]; place: Record<string, string>; inherited?: Record<string, string> };
export const getTeamFolders = (base: string) => apiGetE<TeamFolders>(`${base}/api/team/folders`);
export const saveTeamFolders = (base: string, body: { folders: TeamFolder[]; place: Record<string, string> }) =>
  apiPutE<TeamFolders>(`${base}/api/team/folders`, body);

export const listGroups = (base: string) => apiGetE<{ groups: GroupItem[] | null }>(`${base}/api/team/groups`);
export const createGroup = (base: string, body: GroupWrite) => apiPostE<GroupItem>(`${base}/api/team/groups`, body);
export const updateGroup = (base: string, id: string, body: GroupWrite) =>
  apiPatchE<GroupItem>(`${base}/api/team/groups/${enc(id)}`, body);
export const deleteGroup = (base: string, id: string) =>
  apiDeleteE<{ status: string }>(`${base}/api/team/groups/${enc(id)}`);
export const markGroupRead = (base: string, id: string) =>
  apiPostE<{ status: string }>(`${base}/api/team/groups/${enc(id)}/read`, {});
export const groupConversation = (base: string, id: string) =>
  apiGetE<{ turns: GroupTurn[] | null }>(`${base}/api/sessions/${enc(id)}/conversation?limit=200`);
export const sendToGroup = (base: string, id: string, text: string) =>
  apiPostE<{ status: string }>(`${base}/sessions/${enc(id)}/send`, { text });

/** runApi runs one of the effects above as a promise — the Agents app
    components only ever need the result or the error message. */
export const runApi = <T>(eff: Effect.Effect<T, APIError, HttpClient.HttpClient>): Promise<T> =>
  Effect.runPromise(eff.pipe(Effect.provide(WickClientLayer)));

/** runApiRaw is runApi rejecting with the APIError itself (status + body),
    not Effect's FiberFailure — for callers that read the error body. */
export const runApiRaw = <T>(eff: Effect.Effect<T, APIError, HttpClient.HttpClient>): Promise<T> =>
  runPromiseUnwrapped(eff.pipe(Effect.provide(WickClientLayer)));

/** isWorking reads a session status as "the agent is busy right now". */
export const isWorking = (status: string | undefined) => status === "running" || status === "queued";

/** Sends text into a chat as the user (the "Create skill from this chat"
    button posts its instruction to the agent's main chat). */
export const sendToChat = (base: string, sessionID: string, text: string) =>
  apiPostE<{ status: string }>(`${base}/sessions/${enc(sessionID)}/send`, { text });

/** team.SuggestedPrompt: the chip's title and what clicking it sends. */
export type SuggestedPrompt = { title: string; message: string };

/* Connections › Slack (api_team_slack.go). Secrets never come back: the
   server answers whether each one is set, nothing more. */
export type SlackSecretKey = "bot_token" | "app_token" | "signing_secret" | "app_config_token" | "app_refresh_token" | "client_secret";
export type AgentSlackStatus = {
  connected: boolean;
  online: boolean;
  mode: "socket" | "http";
  bot_id?: string;
  bot_name?: string;
  team_name?: string;
  dm_main_chat: boolean;
  app_id?: string;
  secrets: Partial<Record<SlackSecretKey, boolean>>;
  disabled: boolean;
  /* Rotating = an xoxe.xapp- app token wick refreshes itself; times are RFC 3339. */
  rotating?: boolean;
  client_id?: string;
  app_token_expires_at?: string;
  last_refresh?: string;
  last_error?: string;
};
export type AgentSlackConnect = Partial<{
  mode: "socket" | "http";
  bot_token: string;
  app_token: string;
  signing_secret: string;
  app_config_token: string;
  app_id: string;
  dm_main_chat: boolean;
  app_refresh_token: string;
  client_id: string;
  client_secret: string;
  /* Stored secrets to drop (a blank field keeps them). */
  clear: SlackSecretKey[];
  /* Switch off the Channels-page instance running this bot (owner/admin). */
  take_over: boolean;
}>;
export type SlackMatrixItem = { name: string; status: SlackMatrixStatus; hint?: string };
export type SlackMatrixStatus = "ok" | "warn" | "error" | "off" | "pending";
export type SlackMatrixRow = {
  key: string; label: string; need: string; status: SlackMatrixStatus;
  /** Where the event verdicts come from. */
  events_from?: "manifest" | "received";
  scopes: SlackMatrixItem[]; events: SlackMatrixItem[];
};
export type SlackHealthCheck = { name: string; ok: boolean; error?: string; detail?: string };
export type AgentSlackHealth = { checks: SlackHealthCheck[] | null; matrix: SlackMatrixRow[] | null };

export const getAgentSlack = (base: string, id: string) =>
  apiGetE<AgentSlackStatus>(`${base}/api/team/agents/${enc(id)}/slack`);
export const connectAgentSlack = (base: string, id: string, body: AgentSlackConnect) =>
  apiPutE<AgentSlackStatus>(`${base}/api/team/agents/${enc(id)}/slack`, body);
export const updateAgentSlack = (base: string, id: string, body: AgentSlackConnect) =>
  apiPatchE<AgentSlackStatus>(`${base}/api/team/agents/${enc(id)}/slack`, body);
export const disconnectAgentSlack = (base: string, id: string) =>
  apiDeleteE<unknown>(`${base}/api/team/agents/${enc(id)}/slack`);
export const getAgentSlackHealth = (base: string, id: string) =>
  apiGetE<AgentSlackHealth>(`${base}/api/team/agents/${enc(id)}/slack/health`);
export const getAgentSlackManifest = (base: string, id: string) =>
  apiGetE<{ manifest: unknown; create_url: string }>(`${base}/api/team/agents/${enc(id)}/slack/manifest`);

/** One row of an agent's Scheduled drawer (GET /api/team/agents/{id}/scheduled). */
export type AgentSchedule = {
  id: string;
  title: string;
  message: string;
  kind: "once" | "recurring";
  status: string;
  paused?: boolean;
  held_by_agent?: boolean;
  interval_ms?: number;
  cron?: string;
  cron_timezone?: string;
  next_run_at?: string;
  last_run_at?: string;
  last_error?: string;
  run_count: number;
  destination: "main" | "telegram" | "slack" | "chat" | "new_chat";
  session_id: string;
  /** The Telegram chat a "telegram" destination posts into. */
  telegram_session?: string;
  /** The Slack channel a "slack" destination's thread is in. */
  slack_channel?: string;
};
/** A chat of the agent's Telegram bot a schedule can post into. */
export type AgentTelegramChat = { session_id: string; title: string };
/** A Slack channel the agent's threads already live in (or, Instant, is bound to). */
export type AgentSlackChannel = { id: string };
export type AgentScheduledList = {
  items: AgentSchedule[];
  feature_on: boolean;
  agent_disabled: boolean;
  server_timezone: string;
  main_session_id: string;
  slack_online: boolean;
  /** The Telegram destination exists only while the bot is connected. */
  telegram_connected?: boolean;
  telegram_chats?: AgentTelegramChat[];
  /** The Slack destination exists only while the agent's Slack connection
      (its own app, or Instant on the shared app) can post. */
  slack_ready?: boolean;
  slack_mode?: "custom" | "instant" | "";
  slack_channels?: AgentSlackChannel[];
};
/** Create/edit body: exactly one of run_at / every / cron. */
export type AgentScheduleWrite = {
  message?: string;
  run_at?: string;
  every?: string;
  cron?: string;
  destination?: "main" | "telegram" | "slack";
  telegram_session?: string;
  slack_channel?: string;
};
/** One fire of a schedule (GET …/scheduled/{sid}/runs), newest first. */
export type AgentScheduleRun = {
  at: string;
  session_id: string;
  turn_id: string;
  status: "ok" | "failed" | "running";
  error?: string;
};
export type AgentScheduleRuns = { items: AgentScheduleRun[]; last_error?: string };

export const getAgentScheduled = (base: string, id: string) =>
  apiGetE<AgentScheduledList>(`${base}/api/team/agents/${enc(id)}/scheduled`);
export const createAgentSchedule = (base: string, id: string, body: AgentScheduleWrite) =>
  apiPostE<AgentSchedule>(`${base}/api/team/agents/${enc(id)}/scheduled`, body);
export const updateAgentSchedule = (base: string, id: string, sid: string, body: AgentScheduleWrite) =>
  apiPatchE<AgentSchedule>(`${base}/api/team/agents/${enc(id)}/scheduled/${enc(sid)}`, body);
export const deleteAgentSchedule = (base: string, id: string, sid: string) =>
  apiDeleteE<unknown>(`${base}/api/team/agents/${enc(id)}/scheduled/${enc(sid)}`);
export const getAgentScheduleRuns = (base: string, id: string, sid: string) =>
  apiGetE<AgentScheduleRuns>(`${base}/api/team/agents/${enc(id)}/scheduled/${enc(sid)}/runs`);
export const agentScheduleAction = (base: string, id: string, sid: string, action: "pause" | "resume" | "run") =>
  apiPostE<AgentSchedule>(`${base}/api/team/agents/${enc(id)}/scheduled/${enc(sid)}/${action}`, {});

/** Settings › Session (GET/PATCH /api/team/agents/{id}/session). */
export type AgentSessionPolicy = {
  compact: "auto" | "idle";
  idle_hours: number;
  summarise_threads: boolean;
  main_session_id: string;
  slack_dm_main_chat: boolean;
  slack_connected: boolean;
};
export const getAgentSession = (base: string, id: string) =>
  apiGetE<AgentSessionPolicy>(`${base}/api/team/agents/${enc(id)}/session`);
export const updateAgentSession = (base: string, id: string, body: Partial<Pick<AgentSessionPolicy, "compact" | "idle_hours" | "summarise_threads">>) =>
  apiPatchE<AgentSessionPolicy>(`${base}/api/team/agents/${enc(id)}/session`, body);
export const compactAgentMain = (base: string, id: string) =>
  apiPostE<{ status: string; session_id: string }>(`${base}/api/team/agents/${enc(id)}/compact`, {});

/* ── Sharing (chat only) ─────────────────────────────────────────────── */

/** history_visible: "Recipients can view chat history" for this share —
    the stored choice, else the agent type's default (history_default). */
export type AgentShare = { user_id: string; name: string; created_at: string; history_visible?: boolean };
/** remote_kind: "slack" | "a2a" | "plugin" for a remote agent, "" built-in. */
export type AgentShares = {
  shares: AgentShare[];
  shareable: boolean;
  reason: string;
  history_default?: boolean;
  remote_kind?: string;
};
export type ShareUser = { id: string; name: string };

export const listAgentShares = (base: string, id: string) =>
  apiGetE<AgentShares>(`${base}/api/team/agents/${enc(id)}/shares`);

export const addAgentShare = (base: string, id: string, userId: string) =>
  apiPostE<{ status: string }>(`${base}/api/team/agents/${enc(id)}/shares`, { user_id: userId });

/** setShareHistory flips "Recipients can view chat history" for one share. */
export const setShareHistory = (base: string, id: string, userId: string, visible: boolean) =>
  apiPatchE<{ status: string; history_visible: boolean }>(`${base}/api/team/agents/${enc(id)}/shares/${enc(userId)}`, {
    history_visible: visible,
  });

export const removeAgentShare = (base: string, id: string, userId: string) =>
  apiDeleteE<{ status: string }>(`${base}/api/team/agents/${enc(id)}/shares/${enc(userId)}`);

/** listShareUsers is who an agent may be shared with: approved wick users,
    the caller aside; ids and names only. */
export const listShareUsers = (base: string) =>
  apiGetE<{ users: ShareUser[] }>(`${base}/api/team/share-users`);

/* ── Plugin remote agents (service plugins with remote_source) ── */

/** One per-agent config field a plugin declares (RemoteConfigs). A secret's
    value is never sent back: "" or the mask, with has_value telling it is set. */
export type PluginRemoteField = {
  key: string;
  value: string;
  type?: string;
  options?: string;
  description?: string;
  is_secret: boolean;
  has_value: boolean;
  required: boolean;
};
export type PluginSource = {
  key: string;
  name: string;
  description?: string;
  version: string;
  state: string;
  remote_configs?: PluginRemoteField[];
};
export type PluginRemoteInfo = { plugin_key: string; configs: PluginRemoteField[] };

export type PluginRemoteCreate = {
  plugin_key: string;
  name?: string;
  handle?: string;
  tagline?: string;
  config?: Record<string, string>;
};

export const listPluginSources = (base: string) => apiGetE<PluginSource[]>(`${base}/api/team/plugin-sources`);

export const createPluginRemote = (base: string, body: PluginRemoteCreate) =>
  apiPostE<AgentItem>(`${base}/api/team/plugin-remote`, body);

export const getPluginRemote = (base: string, id: string) =>
  apiGetE<PluginRemoteInfo>(`${base}/api/team/agents/${enc(id)}/plugin-remote`);

/** An empty or masked secret keeps the stored one. */
export const updatePluginRemote = (base: string, id: string, config: Record<string, string>) =>
  apiPatchE<PluginRemoteInfo>(`${base}/api/team/agents/${enc(id)}/plugin-remote`, { config });

/** SessionField is a value a plugin remote agent's new chat takes before
    its first message (e.g. a repository and a branch). The plugin declares
    them; wick only renders them. */
export type SessionField = { key: string; label: string; placeholder?: string; default?: string; required?: boolean };

/** The session's answers, and whether they are locked because the remote
    session already exists. Without a session_id: a draft's fields only. */
export type SessionOptions = { fields: SessionField[]; values: Record<string, string>; locked: boolean };

export const getSessionOptions = (base: string, id: string, sessionId?: string) =>
  apiGetE<SessionOptions>(
    `${base}/api/team/agents/${enc(id)}/plugin-remote/session-options${sessionId ? `?session_id=${enc(sessionId)}` : ""}`,
  );

/** Empty values mean the field's default. Refused (409) once the remote
    session exists. */
export const putSessionOptions = (base: string, id: string, sessionId: string, options: Record<string, string>) =>
  apiPutE<SessionOptions>(`${base}/api/team/agents/${enc(id)}/plugin-remote/session-options?session_id=${enc(sessionId)}`, { options });

/** uploadAvatarImage sends a picture (base64 in JSON, like every other
    write) for the server to check, re-encode and store; the avatar uses
    it once an "image" avatar is saved. */
export const uploadAvatarImage = (base: string, id: string, data: string) =>
  apiPostE<{ v: string; aspect: number; width: number; height: number }>(`${base}/api/team/agents/${enc(id)}/avatar/image`, { data });

/* ── Access & roles: effective preview and lend trail ── */

/** One connector as a caller gets it through an agent, computed by the
    server with the same scope and lend rules a run uses. */
export type EffectiveRow = {
  connector_id: string;
  label: string;
  key: string;
  level: "all" | "read" | "pick" | "off";
  ops: string[];
  runs_as: "self" | "owner" | "none";
  lent: boolean;
  account?: string;
  account_owner?: string;
  account_status?: "" | "connected" | "other_user" | "missing";
};

export const getAccessEffective = (base: string, id: string, as: "owner" | "user" | "guest", userId = "") =>
  apiGetE<{ as: string; user_id: string; role?: string; items: EffectiveRow[] | null }>(
    `${base}/api/team/agents/${enc(id)}/access/effective?as=${enc(as)}${userId ? `&user_id=${enc(userId)}` : ""}`,
  );

/** One run that went out on a lend: who asked, on whose behalf. */
export type AccessTrailItem = {
  run_id: string;
  connector_id: string;
  connector_label: string;
  operation: string;
  status: string;
  caller_id: string;
  caller_name: string;
  on_behalf_of_id: string;
  on_behalf_of_name: string;
  session_id: string;
  at: string;
};

export const getAccessTrail = (base: string, id: string, limit = 20) =>
  apiGetE<{ items: AccessTrailItem[] | null }>(`${base}/api/team/agents/${enc(id)}/access/trail?limit=${limit}`);

/* ── By role access (RBAC): the role document ── */

/** A lend level: a plain level, or picked ops. */
export type RBACLevel = "off" | "read" | "all" | { level: "pick"; ops: string[] };

/** A rule: a wick user by id, anyone the agent is shared with, or anyone
    carrying a wick tag (value = tag id). First match wins. */
export type RBACRule = { match: "user" | "shared" | "tag"; value?: string; role: string };

export type RBACDoc = {
  roles: Record<string, { rank: number; lend: "off" | "read" | "all"; write_needs_approval?: boolean }>;
  rules: RBACRule[];
  lend: Record<string, Record<string, RBACLevel>>;
  /** Native tools each role may use; a role not listed keeps them all,
      except guest, which by default loses Bash, Edit and Write. */
  tools?: Record<string, string[]>;
};

export type RBACRevision = { rev: number; doc: RBACDoc; updated_by: string; reason: string; at: string };

/** putRBAC saves an edited role document as a new revision (owner only).
    base_rev is the rev it was read at: a stale one answers 409. */
export const putRBAC = (base: string, id: string, doc: RBACDoc, baseRev: number, reason: string) =>
  apiPutE<{ rev: number }>(`${base}/api/team/agents/${enc(id)}/rbac`, { doc, base_rev: baseRev, reason });

/** RoleTag is a wick tag a tag rule can name. */
export type RoleTag = { id: string; name: string };

/** listRoleTags lists the wick tags for the roles editor. */
export const listRoleTags = (base: string) => apiGetE<{ tags: RoleTag[] | null }>(`${base}/api/team/role-tags`);

/** getRBAC reads an agent's role document (owner only). */
export const getRBAC = (base: string, id: string) =>
  apiGetE<{ enabled: boolean; rev: number; doc: RBACDoc; history: RBACRevision[] | null }>(`${base}/api/team/agents/${enc(id)}/rbac`);
