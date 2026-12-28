---
name: wick-plugin-authoring
description: Use when the user asks you to BUILD a wick plugin — write the code for a new connector, tool, job, or service plugin, wrap existing code as one, or turn an HTTP app, webhook receiver or remote agent into a service plugin. Covers picking the kind, starting from plugins/<kind>/_template, the Module contract and main.go entry per kind, testing without wick, the Host API (host_scopes / host_resources, calling wick back as the user), `wick plugin build` packaging, installing through Add new plugin, verifying, and service specifics (routes and auth, config, callback, RemoteSource for Team). For installing, updating or troubleshooting an existing plugin use wick-plugins instead.
---

# Building a wick plugin

A plugin is a Go `package main` that wraps ONE module value and calls the kind's serve function. wick runs the binary in its own process. Using plugins (sources, Add new plugin, update, disable, troubleshooting) is covered by the **wick-plugins** skill — read it for anything past "the zip is built".

## 1. Pick the kind

| The user wants… | Kind | Lifetime |
|---|---|---|
| Operations an agent or workflow calls (an API wrapper) | **connector** | spawned on demand, idle-killed |
| A page in wick, under `/tools/{key}`, for signed-in users | **tool** | spawned on first request, idle-killed |
| Something that runs on a schedule and returns a markdown result | **job** | spawned per run, killed when `Run` returns |
| An always-on HTTP server: webhooks, a public API, SSE, a remote agent | **service** | always on, restarted on crash; may sleep while idle when it declares `AutoOff` (see wick-plugin-service) |

Pick the lightest kind that fits. A service is the only kind that keeps in-memory state between requests and the only one reachable without a wick login.

## 2. Start from the template

Work in a folder that holds `connector/ tool/ job/ service/` (the wick repo's `plugins/` nested module, or a plugins repo laid out the same way). Copy the template; folders starting with `_` are skipped by the tooling.

```bash
cp -r service/_template service/my_service   # or connector/, tool/, job/
```

Then:

- Set `Meta.Key` to the **folder name**. `wick plugin build` fails if they differ. Keys are lowercase letters, digits, `_` and `-` (not first or last), max 64 characters; use `_` for new plugins.
- Set `VERSION` (e.g. `0.1.0`). It is the plugin version.
- Edit the module file (`connector.go`, `tool.go`, `job.go` or `service.go`). `main.go` normally stays as is.

## 3. The contract per kind

| Kind | Module | `main.go` |
|---|---|---|
| connector | `connector.Module` (`pkg/connector`): `Meta`, `Configs`, `Operations` | `wickplugin.Serve(Module())` |
| tool | `tool.Module` (`pkg/tool`): `Meta tool.Tool`, `Configs`, `Register func(r tool.Router)` | `toolplugin.ServeTool(Module())` |
| job | `job.Module` (`pkg/job`): `Meta job.Meta` (incl. `DefaultCron`), `Configs`, `Run func(ctx) (string, error)` | `wickplugin.ServeJob(Module())` |
| service | `service.Module` (`pkg/service`): `Meta`, `Routes`, `Configs`, `CallbackScopes`, `Register func(mux *http.ServeMux, env *service.Env)`, `RemoteSource` | `service.ServeService(Module())` |

Config fields come from a struct with `wick:"..."` tags via `entity.StructToConfigs(Config{})` (`desc=…`, `secret`, `required`, `url`; the field name becomes the snake_case key). Admins edit them in wick; never hard-code credentials.

- **connector** — one input struct per operation; mark writes as destructive. Read config from the op's `Ctx`. An op only some instance configs can serve sets `op.VisibleWhen = "<configKey>:<a|b>"` (e.g. `"browser:moli"`) so other instances never offer it (`wick_get` lists it there as `unavailable`, with the reason). A config field tagged `wick:"session_locked"` cannot be set by the agent on a session-workspace clone — only a human in the Session Workspace tab; use it on the field a `VisibleWhen` reads.
- **tool** — same `tool.Router` as a built-in tool (`r.GET("/", …)`, `c.HTML`, `c.Cfg`, `c.User()`). wick wraps `c.HTML` pages in its layout. In a webhook route `c.TokenUser()` returns the person the host verified: a wick PAT (`Authorization: Bearer`, checked first) or wick's own SSO JWT in `X-Wick-User` (a custom MCP connector with the `sso` scheme whose URL is this tool on this wick). The host binds that JWT through its `wick_url` claim, which must be on a wick host and this tool's `/tools/{key}` or a path under it, and requires a lifetime of at most 15 min. `aud` alone is not trusted. `User.Source` / header `X-Wick-Token-User-Source` is `pat` or `sso`. `c.TokenCaller()` additionally returns `system` (`system:wick`, wick listing tools at boot: role `system`, no email, no Host API call as a user); treat it as read-only. Client-sent `X-Wick-*` headers are dropped.
- **job** — read config with `job.FromContext(ctx).Cfg("key")`, log progress with `job.Logf(ctx, …)` (it lands in the run history), return markdown. Honour `ctx`; nothing survives between runs.
- **service** — see section 6.

## 4. Test without wick

```bash
cd plugins && go test ./service/my_service/   # or ./tool/..., ./job/..., ./connector/...
```

- tool: `toolplugin.Handler(Module(), cfg)` returns the `http.Handler`; drive it with `httptest`.
- job: call `Run(context.Background())` directly — a bare context gives a no-op Ctx whose `Cfg` returns `""`.
- service: `service.Handler(Module(), cfg)` returns the handler with config applied. It does **no** route auth, so test auth in wick itself.

`plugins/tool/example_counter` and `plugins/service/example_a2a_repeater` have `main_test.go` files to copy from.

**Connector: run one op from source.** `go run ./connector/<key> --run-op <op> --params '<json>' --config cfg.json` runs the op in-process and prints the result (`dlv debug ./connector/<key> -- --run-op …` to breakpoint it). Details: `docs/plugins/authoring-connector.md`.

**Connector: test against a REAL instance (development mode).** Add `--instance "<label or id>"`. There is no separate request step and nothing waits:

1. First run → files a request and exits 1 with `plugin test request <id> filed … Not run: ask an admin to approve it`. Tell the user the id and ask them to approve it on Admin → Plugins → Development mode (the switch "Allow plugin test requests" must be on).
2. Any run while it is pending or after a reject → refused. Do not loop or poll; wait for the user to say it is approved.
3. After approval → rerun the same command; it works until the approval expires (15 min–8 h).

As an AGENT on the wick host: mint a token with `wick_cli_token`, build the candidate (`go build -o ./candidate ./connector/<key>`, through buildq on a shared host), then run it with `WICK_CLI_TOKEN=<token> WICK_BASE_URL=http://127.0.0.1:<port>` and NO `WICK_PAT`. wick spawns the binary itself and you only get the masked result — you never hold the instance's config. A person uses `WICK_PAT` instead and gets the config locally. The approval is bound to the token, `<os user>@<hostname>`, a local secret and the IP: a different token (even the same user's) or machine must file its own request. For a PAT runner with changing egress IPs, an admin can explicitly select **Allow any IP** at approval; otherwise a network change requires a new request. The original and last-used IP are recorded. Agent session tokens remain loopback-only. Only non-destructive ops run this way.

