import type {
  AccountDetail,
  ProvidersListResponse,
  ProviderDetailResponse,
  StorageResponse,
  StorageFileDTO,
  ProviderStatusDTO,
  ProviderInstanceDTO,
  ProviderCapDTO,
  HookCapabilityDTO,
  SpawnLogFileDTO,
  SpawnEvent,
  SpawnDetailResponse,
  MCPClientDTO,
  MCPStatusDTO,
  GateStatusDTO,
  LiveProcessDTO,
  ConfigFieldDTO,
  ProviderConnection,
} from "./types.js";
import type { ModelCaps, ComposerModelOption, EffortInfo } from "@wick-fe/common-ui";
import type { ProviderListItem } from "@wick-fe/common-api";
import { parseSavedResets, type WireSavedResets } from "@wick-fe/common-ui/usage";

interface WireProviderInstance {
  type: string;
  name: string;
  binary: string;
  disabled: boolean;
  max_concurrent: number;
  send_mode: string;
  idle_compact?: { seconds: number; trigger: string; threshold: number; scope?: string; match?: string[] } | null;
  failover?: { enabled?: boolean; targets?: string[] | null } | null;
  health?: { kind: string; since?: string; until?: string; reason?: string; retrying?: boolean } | null;
}

interface WireProviderCap {
  used: number;
  max: number;
  unlimited: boolean;
}

interface WireHookCapability {
  supported: boolean;
  verified: boolean;
  probed_at?: string;
  error?: string;
  scope?: string;
}

interface WireProviderStatus {
  can_manage?: boolean;
  instance: WireProviderInstance;
  path: string;
  path_found: boolean;
  source?: string;
  version: string;
  version_err?: string;
  probing: boolean;
  hooks: Record<string, WireHookCapability> | null;
  cap: WireProviderCap;
  hook_enabled: Record<string, boolean> | null;
}

interface WireSpawnLogFile {
  path: string;
  provider_type: string;
  provider_name: string;
  session_id: string;
  started_at: string;
  pid?: number;
  origin?: string;
  first_user_message?: string;
  binary?: string;
  exit_reason?: string;
  reason_detail?: string;
  exit_code?: number;
  stderr_tail?: string;
}

interface WireSpawnEvent {
  type: string;
  at: string;
  provider_type?: string;
  provider_name?: string;
  agent_name?: string;
  workspace?: string;
  resume_id?: string;
  binary?: string;
  args?: string[];
  env?: string[];
  pid?: number;
  origin?: string;
  first_user_message?: string;
  exit_reason?: string;
  reason_detail?: string;
  exit_code?: number;
  stderr_tail?: string;
  duration_ms?: number;
  error?: string;
  message?: string;
}

interface WireLogRef {
  prefix?: string;
  path?: string;
}

interface WireSpawnWindow {
  start?: string;
  end?: string;
  duration_ms?: number;
  running?: boolean;
  unclean?: boolean;
}

interface WireSpawnLogs {
  spawn_path?: string;
  logs_dir?: string;
  components?: WireLogRef[] | null;
  window?: WireSpawnWindow;
  logs_present?: number;
}

interface WireSpawnDetailResponse {
  file: WireSpawnLogFile;
  events: WireSpawnEvent[] | null;
  session_deleted: boolean;
  repro: Record<string, string> | null;
  has_resume: boolean;
  prompt_supported?: boolean;
  wick_prompt?: string;
  logs?: WireSpawnLogs;
}

interface WireMCPClient {
  id: string;
  label: string;
  detected: boolean;
  installed: boolean;
  blocklisted: boolean;
  config_path: string;
}

interface WireMCPStatus {
  app_name: string;
  clients: WireMCPClient[] | null;
}

interface WireGateStatus {
  enabled: boolean;
  binary: string;
  source: string;
  reason?: string;
  note: string;
  permission_mode: string;
  bypass_locked: boolean;
}

interface WireLiveProcess {
  session_id: string;
  agent_name: string;
  pid: number;
  lifecycle: string;
  substate: string;
}

interface WireConfigField {
  key: string;
  value: string;
  type: string;
  options?: string;
  is_secret: boolean;
  description?: string;
  required: boolean;
}

interface WireProvidersListResponse {
  is_admin?: boolean;
  can_create?: boolean;
  can_host_config?: boolean;
  create_perms?: Record<string, boolean> | null;
  providers: WireProviderStatus[] | null;
  gate: WireGateStatus | null;
  mcp: WireMCPStatus | null;
  auto_rescan: boolean;
  pool_active: number;
  pool_queue_len: number;
  pool_max: number;
  live_processes: WireLiveProcess[] | null;
  supported_keys: string[] | null;
}

interface WireProviderCaps {
  configure?: boolean;
  models?: boolean;
  env?: boolean;
  extra_args?: boolean;
  binary?: boolean;
  extra_mcp_servers?: boolean;
  external_skills?: boolean;
  sandbox?: boolean;
  airouter_raw_config?: boolean;
  borrow_login?: boolean;
  rename?: boolean;
  delete?: boolean;
  airouter?: boolean;
  storage_sync?: boolean;
  rescan?: boolean;
  view_sessions?: boolean;
  failover?: boolean;
}

interface WireProviderDetailResponse {
  read_only?: boolean;
  can_manage?: boolean;
  secrets_hidden?: boolean;
  is_admin?: boolean;
  has_terminal?: boolean;
  can?: WireProviderCaps;
  owner_perms?: Record<string, boolean> | null;
  instance: WireProviderInstance;
  path: string;
  path_found: boolean;
  source?: string;
  version: string;
  version_err?: string;
  probing: boolean;
  hooks: Record<string, WireHookCapability> | null;
  hook_enabled: Record<string, boolean> | null;
  gate: WireGateStatus | null;
  global_max: number;
  active_count: number;
  active_pids: WireLiveProcess[] | null;
  config_fields: WireConfigField[] | null;
  default_models?: { id: string; desc?: string }[] | null;
  airouter?: {
    supported?: boolean;
    enabled?: boolean;
    provider?: string;
    routers?: { id: string; name: string }[] | null;
    models?: Record<string, string> | null;
    key_set?: boolean;
    raw_config?: string;
    preview?: string;
  } | null;
}

class ApiError extends Error {
  constructor(public readonly status: number, message: string) {
    super(message);
  }
}

function getBase(): string {
  return document.getElementById("app")?.dataset.base ?? "";
}

/* get/post/del are shared with sibling api modules (logintty.ts) — one
   fetch wrapper for the whole SPA, per the dedup rule. */
export async function get<T>(path: string): Promise<T> {
  const resp = await fetch(path, {
    credentials: "same-origin",
    headers: { "Accept": "application/json" },
  });
  if (!resp.ok) {
    if (resp.status === 428 && resp.headers.get("X-Wick-Sensitive-Passkey")) {
      const gate = resp.headers.get("X-Wick-Sensitive-Passkey");
      window.location.assign("/auth/passkey/verify?gate=" + encodeURIComponent(gate!) + "&next=" + encodeURIComponent(window.location.pathname + window.location.search));
    }
    const body = await resp.text().catch(() => "");
    throw new ApiError(resp.status, body || `HTTP ${resp.status}`);
  }
  return resp.json() as Promise<T>;
}

export async function post<T>(path: string, body?: unknown): Promise<T> {
  const init: RequestInit = { method: "POST", redirect: "follow" };
  if (body !== undefined) {
    init.headers = { "Content-Type": "application/json", "Accept": "application/json" };
    init.body = JSON.stringify(body);
  } else {
    init.headers = { "Accept": "application/json" };
  }
  const resp = await fetch(path, init);
  if (resp.type === "opaqueredirect" || resp.status === 303) return undefined as unknown as T;
  if (!resp.ok) {
    if (resp.status === 428 && resp.headers.get("X-Wick-Sensitive-Passkey")) {
      const gate = resp.headers.get("X-Wick-Sensitive-Passkey");
      window.location.assign("/auth/passkey/verify?gate=" + encodeURIComponent(gate!) + "&next=" + encodeURIComponent(window.location.pathname + window.location.search));
    }
    const text = await resp.text().catch(() => "");
    throw new ApiError(resp.status, text || `HTTP ${resp.status}`);
  }
  const ct = resp.headers.get("content-type") ?? "";
  if (ct.includes("application/json")) return resp.json() as Promise<T>;
  return undefined as unknown as T;
}

async function del<T>(path: string): Promise<T> {
  const resp = await fetch(path, {
    method: "DELETE",
    credentials: "same-origin",
    headers: { "Accept": "application/json" },
  });
  if (!resp.ok) {
    const text = await resp.text().catch(() => "");
    throw new ApiError(resp.status, text || `HTTP ${resp.status}`);
  }
  const ct = resp.headers.get("content-type") ?? "";
  if (ct.includes("application/json")) return resp.json() as Promise<T>;
  return undefined as unknown as T;
}

