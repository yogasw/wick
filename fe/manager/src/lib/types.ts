export interface ConnectorDef {
  key: string;
  name: string;
  description: string;
  category: string;
  category_desc: string;
  icon: string;
  op_count: number;
  active_count: number;
  needs_setup_count: number;
  disabled_count: number;
  system: boolean;
  custom: boolean;
  custom_source: string;
  needs_reload: boolean;
  disabled: boolean;
  /* Connector-TYPE off-switch (header kebab) — hidden from the LLM, still
     listed here with a Disabled badge. Distinct from `disabled` (every
     instance row is off). */
  disabled_type?: boolean;
  /* Connector-TYPE sharing: "everyone" or "restricted" (hidden from all but
     the people/tags it is shared with, its owner and admins). */
  visibility?: "everyone" | "restricted";
  /* True when the viewer may open the Share dialog (admin or owner). */
  can_share?: boolean;
}

export interface ConnectorRow {
  id: string;
  label: string;
  disabled: boolean;
  status: string;
  rate_limit_rpm: number;
  tags: string[] | null;
  /* Owner-only: row visible to its owner + admins until an admin adds a
     sharing tag. Drives the 🔒 Private chip vs the Everyone fallback. */
  private?: boolean;
  /* True when the caller may configure this row (admin, owner tag, or the
     row's allow-others-configure). Hides the row menu's configuring actions
     from a view-only viewer. */
  can_configure?: boolean;
  /* OAuth/SSO surface — present only for OAuth connector types. oauth.start_url
     is non-empty only when the caller may connect (SSO on + policy + client_id
     set), which drives whether the per-row Connect button renders. */
  oauth?: ConnectorOAuthMeta | null;
  enable_sso?: boolean;
  multi_account?: boolean;
  accounts?: ConnectorAccount[] | null;
  /* Per-instance MCP login state, present only for MCP-backed custom
     connectors whose server uses the oauth scheme. Each instance holds its
     own token against the shared server URL, so Connect / Re-connect is a
     row action. start_url is empty when the caller may not configure. */
  mcp_auth?: ConnectorMCPAuth | null;
  /* Per-user "Hide for me": the caller tucked this row away from their own
     list (and wick_list). Purely cosmetic — access is unchanged. */
  hidden_for_me?: boolean;
}

export interface ConnectorMCPAuth {
  connected: boolean;
  account: string;
  start_url: string;
  /* Token past its expiry with no refresh left — looks connected but every
     call will 401. Rendered as a red flag, not a reassuring account chip. */
  expired?: boolean;
  /* Last auth refusal stored on the instance (failed refresh, refused
     probe), so the red flag survives a reload until a token works again. */
  auth_error?: string;
  /* Per-instance auth probe endpoint; empty when the caller can't configure. */
  test_url?: string;
  /* Per-user (SSO) instance: holds no credential itself, each user connects
     their own account. account_count = accounts the viewer may see;
     mine_connected = the viewer connected theirs. */
  per_user?: boolean;
  account_count?: number;
  mine_connected?: boolean;
  connect_mine_url?: string;
  /* Per-user bearer / custom-header instance: "Connect my account" opens
     a form with these fields and POSTs { values } to connect_token_url. */
  token_fields?: Array<{ key: string; label: string }>;
  connect_token_url?: string;
}

export interface InstanceAuthTestResult {
  ok: boolean;
  error: string;
  latency_ms: number;
  tools: number;
}

export interface ConnectorList {
  key: string;
  name: string;
  description: string;
  icon: string;
  fixed: boolean;
  op_count: number;
  custom: boolean;
  custom_source?: string;
  def_id?: string;
  mcp?: boolean;
  mcp_status?: string;
  needs_reload?: boolean;
  /* Connector-TYPE off-switch (header kebab). True = hidden from the LLM. */
  disabled_type?: boolean;
  visibility?: "everyone" | "restricted";
  can_share?: boolean;
  rows: ConnectorRow[] | null;
}

/* Connector-TYPE sharing state (Share dialog). */
export interface SharePerson {
  id: string;
  name: string;
  email: string;
}

export interface ShareTag {
  id: string;
  name: string;
}