**Connector: return a file, not rows.** For exports/reports, return `connector.WithFile(summary, connector.FileOutput{Name, Format, Content})`. wick writes it to `artifacts/<name>.<format>` in the calling session's working directory (creates `artifacts/`, never overwrites) and replaces it with `{"file":{"path":"artifacts/…","format":…,"bytes":…}}`. Text goes in `Content` (csv, tsv, json, ndjson, txt, 60 MB cap); a binary file (or non-UTF-8 text) goes in `ContentBase64` or `Data` (raw bytes, in-process; plugin gRPC caps it near 48 MB) instead (default png, jpg, jpeg, gif, webp, pdf, mp4, mov, webm, mp3, ogg, wav, zip, docx, xlsx, pptx, 50 MB cap; the admin can change both via `file_io.allowed_formats` / `file_io.max_binary_mb`, scripts and executables never) and wick writes the decoded bytes. Exactly one of the two, agent sessions only. Make `format` and `file_name` required inputs, and give the user the path — do not read the file back into the chat.

## 5. Build, install, verify

```bash
wick plugin build --kind service my_service --target linux/amd64   # --kind defaults to connector
wick plugin build --kind tool my_tool --all                         # every OS/arch
```

The zip lands in `bin/` (`--output`) as `<key>-<version>-<os>-<arch>.zip`, holding the binary and a `plugin.json` the build generates by running the binary with `--dump-manifest`. Never hand-edit `plugin.json`. Build for the OS/arch wick runs on; signing flags (`--sign-key`, `--cosign-key`) and releases are in **wick-plugins**.

Install: Admin → Plugins → **Add new plugin** → upload the zip (or add a link / GitHub release source). wick verifies the manifest (os/arch, protocol version, sha256, signature if a trusted key is set) before installing.

Verify:

- connector: it appears in the connector list; add an instance, fill config, run an op.
- tool: open `/tools/{key}`.
- job: open it on the Jobs page, fill config, **Run now**, read the run result.
- service: on the manager Connectors page, open it under **Service plugins** (detail page `/services/{key}`). State should be `running`; the Log card shows the plugin's stderr. Fill the Configuration card; call `/x/{key}/…`.

## 6. Service specifics

The full service reference (headers, callback API, admin API, Team remote agent, testing, pitfalls) is the **wick-plugin-service** skill; the essentials:

**Routes and auth.** wick mounts the service at `/x/{key}/*`, strips that prefix, and matches the rest against `Routes` by **longest prefix**. A path no route covers is 404. Register handlers on the same paths:

```go
Routes: []service.Route{
    {Prefix: "/hook", Auth: service.Public},   // anyone: webhooks, agent cards
    {Prefix: "/api", Auth: service.Token},     // Authorization: Bearer <token>
    {Prefix: "/", Auth: service.Session},      // a signed-in wick user
},
```

- `Token`: an admin creates the token in the **Access tokens** card on the service page. wick checks it and strips the `Authorization` header; the plugin never sees it.
- `Session`: wick checks the login and adds `X-Wick-User-Id`, `-Email`, `-Name`, `-Role`.
- Every request gets `X-Wick-Base` (the mount path `/x/{key}`); `service.BaseURL(r)` turns it into an absolute URL for links you hand out. Client-sent `X-Wick-*` headers are dropped.
- Paths under `/_wick/` are internal and answer 404 from outside.

**Config.** `env.Cfg("key")` reads the current value. wick pushes config after each start and again on every save, without a restart — read it per request, do not copy it at startup.

**Callback.** `env.Callback()` returns the wick base URL and a per-process token; `env.CallbackRequest(ctx, method, path, body)` builds an authorized request. `/x/-/api/` is the HTTP door of the Host API (section 7); prefer `host.Default()` over hand-built requests. Never log the token.

**Lifecycle.** wick starts every enabled service at boot and restarts a crashed one with backoff (1 s doubling to 30 s; reset after a minute of uptime). Stop sends SIGTERM and kills after 5 s. Keep startup fast and handle SIGTERM. Installing or updating a service loads its new manifest and starts it right away — no wick reload.

**RemoteSource (Team remote agent).** Set `Module.RemoteSource` to a value implementing `Send(ctx, service.RemoteTurn) (service.RemoteSendResult, error)`, `Receive(ctx, handle) (<-chan service.RemoteEvent, error)` and `Done(handle)`. Optionally implement `Describe() (name, detail string)` to name the agent in the wizard. The plugin then shows up as a **Plugin** source when adding a Team remote agent. Event kinds are `text_delta`, `text`, `status`, `attachment`, `done`, `error`; close the channel after `done` or `error`. Return `ContextID` from `Send` to keep a conversation thread; wick sends it back on the next turn. For an A2A agent, `a2aservice.Mount(mux, card, reply)` (`pkg/service/a2aservice`) serves the agent card and JSON-RPC endpoint — `plugins/service/example_a2a_repeater` does both.

## 7. Host API (calling back into wick)

Any kind can call wick: users, sessions, tickets, config, another connector's op, and (as a safety net) wick's REST API or database. Full reference: `docs/plugins/host-api.md` (site page `plugins/host-api`). Two doors, same rules: the gRPC broker (connector/tool/job; the SDK dials it) and the HTTP door `$WICK_HOST_API_URL/x/-/api/...` with `Authorization: Bearer $WICK_PLUGIN_TOKEN` (every kind, service and non-Go included).

**Scopes** (declare each one you use in `host_scopes`):

| Scope | RPCs | Default | Needs `host_resources` |
|---|---|---|---|
| `whoami` | `Whoami`, `ListMethods` | allow | – |
| `users.read` | `ListUsers`, `GetUser`, `GetUserByEmail` | allow | – |
| `accounts.read` | `ConnectedAccounts` | allow | – |
| `sessions.read` | `ListSessions`, `GetSessionMeta` | allow | – |
| `sessions.notify` | `SendToSession` (destructive) | allow | – |
| `tickets.read` | `GetTicket`, `ListTickets` | allow | – |
| `tickets.write` | `CreateTicket`, `UpdateTicket`, `AttachSession` (destructive) | allow | – |
| `config.read_other` | `GetConfig` of another owner (secrets stay empty) | allow | – |
| `config.read_secret` | `GetConfig` of another owner's secret (sensitive); without it the reply is `withheld: true` | **OFF** | `config` |
| `connectors.read` | `ListConnectorInstances` | allow | – |
| `connectors.execute` | `ExecuteConnector` | allow | `connectors` |
| `connectors.unmask` | `ExecuteConnector` result decoded (no `wick_enc_`) for the declared ops (sensitive); without it results stay masked | **OFF** | `connectors` |
| `rest.read` | `Rest` GET/HEAD | allow | `rest` |
| `rest.write` | `Rest` POST/PUT/PATCH/DELETE (destructive) | **OFF** | `rest` |
| `db.read` | `Query` | **OFF** | `db` |
| `db.write` | `Query` with `write=true` (destructive) | **OFF** | `db` |
| `replica.metadata.read` | `Invoke` method `replica.metadata.capture` | **OFF** | – |
| `replica.metadata.apply` | `Invoke` method `replica.metadata.apply` (destructive) | **OFF** | – |
| `events.publish` | `Invoke` method `events.publish` (wakes `wake_on` watches) | allow | – |
| `datadir` | none (declarative) | allow | – |
| `http.mount` | Serve fixed connector pages and scripts on the Wick origin with session or token authentication (sensitive) | **OFF** | `http_routes` |
| `http.mount.public` | Allow unauthenticated connector routes in addition to `http.mount` (sensitive) | **OFF** | `public_http_routes` |
| `net.listen` | none (declarative) | allow | – |