function mapInstance(w: WireProviderInstance): ProviderInstanceDTO {
  return {
    Type: w.type ?? "",
    Name: w.name ?? "",
    Binary: w.binary ?? "",
    Disabled: w.disabled ?? false,
    MaxConcurrent: w.max_concurrent ?? 0,
    SendMode: w.send_mode ?? "",
    IdleCompact: w.idle_compact
      ? { Seconds: w.idle_compact.seconds ?? 0, Trigger: w.idle_compact.trigger ?? "", Threshold: w.idle_compact.threshold ?? 0, Scope: w.idle_compact.scope ?? "skip", Match: w.idle_compact.match ?? [] }
      : null,
    Failover: w.failover ? { Enabled: w.failover.enabled ?? false, Targets: w.failover.targets ?? [] } : null,
    Health: w.health
      ? { Kind: w.health.kind ?? "", Since: w.health.since ?? "", Until: w.health.until ?? "", Reason: w.health.reason ?? "", Retrying: w.health.retrying ?? false }
      : null,
  };
}

function mapCap(w: WireProviderCap | undefined): ProviderCapDTO {
  return {
    Used: w?.used ?? 0,
    Max: w?.max ?? 0,
    Unlimited: w?.unlimited ?? false,
  };
}

function mapHooks(w: Record<string, WireHookCapability> | null | undefined): Record<string, HookCapabilityDTO> {
  const out: Record<string, HookCapabilityDTO> = {};
  for (const [k, v] of Object.entries(w ?? {})) {
    out[k] = {
      Supported: v.supported ?? false,
      Verified: v.verified ?? false,
      ProbedAt: v.probed_at ?? "",
      Error: v.error ?? "",
      Scope: v.scope ?? "",
    };
  }
  return out;
}

function mapGate(w: WireGateStatus | null | undefined): GateStatusDTO {
  return {
    Enabled: w?.enabled ?? false,
    Binary: w?.binary ?? "",
    Source: w?.source ?? "",
    Reason: w?.reason ?? "",
    Note: w?.note ?? "",
    PermissionMode: w?.permission_mode ?? "",
    BypassLocked: w?.bypass_locked ?? false,
  };
}

function mapSpawn(w: WireSpawnLogFile): SpawnLogFileDTO {
  return {
    Path: w.path ?? "",
    ProviderType: w.provider_type ?? "",
    ProviderName: w.provider_name ?? "",
    SessionID: w.session_id ?? "",
    StartedAt: w.started_at ?? "",
    PID: w.pid ?? 0,
    Origin: w.origin ?? "",
    FirstUserMessage: w.first_user_message ?? "",
    Binary: w.binary ?? "",
    ExitReason: w.exit_reason ?? "",
    ReasonDetail: w.reason_detail ?? "",
    ExitCode: w.exit_code ?? 0,
    StderrTail: w.stderr_tail ?? "",
  };
}

function mapMCPClient(w: WireMCPClient): MCPClientDTO {
  return {
    ID: w.id ?? "",
    Label: w.label ?? "",
    Detected: w.detected ?? false,
    Installed: w.installed ?? false,
    Blocklisted: w.blocklisted ?? false,
    ConfigPath: w.config_path ?? "",
  };
}

function mapMCP(w: WireMCPStatus | null | undefined): MCPStatusDTO {
  return {
    AppName: w?.app_name ?? "",
    Clients: (w?.clients ?? []).map(mapMCPClient),
  };
}

function mapLiveProcess(w: WireLiveProcess): LiveProcessDTO {
  return {
    SessionID: w.session_id ?? "",
    AgentName: w.agent_name ?? "",
    PID: w.pid ?? 0,
    Lifecycle: w.lifecycle ?? "",
    Substate: w.substate ?? "",
  };
}

function mapConfigField(w: WireConfigField): ConfigFieldDTO {
  return {
    Key: w.key ?? "",
    Value: w.value ?? "",
    Type: w.type ?? "",
    Options: w.options ?? "",
    IsSecret: w.is_secret ?? false,
    Description: w.description ?? "",
    Required: w.required ?? false,
  };
}

function mapProviderStatus(w: WireProviderStatus): ProviderStatusDTO {
  return {
    Instance: mapInstance(w.instance),
    Path: w.path ?? "",
    PathFound: w.path_found ?? false,
    Source: w.source ?? "",
    Version: w.version ?? "",
    VersionErr: w.version_err ?? "",
    Probing: w.probing ?? false,
    Hooks: mapHooks(w.hooks),
    Cap: mapCap(w.cap),
    HookEnabled: w.hook_enabled ?? {},
    CanManage: w.can_manage ?? false,
  };
}

export function normalizeProviders(r: WireProvidersListResponse): ProvidersListResponse {
  return {
    // Absent is-admin reads as NOT admin: a payload from an older server
    // (or a field that silently disappears) must render the read-only
    // page, never hand out admin chrome the API would refuse anyway.
    IsAdmin: r.is_admin ?? false,
    CanCreate: r.can_create ?? false,
    CanHostConfig: r.can_host_config ?? false,
    // Absent (older server) = nothing beyond what CanHostConfig said.
    CreatePerms: r.create_perms ?? {},
    Providers: (r.providers ?? []).map(mapProviderStatus),
    Gate: mapGate(r.gate),
    MCPClients: mapMCP(r.mcp),
    AutoRescan: r.auto_rescan ?? false,
    PoolActive: r.pool_active ?? 0,
    PoolQueueLen: r.pool_queue_len ?? 0,
    PoolMax: r.pool_max ?? 0,
    LiveProcesses: (r.live_processes ?? []).map(mapLiveProcess),
    SupportedKeys: r.supported_keys ?? [],
  };
}

export async function apiGetProviders(): Promise<ProvidersListResponse> {
  const r = await get<WireProvidersListResponse>(getBase() + "/api/providers");
  return normalizeProviders(r);
}

export async function apiRescanAll(): Promise<void> {
  return post<void>(getBase() + "/providers/rescan");
}

export async function apiRescanOne(type: string, name: string): Promise<void> {
  return post<void>(getBase() + `/providers/rescan/${encodeURIComponent(type)}/${encodeURIComponent(name)}`);
}

export async function apiGateToggle(): Promise<void> {
  return post<void>(getBase() + "/providers/gate/toggle");
}

export async function apiGateModes(fields: { permission_mode: string }): Promise<void> {
  const form = new URLSearchParams();
  form.set("permission_mode", fields.permission_mode);
  const resp = await fetch(getBase() + "/providers/gate/modes", {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: form.toString(),
    redirect: "manual",
  });
  if (resp.type === "opaqueredirect" || resp.status === 303 || resp.status === 302) {
    return;
  }
  if (!resp.ok) {
    const text = await resp.text().catch(() => "");
    throw new ApiError(resp.status, text || `HTTP ${resp.status}`);
  }
}

export async function apiAutoRescanToggle(): Promise<void> {
  return post<void>(getBase() + "/providers/auto-rescan/toggle");
}

export async function apiMCPInstall(clientID: string): Promise<void> {
  return post<void>(getBase() + `/providers/mcp/${encodeURIComponent(clientID)}/install`);
}

export async function apiMCPUninstall(clientID: string): Promise<void> {
  return post<void>(getBase() + `/providers/mcp/${encodeURIComponent(clientID)}/uninstall`);
}

export async function apiDeleteProvider(type: string, name: string): Promise<void> {
  return del<void>(getBase() + `/providers/${encodeURIComponent(type)}/${encodeURIComponent(name)}`);
}

export type RenameProviderResult = {
  status: string;
  name: string;
  projects_migrated: number;
};

export async function apiRenameProvider(type: string, name: string, newName: string): Promise<RenameProviderResult> {
  const form = new URLSearchParams();
  form.set("new_name", newName);
  const resp = await fetch(
    getBase() + `/providers/rename/${encodeURIComponent(type)}/${encodeURIComponent(name)}`,
    {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/x-www-form-urlencoded", "Accept": "application/json" },
      body: form.toString(),
    },
  );
  if (!resp.ok) {
    const text = await resp.text().catch(() => "");
    let msg = text || `HTTP ${resp.status}`;
    try {
      const j = JSON.parse(text) as { error?: string };
      if (j.error) msg = j.error;
    } catch { /* not JSON — keep raw text */ }
    throw new ApiError(resp.status, msg);
  }
  return resp.json() as Promise<RenameProviderResult>;
}

