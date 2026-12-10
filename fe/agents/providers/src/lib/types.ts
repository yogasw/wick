export interface ProviderCapDTO {
  Used: number;
  Max: number;
  Unlimited: boolean;
}

export interface LiveProcessDTO {
  SessionID: string;
  AgentName: string;
  PID: number;
  Lifecycle: string;
  Substate: string;
}

export interface HookCapabilityDTO {
  Supported: boolean;
  Verified: boolean;
  ProbedAt: string;
  Error: string;
  Scope: string;
}

export interface ProviderInstanceDTO {
  Type: string;
  Name: string;
  Binary: string;
  Disabled: boolean;
  MaxConcurrent: number;
  SendMode: string;
  /* IdleCompact is the enabled compact-when-idle policy; null when off. */
  IdleCompact?: IdleCompactDTO | null;
  /* Failover summarizes the failover chain; null when never saved. */
  Failover?: FailoverSummaryDTO | null;
  /* Health is the account's recorded failure; null while healthy. */
  Health?: ProviderHealthDTO | null;
}

export interface FailoverSummaryDTO {
  Enabled: boolean;
  /* Targets are the chain's "type/name" tags, in order. */
  Targets: string[];
}

export interface ProviderHealthDTO {
  /* Kind is limit, auth or unavailable. */
  Kind: string;
  /* RFC 3339; Until is "" when the vendor named no reset time. */
  Since: string;
  Until: string;
  Reason: string;
  /* Retrying: a broken login inside an open retry window (auth only). */
  Retrying?: boolean;
}

export interface IdleCompactDTO {
  Seconds: number;
  Trigger: string;
  /* Threshold is a percentage or a token count, by Trigger. */
  Threshold: number;
  /* Scope is skip, whitelist or all; Match is its pattern lines. */
  Scope: string;
  Match: string[];
}

export interface ProviderStatusDTO {
  Instance: ProviderInstanceDTO;
  Path: string;
  PathFound: boolean;
  /* Where Path came from: "managed" (wick-managed version), "registry"
     (manual Binary path), "path", "scan", "miss". */
  Source?: string;
  Version: string;
  VersionErr: string;
  Probing: boolean;
  Hooks: Record<string, HookCapabilityDTO>;
  Cap: ProviderCapDTO;
  HookEnabled: Record<string, boolean>;
  /* CanManage: may this caller reconnect the instance and force a usage
     re-check? Admins always; everyone else by manage tag. Never implies
     permission to edit configuration. */
  CanManage: boolean;
}

export interface SpawnLogFileDTO {
  Path: string;
  ProviderType: string;
  ProviderName: string;
  SessionID: string;
  StartedAt: string;
  PID: number;
  Origin: string;
  FirstUserMessage: string;
  Binary: string;
  ExitReason: string;
  ReasonDetail: string;
  ExitCode: number;
  StderrTail: string;
}

/** Paged Recent Spawns result from GET /api/providers/spawns. */
export interface SpawnsList {
  Spawns: SpawnLogFileDTO[];
  Page: number;
  HasNext: boolean;
  Total: number;
}

/** One session row in the per-session Recent Spawns list. */
export interface SessionSummary {
  SessionID: string;
  ProviderType: string;
  ProviderName: string;
  SpawnCount: number;
  LastStatus: string;
  LastStarted: string;
  FirstMessage: string;
  Origin: string;
}

export interface SessionsList {
  Sessions: SessionSummary[];
  Page: number;
  HasNext: boolean;
  Total: number;
}

/** Every spawn of one session (session detail page). */
export interface SessionSpawns {
  SessionID: string;
  ProviderType: string;
  ProviderName: string;
  Spawns: SpawnLogFileDTO[];
}

/** Tail of one runtime log file (log viewer). */
export interface LogTail {
  Name: string;
  Path: string;
  Size: number;
  Content: string;
  Truncated: boolean;
  Modified: string;
}

export interface SpawnEvent {
  Type: string;
  At: string;
  ProviderType: string;
  ProviderName: string;
  AgentName: string;
  Workspace: string;
  ResumeID: string;
  Binary: string;
  Args: string[];
  Env: string[];
  PID: number;
  Origin: string;
  FirstUserMessage: string;
  ExitReason: string;
  ReasonDetail: string;
  ExitCode: number;
  StderrTail: string;
  DurationMs: number;
  Error: string;
  Message: string;
}