export interface ConnectorSharing {
  visibility: "everyone" | "restricted";
  owner?: SharePerson;
  people: SharePerson[];
  tags: ShareTag[];
  available_tags: ShareTag[];
  is_admin: boolean;
}

export type ShareAction =
  | { action: "share_email"; email: string }
  | { action: "unshare_user"; user_id: string }
  | { action: "restrict" }
  | { action: "everyone" }
  | { action: "link_tag"; tag_id: string }
  | { action: "unlink_tag"; tag_id: string };

export interface ConfigField {
  key: string;
  type: string;
  value: string;
  options: string;
  required: boolean;
  is_secret: boolean;
  has_value: boolean;
  secret_preview?: { status: string; mask?: string };
  description: string;
  visible_when: string;
  col_options?: Record<string, string>;
  env_override: string;
  /** Machine-managed: never rendered, but present in the schema so an html
      widget's {fields} write is recognised. Its value is withheld by the API. */
  hidden?: boolean;
  /** Optional "Title" or "Title|Description" — groups simple fields into a
      titled card so shared context lives once on the group, not per field. */
  group?: string;
}

export interface ConnectorOp {
  key: string;
  name: string;
  description: string;
  destructive: boolean;
  config_only?: boolean;
  enabled: boolean;
  system_disabled: boolean;
  system_disabled_reason: string;
  admin_only: boolean;
  category: string;
  /** Config predicate (`field:a|b`) gating the op; empty when ungated. */
  visible_when?: string;
  /** True when this instance's config does not satisfy visible_when, so the
      op is not exposed to agents (the admin table still lists it, greyed). */
  hidden_by_config?: boolean;
}

export interface ConnectorCategory {
  key: string;
  title: string;
  description: string;
}

export interface ConnectorAccount {
  id: string;
  display_name: string;
  wick_user_id: string;
  disabled_ops: string[] | null;
  can_manage: boolean;
  /** Last call failed on auth: the account needs a reconnect. */
  auth_error?: string;
  auth_error_at?: string;
}

export interface ConnectorOAuthMeta {
  display_name: string;
  start_url: string;
  /* Effective "allow shared instance credential": a call with no connected
     account of its own may run on the instance user_token / refresh_token. */
  shared_credential?: boolean;
  /* The instance still holds a value in those slots (policy managers only). */
  shared_credential_stored?: boolean;
  /* SSO on, shared credential off, and the viewer has no account: every
     call they make fails until they connect. */
  needs_connect?: boolean;
}

export interface ConnectorDetail {
  key: string;
  name: string;
  icon: string;
  id: string;
  label: string;
  description?: string;
  disabled: boolean;
  rate_limit_rpm: number;
  has_health_check: boolean;
  can_configure: boolean;
  is_admin: boolean;
  /* True when the caller hid this instance for themselves ("Hide for me"). */
  hidden_for_me?: boolean;
  /* When true the per-instance AI description is mandatory: the section is
     forced on and marked required, and a blank one keeps the instance
     needs_setup (mirrors Meta.RequireAIDescription). */
  require_ai_description?: boolean;
  /* True for an admin OR the instance owner — gates the Access policy +
     per-session config sections. Broader than is_admin (owner included),
     narrower than can_configure (excludes AllowOthersConfigure users). */
  can_manage_policy: boolean;
  fields: ConfigField[] | null;
  operations: ConnectorOp[] | null;
  categories: ConnectorCategory[] | null;
  accounts: ConnectorAccount[] | null;
  oauth: ConnectorOAuthMeta | null;
  enable_sso: boolean;
  multi_account: boolean;
  allow_others_connect_sso: boolean;
  allow_others_configure: boolean;
  allow_others_see_accounts: boolean;
  session_config_capable: boolean;
  session_config_allowed: boolean;
}

export interface HealthCheckResult {
  ok: boolean;
  error?: string;
  newly_locked?: string[] | null;
  newly_cleared?: string[] | null;
  ops?: Record<string, { enabled: boolean; system_disabled: boolean; reason: string }>;
}

export interface TestInputField {
  key: string;
  type: string;
  required: boolean;
  description: string;
}