export async function apiCreateProvider(fields: {
  type: string;
  name: string;
  binary?: string;
  extra_args?: string;
  env?: string;
  use_airouter?: boolean;
  airouter_provider?: string;
  airouter_models?: Record<string, string>;
  airouter_api_key?: string;
  airouter_raw_config?: string;
  omp_profile?: string;
  opencode_data_dir?: string;
}): Promise<void> {
  const form = new URLSearchParams();
  form.set("type", fields.type);
  form.set("name", fields.name);
  // Account-store override (omp/opencode). Empty = server default, pinned
  // on first save.
  if (fields.omp_profile) {
    form.set("omp_profile", fields.omp_profile);
  }
  if (fields.opencode_data_dir) {
    form.set("opencode_data_dir", fields.opencode_data_dir);
  }
  if (fields.binary) {
    form.set("binary", fields.binary);
  }
  if (fields.extra_args) {
    form.set("extra_args", fields.extra_args);
  }
  if (fields.env) {
    form.set("env", fields.env);
  }
  if (fields.use_airouter) {
    form.set("use_airouter", "on");
  }
  if (fields.airouter_provider) {
    form.set("airouter_provider", fields.airouter_provider);
  }
  for (const [slot, model] of Object.entries(fields.airouter_models ?? {})) {
    if (model.trim() !== "") form.set(`airouter_model_${slot}`, model.trim());
  }
  if (fields.airouter_api_key && fields.airouter_api_key.trim() !== "") {
    form.set("airouter_api_key", fields.airouter_api_key);
  }
  if (fields.airouter_raw_config) {
    form.set("airouter_raw_config", fields.airouter_raw_config);
  }
  const resp = await fetch(getBase() + "/providers", {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: form.toString(),
    redirect: "manual",
  });
  if (resp.type === "opaqueredirect" || resp.status === 303 || resp.status === 302) {
    return;
  }
  if (!resp.ok) {
    const text = await resp.text().catch(() => "");
    throw new ApiError(resp.status, text || `HTTP ${resp.status}`);
  }
}

export type CatalogValueKind = "bool" | "enum" | "string" | "int";

export type CatalogEntry = {
  key: string;
  description: string;
  kind: CatalogValueKind;
  options?: string[];
  placeholder?: string;
};

export type ProviderCatalog = {
  env: CatalogEntry[];
  args: CatalogEntry[];
};

// apiGetProviderCatalog fetches the curated env + args picker entries for
// a provider type. Type-only — no per-instance state. Returns empty
// arrays for unknown types so the picker just has nothing to offer.
export async function apiGetProviderCatalog(base: string, type: string): Promise<ProviderCatalog> {
  const r = await get<ProviderCatalog | null>(`${base}/providers/catalog/${encodeURIComponent(type)}`);
  return r ?? { env: [], args: [] };
}

export async function apiProbeGate(type: string, name: string): Promise<void> {
  return post<void>(getBase() + `/providers/probe-gate/${encodeURIComponent(type)}/${encodeURIComponent(name)}`);
}

export function normalizeProviderDetail(r: WireProviderDetailResponse): ProviderDetailResponse {
  return {
    // Absent read_only means an older server that only ever served
    // admins — treat it as read-only rather than rendering an editor
    // whose saves would be refused.
    ReadOnly: r.read_only ?? true,
    CanManage: r.can_manage ?? false,
    SecretsHidden: r.secrets_hidden ?? false,
    IsAdmin: r.is_admin ?? false,
    HasTerminal: r.has_terminal ?? false,
    Can: {
      Configure: r.can?.configure ?? false,
      Models: r.can?.models ?? false,
      Env: r.can?.env ?? false,
      ExtraArgs: r.can?.extra_args ?? false,
      Binary: r.can?.binary ?? false,
      ExtraMCPServers: r.can?.extra_mcp_servers ?? false,
      ExternalSkills: r.can?.external_skills ?? false,
      Sandbox: r.can?.sandbox ?? false,
      AIRouterRawConfig: r.can?.airouter_raw_config ?? false,
      BorrowLogin: r.can?.borrow_login ?? false,
      Rename: r.can?.rename ?? false,
      Delete: r.can?.delete ?? false,
      AIRouter: r.can?.airouter ?? false,
      StorageSync: r.can?.storage_sync ?? false,
      Rescan: r.can?.rescan ?? false,
      ViewSessions: r.can?.view_sessions ?? false,
      Failover: r.can?.failover ?? false,
    },
    OwnerPerms: r.owner_perms ?? {},
    Instance: mapInstance(r.instance),
    Path: r.path ?? "",
    PathFound: r.path_found ?? false,
    Source: r.source ?? "",
    Version: r.version ?? "",
    VersionErr: r.version_err ?? "",
    Probing: r.probing ?? false,
    Hooks: mapHooks(r.hooks),
    HookEnabled: r.hook_enabled ?? {},
    Gate: mapGate(r.gate),
    GlobalMax: r.global_max ?? 0,
    ActiveCount: r.active_count ?? 0,
    ActivePIDs: (r.active_pids ?? []).map(mapLiveProcess),
    ConfigFields: (r.config_fields ?? []).map(mapConfigField),
    DefaultModels: (r.default_models ?? []).map((m) => ({ id: m.id, desc: m.desc ?? "" })),
    AIRouter: {
      Supported: r.airouter?.supported ?? false,
      Enabled: r.airouter?.enabled ?? false,
      Provider: r.airouter?.provider ?? "",
      Routers: (r.airouter?.routers ?? []).map((x) => ({ ID: x.id, Name: x.name })),
      Models: r.airouter?.models ?? {},
      KeySet: r.airouter?.key_set ?? false,
      RawConfig: r.airouter?.raw_config ?? "",
      Preview: r.airouter?.preview ?? "",
    },
  };
}

export async function apiGetProviderDetail(base: string, type: string, name: string, page?: number): Promise<ProviderDetailResponse> {
  const q = page && page > 1 ? `?page=${page}` : "";
  const r = await get<WireProviderDetailResponse>(`${base}/api/providers/${encodeURIComponent(type)}/${encodeURIComponent(name)}${q}`);
  return normalizeProviderDetail(r);
}

function mapSpawnEvent(w: WireSpawnEvent): SpawnEvent {
  return {
    Type: w.type ?? "",
    At: w.at ?? "",
    ProviderType: w.provider_type ?? "",
    ProviderName: w.provider_name ?? "",
    AgentName: w.agent_name ?? "",
    Workspace: w.workspace ?? "",
    ResumeID: w.resume_id ?? "",
    Binary: w.binary ?? "",
    Args: w.args ?? [],
    Env: w.env ?? [],
    PID: w.pid ?? 0,
    Origin: w.origin ?? "",
    FirstUserMessage: w.first_user_message ?? "",
    ExitReason: w.exit_reason ?? "",
    ReasonDetail: w.reason_detail ?? "",
    ExitCode: w.exit_code ?? 0,
    StderrTail: w.stderr_tail ?? "",
    DurationMs: w.duration_ms ?? 0,
    Error: w.error ?? "",
    Message: w.message ?? "",
  };
}

// apiGetSpawns is the single source for the Recent Spawns table on both the
// list page (type/name omitted = all) and a provider detail page (scoped).
// Search (q) + pagination happen server-side.
export async function apiGetSpawns(
  base: string,
  opts: { type?: string; name?: string; q?: string; page?: number } = {},
): Promise<import("./types.js").SpawnsList> {
  const p = new URLSearchParams();
  if (opts.type) p.set("type", opts.type);
  if (opts.name) p.set("name", opts.name);
  if (opts.q) p.set("q", opts.q);
  if (opts.page && opts.page > 1) p.set("page", String(opts.page));
  const qs = p.toString();
  const r = await get<{ spawns?: WireSpawnLogFile[] | null; page?: number; has_next?: boolean; total?: number }>(
    `${base}/api/providers/spawns${qs ? `?${qs}` : ""}`,
  );
  return {
    Spawns: (r.spawns ?? []).map(mapSpawn),
    Page: r.page ?? 1,
    HasNext: r.has_next ?? false,
    Total: r.total ?? 0,
  };
}

// apiGetSessions lists Recent Spawns grouped by session (row = session).
// type/name scope to a provider; q searches; page paginates.
export async function apiGetSessions(
  base: string,
  opts: { type?: string; name?: string; q?: string; page?: number } = {},
): Promise<import("./types.js").SessionsList> {
  const p = new URLSearchParams();
  if (opts.type) p.set("type", opts.type);
  if (opts.name) p.set("name", opts.name);
  if (opts.q) p.set("q", opts.q);
  if (opts.page && opts.page > 1) p.set("page", String(opts.page));
  const qs = p.toString();
  const r = await get<{
    sessions?: Array<Record<string, unknown>> | null;
    page?: number;
    has_next?: boolean;
    total?: number;
  }>(`${base}/api/providers/sessions${qs ? `?${qs}` : ""}`);
  return {
    Sessions: (r.sessions ?? []).map((s) => ({
      SessionID: String(s.session_id ?? ""),
      ProviderType: String(s.provider_type ?? ""),
      ProviderName: String(s.provider_name ?? ""),
      SpawnCount: Number(s.spawn_count ?? 0),
      LastStatus: String(s.last_status ?? ""),
      LastStarted: String(s.last_started ?? ""),
      FirstMessage: String(s.first_message ?? ""),
      Origin: String(s.origin ?? ""),
    })),
    Page: r.page ?? 1,
    HasNext: r.has_next ?? false,
    Total: r.total ?? 0,
  };
}

