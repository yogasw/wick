import { apiDelete, apiGet, apiPost, apiPostSSE } from "@wick-fe/common-api";
import type {
  ConnectorDef,
  ConnectorList,
  ConnectorDetail,
  HealthCheckResult,
  TestMeta,
  TestRunResult,
  HistoryResult,
  HistoryFilter,
  AccountDetail,
  CustomMeta,
  CustomDraftResult,
  Draft,
  SaveDraftResult,
  McpServerForm,
  McpServerFormResult,
  McpTestResult,
  McpGroupPreviewResult,
  McpTool,
  McpOAuthStartResult,
  McpOAuthStatusResult,
  JobDetail,
  JobSettings,
  JobRunResult,
  ToolDetail,
  AuditResult,
  AuditFilter,
  AuditRunDetail,
  CodeRunResult,
  CodeRunFilter,
  ConnectorSharing,
  ShareAction,
} from "./types.js";

/* Connector definitions live at the server-absolute /manager/api surface
   (the SPA itself is mounted at /manager). */
export async function listConnectors(): Promise<ConnectorDef[]> {
  const r = await apiGet<Partial<ConnectorDef>[] | null>("/manager/api/connectors");
  return (r ?? []).map((c) => ({
    key: c.key ?? "",
    name: c.name ?? "",
    description: c.description ?? "",
    category: c.category ?? "",
    category_desc: c.category_desc ?? "",
    icon: c.icon ?? "",
    op_count: c.op_count ?? 0,
    active_count: c.active_count ?? 0,
    needs_setup_count: c.needs_setup_count ?? 0,
    disabled_count: c.disabled_count ?? 0,
    system: c.system ?? false,
    custom: c.custom ?? false,
    custom_source: c.custom_source ?? "",
    needs_reload: c.needs_reload ?? false,
    disabled: c.disabled ?? false,
    disabled_type: c.disabled_type ?? false,
    visibility: c.visibility ?? "everyone",
    can_share: c.can_share ?? false,
  }));
}

function connBase(key: string): string {
  return `/manager/api/connectors/${encodeURIComponent(key)}`;
}

function rowBase(key: string, id: string): string {
  return `${connBase(key)}/${encodeURIComponent(id)}`;
}

export async function getConnector(key: string): Promise<ConnectorList> {
  const r = await apiGet<ConnectorList>(connBase(key));
  return { ...r, rows: r.rows ?? [] };
}

export async function reloadConnector(key: string): Promise<{ ok: boolean }> {
  return apiPost<{ ok: boolean }>(`${connBase(key)}/reload`);
}

/* Connector-TYPE off-switch (admin-only): hide/show the whole connector type
   from the LLM. Distinct from the per-row toggleConnectorDisabled. */
export async function setConnectorTypeDisabled(
  key: string,
  disabled: boolean,
): Promise<{ disabled_type: boolean }> {
  const verb = disabled ? "type-disable" : "type-enable";
  return apiPost<{ disabled_type: boolean }>(`${connBase(key)}/${verb}`);
}

/* Connector-TYPE sharing (Share dialog). Owner shares by email; admins also
   link tags and open the connector to everyone. */
export async function getConnectorSharing(key: string): Promise<ConnectorSharing> {
  return apiGet<ConnectorSharing>(`${connBase(key)}/sharing`);
}

export async function setConnectorSharing(key: string, req: ShareAction): Promise<ConnectorSharing> {
  return apiPost<ConnectorSharing>(`${connBase(key)}/sharing`, req);
}

export async function getConnectorRow(key: string, id: string): Promise<ConnectorDetail> {
  const r = await apiGet<ConnectorDetail>(rowBase(key, id));
  return {
    ...r,
    fields: r.fields ?? [],
    operations: r.operations ?? [],
    accounts: r.accounts ?? [],
  };
}

export async function createConnectorRow(key: string): Promise<string> {
  const r = await apiPost<{ id: string }>(`${connBase(key)}/new`);
  return r.id;
}

export async function setConnectorConfig(
  key: string,
  id: string,
  configKey: string,
  value: string,
): Promise<void> {
  await apiPost(`${rowBase(key, id)}/configs/${encodeURIComponent(configKey)}`, { value });
}

/* Empties a stored config value. The save endpoint treats a blank secret as
   "keep", so this separate DELETE is the only way to remove a stored secret.
   The server refuses required, locked and env-overridden fields. */
export async function clearConnectorConfig(key: string, id: string, configKey: string): Promise<void> {
  await apiDelete(`${rowBase(key, id)}/configs/${encodeURIComponent(configKey)}`);
}

export async function setConnectorLabel(key: string, id: string, label: string): Promise<void> {
  await apiPost(`${rowBase(key, id)}/label`, { label });
}

/* Per-instance AI-facing description (appended to the module description in
   wick_list/wick_get). Empty string clears it. */