export interface TestOp {
  key: string;
  name: string;
  description: string;
  destructive: boolean;
  input: TestInputField[] | null;
}

export interface TestAccount {
  id: string;
  display_name: string;
}

export interface TestMeta {
  key: string;
  name: string;
  icon: string;
  id: string;
  label: string;
  ops: TestOp[] | null;
  accounts: TestAccount[] | null;
}

export interface TestRunResult {
  operation: string;
  run_id?: string;
  status?: string;
  latency_ms?: number;
  response?: unknown;
  error?: string;
}

export interface HistoryRun {
  id: string;
  operation_key: string;
  source: string;
  status: string;
  user_id: string;
  user_name: string;
  account_id: string;
  account_name: string;
  error_msg: string;
  latency_ms: number;
  http_status: number;
  ip_address: string;
  user_agent: string;
  request_json: string;
  response_json: string;
  started_at: string;
}

/* One operation as it applies to one connected account. Four fields rather
   than a boolean because "off" has three causes an operator must tell apart:
   the instance says off and this account follows, the account itself says
   off, or the health check locked it. */
export interface AccountOp {
  key: string;
  name: string;
  description: string;
  destructive: boolean;
  /* What applies right now. */
  enabled: boolean;
  /* How that was decided. */
  state: "inherit" | "on" | "off";
  /* What the instance says — the value clearing the override falls back to. */
  inherited: boolean;
  system_disabled: boolean;
  system_disabled_reason: string;
}

export interface AccountDetail {
  connector_key: string;
  connector_name: string;
  row_id: string;
  row_label: string;
  account_id: string;
  display_name: string;
  can_manage: boolean;
  reconnect_url: string;
  /** Last call failed on auth: the account needs a reconnect. */
  auth_error?: string;
  ops: AccountOp[] | null;
}

export interface HistoryOpOption {
  key: string;
  name: string;
}

export interface HistoryUserOption {
  id: string;
  name: string;
}

/* One entry in the Credential filter: a connected account, or the "default"
   sentinel for the row's own configured credentials. */
export interface HistoryCredentialOption {
  id: string;
  name: string;
}

export interface HistoryResult {
  key: string;
  name: string;
  id: string;
  label: string;
  runs: HistoryRun[] | null;
  ops: HistoryOpOption[] | null;
  users: HistoryUserOption[] | null;
  credentials: HistoryCredentialOption[] | null;
  page: number;
  total_pages: number;
  total: number;
  page_size: number;
}

export interface HistoryFilter {
  op: string;
  source: string;
  status: string;
  user: string;
  /* A connected account id, or "default" for the row's own credentials. */
  credential: string;
  page: number;
}

export interface DraftField {
  key: string;
  widget: string;
  options: string;
  secret: boolean;
  required: boolean;
  default: string;
  desc: string;
  /** Config fields only: a session-workspace clone cannot set this field
      and always runs with `default`. */
  session_locked?: boolean;
  /** Config fields only: section title on the Settings page and the
      session Config tab. */
  group?: string;
}

export interface DraftOpRequest {
  method: string;
  url_template: string;
  headers: Record<string, string>;
  body_template: string;
  content_type: string;
}

export interface DraftMCPSource {
  server_id: string;
  tool_name: string;
}

export interface DraftOp {
  key: string;
  name: string;
  description: string;
  destructive: boolean;
  inputs: DraftField[];
  request?: DraftOpRequest;
  mcp_source?: DraftMCPSource;
  /** API ops only: "<config_field>:<a|b>" — the op is switched off while
      the instance's config holds another value. */
  visible_when?: string;
}

/* A titled section grouping a custom connector's operations. Mirrors the
   Go custom.DefCategory; the connector detail page renders one card per
   section. An empty title is the default/ungrouped section. */
export interface DraftCategory {
  title: string;
  description: string;
  ops: DraftOp[];
}

export interface Draft {
  key: string;
  name: string;
  description: string;
  icon: string;
  source: string;
  category: string;
  single: boolean;
  allow_session_config: boolean;
  health_op: string;
  health_expect: string;
  configs: DraftField[];
  ops: DraftCategory[];
}

export interface CustomMeta {
  ai_providers: string[];
  categories: string[];
}