// apiGetSessionSpawns returns every spawn of one session, newest first.
export async function apiGetSessionSpawns(base: string, id: string): Promise<import("./types.js").SessionSpawns> {
  const r = await get<{ session_id?: string; provider_type?: string; provider_name?: string; spawns?: WireSpawnLogFile[] | null }>(
    `${base}/api/providers/sessions/${encodeURIComponent(id)}`,
  );
  return {
    SessionID: r.session_id ?? id,
    ProviderType: r.provider_type ?? "",
    ProviderName: r.provider_name ?? "",
    Spawns: (r.spawns ?? []).map(mapSpawn),
  };
}

// apiTailLog fetches the tail of one runtime log file for the log viewer.
export async function apiTailLog(base: string, file: string, bytes?: number): Promise<import("./types.js").LogTail> {
  const q = bytes ? `?bytes=${bytes}` : "";
  const r = await get<{ name?: string; path?: string; size?: number; content?: string; truncated?: boolean; modified?: string }>(
    `${base}/api/providers/logs/${encodeURIComponent(file)}${q}`,
  );
  return {
    Name: r.name ?? "",
    Path: r.path ?? "",
    Size: r.size ?? 0,
    Content: r.content ?? "",
    Truncated: r.truncated ?? false,
    Modified: r.modified ?? "",
  };
}

// logDownloadURL builds the attachment download href for a log file.
export function logDownloadURL(base: string, file: string): string {
  return `${base}/api/providers/logs/${encodeURIComponent(file)}/download`;
}

// apiGetSpawnDetail fetches one spawn log's metadata, event timeline, and the
// MASKED reproduce variants. apiRevealSpawn fetches the UNMASKED variants (same
// keys), admin-gated — called only when the user picks "Live" env.
export async function apiGetSpawnDetail(base: string, file: string): Promise<SpawnDetailResponse> {
  const r = await get<WireSpawnDetailResponse>(`${base}/api/providers/spawns/${encodeURIComponent(file)}`);
  return {
    File: mapSpawn(r.file),
    Events: (r.events ?? []).map(mapSpawnEvent),
    SessionDeleted: r.session_deleted ?? false,
    Repro: r.repro ?? {},
    HasResume: r.has_resume ?? false,
    PromptSupported: r.prompt_supported ?? false,
    WickPrompt: r.wick_prompt ?? "",
    Logs: {
      SpawnPath: r.logs?.spawn_path ?? "",
      LogsDir: r.logs?.logs_dir ?? "",
      Components: (r.logs?.components ?? []).map((c) => ({ Prefix: c.prefix ?? "", Path: c.path ?? "" })),
      Window: {
        Start: r.logs?.window?.start ?? "",
        End: r.logs?.window?.end ?? "",
        DurationMs: r.logs?.window?.duration_ms ?? 0,
        Running: r.logs?.window?.running ?? false,
        Unclean: r.logs?.window?.unclean ?? false,
      },
      LogsPresent: r.logs?.logs_present ?? 0,
    },
  };
}

export async function apiRevealSpawn(base: string, file: string): Promise<Record<string, string>> {
  return get<Record<string, string>>(`${base}/providers/spawns/${encodeURIComponent(file)}/reveal`);
}

// apiSpawnRepro re-renders the reproduce variants (same keys) with a prompt
// folded in — piped to stdin as stream-json for a headless spawn, appended as a
// positional arg for an interactive one. Server-side because the quoting is
// per-shell and lives in Go; POST because a prompt can be kilobytes.
export async function apiSpawnRepro(
  base: string,
  file: string,
  env: string,
  prompt: string,
): Promise<Record<string, string>> {
  return post<Record<string, string>>(
    `${base}/api/providers/spawns/${encodeURIComponent(file)}/repro`,
    { env, prompt },
  );
}

export async function apiSaveProviderDetail(base: string, type: string, name: string, fields: Record<string, string>): Promise<void> {
  const form = new URLSearchParams(fields);
  const resp = await fetch(
    `${base}/providers/detail/${encodeURIComponent(type)}/${encodeURIComponent(name)}/save`,
    {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/x-www-form-urlencoded" },
      body: form.toString(),
      redirect: "manual",
    },
  );
  if (resp.type === "opaqueredirect" || resp.status === 303 || resp.status === 302) return;
  if (!resp.ok) {
    const text = await resp.text().catch(() => "");
    throw new ApiError(resp.status, text || `HTTP ${resp.status}`);
  }
}

export async function apiSaveConfigKey(base: string, type: string, name: string, key: string, value: string): Promise<void> {
  const form = new URLSearchParams({ value });
  const resp = await fetch(
    `${base}/providers/detail/${encodeURIComponent(type)}/${encodeURIComponent(name)}/${encodeURIComponent(key)}`,
    {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/x-www-form-urlencoded", "Accept": "application/json" },
      body: form.toString(),
      redirect: "follow",
    },
  );
  if (!resp.ok) {
    const text = await resp.text().catch(() => "");
    throw new ApiError(resp.status, text || `HTTP ${resp.status}`);
  }
}

export async function apiHookCheck(base: string, type: string, name: string, event: string): Promise<unknown> {
  return post<unknown>(
    `${base}/providers/${encodeURIComponent(type)}/${encodeURIComponent(name)}/hooks/${encodeURIComponent(event)}/check`,
  );
}

export async function apiHookEnable(base: string, type: string, name: string, event: string): Promise<unknown> {
  return post<unknown>(
    `${base}/providers/${encodeURIComponent(type)}/${encodeURIComponent(name)}/hooks/${encodeURIComponent(event)}/enable`,
  );
}

export async function apiHookDisable(base: string, type: string, name: string, event: string): Promise<unknown> {
  return post<unknown>(
    `${base}/providers/${encodeURIComponent(type)}/${encodeURIComponent(name)}/hooks/${encodeURIComponent(event)}/disable`,
  );
}

export function normalizeStorage(r: StorageResponse): StorageResponse {
  return {
    files: (r.files ?? []).map((f) => ({
      id: f.id ?? 0,
      provider_type: f.provider_type ?? "",
      instance_name: f.instance_name ?? "",
      rel_path: f.rel_path ?? "",
      name: f.name ?? "",
      is_dir: f.is_dir ?? false,
      size: f.size ?? 0,
      synced_at: f.synced_at ?? "",
      retention_days: f.retention_days ?? 0,
    })),
    filter_provider: r.filter_provider ?? "",
    filter_instance: r.filter_instance ?? "",
    provider_types: r.provider_types ?? [],
  };
}

export async function apiGetStorage(filterProvider = "", filterInstance = ""): Promise<StorageResponse> {
  const params = new URLSearchParams();
  if (filterProvider) params.set("provider", filterProvider);
  if (filterInstance) params.set("instance", filterInstance);
  const qs = params.toString();
  const r = await get<StorageResponse>(getBase() + "/api/providers/storage" + (qs ? `?${qs}` : ""));
  return normalizeStorage(r);
}

export async function apiStorageRetention(id: number, days: number): Promise<void> {
  const form = new URLSearchParams({ days: String(days) });
  const resp = await fetch(getBase() + `/providers/storage/${id}/retention`, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: form.toString(),
  });
  if (!resp.ok) {
    const text = await resp.text().catch(() => "");
    throw new ApiError(resp.status, text || `HTTP ${resp.status}`);
  }
}

export async function apiStoragePreview(id: number): Promise<Record<string, unknown>> {
  return get<Record<string, unknown>>(getBase() + `/providers/storage/${id}/preview`);
}

export async function apiStorageRestore(ids: number[]): Promise<{ restored: number }> {
  const form = new URLSearchParams();
  for (const id of ids) form.append("ids", String(id));
  const resp = await fetch(getBase() + "/providers/storage/restore", {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: form.toString(),
  });
  if (!resp.ok) {
    const text = await resp.text().catch(() => "");
    throw new ApiError(resp.status, text || `HTTP ${resp.status}`);
  }
  return resp.json();
}

export async function apiStorageDelete(id: number): Promise<void> {
  return del<void>(getBase() + `/providers/storage/${id}`);
}

export async function apiStorageSync(type: string, name: string): Promise<void> {
  return post<void>(getBase() + `/providers/storage/sync/${encodeURIComponent(type)}/${encodeURIComponent(name)}`);
}