export async function setConnectorDescription(key: string, id: string, description: string): Promise<void> {
  await apiPost(`${rowBase(key, id)}/description`, { description });
}

export async function toggleConnectorDisabled(key: string, id: string): Promise<boolean> {
  const r = await apiPost<{ disabled: boolean }>(`${rowBase(key, id)}/disable`);
  return r.disabled;
}

/* Per-user "Hide for me" — idempotent set (not a toggle), so a double click
   cannot flip it back. Returns the stored state. */
export async function setConnectorHidden(key: string, id: string, hidden: boolean): Promise<boolean> {
  const r = await apiPost<{ hidden: boolean; hidden_ids: string[] }>(`${rowBase(key, id)}/hide`, { hidden });
  return r.hidden;
}

export async function deleteConnectorRow(key: string, id: string): Promise<void> {
  await apiPost(`${rowBase(key, id)}/delete`);
}

export async function runHealthCheck(key: string, id: string, accountId?: string): Promise<HealthCheckResult> {
  const account = accountId ? `/accounts/${encodeURIComponent(accountId)}` : "";
  return apiPost<HealthCheckResult>(`${rowBase(key, id)}${account}/health-check`);
}

/* Save the caller's own values for a per-user token instance (bearer /
   custom header MCP). The server checks them against the MCP server first,
   so a wrong token rejects with its reason. */
export async function saveMyToken(url: string, values: Record<string, string>): Promise<{ ok: boolean; account: string }> {
  return apiPost<{ ok: boolean; account: string }>(url, { values });
}

/* Probe ONE instance's stored credentials. Resolves with ok=false and a
   reason for a refused/expired token — that's a verdict about the account,
   not a transport failure, so it does not reject. */
export async function testInstanceAuth(
  key: string,
  id: string,
): Promise<import("./types.js").InstanceAuthTestResult> {
  return apiPost<import("./types.js").InstanceAuthTestResult>(`${rowBase(key, id)}/test-auth`);
}

/* Re-sync a custom MCP connector's tool catalog. instanceID probes under
   that instance's own OAuth account (servers may list different tools per
   account); omit it to probe with the connector's default credentials. */
export async function resyncMcpTools(
  key: string,
  instanceID?: string,
): Promise<{ ok: boolean; operations: number }> {
  const q = instanceID ? `?instance_id=${encodeURIComponent(instanceID)}` : "";
  return apiPost<{ ok: boolean; operations: number }>(`${connBase(key)}/resync-tools${q}`);
}

/* Per-row admin controls (Phase 7a). Each POSTs JSON to a /manager/api
   twin of the legacy templ form-post route, reusing the same services +
   permission gates server-side. */

export async function setConnectorRateLimit(key: string, id: string, rpm: number): Promise<number> {
  const r = await apiPost<{ rate_limit_rpm: number }>(`${rowBase(key, id)}/rate-limit`, { rpm });
  return r.rate_limit_rpm;
}

export async function duplicateConnectorRow(key: string, id: string): Promise<string> {
  const r = await apiPost<{ id: string }>(`${rowBase(key, id)}/duplicate`);
  return r.id;
}

export interface AccessPolicy {
  allow_others_configure: boolean;
  allow_others_connect_sso: boolean;
  enable_sso: boolean;
  multi_account: boolean;
  /* false (default) = each connected account is private to the user who
     connected it; true = every user with tag access sees the whole pool. */
  allow_others_see_accounts: boolean;
}

export async function setConnectorAccessPolicy(
  key: string,
  id: string,
  policy: AccessPolicy,
): Promise<void> {
  await apiPost(`${rowBase(key, id)}/access-policy`, policy);
}

export async function setConnectorSessionConfig(
  key: string,
  id: string,
  allow: boolean,
): Promise<boolean> {
  const r = await apiPost<{ allow_session_config: boolean }>(`${rowBase(key, id)}/session-config`, {
    allow_session_config: allow,
  });
  return r.allow_session_config;
}

/* Saving false also clears the stored instance user_token / refresh_token,
   so posting false again is how a leftover legacy value is removed. */
export async function setConnectorSharedCredential(
  key: string,
  id: string,
  allow: boolean,
): Promise<boolean> {
  const r = await apiPost<{ allow_shared_credential: boolean }>(`${rowBase(key, id)}/shared-credential`, {
    allow_shared_credential: allow,
  });
  return r.allow_shared_credential;
}

export async function toggleConnectorOperation(
  key: string,
  id: string,
  opKey: string,
  enabled: boolean,
): Promise<boolean> {
  const r = await apiPost<{ enabled: boolean }>(
    `${rowBase(key, id)}/operations/${encodeURIComponent(opKey)}`,
    { enabled },
  );
  return r.enabled;
}