export interface CustomDraftResult {
  def_id: string;
  disabled: boolean;
  mcp: boolean;
  server_id?: string;
  draft: Draft | null;
}

export interface SaveDraftResult {
  redirect?: string;
  ok?: boolean;
  reload_error?: string;
}

export interface McpHeaderRow {
  key: string;
  value: string;
  secret?: boolean;
  /* Auth header filled after register: per instance (instance config), or
     by each user when the server runs in per-user (SSO) mode. */
  config?: boolean;
}

export interface McpSSOExtra {
  audience?: string;
  ttl_seconds?: number;
}

export interface McpOAuthExtra {
  client_id?: string;
  client_secret?: string;
  scopes?: string;
}

export interface McpServerForm {
  label: string;
  icon: string;
  description: string;
  url: string;
  auth_scheme: string;
  auth_secret: string;
  auth_headers: McpHeaderRow[];
  headers: McpHeaderRow[];
  sso: McpSSOExtra;
  oauth: McpOAuthExtra;
  excluded: string[];
  /* Grouping recipe JSON (pins / rules / {group} templates / other); "" = none. */
  group_rules?: string;
  oauth_login_id: string;
  /* oauth / bearer / custom_header: "Users connect their own account
     (SSO)" — save needs no Test, and the first instance turns Enable SSO
     on. Token schemes: each user enters their own token on the instance. */
  oauth_per_user?: boolean;
}

export interface McpTool {
  name: string;
  description: string;
}

export interface McpTestResult {
  ok: boolean;
  tools?: McpTool[];
  latency_ms?: number;
  error?: string;
  needs_login?: boolean;
  server_name?: string;
}

export interface McpServerInfo {
  def_id: string;
  disabled: boolean;
}

export interface McpServerFormResult {
  id: string;
  form: McpServerForm;
  tools: McpTool[];
  info: McpServerInfo | null;
}

export interface McpOAuthStartResult {
  auth_url: string;
  login_id: string;
}

export interface McpOAuthStatusResult {
  status: string;
}

export interface JobDetail {
  key: string;
  name: string;
  description: string;
  icon: string;
  schedule: string;
  enabled: boolean;
  max_runs: number;
  max_timeout_min: number;
  total_runs: number;
  last_status: string;
  can_configure: boolean;
  fields: ConfigField[] | null;
}

export interface JobSettings {
  schedule: string;
  enabled: boolean;
  max_runs: number;
  max_timeout_min: number;
}

export interface JobRunResult {
  id: string;
  job_id: string;
  status: string;
  result: string;
  triggered_by: string;
  started_at: string;
  ended_at: string | null;
}

export interface ToolDetail {
  key: string;
  name: string;
  description: string;
  icon: string;
  can_configure: boolean;
  fields: ConfigField[] | null;
  /** Endpoints this tool serves without authentication, declared via
   *  Router.WebhookGroup. Absent when the tool declares none. */
  webhooks?: WebhookRoute[];
}

/** One unauthenticated endpoint on a tool. Surfaced so an operator can see
 *  what answers without a login without reading the module source. */
export interface WebhookRoute {
  method: string;
  path: string;
  /** Absolute URL, ready to paste into a sender. Empty when no app URL is configured. */
  url?: string;
}

export interface AuditRun {
  id: string;
  connector_id: string;
  connector_key: string;
  connector_name: string;
  operation_key: string;
  source: string;
  status: string;
  user_id: string;
  user_name: string;
  /* Agent session the call ran under and its project; empty for calls
     without a session (PAT, panel test). */
  session_id?: string;
  session_label?: string;
  project_id?: string;
  project_name?: string;
  latency_ms: number;
  /* First line of the error, for the list. */
  error?: string;
  started_at: string;
}

/* One connector call in full (GET /manager/api/runs/{id}). */
export interface AuditRunDetail extends AuditRun {
  account_id: string;
  http_status: number;
  ip_address: string;
  user_agent: string;
  parent_run_id: string;
  ended_at: string;
  error_full: string;
  request: string;
  response: string;
}

export interface AuditCount {
  key: string;
  label: string;
  connector_key?: string;
  op?: string;
  project?: string;
  runs: number;
  failed: number;
}