export interface LogRef {
  Prefix: string;
  Path: string;
}

export interface SpawnWindow {
  Start: string;
  End: string;
  DurationMs: number;
  Running: boolean;
  /** Died without an exit event (crash / OS-kill); End is approximate. */
  Unclean: boolean;
}

export interface SpawnLogsDTO {
  /** Full path to the spawn's own jsonl (event timeline incl. crash stderr). */
  SpawnPath: string;
  /** Absolute logs dir, for display. */
  LogsDir: string;
  /** Process logs (app/server/worker/mcp/gate/daemon) from the spawn day(s). */
  Components: LogRef[];
  /** The spawn's start→end window, to scan the process logs. */
  Window: SpawnWindow;
  /** Total .log files in the logs dir (any date); 0 = no process logs
      written at all (dev/console mode). Lets the UI explain an empty list. */
  LogsPresent: number;
}

export interface SpawnDetailResponse {
  File: SpawnLogFileDTO;
  Events: SpawnEvent[];
  SessionDeleted: boolean;
  /** Masked reproduce commands keyed "<shell>-<h|i>-<full|short>-<res|new>". */
  Repro: Record<string, string>;
  /** True when the spawn had a resume id — the Keep/Fresh toggle is meaningful. */
  HasResume: boolean;
  /** True when this provider takes the prompt on stdin (claude/gemini), so the
      Prompt control is meaningful. False for codex: its argv already ends with
      the message. */
  PromptSupported: boolean;
  /** The message wick sent on this spawn, read from conversation.jsonl — the
      "Wick" option of Prompt. */
  WickPrompt: string;
  Logs: SpawnLogsDTO;
}

export interface MCPClientDTO {
  ID: string;
  Label: string;
  Detected: boolean;
  Installed: boolean;
  Blocklisted: boolean;
  ConfigPath: string;
}

export interface MCPStatusDTO {
  AppName: string;
  Clients: MCPClientDTO[];
}

export interface GateStatusDTO {
  Enabled: boolean;
  Binary: string;
  Source?: string;
  Reason: string;
  Note: string;
  PermissionMode: string;
  BypassLocked: boolean;
}

export interface ProvidersListResponse {
  /* IsAdmin decides which chrome renders at all. Provider configuration
     is admin-only however the access tags are set, so a non-admin gets
     the read-only page rather than buttons that come back 403. */
  IsAdmin: boolean;
  /* CanCreate: admin or the provider_create_tag whitelist. CanHostConfig:
     the create form may set the binary (older field). CreatePerms: the
     owner permissions the create form follows, per field — all for an
     admin, the defaults for a whitelisted creator. */
  CanCreate: boolean;
  CanHostConfig: boolean;
  CreatePerms: OwnerPerms;
  Providers: ProviderStatusDTO[];
  Gate: GateStatusDTO;
  MCPClients: MCPStatusDTO;
  AutoRescan: boolean;
  PoolActive: number;
  PoolQueueLen: number;
  PoolMax: number;
  LiveProcesses: LiveProcessDTO[];
  SupportedKeys: string[];
}

export interface ConfigFieldDTO {
  Key: string;
  Value: string;
  Type: string;
  Options: string;
  IsSecret: boolean;
  Description: string;
  Required: boolean;
}

export interface StorageFileDTO {
  id: number;
  provider_type: string;
  instance_name: string;
  rel_path: string;
  name: string;
  is_dir: boolean;
  size: number;
  synced_at: string;
  retention_days: number;
}

export interface StorageResponse {
  files: StorageFileDTO[];
  filter_provider: string;
  filter_instance: string;
  provider_types: string[];
}

/* OwnerPerms maps an owner permission name (configure, binary, env, …)
   to whether the instance's owner may do it. */
export type OwnerPerms = Record<string, boolean>;

export interface ProviderCaps {
  Configure: boolean;
  Models: boolean;
  Env: boolean;
  ExtraArgs: boolean;
  Binary: boolean;
  ExtraMCPServers: boolean;
  ExternalSkills: boolean;
  Sandbox: boolean;
  AIRouterRawConfig: boolean;
  BorrowLogin: boolean;
  Rename: boolean;
  Delete: boolean;
  AIRouter: boolean;
  StorageSync: boolean;
  Rescan: boolean;
  ViewSessions: boolean;
  Failover: boolean;
}