export async function bulkToggleOperations(
  key: string,
  id: string,
  enabled: boolean,
  ops: string[] = [],
): Promise<void> {
  await apiPost(`${rowBase(key, id)}/operations/bulk`, { enabled, ops });
}

export async function disconnectConnectorAccount(
  key: string,
  id: string,
  accountId: string,
): Promise<void> {
  await apiPost(`${rowBase(key, id)}/accounts/${encodeURIComponent(accountId)}/disconnect`);
}

export async function setAccountDisabledOps(
  key: string,
  id: string,
  accountId: string,
  disabledOps: string[],
): Promise<void> {
  await apiPost(`${rowBase(key, id)}/accounts/${encodeURIComponent(accountId)}/ops`, {
    disabled_ops: disabledOps,
  });
}

export async function getTestMeta(key: string, id: string): Promise<TestMeta> {
  const r = await apiGet<TestMeta>(`${rowBase(key, id)}/test-meta`);
  return { ...r, ops: r.ops ?? [], accounts: r.accounts ?? [] };
}

export async function runConnectorTest(
  key: string,
  id: string,
  operation: string,
  input: Record<string, string>,
  accountId: string,
): Promise<TestRunResult> {
  return apiPost<TestRunResult>(`${rowBase(key, id)}/test`, {
    operation,
    input,
    account_id: accountId,
  });
}

/* Live-browser sessions (playwright_browser only). The row detail page shows an
 * Active sessions section — list + kill. Same endpoints the conversation
 * BrowserPanel uses; key is fixed to playwright_browser. */
export type BrowserTab = { index: number; url: string; title: string };
export type BrowserSession = {
  session_id: string;
  pid: number;
  browser: string;
  created: string;
  tabs: BrowserTab[] | null;
};

export async function listBrowserSessions(id: string): Promise<BrowserSession[]> {
  const r = await apiGet<{ sessions?: BrowserSession[] }>(
    `${rowBase("playwright_browser", id)}/browser/sessions`,
  );
  return r.sessions ?? [];
}

export async function closeBrowserSession(id: string, session: string): Promise<void> {
  await apiPost(
    `${rowBase("playwright_browser", id)}/browser/sessions/${encodeURIComponent(session)}/close`,
  );
}

export type BrowserExtension = {
  id: string;
  name: string;
  version: string;
  size: number;
};

const extBase = (id: string) => `${rowBase("playwright_browser", id)}/browser/extensions`;

export async function listBrowserExtensions(id: string): Promise<BrowserExtension[]> {
  const r = await apiGet<{ extensions?: BrowserExtension[] }>(extBase(id));
  return r.extensions ?? [];
}

// Upload is multipart (a .zip/.crx file), so it bypasses the JSON apiPost helper
// and posts a FormData body directly. Returns the installed extension summary.
export async function uploadBrowserExtension(id: string, file: File): Promise<BrowserExtension> {
  const fd = new FormData();
  fd.append("file", file);
  const res = await fetch(`${extBase(id)}/upload`, { method: "POST", body: fd, credentials: "same-origin" });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data?.error || `Upload failed (${res.status})`);
  return data as BrowserExtension;
}

export async function addBrowserExtensionFromStore(id: string, storeId: string): Promise<BrowserExtension> {
  return apiPost<BrowserExtension>(`${extBase(id)}/from-store`, { id: storeId });
}

export async function removeBrowserExtension(id: string, extId: string): Promise<void> {
  await apiPost(`${extBase(id)}/${encodeURIComponent(extId)}/remove`);
}

const customBase = "/manager/api/connectors/custom";

export async function getCustomMeta(): Promise<CustomMeta> {
  const r = await apiGet<CustomMeta>(`${customBase}/meta`);
  return { ai_providers: r.ai_providers ?? [], categories: r.categories ?? [] };
}

export async function getCustomDraft(defID: string): Promise<CustomDraftResult> {
  return apiGet<CustomDraftResult>(`${customBase}/${encodeURIComponent(defID)}/draft`);
}

export async function parseCustomPaste(
  parser: string,
  provider: string,
  paste: string,
): Promise<Draft> {
  return apiPost<Draft>(`${customBase}/parse`, { parser, provider, paste });
}

export async function saveCustomDraft(draft: Draft): Promise<SaveDraftResult> {
  return apiPost<SaveDraftResult>(`${customBase}/save`, draft);
}

export async function updateCustomDraft(defID: string, draft: Draft): Promise<SaveDraftResult> {
  return apiPost<SaveDraftResult>(`${customBase}/${encodeURIComponent(defID)}/save`, draft);
}

export async function deleteCustomDef(defID: string): Promise<void> {
  await apiPost(`${customBase}/${encodeURIComponent(defID)}/delete`);
}

/* Rename a custom connector's display name. The connector key is immutable
   server-side, so instances, access tags, and MCP tool ids are unaffected. */