export async function apiStorageUpload(
  providerType: string,
  instanceName: string,
  relPath: string,
  file: File,
): Promise<void> {
  const form = new FormData();
  form.append("provider_type", providerType);
  form.append("instance_name", instanceName);
  form.append("rel_path", relPath);
  form.append("file", file);
  const resp = await fetch(getBase() + "/providers/storage/upload", {
    method: "POST",
    credentials: "same-origin",
    body: form,
    redirect: "follow",
  });
  if (resp.type === "opaqueredirect" || resp.status === 303 || resp.status === 302) return;
  if (!resp.ok) {
    const text = await resp.text().catch(() => "");
    throw new ApiError(resp.status, text || `HTTP ${resp.status}`);
  }
}

// ── AI Router ────────────────────────────────────────────────────────

export type AIRouterStatus = {
  installed: boolean;
  running: boolean;
  version: string;
  // "not-installed" | "starting" | "running" | "stopped"
  state: string;
  // prefPort/boundPort: the router's loopback port (preferred / actually bound).
  // Used to render a concrete default Base URL even before install/start.
  prefPort: number;
  boundPort: number;
};

// apiAIRouterStatus reports install + run state (plus the loopback port) for
// the given router. The form no longer BLOCKS on this — the config is always
// editable; status just drives a non-blocking install/run indicator.
export async function apiAIRouterStatus(base: string, id: string): Promise<AIRouterStatus> {
  const r = await get<Partial<AIRouterStatus> & { pref_port?: number; bound_port?: number }>(
    `${base}/airouter/${encodeURIComponent(id)}/status`,
  );
  return {
    installed: r.installed ?? false,
    running: r.running ?? false,
    version: r.version ?? "",
    state: r.state ?? "stopped",
    prefPort: r.pref_port ?? 0,
    boundPort: r.bound_port ?? 0,
  };
}

// apiAIRouterStart spawns the given router process (installed required).
// Waits for the dashboard to answer before resolving.
export async function apiAIRouterStart(base: string, id: string): Promise<void> {
  return post<void>(`${base}/airouter/${encodeURIComponent(id)}/start`);
}

export type AIRouterModel = {
  id: string;
  // owned_by groups models in the picker (e.g. "combo", "kc", "gc").
  ownedBy: string;
};

// apiAIRouterModels lists the models the given router serves, via the
// unauthenticated OpenAI-compatible proxy at the wick root
// (/airouter/<id>/v1/models). Returns [] when the endpoint is unreachable
// (process not running) so the caller can show an empty picker + a hint
// instead of throwing.
export async function apiAIRouterModels(id: string): Promise<AIRouterModel[]> {
  try {
    const r = await get<{ data?: Array<{ id?: string; owned_by?: string }> }>(`/airouter/${encodeURIComponent(id)}/v1/models`);
    return (r.data ?? [])
      .map((m) => ({ id: m.id ?? "", ownedBy: m.owned_by ?? "" }))
      .filter((m) => m.id !== "");
  } catch {
    return [];
  }
}

export type AIRouterSlot = {
  key: string;
  label: string;
  placeholder: string;
};

// apiAIRouterSlots returns the model slots a provider type exposes under the
// given router. Defined in the BE so the count/shape differs per router+type.
export async function apiAIRouterSlots(base: string, type: string, routerId: string): Promise<AIRouterSlot[]> {
  const r = await get<{ slots?: AIRouterSlot[] }>(
    `${base}/providers/airouter/slots/${encodeURIComponent(type)}?router=${encodeURIComponent(routerId)}`,
  );
  return r.slots ?? [];
}

// apiSaveAIRouter persists an instance's AI-router settings (toggle +
// selected router + per-slot models + optional key) in one request. Slot
// models are sent as airouter_model_<slot>. A blank key keeps the stored one.
// apiSaveOwnerPerms stores what the owner of one instance may do to it
// (admin-only). Returns the instance's effective owner permissions.
export async function apiSaveOwnerPerms(
  base: string,
  type: string,
  name: string,
  perms: Record<string, boolean>,
): Promise<Record<string, boolean>> {
  const r = await post<{ owner_perms?: Record<string, boolean> }>(
    `${base}/providers/detail/${encodeURIComponent(type)}/${encodeURIComponent(name)}/owner-perms`,
    perms,
  );
  return r?.owner_perms ?? perms;
}

export async function apiSaveAIRouter(
  base: string,
  type: string,
  name: string,
  fields: { use_airouter: boolean; provider: string; models: Record<string, string>; api_key?: string; raw_config?: string },
): Promise<void> {
  const form = new URLSearchParams();
  form.set("use_airouter", fields.use_airouter ? "on" : "false");
  if (fields.provider) {
    form.set("airouter_provider", fields.provider);
  }
  for (const [slot, model] of Object.entries(fields.models)) {
    if (model.trim() !== "") form.set(`airouter_model_${slot}`, model.trim());
  }
  if (fields.api_key && fields.api_key.trim() !== "") {
    form.set("airouter_api_key", fields.api_key);
  }
  // Raw config is free-form (not secret); send it always so clearing persists.
  form.set("airouter_raw_config", fields.raw_config ?? "");
  const resp = await fetch(
    `${base}/providers/detail/${encodeURIComponent(type)}/${encodeURIComponent(name)}/airouter`,
    {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/x-www-form-urlencoded", "Accept": "application/json" },
      body: form.toString(),
      redirect: "follow",
    },
  );
  if (!resp.ok) {
    const text = await resp.text().catch(() => "");
    let msg = text || `HTTP ${resp.status}`;
    try {
      const j = JSON.parse(text) as { error?: string };
      if (j.error) msg = j.error;
    } catch { /* keep raw */ }
    throw new ApiError(resp.status, msg);
  }
}

// ── Wick provider (built-in) ─────────────────────────────────────────
//
// The `wick` provider type is the in-process runtime. Unlike the CLI
// providers it has no binary / args / env — instead it owns a Models
// list + instance-level Provider settings, read from a dedicated config
// endpoint (the generic /api/providers detail payload does NOT carry them).

export interface WickModelDTO {
  ID: string;
  /** google | openai | anthropic | openrouter | other */
  Kind: string;
  Label: string;
  Model: string;
  /** Masked stored key ("••••••••…"); never the real value. */
  KeyMasked: string;
  /** Whether a key is stored server-side for this model. */
  HasKey: boolean;
  BaseURL: string;
  APIFormat: string;
  MaxOutputTokens: number;
  Default: boolean;
  Disabled: boolean;
  Temperature: number | null;
  TopP: number | null;
  ThinkingBudget: number | null;
  RawConfig: string;
  /** Custom HTTP headers sent with every call for this model, one per line
      ("Key: Value"). Applied over the vendor defaults, auth included. */
  Headers: string;
  /** True → a live model set: the picker expands to the vendor's models
      (optionally narrowed by DiscoveryFilter) rather than one pinned model. */
  LiveSet: boolean;
  /** Optional filter narrowing a live set's list; empty = match all. */
  DiscoveryFilter: string;
  /** Sticky default vendor model id WITHIN a live set. Empty = top-of-list. */
  DefaultVendorModel: string;
}

export interface WickSettingsDTO {
  ShellToolDisabled: boolean;
  // ShowCapabilities is the FE-friendly inverse of the wire's hide_capabilities
  // (default true = chips shown). CapabilityMode: "icon" (default) | "label".
  ShowCapabilities: boolean;
  CapabilityMode: string;
  // EnableStreaming is the FE-friendly inverse of the wire's stream_disabled
  // (default true = SSE streaming on).
  EnableStreaming: boolean;
  Connectors: string[];
  MaxContextTokens: number;
  MaxTurns: number;
  MaxConsecErrors: number;
  MaxTurnMinutes: number;
  MaxModelRetries: number;
  ModelCallTimeoutSec: number;
  Temperature: number | null;
  TopP: number | null;
  ThinkingBudget: number | null;
  RawConfig: string;
}

export type WickConfig = { models: WickModelDTO[]; settings: WickSettingsDTO };

interface WireWickModel {
  id?: string;
  kind?: string;
  label?: string;
  model?: string;
  key_masked?: string;
  has_key?: boolean;
  base_url?: string;
  api_format?: string;
  max_output_tokens?: number;
  default?: boolean;
  disabled?: boolean;
  temperature?: number | null;
  top_p?: number | null;
  thinking_budget?: number | null;
  raw_config?: string;
  headers?: string;
  live_set?: boolean;
  discovery_filter?: string;
  default_vendor_model?: string;
}

interface WireWickSettings {
  shell_tool_disabled?: boolean;
  hide_capabilities?: boolean;
  stream_disabled?: boolean;
  capability_display_mode?: string;
  connectors?: string[] | null;
  max_context_tokens?: number;
  max_turns?: number;
  max_consec_errors?: number;
  max_turn_minutes?: number;
  max_model_retries?: number;
  model_call_timeout_sec?: number;
  temperature?: number | null;
  top_p?: number | null;
  thinking_budget?: number | null;
  raw_config?: string;
}