export interface ProviderDetailResponse {
  /* ReadOnly: the caller may look at this instance but not edit it.
     CanManage is separate — reconnecting is not editing. SecretsHidden
     says the resolved-config previews were withheld because they carry
     live tokens. */
  ReadOnly: boolean;
  CanManage: boolean;
  SecretsHidden: boolean;
  /* IsAdmin: admin-only parts (terminal, hooks, gate, opening a session)
     render only for an admin. Can: what the caller may do beyond viewing —
     everything for an admin, the ticked owner permissions for its owner. */
  IsAdmin: boolean;
  /* HasTerminal: the backend registered a web terminal for this type
     (terminal.Supported); the Terminal section shows from it, admin-only. */
  HasTerminal: boolean;
  Can: ProviderCaps;
  /* OwnerPerms: the instance's effective owner permissions, sent to admins
     only (the Owner permissions card). Empty for everyone else. */
  OwnerPerms: OwnerPerms;
  Instance: ProviderInstanceDTO;
  Path: string;
  PathFound: boolean;
  /* Where Path came from: "managed" (wick-managed version), "registry"
     (manual Binary path), "path", "scan", "miss". */
  Source?: string;
  Version: string;
  VersionErr: string;
  Probing: boolean;
  Hooks: Record<string, HookCapabilityDTO>;
  HookEnabled: Record<string, boolean>;
  Gate: GateStatusDTO;
  GlobalMax: number;
  ActiveCount: number;
  ActivePIDs: LiveProcessDTO[];
  ConfigFields: ConfigFieldDTO[];
  DefaultModels: { id: string; desc: string }[];
  AIRouter: AIRouterDetailDTO;
}

export interface AIRouterDetailDTO {
  Supported: boolean;
  Enabled: boolean;
  Provider: string;
  Routers: { ID: string; Name: string }[];
  Models: Record<string, string>;
  KeySet: boolean;
  RawConfig: string;
  Preview: string;
}

/* AccountDetail is one extra account fact a provider knows (seat tier,
   extra usage, ...). Rows without a value are dropped at the edge, so
   whatever a provider does not know is simply not shown. short rows are
   also shown next to the email on provider cards. */
export interface AccountDetail {
  label: string;
  value: string;
  hint?: string;
  short?: boolean;
}

/* ProviderConnection is one instance's account + usage, from
   GET /api/providers/connections. Keyed by {type, name} so the list can
   join it onto cards it already rendered. */
export interface ProviderConnection {
  type: string;
  name: string;
  connected: boolean;
  /* accountUnknown: the login could not be read this time (the CLI probe
     failed or timed out). Not a logout — shown as "checking". */
  accountUnknown: boolean;
  email: string;
  plan: string;
  org: string;
  authMethod: string;
  details?: AccountDetail[];
  /* usageSupported is false for provider types with no usage API
     (codex/gemini today) — distinct from a fetch that failed. */
  usageSupported: boolean;
  usageErr: string;
  /* usagePending is true while the first reading for this account is
     still being fetched. The probe is paced to stay under the
     endpoint's rate limit, so a cold page shows this before numbers. */
  usagePending: boolean;
  /* usageChecking is true while a probe for this account is in flight,
     so the card can show it is working instead of looking frozen. */
  usageChecking: boolean;
  /* Provenance of the reading: when it was taken (RFC3339), its age in
     seconds, and how long until the next probe is allowed. Readings are
     cached per account, so the card shows how old the numbers are. */
  usageFetchedAt: string;
  usageAgeS: number;
  usageNextS: number;
  /* usageLastErr is the latest probe's failure while `windows` still
     holds an OLDER reading — the card labels those numbers cached.
     Empty when the latest probe succeeded. usageRateLimited marks it a
     429; usageFails counts the consecutive failures behind it. */
  usageLastErr?: string;
  usageRateLimited?: boolean;
  usageFails?: number;
  windows: { key: string; utilization: number; resetsAt: string }[];
  /* Saved rate-limit resets (shared model, see @wick-fe/common-ui);
     null when the type reports none or the read failed. */
  savedResets?: import("@wick-fe/common-ui/usage").SavedResets | null;
}