export async function renameCustomDef(defID: string, name: string): Promise<void> {
  await apiPost(`${customBase}/${encodeURIComponent(defID)}/rename`, { name });
}

export async function setCustomDefDisabled(defID: string, disabled: boolean): Promise<boolean> {
  const verb = disabled ? "disable" : "enable";
  const r = await apiPost<{ disabled: boolean }>(`${customBase}/${encodeURIComponent(defID)}/${verb}`);
  return r.disabled;
}

/* MCP server form. The test/save/oauth endpoints live on the legacy
   /manager/connectors/custom/mcp-servers/* surface (already JSON, reused
   verbatim); only the edit-mode prefill has a /manager/api/ twin. */
const mcpBase = "/manager/connectors/custom/mcp-servers";

export async function getMcpServerForm(id: string): Promise<McpServerFormResult> {
  const r = await apiGet<McpServerFormResult>(
    `/manager/api/connectors/custom/mcp-servers/edit?id=${encodeURIComponent(id)}`,
  );
  return { ...r, tools: r.tools ?? [] };
}

export async function testMcpServer(form: McpServerForm): Promise<McpTestResult> {
  return apiPost<McpTestResult>(`${mcpBase}/test`, form);
}

/* Dry-run a grouping recipe over the tools the form holds; suggest=true
   guesses one first. Nothing is saved. */
export async function previewMcpGrouping(
  tools: McpTool[],
  rules: string,
  suggest = false,
): Promise<McpGroupPreviewResult> {
  return apiPost<McpGroupPreviewResult>(`${mcpBase}/grouping/preview`, { tools, rules, suggest });
}

export async function saveMcpServer(
  form: McpServerForm,
  testedOk: boolean,
  id: string,
): Promise<{ redirect?: string }> {
  return apiPost<{ redirect?: string }>(`${mcpBase}/save`, { form, tested_ok: testedOk, id });
}

export async function startMcpOAuth(form: McpServerForm): Promise<McpOAuthStartResult> {
  return apiPost<McpOAuthStartResult>(`${mcpBase}/oauth/start`, { form });
}

export async function getMcpOAuthStatus(loginId: string): Promise<McpOAuthStatusResult> {
  return apiGet<McpOAuthStatusResult>(
    `${mcpBase}/oauth/status?login_id=${encodeURIComponent(loginId)}`,
  );
}

/* Jobs + tools live at the server-absolute /manager/api surface, like the
   connector endpoints — the SPA mount base is ignored by the api client. */
function jobBase(key: string): string {
  return `/manager/api/jobs/${encodeURIComponent(key)}`;
}

export async function getJob(key: string): Promise<JobDetail> {
  const r = await apiGet<JobDetail>(jobBase(key));
  return { ...r, fields: r.fields ?? [] };
}

export async function updateJobSettings(key: string, settings: JobSettings): Promise<void> {
  await apiPost(`${jobBase(key)}/settings`, settings);
}

export async function setJobConfig(key: string, configKey: string, value: string): Promise<void> {
  await apiPost(`${jobBase(key)}/configs/${encodeURIComponent(configKey)}`, { value });
}

export async function runJob(key: string): Promise<string> {
  const r = await apiPost<{ run_id: string }>(`${jobBase(key)}/run`);
  return r.run_id;
}

export async function cancelJob(key: string): Promise<void> {
  await apiPost(`${jobBase(key)}/cancel`);
}

export async function getJobRun(key: string, runID: string): Promise<JobRunResult> {
  return apiGet<JobRunResult>(`${jobBase(key)}/runs/${encodeURIComponent(runID)}`);
}

export async function getTool(key: string): Promise<ToolDetail> {
  const r = await apiGet<ToolDetail>(`/manager/api/tools/${encodeURIComponent(key)}`);
  return { ...r, fields: r.fields ?? [] };
}

export async function setToolConfig(key: string, configKey: string, value: string): Promise<void> {
  await apiPost(`/manager/api/tools/${encodeURIComponent(key)}/configs/${encodeURIComponent(configKey)}`, { value });
}

/* AUDIT_FILTER_KEYS are the AuditFilter fields sent as query params, in
   the order the URL shows them. */
export const AUDIT_FILTER_KEYS = [
  "connector", "instance", "op", "source", "status", "user", "session", "error", "min_ms", "max_ms", "from", "to",
] as const;

export async function getAuditRuns(filter: AuditFilter): Promise<AuditResult> {
  const params = new URLSearchParams();
  for (const k of AUDIT_FILTER_KEYS) {
    const v = filter[k];
    if (v) params.set(k, v);
  }
  if (filter.page > 1) params.set("page", String(filter.page));
  const qs = params.toString();
  const path = qs ? `/manager/api/runs?${qs}` : "/manager/api/runs";
  const r = await apiGet<AuditResult>(path);
  return { ...r, runs: r.runs ?? [] };
}