function mapWickModel(w: WireWickModel): WickModelDTO {
  return {
    ID: w.id ?? "",
    Kind: w.kind ?? "",
    Label: w.label ?? "",
    Model: w.model ?? "",
    KeyMasked: w.key_masked ?? "",
    HasKey: w.has_key ?? false,
    BaseURL: w.base_url ?? "",
    APIFormat: w.api_format ?? "",
    MaxOutputTokens: w.max_output_tokens ?? 0,
    Default: w.default ?? false,
    Disabled: w.disabled ?? false,
    Temperature: w.temperature ?? null,
    TopP: w.top_p ?? null,
    ThinkingBudget: w.thinking_budget ?? null,
    RawConfig: w.raw_config ?? "",
    Headers: w.headers ?? "",
    LiveSet: w.live_set ?? false,
    DiscoveryFilter: w.discovery_filter ?? "",
    DefaultVendorModel: w.default_vendor_model ?? "",
  };
}

function mapWickSettings(w: WireWickSettings | null | undefined): WickSettingsDTO {
  return {
    ShellToolDisabled: w?.shell_tool_disabled ?? false,
    ShowCapabilities: !(w?.hide_capabilities ?? false),
    EnableStreaming: !(w?.stream_disabled ?? false),
    CapabilityMode: w?.capability_display_mode ?? "list",
    Connectors: w?.connectors ?? [],
    MaxContextTokens: w?.max_context_tokens ?? 0,
    MaxTurns: w?.max_turns ?? 0,
    MaxConsecErrors: w?.max_consec_errors ?? 0,
    MaxTurnMinutes: w?.max_turn_minutes ?? 0,
    MaxModelRetries: w?.max_model_retries ?? 0,
    ModelCallTimeoutSec: w?.model_call_timeout_sec ?? 0,
    Temperature: w?.temperature ?? null,
    TopP: w?.top_p ?? null,
    ThinkingBudget: w?.thinking_budget ?? null,
    RawConfig: w?.raw_config ?? "",
  };
}

// apiGetWickConfig loads the wick instance's registered models + provider
// settings. This is the read side the generic detail endpoint lacks —
// call it on WickDetail mount and after every save/delete/default change.
export async function apiGetWickConfig(base: string): Promise<WickConfig> {
  const r = await get<{ models?: WireWickModel[] | null; settings?: WireWickSettings | null }>(
    `${base}/providers/wick/config`,
  );
  return {
    models: (r.models ?? []).map(mapWickModel),
    settings: mapWickSettings(r.settings),
  };
}

// Body for creating/updating a wick model. Snake_case matches the BE
// contract. Omit `api_key` (or leave it undefined) to keep the stored key
// on edit; `id` present = update, absent = create. Undefined keys are
// dropped by JSON.stringify so optional fields fall back to BE defaults.
export type WickModelInput = {
  id?: string;
  kind: string;
  label?: string;
  model: string;
  api_key?: string;
  base_url?: string;
  api_format?: string;
  max_output_tokens?: number;
  default?: boolean;
  disabled?: boolean;
  temperature?: number;
  top_p?: number;
  thinking_budget?: number;
  raw_config?: string;
  /** Custom HTTP headers, one per line ("Key: Value"). Pasted curl
      `--header '...'` fragments are accepted — the BE parses them. */
  headers?: string;
  /** Mark this a live model set; `model` may be empty and the filter optional. */
  live_set?: boolean;
  /** Optional filter narrowing a live set (empty = all vendor models). */
  discovery_filter?: string;
  /** Sticky default vendor model within a live set (only with live_set).
      Empty string clears the pin (→ top-of-list). */
  default_vendor_model?: string;
};

export async function apiSaveWickModel(base: string, input: WickModelInput): Promise<{ status: string; id: string }> {
  const r = await post<{ status?: string; id?: string }>(`${base}/providers/wick/models`, input);
  return { status: r?.status ?? "", id: r?.id ?? "" };
}

export async function apiDeleteWickModel(base: string, id: string): Promise<void> {
  return del<void>(`${base}/providers/wick/models/${encodeURIComponent(id)}`);
}

export async function apiSetWickModelDefault(base: string, id: string): Promise<void> {
  return post<void>(`${base}/providers/wick/models/${encodeURIComponent(id)}/default`);
}

// apiSetWickDefaultVendorModel pins the sticky default vendor model WITHIN a
// live set (the id used when the set is picked with no explicit @vendor).
// Empty vendorModel clears the pin (→ top-of-list). The entry must be a live
// set (has a discovery filter).
export async function apiSetWickDefaultVendorModel(base: string, id: string, vendorModel: string): Promise<void> {
  return post<void>(`${base}/providers/wick/models/${encodeURIComponent(id)}/default-vendor`, { vendor_model: vendorModel });
}

export async function apiSetWickModelDisabled(base: string, id: string, disabled: boolean): Promise<void> {
  return post<void>(`${base}/providers/wick/models/${encodeURIComponent(id)}/disabled`, { disabled });
}

export async function apiDuplicateWickModel(base: string, id: string): Promise<{ status: string; id: string }> {
  const r = await post<{ status?: string; id?: string }>(`${base}/providers/wick/models/${encodeURIComponent(id)}/duplicate`);
  return { status: r?.status ?? "", id: r?.id ?? "" };
}

export type WickTestResult = { ok: boolean; latencyMs: number; error: string };

export async function apiTestWickModel(base: string, id: string): Promise<WickTestResult> {
  const r = await post<{ ok?: boolean; latency_ms?: number; error?: string }>(
    `${base}/providers/wick/models/${encodeURIComponent(id)}/test`,
  );
  return { ok: r?.ok ?? false, latencyMs: r?.latency_ms ?? 0, error: r?.error ?? "" };
}

export type WickSettingsInput = {
  shell_tool_disabled: boolean;
  hide_capabilities?: boolean;
  stream_disabled?: boolean;
  capability_display_mode?: string;
  connectors?: string[];
  max_context_tokens?: number;
  max_turns?: number;
  max_consec_errors?: number;
  max_turn_minutes?: number;
  max_model_retries?: number;
  model_call_timeout_sec?: number;
  temperature?: number;
  top_p?: number;
  thinking_budget?: number;
  raw_config?: string;
};

export async function apiSaveWickSettings(base: string, input: WickSettingsInput): Promise<void> {
  return post<void>(`${base}/providers/wick/settings`, input);
}

// apiGetWickLiveSetModels expands ONE live set (by its entry id) into its
// current vendor models, already filtered by the set's discovery query and
// with the sticky default marked (top-of-list when the pin is missing) —
// the same server path the composer picker uses. For the "set default model"
// picker on a live-set row.
export async function apiGetWickLiveSetModels(
  base: string,
  entryId: string,
): Promise<{ id: string; label: string; default: boolean }[]> {
  const r = await get<{ models?: { id?: string; label?: string; default?: boolean }[] | null }>(
    `${base}/providers/options/wick/wick/models?entry=${encodeURIComponent(entryId)}`,
  );
  return (r?.models ?? [])
    .map((m) => ({ id: m.id ?? "", label: m.label ?? m.id ?? "", default: m.default ?? false }))
    .filter((m) => m.id !== "");
}

// headers carries the custom headers currently typed into the Add/Edit form
// so listing works against a gateway that requires them, before the model
// row exists server-side.
export type WickDiscoverInput = { kind: string; api_key?: string; base_url?: string; headers?: string; model_ref?: string };
// WickModelCaps is the shared ModelCaps type (vendor's raw "capabilities"
// object). Re-exported from common-ui so there's ONE definition — the chips /
// detail modal + this SPA all use the same shape (dedup rule).
export type WickModelCaps = ModelCaps;
export type WickDiscoverModel = { id: string; label: string; caps?: WickModelCaps };
export type WickDiscoverResult = { models: WickDiscoverModel[]; error: string };

// apiDiscoverWickModels proxies the vendor model-list API server-side so
// the key never touches the browser. Pass `api_key` when the user typed a
// fresh key, or `model_ref` (an existing model id) to reuse the stored
// key on edit. A non-empty `error` means discovery failed — the caller
// should fall back to a free-text model id input (non-fatal).
export async function apiDiscoverWickModels(base: string, input: WickDiscoverInput): Promise<WickDiscoverResult> {
  const r = await post<{ models?: { id?: string; label?: string; capabilities?: WickModelCaps }[] | null; error?: string }>(
    `${base}/providers/wick/models/discover`,
    input,
  );
  return {
    models: (r?.models ?? [])
      .map((m) => ({ id: m.id ?? "", label: m.label ?? m.id ?? "", caps: m.capabilities }))
      .filter((m) => m.id !== ""),
    error: r?.error ?? "",
  };
}

// ── Wick interactions (session log) ────────────────────────────────────

// WickInteraction is one model call the in-process wick engine made —
// the request it sent (system + messages + tools) and the response
// (text + tool calls + tokens + latency + error). This is the wick
// provider's session log: "why did the model answer this".
export interface WickInteractionMsg {
  role: string;
  text?: string;
  tool_call?: string;
  tool_resp?: string;
}