export interface AuditBreakdown {
  instances: AuditCount[] | null;
  operations: AuditCount[] | null;
  users: AuditCount[] | null;
  sessions: AuditCount[] | null;
  sources: AuditCount[] | null;
  errors: AuditCount[] | null;
}

/* Connector type → its instances → each instance's operations. */
export interface AuditConnectorOption {
  key: string;
  runs: number;
  instances: { id: string; label: string; runs: number; ops: string[] | null }[] | null;
}

export interface AuditSummary {
  total: number;
  succeeded: number;
  errored: number;
  avg_latency_ms: number;
}

export interface AuditResult {
  runs: AuditRun[] | null;
  source: string;
  status: string;
  from: string;
  to: string;
  page: number;
  total_pages: number;
  total: number;
  page_size: number;
  summary: AuditSummary;
  /* People with runs in the window, for the User filter. */
  users?: { id: string; name: string }[] | null;
  breakdown?: AuditBreakdown;
  options?: AuditConnectorOption[] | null;
}

/* Every audit filter. source/status/op/connector/instance/user take one
   value or a comma list; from/to take YYYY-MM-DD or an ISO time. */
export interface AuditFilter {
  source: string;
  status: string;
  user?: string;
  connector?: string;
  instance?: string;
  op?: string;
  session?: string;
  error?: string;
  min_ms?: string;
  max_ms?: string;
  from: string;
  to: string;
  page: number;
}

/* One Code Mode script run (agent tool call, CLI, watch step, workflow node). */
export interface CodeRun {
  id: string;
  user_id: string;
  user_name: string;
  session_id: string;
  project_id: string;
  project_name: string;
  via: string;
  script: string;
  lang: string;
  runner: string;
  status: string;
  error: string;
  calls: number;
  call_errors: number;
  duration_ms: number;
  queued_ms: number;
  started_at: string;
}

export interface CodeRunCount {
  key: string;
  label: string;
  runs: number;
  failed: number;
}

export interface CodeRunSummary {
  total: number;
  ok: number;
  failed: number;
  by_status: Record<string, number> | null;
  avg_duration_ms: number;
  calls: number;
  call_errors: number;
  top_users: CodeRunCount[] | null;
  top_projects: CodeRunCount[] | null;
  top_scripts: CodeRunCount[] | null;
  top_errors: CodeRunCount[] | null;
}

export interface CodeRunResult {
  runs: CodeRun[] | null;
  page: number;
  total_pages: number;
  total: number;
  page_size: number;
  summary: CodeRunSummary;
}

export interface CodeRunFilter {
  user: string;
  project: string;
  via: string;
  status: string;
  script: string;
  from: string;
  to: string;
  page: number;
}

/* Plugin marketplace — one installable/installed connector plugin. */
export interface PluginEntry {
  kind?: "connector" | "tool" | "job" | "service";
  key: string;
  name: string;
  description: string;
  version: string;
  installed: boolean;
  enabled: boolean;
  arch_ok: boolean;
  host?: string; // this server's os/arch, for the "no build for X" notice
  os_arch?: string[]; // os/arch the plugin ships a build for
  category?: string; // derived from the plugin's DefaultTags, like built-in connectors
  signed: string;
  update_available?: boolean; // catalog carries a newer version than the one on disk
  latest_version?: string; // that newer catalog version
}

export interface PluginsList {
  installed: PluginEntry[];
  available: PluginEntry[];
  /* Every catalog entry, installed or not; available is the not-installed subset. */
  catalog?: PluginEntry[];
  registry_error?: string;
  /* Whether the viewer may install / update / enable / disable / remove.
     Non-admins still receive the full list; the action buttons render
     disabled with a "requires admin" hint. */
  is_admin: boolean;
}

export interface McpGroupPlacement {
  tool: string;
  group: string;
  by: string;
}

export interface McpGroupPreview {
  groups: { title: string; tools: string[] }[];
  other: string[] | null;
  orphan_pins?: string[] | null;
  placements: McpGroupPlacement[] | null;
  total: number;
}

export interface McpGroupPreviewResult {
  rules: string;
  preview: McpGroupPreview;
}