export async function getAuditRun(id: string): Promise<AuditRunDetail> {
  return apiGet<AuditRunDetail>(`/manager/api/runs/${encodeURIComponent(id)}`);
}

export async function getCodeRuns(filter: CodeRunFilter): Promise<CodeRunResult> {
  const params = new URLSearchParams();
  for (const k of ["user", "project", "via", "status", "script", "from", "to"] as const) {
    if (filter[k]) params.set(k, filter[k]);
  }
  if (filter.page > 1) params.set("page", String(filter.page));
  const qs = params.toString();
  const r = await apiGet<CodeRunResult>(qs ? `/manager/api/codemode-runs?${qs}` : "/manager/api/codemode-runs");
  return { ...r, runs: r.runs ?? [] };
}

/* The per-account read model: which operations apply to this identity, and
   whether each one is inherited or overridden. */
export async function getConnectorAccount(
  key: string,
  id: string,
  accountId: string,
): Promise<AccountDetail> {
  const r = await apiGet<AccountDetail>(`${rowBase(key, id)}/accounts/${encodeURIComponent(accountId)}`);
  return { ...r, ops: r.ops ?? [] };
}

/* One operation per call, not the whole map: a stale tab writing a whole map
   would silently revert everything somebody else changed meanwhile. */
export async function setAccountOpState(
  key: string,
  id: string,
  accountId: string,
  opKey: string,
  state: "inherit" | "on" | "off",
): Promise<void> {
  await apiPost<{ key: string; state: string }>(
    `${rowBase(key, id)}/accounts/${encodeURIComponent(accountId)}/ops/${encodeURIComponent(opKey)}`,
    { state },
  );
}

export async function getConnectorHistory(
  key: string,
  id: string,
  filter: HistoryFilter,
): Promise<HistoryResult> {
  const params = new URLSearchParams();
  if (filter.op) params.set("op", filter.op);
  if (filter.source) params.set("source", filter.source);
  if (filter.status) params.set("status", filter.status);
  if (filter.user) params.set("user", filter.user);
  if (filter.credential) params.set("credential", filter.credential);
  if (filter.page > 1) params.set("page", String(filter.page));
  const qs = params.toString();
  const path = qs ? `${rowBase(key, id)}/history?${qs}` : `${rowBase(key, id)}/history`;
  const r = await apiGet<HistoryResult>(path);
  return { ...r, runs: r.runs ?? [], ops: r.ops ?? [], users: r.users ?? [], credentials: r.credentials ?? [] };
}

/* Kill one in-flight run (the per-run Cancel button on a "running" history row).
   Cancels the op's context server-side so it unwinds and finalizes as
   "cancelled". reclaimed=true means the row was a stale leftover reclaimed
   rather than an active op that was cancelled. */
export async function cancelConnectorRun(
  key: string,
  id: string,
  runID: string,
): Promise<{ cancelled: boolean; reclaimed?: boolean }> {
  return apiPost<{ cancelled: boolean; reclaimed?: boolean }>(
    `${rowBase(key, id)}/runs/${encodeURIComponent(runID)}/cancel`,
  );
}

/* Plugin marketplace. Listing is readable by any logged-in user; the
   actions below are admin-only server-side. Backed by internal/manager/plugins_api.go. */
export async function listPlugins(allKinds = false): Promise<import("./types.js").PluginsList> {
  return apiGet<import("./types.js").PluginsList>("/manager/api/plugins" + (allKinds ? "?all=1" : ""));
}
/* Install/update progress phases streamed over SSE by plugins_api.go.
   pct is the download percentage while phase==="downloading" (-1 = unknown
   size). "error" carries a message; "done" is the terminal success frame. */
export type PluginProgress =
  | { phase: "downloading" | "verifying" | "replacing" | "done"; pct: number }
  | { phase: "error"; error: string };

export async function installPlugin(name: string, kind?: string): Promise<{ ok: boolean }> {
  return apiPost<{ ok: boolean }>("/manager/api/plugins/install", { name, kind });
}
export async function updatePlugin(key: string): Promise<{ ok: boolean; version?: string }> {
  return apiPost<{ ok: boolean; version?: string }>(
    `/manager/api/plugins/${encodeURIComponent(key)}/update`,
  );
}

export async function refreshOfficialPluginCatalog(): Promise<{ ok: boolean; count: number }> {
  return apiPost<{ ok: boolean; count: number }>("/manager/api/plugins/catalog/refresh", {});
}

/* Streaming variants: same endpoints, but with Accept: text/event-stream so the
   server streams staged progress. onProgress fires per phase / percent tick.
   Resolves when the stream ends; rejects (via APIError) on an "error" frame. */