export interface WickInteraction {
  seq: number;
  kind: string; // "generate" | "compaction"
  model: string;
  latency_ms: number;
  system?: string;
  tools?: string[];
  request: WickInteractionMsg[];
  response?: string;
  tool_calls?: string[];
  prompt_tokens?: number;
  output_tokens?: number;
  cached_tokens?: number;
  error?: string;
}

// WickInteractionsPage is one page of the interaction log — the server
// does the search / sort / pagination so a big session doesn't ship its
// whole log to the browser.
export interface WickInteractionsPage {
  interactions: WickInteraction[];
  total: number;
  page: number;
  page_size: number;
  // True while an outbound model call is in flight right now (HTTP out to the
  // vendor, no record landed yet). Lets the UI label the live row as a model
  // call vs a running tool, with how long it's been waiting.
  model_call_in_flight?: boolean;
  model_call_elapsed_ms?: number;
  // Full live snapshot of the in-flight call: retry attempt/reason (for a
  // "retrying (attempt N)" badge) and the request being sent (for live view/curl
  // before any record lands).
  model_call?: WickLiveModelCall;
}

// WickLiveModelCall is the in-flight call snapshot. attempt>1 means a retry is
// underway (retry_reason says why). The request fields mirror a finished record
// so the same viewer/curl render them.
export interface WickLiveModelCall {
  in_flight: boolean;
  elapsed_ms: number;
  attempt: number;
  retry_reason?: string;
  kind: string;
  model: string;
  model_id: string;
  system?: string;
  tools?: string[];
  messages?: { role: string; text?: string; tool_call?: string; tool_resp?: string }[];
}

export interface WickInteractionsQuery {
  q?: string;
  sort?: "newest" | "oldest";
  page?: number;
  pageSize?: number;
}

// apiGetWickInteractions loads one page of the interaction log for a
// session (server-side search/sort/pagination).
export async function apiGetWickInteractions(
  base: string,
  session: string,
  opts: WickInteractionsQuery = {},
): Promise<WickInteractionsPage> {
  const p = new URLSearchParams();
  if (opts.q) p.set("q", opts.q);
  if (opts.sort) p.set("sort", opts.sort);
  if (opts.page) p.set("page", String(opts.page));
  if (opts.pageSize) p.set("page_size", String(opts.pageSize));
  const qs = p.toString();
  const url = `${base}/providers/wick/interactions/${encodeURIComponent(session)}${qs ? "?" + qs : ""}`;
  const r = await get<WickInteractionsPage>(url);
  return {
    interactions: r?.interactions ?? [],
    total: r?.total ?? 0,
    page: r?.page ?? 1,
    page_size: r?.page_size ?? (opts.pageSize ?? 10),
    model_call_in_flight: r?.model_call_in_flight ?? false,
    model_call_elapsed_ms: r?.model_call_elapsed_ms ?? 0,
    model_call: r?.model_call,
  };
}

// apiGetWickLiveCurl reconstructs the request for the CURRENTLY in-flight model
// call (no seq — reads the live snapshot). Throws on 404 (nothing in flight) or
// 422 (no model id / model gone).
export async function apiGetWickLiveCurl(base: string, session: string): Promise<WickCurlForms> {
  return get<WickCurlForms>(
    `${base}/providers/wick/interactions/${encodeURIComponent(session)}/live/curl`,
  );
}

// apiCancelWickModelCall aborts just the in-flight model call (not the turn).
export async function apiCancelWickModelCall(base: string, session: string): Promise<{ cancelled: boolean }> {
  return post<{ cancelled: boolean }>(
    `${base}/providers/wick/interactions/${encodeURIComponent(session)}/cancel-call`,
  );
}

// WickCurlForms is every render of one reconstructed request, so the curl
// builder can switch format without a refetch. The key is a placeholder
// ($WICK_MODEL_API_KEY) in all of them; the real key is fetched separately
// via apiGetWickModelKey only when the operator asks.
export interface WickCurlForms {
  single_line: string;
  multiline: string;
  raw_http: string;
  json_body: string;
  model_id: string;
  env: Record<string, string>;
}

// apiGetWickInteractionCurl reconstructs the request for one interaction (by
// seq) in every format, for the curl builder. Throws ApiError on 422
// (interaction predates model-id tracking, or the model was deleted).
export async function apiGetWickInteractionCurl(base: string, session: string, seq: number): Promise<WickCurlForms> {
  const r = await get<WickCurlForms>(
    `${base}/providers/wick/interactions/${encodeURIComponent(session)}/${seq}/curl`,
  );
  return r;
}

// apiGetWickModelKey reveals a model's real API key (admin-only) for the
// "use real token" option in the curl builder. The admin entered this key,
// so returning it to them is not a new exposure.
export async function apiGetWickModelKey(base: string, modelId: string): Promise<string> {
  const r = await get<{ key?: string }>(
    `${base}/providers/wick/models/${encodeURIComponent(modelId)}/key`,
  );
  return r?.key ?? "";
}

export type { StorageFileDTO };

export { ApiError };

export interface WireAccountDetail {
  label?: string;
  value?: string;
  hint?: string;
  short?: boolean;
}

/* mapAccountDetails drops rows with no label or value and returns
   undefined when nothing is left, so an account that has no extra facts
   carries no field at all. */
export function mapAccountDetails(raw: WireAccountDetail[] | null | undefined): AccountDetail[] | undefined {
  const rows = (raw ?? [])
    .filter((d) => (d.label ?? "") !== "" && (d.value ?? "") !== "")
    .map((d) => ({ label: d.label as string, value: d.value as string, hint: d.hint || undefined, short: d.short || undefined }));
  return rows.length ? rows : undefined;
}

/* accountLine is the compact account text of a provider card: the email
   (or plan) followed by the short details in brackets, e.g.
   "dev@example.com (Premium)". */
export function accountLine(c: Pick<ProviderConnection, "email" | "plan" | "details">): string {
  const base = c.email || c.plan || "logged in";
  const short = (c.details ?? []).filter((d) => d.short && d.value !== "").map((d) => d.value);
  return short.length ? `${base} (${short.join(", ")})` : base;
}

interface WireProviderConnection {
  type: string;
  name: string;
  connected?: boolean;
  account_unknown?: boolean;
  email?: string;
  plan?: string;
  org?: string;
  auth_method?: string;
  details?: WireAccountDetail[] | null;
  usage_supported?: boolean;
  usage_err?: string;
  usage_pending?: boolean;
  usage_checking?: boolean;
  usage_fetched_at?: string;
  usage_age_s?: number;
  usage_next_s?: number;
  usage_last_err?: string;
  usage_rate_limited?: boolean;
  usage_fails?: number;
  windows?: { key?: string; utilization?: number; resets_at?: string }[] | null;
  saved_resets?: WireSavedResets | null;
}

export function normalizeConnections(
  raw: { connections?: WireProviderConnection[] | null },
): ProviderConnection[] {
  return (raw?.connections ?? []).map((c) => ({
    type: c.type ?? "",
    name: c.name ?? "",
    connected: c.connected ?? false,
    accountUnknown: c.account_unknown ?? false,
    email: c.email ?? "",
    plan: c.plan ?? "",
    org: c.org ?? "",
    authMethod: c.auth_method ?? "",
    details: mapAccountDetails(c.details),
    usageSupported: c.usage_supported ?? false,
    usageErr: c.usage_err ?? "",
    usagePending: c.usage_pending ?? false,
    usageChecking: c.usage_checking ?? false,
    usageFetchedAt: c.usage_fetched_at ?? "",
    usageAgeS: c.usage_age_s ?? 0,
    usageNextS: c.usage_next_s ?? 0,
    usageLastErr: c.usage_last_err ?? "",
    usageRateLimited: c.usage_rate_limited ?? false,
    usageFails: c.usage_fails ?? 0,
    windows: (c.windows ?? []).map((w) => ({
      key: w.key ?? "",
      utilization: w.utilization ?? 0,
      resetsAt: w.resets_at ?? "",
    })),
    savedResets: parseSavedResets(c.saved_resets),
  }));
}

/* apiGetConnections fetches account + usage for every instance in one
   request. Separate from apiGetProviders so the list paints from the
   local-only payload first and fills these badges in when the remote
   usage probe returns. */
export async function apiGetConnections(): Promise<ProviderConnection[]> {
  const r = await get<{ connections?: WireProviderConnection[] | null }>(
    getBase() + "/api/providers/connections",
  );
  return normalizeConnections(r);
}

/* ── omp/opencode live CLI model list ─────────────────────────────────── */

export interface CLIModel {
  id: string;
  desc?: string;
  /** Listed by the CLI, but this account was refused it (model_not_found). */
  unavailable?: boolean;
  /** Recorded refusal reason, when the CLI gave one. */
  reason?: string;
  /** The model a turn with no pin runs (server's effective default). */
  default?: boolean;
}