Replica scopes are off by default and require an independently approved mapping.
Approved connector settings can include reviewed portable credentials, such as
API tokens. Core seals these values before delivery and opens and stores them
only on an authorized recipient; the plugin does not receive plaintext. OAuth
accounts and refresh tokens, sessions, device-local secrets and ACLs are excluded.

For connector mounts, Wick derives private and public items from HTTPRoutes.
Declare exact method/path pairs. Admins must approve each endpoint as well
as its scope. Public routes require both scopes. New items start blocked.

`Invoke` calls a method by name under that method's scope. A plugin's own config needs no scope; `wick_pat` is never readable.

**Whitelist rules.** No declaration, no access for `rest.*`, `db.*`, `connectors.execute`, `config.read_secret`. Declare as narrowly as possible — the admin blocks per item: `connectors` = connector key + exact ops (`slack.lookup_user_by_email`); `rest` = method + path pattern under `/api/` or `/manager/api/` (`*` one segment, `**` last only; plugin-management paths are refused); `db` = table + `read`/`write`; `config` = exact owner + key (no wildcard for secrets). Default-OFF scopes do nothing until an admin allows them on Plugins → Host access.

**Declare in `main`** — never by editing `plugin.json`; the build dumps it and fails on an invalid declaration:

```go
func main() {
	wickplugin.DeclareHostAccess(
		[]string{wickplugin.ScopeHostUsersRead, wickplugin.ScopeHostConnectorsExec},
		&wickplugin.HostResources{Connectors: []wickplugin.HostConnectorResource{
			{Connector: "slack", Ops: []string{"lookup_user_by_email"}},
		}},
	)
	wickplugin.Serve(Module())
}
```

A non-Go plugin writes `"host_scopes": [...]` and `"host_resources": {...}` at the top level of its `plugin.json`.

**Identity.** User-level RPCs (sessions, tickets, connectors, `Rest`, `Query`) run as the person who triggered the plugin (via the request's call id — always pass the request context), else as the owner of the PAT in the plugin's `wick_pat` config, else they fail with `FailedPrecondition`. Never as a synthetic admin. Service routes: `Session` → the signed-in user, `Token` → the token's owner, `Public`/background → `wick_pat`.

**Code per kind:**

- connector: `c.UserName(id)` already uses the Host API; otherwise `h, err := wickplugin.Host(c.Context())` (live sample: `plugins/connector/httpbin`, op `whoami_host` — `Whoami` + `GetUser` on `c.CallerUserID()`, declared `users.read`).
- tool: `h, err := toolplugin.Host(c.Context())`.
- job: `h, err := wickplugin.Host(ctx)` with the `Run` context (cron runs have no caller → `wick_pat`).
- service: `h, err := host.Default()` and call with `r.Context()`.

Then e.g. `h.GetUser(ctx, &hostpb.GetUserRequest{Id: id})`. Always handle `errors.Is(err, host.ErrHostAPIUnavailable)` (older wick → degrade) and `errors.As(err, &pd)` with `pd *host.PermissionDeniedError` (scope/item blocked or undeclared).

**Adding a scope** (wick repo): change `pkg/plugin/hostscopes.go`, then `docs/plugins/host-api.md`, this skill and the admin section of **wick-plugins**. `TestHostAPIDocsInSync` (`go test ./pkg/plugin/`) fails, naming the file, until every scope and RPC appears in all of them.

## Pitfalls

- `Meta.Key` ≠ folder name → build fails. Changing the key later makes it a different plugin.
- Building for the wrong OS/arch → install refuses with "has no build for …".
- A service route without a matching `Routes` prefix is unreachable (404), and a `Public` prefix exposes everything under it — keep public prefixes narrow.
- `wickplugin.DataDir` only resolves a persistent directory for connectors; a tool, job or service gets a temp directory, so keep durable state in a configured path or an external store. wick passes a connector its data dir in `WICK_PLUGIN_DATA_DIR` (pool and development-mode candidate alike), so a candidate binary shares the installed plugin's downloads.
- A job keeps nothing in memory between runs; a tool may be stopped when idle. Use a service when state must live in the process.