export async function updatePluginStream(
  key: string,
  onProgress: (p: PluginProgress) => void,
  signal?: AbortSignal,
  kind?: string,
): Promise<void> {
  return streamInstall(`/manager/api/plugins/${encodeURIComponent(key)}/update${kind ? "?kind=" + encodeURIComponent(kind) : ""}`, onProgress, signal);
}

async function streamInstall(
  path: string,
  onProgress: (p: PluginProgress) => void,
  signal?: AbortSignal,
): Promise<void> {
  let failed: string | null = null;
  await apiPostSSE<PluginProgress & { error?: string }>(
    path,
    (p) => {
      onProgress(p);
      if (p.phase === "error") failed = p.error ?? "install failed";
    },
    signal,
  );
  if (failed) throw new Error(failed);
}
export async function setPluginEnabled(key: string, enabled: boolean): Promise<{ ok: boolean }> {
  const verb = enabled ? "enable" : "disable";
  return apiPost<{ ok: boolean }>(`/manager/api/plugins/${encodeURIComponent(key)}/${verb}`);
}
/* Uninstalls a plugin of any kind; kind picks one when a connector and a
   tool share a key. Its config stays for a reinstall. */
export async function removePlugin(key: string, kind?: string): Promise<{ ok: boolean }> {
  const q = kind ? `?kind=${encodeURIComponent(kind)}` : "";
  return apiPost<{ ok: boolean }>(`/manager/api/plugins/${encodeURIComponent(key)}/remove${q}`);
}

/* Installed plugins across every kind, with where each came from
   (plugins_installed_api.go). Every URL is token-free: source_url is the
   GitHub repo page or the index URL without userinfo/query; private sources
   only get their release page as download_url. */
export type PluginOrigin = "official" | "source" | "url-zip" | "upload" | "local";
export interface InstalledPlugin {
  key: string;
  name: string;
  kind: "connector" | "tool" | "job" | "service";
  version: string;
  enabled: boolean;
  detail_path: string;
  external_url?: string; // link-only tool: opens this URL in a new tab
  origin: PluginOrigin;
  source_id?: string;
  source_name?: string;
  source_url?: string;
  last_check_at?: string;
  latest_version?: string;
  update_available: boolean;
  download_url?: string;
  last_health_at?: string;
  last_health_ok: boolean;
  last_health_detail?: string;
  // What the running wick does with it: active = loaded, pending = installed
  // moments ago and about to load, error = enabled but not loaded
  // (status_detail says why). Absent on older servers.
  status?: "active" | "disabled" | "error" | "pending";
  status_detail?: string;
}
export interface OfficialCatalog {
  url: string;
  plugins: number;
  last_check_at?: string;
  error?: string;
}
export function listInstalledPlugins(): Promise<{ plugins: InstalledPlugin[]; official: OfficialCatalog; is_admin: boolean }> {
  return apiGet("/manager/api/plugins/installed");
}

/* ── Service plugins (always-on, /x/{key}) ── */

export type ServiceRoute = { prefix: string; auth: "public" | "token" | "wick-session" | "wick-admin" };
export type ServiceStatus = {
  state: "stopped" | "starting" | "running" | "backoff" | "sleeping";
  restarts: number;
  started_at?: string;
  next_start?: string;
  last_error?: string;
  /* Auto-off: when it last went to sleep, last request/turn, last wake time. */
  slept_at?: string;
  last_active?: string;
  last_wake_ms?: number;
};
export type ServiceAutoOffMode = "default" | "on" | "off";
/* What the plugin declares (supported/reason/default idle), what the admin
   set (mode/idle), and the effective result (enabled, forced = overridden). */
export type ServiceAutoOff = {
  supported: boolean;
  reason?: string;
  default_idle_seconds: number;
  mode: ServiceAutoOffMode;
  idle_seconds: number;
  enabled: boolean;
  forced: boolean;
};
export type ServiceToken = { id: string; name: string; hint: string; created_at: string; last_used?: string };
export type ServicePlugin = {
  key: string;
  name: string;
  description?: string;
  version: string;
  path: string;
  status: ServiceStatus;
  routes: ServiceRoute[];
  admin_page?: string;
  capabilities?: string[];
  callback_scopes?: string[];
  callback_revoked: boolean;
  auto_off?: ServiceAutoOff;
  /* Manifest config rows; a secret's value is never sent (has_value only). */
  configs?: ServiceConfigField[];
  tokens?: ServiceToken[];
  logs?: string[];
};
export type ServiceConfigField = {
  key: string;
  value: string;
  type?: string;
  options?: string;
  description?: string;
  is_secret: boolean;
  has_value: boolean;
  required: boolean;
};
export type ServiceTokenSecret = { token: ServiceToken; secret: string };

const serviceBase = (key: string) => `/manager/api/service-plugins/${encodeURIComponent(key)}`;

/* Admin-only; non-admins get an error and simply see no service section. */
export function listServicePlugins(): Promise<ServicePlugin[]> {
  return apiGet<ServicePlugin[]>("/manager/api/service-plugins");
}