/** GET /api/providers/{type}/{name}/cli-models — the CLI's own model list,
    cached server-side ~10 min (refresh=true re-runs the CLI), refusals
    marked: the raw list an unsaved filter is previewed over. The effective
    list comes from apiGetEffectiveLiveModels (the composer picker's own
    endpoint). `error` = a failed refresh over a stale list. */
export interface CLIModelsResponse {
  models: CLIModel[];
  hostedAllowed: boolean;
  /** "" when nothing is known yet (no harvest, no Refresh). */
  fetchedAt: string;
  /** "files" / "server" (read without the CLI) or "cli" (a Refresh). */
  source?: string;
  error?: string;
}

export async function apiGetCLIModels(base: string, type: string, name: string, refresh = false): Promise<CLIModelsResponse> {
  const r = await get<{ models?: CLIModel[]; hosted_allowed?: boolean; fetched_at?: string; source?: string; error?: string }>(
    `${base}/api/providers/${encodeURIComponent(type)}/${encodeURIComponent(name)}/cli-models${refresh ? "?refresh=1" : ""}`,
  );
  return {
    models: r.models ?? [],
    hostedAllowed: r.hosted_allowed ?? true,
    fetchedAt: r.fetched_at ?? "",
    source: r.source,
    error: r.error,
  };
}

/** GET /providers/options/{type}/{name}/models?all=1 — the instance's
    EFFECTIVE live list through the composer picker's own pipeline
    (ModelSets: saved filter, chosen Default first, refusals marked
    "unavailable", the default a spawn runs flagged), every level
    flattened. The same endpoint the wick provider page reads its live
    sets from, so the page and the picker cannot disagree. */
export async function apiGetEffectiveLiveModels(base: string, type: string, name: string): Promise<CLIModel[]> {
  const r = await get<{ models?: { id?: string; desc?: string; default?: boolean; unavailable?: boolean }[] | null }>(
    `${base}/providers/options/${encodeURIComponent(type)}/${encodeURIComponent(name)}/models?all=1`,
  );
  return (r?.models ?? [])
    .filter((m) => !!m.id)
    .map((m) => ({ id: m.id!, desc: m.unavailable ? undefined : m.desc, reason: m.unavailable ? m.desc : undefined, unavailable: m.unavailable, default: m.default }));
}

/** POST …/cli-models/recheck — forget one refusal so the next turn tries
    the model again (a second refusal records it again). */
export async function apiRecheckCLIModel(base: string, type: string, name: string, model: string): Promise<boolean> {
  const r = await post<{ cleared?: boolean }>(
    `${base}/api/providers/${encodeURIComponent(type)}/${encodeURIComponent(name)}/cli-models/recheck`,
    { model },
  );
  return !!r.cleared;
}

/** Hosted opencode models (opencode/…, opencode-go/…) — mirrors
    provider.IsOpencodeHostedModel. */
export function isOpencodeHostedModel(id: string): boolean {
  const p = id.split("/")[0];
  return p === "opencode" || p === "opencode-go";
}

export interface IdleCompactProbe {
  session_id: string;
  title: string;
  project: string;
  project_id: string;
  /* sub_agent: a sub-agent's session, never compacted. */
  sub_agent?: boolean;
  /* rule is the 1-based pattern line that matched, 0 for none. */
  rule: number;
  rule_text?: string;
  in_scope: boolean;
  enabled: boolean;
  session_provider?: string;
  same_provider: boolean;
  context_used: number;
  context_window: number;
  over_threshold: boolean;
}

/* apiIdleCompactProbe asks whether a session (link or id) would be
   compacted by this instance under the given, possibly unsaved, scope
   and patterns. */
export async function apiIdleCompactProbe(
  base: string,
  type: string,
  name: string,
  session: string,
  scope: string,
  match: string,
): Promise<IdleCompactProbe> {
  const resp = await fetch(
    `${base}/providers/idle-compact-probe/${encodeURIComponent(type)}/${encodeURIComponent(name)}`,
    {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/x-www-form-urlencoded", "Accept": "application/json" },
      body: new URLSearchParams({ session, scope, match }).toString(),
    },
  );
  const text = await resp.text().catch(() => "");
  if (!resp.ok) {
    let msg = text || `HTTP ${resp.status}`;
    try {
      msg = (JSON.parse(text) as { error?: string }).error || msg;
    } catch {
      /* not JSON */
    }
    throw new ApiError(resp.status, msg);
  }
  return JSON.parse(text) as IdleCompactProbe;
}

/* ── Failover ─────────────────────────────────────────────────────────
   Wire shapes of /providers/detail/{type}/{name}/failover, kept snake
   case like IdleCompactProbe: only FailoverCard reads them. */

export interface FailoverTarget {
  /* instance is the "type/name" tag; model_id the pin ("" = default). */
  instance: string;
  model_id?: string;
  /* Reasoning effort on this target ("" = its model default). */
  effort?: string;
}

export interface FailoverConfig {
  enabled: boolean;
  triggers: string[];
  chain: FailoverTarget[];
  recheck_minutes: number;
  return_home: boolean;
}

export interface FailoverResponse {
  config: FailoverConfig;
  warnings: { instance: string; message: string }[];
  /* errors: on GET what the stored chain no longer satisfies, on a
     refused POST why nothing was saved. */
  errors: string[];
  can_edit: boolean;
}

function failoverPath(base: string, type: string, name: string): string {
  return `${base}/providers/detail/${encodeURIComponent(type)}/${encodeURIComponent(name)}/failover`;
}

function normalizeFailover(r: Partial<FailoverResponse> | null | undefined): FailoverResponse {
  const c = r?.config;
  return {
    config: {
      enabled: c?.enabled ?? false,
      triggers: c?.triggers ?? [],
      chain: c?.chain ?? [],
      recheck_minutes: c?.recheck_minutes ?? 10,
      return_home: c?.return_home ?? true,
    },
    warnings: r?.warnings ?? [],
    errors: r?.errors ?? [],
    can_edit: r?.can_edit ?? false,
  };
}

export async function apiGetFailover(base: string, type: string, name: string): Promise<FailoverResponse> {
  return normalizeFailover(await get<Partial<FailoverResponse>>(failoverPath(base, type, name)));
}

/* apiSaveFailover stores the whole config. A refused save (400) is not
   thrown: it resolves with the server's errors so the card can list them
   next to the form. Anything else non-OK throws. */
export async function apiSaveFailover(base: string, type: string, name: string, cfg: FailoverConfig): Promise<FailoverResponse> {
  const resp = await fetch(failoverPath(base, type, name), {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json", "Accept": "application/json" },
    body: JSON.stringify(cfg),
  });
  const text = await resp.text().catch(() => "");
  let body: (Partial<FailoverResponse> & { error?: string }) | null = null;
  try {
    body = JSON.parse(text);
  } catch {
    /* not JSON */
  }
  if (resp.ok || (resp.status === 400 && body?.errors)) return normalizeFailover(body);
  throw new ApiError(resp.status, body?.error || text || `HTTP ${resp.status}`);
}

/* apiResetProviderHealth forgets the account's recorded failure. */
export async function apiResetProviderHealth(base: string, type: string, name: string): Promise<void> {
  await post<unknown>(`${failoverPath(base, type, name)}/reset-health`);
}

/* apiFailoverOptions lists the instances the caller may pick, the same
   access-filtered list every provider picker reads. */
export async function apiFailoverOptions(base: string): Promise<ProviderListItem[]> {
  return (await get<ProviderListItem[] | null>(`${base}/providers/options`)) ?? [];
}

/* apiFailoverOptionModels backs ProviderPicker's lazy model loader; the
   caller attaches the list stamp (withModelListMeta). */
export async function apiFailoverOptionModels(
  base: string,
  optionValue: string,
  opts?: { entry?: string; refresh?: boolean },
): Promise<{ models?: ComposerModelOption[] | null; fetched_at?: string; source?: string; can_refresh?: boolean }> {
  const s = optionValue.indexOf("/");
  const type = s < 0 ? optionValue : optionValue.slice(0, s);
  const name = s < 0 ? optionValue : optionValue.slice(s + 1);
  const q = new URLSearchParams();
  if (opts?.entry) q.set("entry", opts.entry);
  if (opts?.refresh) q.set("refresh", "1");
  const qs = q.toString();
  return get(`${base}/providers/options/${encodeURIComponent(type)}/${encodeURIComponent(name)}/models${qs ? `?${qs}` : ""}`);
}

/** What a provider + model offers for reasoning effort (a failover target's
    effort step, shown once its model is picked). */
export async function apiProviderEffort(base: string, provider: string, model: string): Promise<EffortInfo> {
  return get<EffortInfo>(`${base}/providers/effort?${new URLSearchParams({ provider, model }).toString()}`);
}