export function getServicePlugin(key: string): Promise<ServicePlugin> {
  return apiGet<ServicePlugin>(serviceBase(key));
}

export function serviceAction(key: string, action: "start" | "stop" | "restart" | "callback-revoke" | "callback-allow"): Promise<ServicePlugin> {
  return apiPost<ServicePlugin>(`${serviceBase(key)}/${action}`);
}

/* Saves config values (an empty secret keeps the stored one); wick pushes
   them to the running plugin, restarting it when it cannot take a push. */
export function setServiceConfig(key: string, values: Record<string, string>): Promise<ServicePlugin> {
  return apiPost<ServicePlugin>(`${serviceBase(key)}/config`, { values });
}

/* Admin override of auto-off; forcing "on" while the plugin says it cannot
   auto-off needs confirm. idleSeconds 0 = the plugin's default. */
export function setServiceAutoOff(key: string, mode: ServiceAutoOffMode, idleSeconds: number, confirm = false): Promise<ServicePlugin> {
  return apiPost<ServicePlugin>(`${serviceBase(key)}/auto-off`, { mode, idle_seconds: idleSeconds, confirm });
}

export function generateServiceToken(key: string, name: string): Promise<ServiceTokenSecret> {
  return apiPost<ServiceTokenSecret>(`${serviceBase(key)}/tokens`, { name });
}

export function rotateServiceToken(key: string, id: string): Promise<ServiceTokenSecret> {
  return apiPost<ServiceTokenSecret>(`${serviceBase(key)}/tokens/${encodeURIComponent(id)}/rotate`);
}

export function revokeServiceToken(key: string, id: string): Promise<void> {
  return apiDelete<void>(`${serviceBase(key)}/tokens/${encodeURIComponent(id)}`);
}

/* ── Plugin sources (Admin → Plugins). Backed by internal/manager/plugin_sources_api.go.
   Reading is open to any logged-in user; every action is admin-only. The PAT is
   write-only: responses only carry has_pat. ── */

export type PluginSource = {
  id: string;
  name: string;
  type: "url" | "github";
  url?: string;
  repo?: string;
  private: boolean;
  has_pat: boolean;
  pub_key?: string;
  key_filter?: string;
  allow_prerelease: boolean;
  auto_update: boolean;
  poll_minutes: number;
  enabled: boolean;
  last_check_at?: string;
  last_status?: string;
  last_error?: string;
  plugins: number;
};
export type PluginSourceInput = {
  name?: string;
  type: "url" | "github";
  url?: string;
  repo?: string;
  private?: boolean;
  pat?: string;
  pub_key?: string;
  key_filter?: string;
  allow_prerelease?: boolean;
  auto_update?: boolean;
  poll_minutes?: number;
};
export type SourceStep = { n: number; name: string; status: "ok" | "fail" | "skip"; message: string };
export type AvailablePlugin = {
  source_id: string;
  source_name: string;
  key: string;
  kind: string;
  name: string;
  description?: string;
  version: string;
  installed_version?: string;
  arch_ok: boolean;
  os_arch: string[];
};
export type PluginSourceStatus = {
  key: string;
  kind: string;
  source_id?: string;
  source_name?: string;
  installed_version?: string;
  available_version?: string;
  is_admin: boolean;
};

const sourcesBase = "/manager/api/plugin-sources";

export function listPluginSources(): Promise<{ sources: PluginSource[]; is_admin: boolean }> {
  return apiGet(sourcesBase);
}
export function savePluginSource(input: PluginSourceInput, id?: string): Promise<PluginSource> {
  return apiPost(id ? `${sourcesBase}/${encodeURIComponent(id)}` : sourcesBase, input);
}
export function deletePluginSource(id: string): Promise<{ ok: boolean }> {
  return apiDelete(`${sourcesBase}/${encodeURIComponent(id)}`);
}
export function testPluginSource(id: string): Promise<{ steps: SourceStep[] }> {
  return apiPost(`${sourcesBase}/${encodeURIComponent(id)}/test`);
}
// Test an unsaved source from the Add form; nothing is stored. id tests an
// edit so a stored PAT is used when the field is left empty.
export function testPluginSourceInput(input: PluginSourceInput, id?: string): Promise<{ steps: SourceStep[] }> {
  return apiPost(`${sourcesBase}/test${id ? `?id=${encodeURIComponent(id)}` : ""}`, input);
}
export function checkPluginSource(id: string): Promise<{ updates?: string[] | null }> {
  return apiPost(`${sourcesBase}/${encodeURIComponent(id)}/check`);
}
export function installFromSource(id: string, key: string): Promise<{ ok: boolean; version: string }> {
  return apiPost(`${sourcesBase}/${encodeURIComponent(id)}/install`, { key });
}
export function listAvailablePlugins(): Promise<{ available: AvailablePlugin[]; is_admin: boolean }> {
  return apiGet("/manager/api/plugin-available");
}
export function getPluginSourceStatus(key: string): Promise<PluginSourceStatus> {
  return apiGet(`/manager/api/plugins/${encodeURIComponent(key)}/source`);
}

/* Multipart upload: the shared JSON client cannot send FormData. */
export async function uploadPluginZip(file: File): Promise<{ key: string; kind: string; version: string }> {
  const form = new FormData();
  form.append("file", file);
  const res = await fetch("/manager/api/plugins/upload", { method: "POST", body: form, credentials: "same-origin" });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(body.error || `upload failed (${res.status})`);
  return body;
}

/* ── Plugin Host API access (Admin → Plugins → Host access) ────────────── */

export type HostAccessStatus = "allowed" | "blocked" | "undeclared" | "off-by-default" | "unknown";

export interface HostAccessItem {
  item: string;
  blocked: boolean;
  destructive: boolean;
}

export interface HostAccessScope {
  scope: string;
  label?: string;
  description?: string;
  declared: boolean;
  known: boolean;
  status: HostAccessStatus;
  reason?: string;
  /* "allow" / "block" = an admin decision; "" or absent = the default. */
  overlay?: "allow" | "block" | "";
  default_allow: boolean;
  destructive: boolean;
  sensitive: boolean;
  declarative: boolean;
  resource?: string;
  items?: HostAccessItem[];
  calls_24h: number;
  /* failed = every unsuccessful call; denied = refused with PermissionDenied. */
  failed_24h: number;
  denied_24h: number;
}

export interface PluginHostAccess {
  key: string;
  kind: string;
  version: string;
  declares: boolean;
  blocked_all: boolean;
  /* An admin revoked all Host API access (tokens and broker) until restored. */
  revoked: boolean;
  scopes: HostAccessScope[];
  item_count: number;
  calls_24h: number;
  failed_24h: number;
  denied_24h: number;
  last_call?: string;
}

export interface HostCall {
  ts: string;
  plugin: string;
  kind: string;
  rpc: string;
  scope: string;
  item?: string;
  user_id?: string;
  source?: string;
  ok: boolean;
  code?: string;
  duration_ms: number;
}

export interface HostCallPage {
  calls: HostCall[];
  total: number;
  page: number;
  limit: number;
}

const hostAccessBase = (key: string) => `/manager/api/plugin-host-access/${encodeURIComponent(key)}`;

/* Admin-only: plugins that declare (or were seen using) the Host API. */
export function listHostAccess(): Promise<PluginHostAccess[]> {
  return apiGet<PluginHostAccess[]>("/manager/api/plugin-host-access");
}

/* One plugin of any kind (the "What it can do" card). */
export function getHostAccess(key: string): Promise<PluginHostAccess> {
  return apiGet<PluginHostAccess>(hostAccessBase(key));
}

/* Turns a scope ON/OFF; null clears the admin decision back to the default. */
export function setHostScope(key: string, scope: string, allowed: boolean | null): Promise<PluginHostAccess> {
  return apiPost<PluginHostAccess>(`${hostAccessBase(key)}/scope`, { scope, allowed });
}

/* Blocks one declared item (✕) or lets it follow its scope again (↺). */
export function setHostItem(key: string, scope: string, item: string, blocked: boolean): Promise<PluginHostAccess> {
  return apiPost<PluginHostAccess>(`${hostAccessBase(key)}/item`, { scope, item, blocked });
}

export function setHostBlockAll(key: string, blocked: boolean): Promise<PluginHostAccess> {
  return apiPost<PluginHostAccess>(`${hostAccessBase(key)}/block-all`, { blocked });
}

export interface HostRevokeResult {
  access: PluginHostAccess;
  /* Live process tokens dropped by this revoke. */
  dropped: number;
  /* false when the plugin already was in the asked state. */
  changed: boolean;
}

/* Revokes (true) all Host API access of a plugin — its tokens and broker
   calls, persistently, every kind — or restores it (false). */
export function setHostRevoked(key: string, revoked: boolean): Promise<HostRevokeResult> {
  return apiPost<HostRevokeResult>(`${hostAccessBase(key)}/revoke`, { revoked });
}

export function listHostCalls(f: { plugin?: string; failed?: boolean; page?: number; limit?: number } = {}): Promise<HostCallPage> {
  const p = new URLSearchParams();
  if (f.plugin) p.set("plugin", f.plugin);
  if (f.failed) p.set("failed", "1");
  if (f.page && f.page > 1) p.set("page", String(f.page));
  if (f.limit) p.set("limit", String(f.limit));
  const qs = p.toString();
  return apiGet<HostCallPage>("/manager/api/plugin-host-calls" + (qs ? `?${qs}` : ""));
}
