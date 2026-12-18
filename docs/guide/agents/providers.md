---
outline: deep
---

# Providers

A **provider type** is an AI CLI: `claude`, `codex`, `gemini` ([provider.go:36-40](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go#L36)).
A **provider instance** is a configured copy of one. Multiple instances per type are supported — same `claude` binary, different env vars (e.g. two PATs).

::: info Source
Code: [`internal/agents/provider/`](https://github.com/yogasw/wick/blob/master/internal/agents/provider).
UI handler: [`internal/tools/agents/providers.go`](https://github.com/yogasw/wick/blob/master/internal/tools/agents/providers.go).
:::

## Why multi-instance

The use case is mundane: you have a personal Anthropic PAT and a work one. Both target the same `claude` binary. You want to pick which to use per session.

Each instance carries:

| Field | Notes | Source |
|---|---|---|
| `Type` | `claude` / `codex` / `gemini`. | [provider.go:34](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go#L34) |
| `Name` | Unique within type. Defaults to `Type` itself. Pick anything: `work`, `personal`, `staging`. | [provider.go:53](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go#L53) |
| `Binary` | Absolute path. Empty = let wick resolve via PATH + scan. | [provider.go:54](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go#L54) |
| `ExtraArgs` | Appended to every spawn argv. | [provider.go:55](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go#L55) |
| `Env` | Extra env vars. **This is where `ANTHROPIC_API_KEY` goes for a per-instance PAT.** | [provider.go:56](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go#L56) |
| `Disabled` | Toggle without deleting. | [provider.go:57](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go#L57) |
| `UseAIRouter` | Route this instance's CLI through an embedded AI router instead of the provider's own API. `claude`/`codex` only. See [AI Router provider integration](./airouter#routing-providers-through-a-router). | [provider.go](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go) |
| `AIRouterProvider` | Which registered router to route through (`9router`, `omniroute`, …). Empty = default (`9router`). | [provider.go](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go) |
| `AIRouterModels` | Per-slot model IDs (e.g. `opus → cc/claude-opus-4-6`). Slots defined by the selected router. All optional. | [airouter.go](https://github.com/yogasw/wick/blob/master/internal/agents/provider/airouter.go) |
| `AIRouterAPIKey` | Custom router API key, stored encrypted. Empty = the router's default credential. | [airouter.go](https://github.com/yogasw/wick/blob/master/internal/agents/provider/airouter.go) |
| `MemoryMaxMB` | Memory limit for this instance's agents, in MB, counting the whole process tree. `0` = follow the global `agent_memory_max_mb`. May exceed the global value — a memory ceiling is per-process, not a shared pool slot, so one heavy instance can be given more without making every other agent fatter. See [Memory Guard](./memory-guard#per-instance-memory-limit). | [provider.go](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go) |

The default seed: when the instance list is empty, [`Load`](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go#L89) auto-creates one default per type whose `Name` equals the type. So a fresh install always shows three cards (`claude/claude`, `codex/codex`, `gemini/gemini`).

Codex instances expose `sandbox_mode` in **Providers → instance → Configuration**. Choose `read-only`, `workspace-write`, or `danger-full-access` and save the field. The value applies to the next turn. Existing instances without an explicit value retain their current `danger-full-access` default. This filesystem setting does not change tool approvals or grant permission to edit it: the existing sandbox owner permission still applies.

## Instance names and the type/name key

Every provider instance is identified by a `type/name` key — the type plus a slash plus the instance name. Examples: `claude/claude` (the default), `claude/work`, `codex/fast`. This key is what project defaults, the composer's [provider chip](../agents#composer), and `agents.json` store.

**Name rules:** letters, digits, and `_` only. Spaces in the create/rename form auto-convert to `_`; any other character outside `[A-Za-z0-9_]` is rejected with an inline error. The name must be unique within its type.

Bare type strings (`claude`, `codex`, `gemini`) stored in older project defaults are promoted to the canonical default instance key (`claude/claude`) automatically at runtime — no migration needed.

## Renaming an instance

On the provider detail page, click the pencil icon next to the instance title to rename it inline:

- Type the new name — spaces auto-convert to `_`, invalid characters are flagged immediately.
- Confirm: wick calls `POST /providers/rename/{type}/{old-name}` with the new name.
- **Project defaults auto-migrate:** every project whose `Defaults.Provider` matched the old `type/name` key is rewritten to the new key and saved. The response includes a `projects_migrated` count; the UI reports how many projects were updated.
- **Live sessions are not migrated:** a session's `agents.json` entry keeps the old provider key. The agent continues running with the old instance until it is killed and the user re-selects the provider manually when creating a new session or via the session settings. This is intentional — wick does not know which sessions are mid-conversation vs. idle.

## Env / args catalog picker

The provider detail page's **Env** and **Extra Args** fields include a **Browse catalog** button that opens a searchable modal of known env vars and CLI flags for that provider type. Each entry shows the variable name, a description, and its default value.

**How it works:**

- Selecting one or more entries and clicking **Add selected** inserts them as rows in the KV editor below — no need to remember exact variable names.
- For the **Env** field, value cells for known variables render as a dropdown of accepted options (e.g. `1` / `0` for bool flags, enum choices for model-selection vars) instead of a plain text input. Variables not in the catalog still get a free-text input.
- Already-added variables appear checked and disabled in the modal (prevents duplicates).
- The catalog is fetched once per page load from `GET /providers/catalog/{type}` and cached for the session. Unknown provider types return an empty catalog — the manual KV editor still works.

**Catalog coverage per type:**

The exact lists live in each provider subpackage's `catalog.go` (`internal/agents/provider/{claude,codex,gemini}/catalog.go`), sourced from each CLI's official docs. A summary:

| Provider | Env vars | CLI args |
|---|---|---|
| `claude` | `ANTHROPIC_API_KEY`, `ANTHROPIC_MODEL`, `MAX_THINKING_TOKENS`, `CLAUDE_CODE_EFFORT_LEVEL`, `CLAUDE_CONFIG_DIR`, `DISABLE_AUTOUPDATER` + the rest of the `CLAUDE_CODE_*` feature toggles, telemetry, and rendering vars | `--model`, `--permission-mode` |
| `codex` | `CODEX_HOME`, `CODEX_API_KEY`, `CODEX_ACCESS_TOKEN`, `CODEX_NON_INTERACTIVE`, `RUST_LOG`, TLS cert vars | `--model`, `--sandbox`, `--ask-for-approval`, `--add-dir`, `--profile`, `--search`, `--oss`, plus `-c key=value` config overrides (`model_reasoning_effort`, `sandbox_mode`, `approval_policy`, `web_search`, …) |
| `gemini` | `GEMINI_API_KEY`, `GOOGLE_API_KEY`, `GOOGLE_CLOUD_PROJECT`, `GOOGLE_APPLICATION_CREDENTIALS`, `GOOGLE_GENAI_USE_VERTEXAI`, `GEMINI_MODEL`, `GEMINI_SANDBOX`, trust + telemetry vars | `--model`, `--approval-mode`, `--yolo` |

## Reconnect (login TTY)

::: info Source
Code: [`internal/agents/provider/logintty/`](https://github.com/yogasw/wick/blob/master/internal/agents/provider/logintty).
API handlers: [`internal/tools/agents/api_provider_logintty.go`](https://github.com/yogasw/wick/blob/master/internal/tools/agents/api_provider_logintty.go).
:::

The provider detail page has a **Connection** panel, collapsed by default like the page's other sections (Configuration, Extra Args, Env, Recent Sessions — click any header to expand it). Collapsed, it still shows a status badge (`Connected` / `Not connected`) and the account email when connected.

Expanded, it shows:

- **Account** — email, organization, plan, and auth method (`Claude AI`, `ChatGPT`, `API key`, `Google`), read straight from the instance's own credential files — never from a running process. `.credentials.json` + `.claude.json` for claude, `auth.json` for codex, `google_accounts.json` + `oauth_creds.json` for gemini. An instance's `CLAUDE_CONFIG_DIR` / `CODEX_HOME` env override is honoured; the per-type home directory (`~/.claude`, `~/.codex`, `~/.gemini`) is the fallback.
- **Usage** (claude only) — the account's rate-limit utilization windows (session / weekly), each as a percentage bar with a "resets in" countdown, read from the same OAuth usage endpoint claude's own `/usage` screen uses.

### Reconnect button

**Reconnect** launches the instance's binary's dedicated login command inside a wick-owned PTY and opens a terminal modal (xterm.js over a websocket) to complete the flow. Claude uses `claude auth login` instead of starting a project REPL with `/login`, so reconnect does not need to trust the shared working directory or load its project hooks just to authenticate:

- The most recently detected `https://` login link in the raw output is shown as its own row with **Copy** and **Open** actions, so you don't have to find and select it inside the terminal yourself.
- wick also watches the output for known success/failure phrases (e.g. "logged in as", "invalid authorization code") and shows a one-line **Success** / **Failed** banner with a timestamp; the raw terminal is always there too if a phrase isn't recognized.
- An **authorization code** field + **Submit** types a pasted code into the TUI, for login flows that ask you to paste one back.
- **Auto-open login link in this browser** (off by default, per-open, never persisted) opens the first detected link in a new tab automatically instead of requiring a click.
- The terminal is fully live underneath all of this — typing directly into it works too.

wick spoofs the spawn's environment so the CLI's own "open a browser" step never fires on the wick host (which is almost never where you're sitting) — the link is parsed out and handed to you instead, via Copy/Open or the auto-open toggle.

The collapsed row only offers **Reconnect** when the account isn't currently connected; expanding the panel always offers it, for a deliberate re-login (e.g. switching accounts). While a login session is already running, the row shows **Open login terminal** to reattach instead — there is at most one login session per instance, and reattaching replays everything that already happened (buffered output, detected link, elapsed TTL) to the new viewer.

The binary is resolved the same way as any other spawn (see [Binary resolution chain](#binary-resolution-chain)); Reconnect fails immediately with an error if none is found instead of trying to spawn one.

#### Per-type login flow

The two wired types reach the same place by different routes, because their CLIs do:

| | `claude` | `codex` |
|---|---|---|
| argv | `auth login` — ExtraArgs dropped | `login --device-auth` — ExtraArgs dropped |
| What you get | an OAuth link | a link (`auth.openai.com/codex/device`) **plus a one-time code**, valid 15 minutes |
| What you do | open the link, paste the returned code into the modal's **authorization code** field | open the link, type the code shown in the terminal into the page |
| Browser suppression | needed — `LoginEnv` spoofs `$BROWSER` + SSH markers so the CLI prints the link instead of opening a tab on the wick host | not needed — device auth never opens a browser or binds a callback |

Why codex uses device auth: its default login binds a callback on `localhost:1455` and waits for the browser to hit it. On a wick host nobody is sitting at that browser, so the flow never completes. The device-code flow polls OpenAI instead, which survives the user being somewhere else entirely.

Both login commands are dedicated subcommands and omit the instance's REPL ExtraArgs (for example, `--model` and `--permission-mode`). The CLI still applies its own authentication and managed settings. Claude requires a version supporting `auth login`; update an older CLI before reconnecting, and follow the CLI's instructions if a managed sign-in policy requires `/login` in a trusted project.

The one-time code is shown in the live terminal, not lifted into its own row like the link — the modal's terminal is fully rendered underneath, so it is readable there.

The instance's `Env` is passed into the login spawn. Use distinct absolute `CLAUDE_CONFIG_DIR` or `CODEX_HOME` paths to keep logins separate without changing the shared working directory. Claude's instance setting overrides an inherited daemon value (the last entry wins), and account and usage probes use the same selection. For a custom Claude config directory, email and organization come only from that profile's metadata; missing metadata is not filled from the primary account's `~/.claude.json`. The default `~/.claude` store retains the home-root metadata fallback.

#### Creating the home

wick reads a per-instance home but does not create one. [`scripts/new-provider-home.sh`](https://github.com/yogasw/wick/blob/master/scripts/new-provider-home.sh) does, for `claude` and `codex` alike — run it with no arguments and press enter through the defaults, or `./scripts/new-provider-home.sh -y codex work`.

It symlinks what should be shared and copies what must not be, and the split differs per provider for one reason worth knowing before overriding it:

| | `claude` | `codex` |
|---|---|---|
| env var | `CLAUDE_CONFIG_DIR` | `CODEX_HOME` |
| symlinked | `skills`, `plugins`, `projects`, `sessions`, `session-env` | `skills`, `plugins`, `rules` |
| copied | `settings.json` | `config.toml` |
| never shared | `.credentials.json` | `auth.json`, **`sessions`** |

`sessions` is shared for claude and not for codex because of where each one's usage numbers come from. claude's are fetched over HTTP against the credential, so a shared history costs nothing. codex has no usage endpoint — wick reads the rate-limit windows out of `$CODEX_HOME/sessions/**/rollout-*.jsonl`, and the context ledger and `/compact` read the same files. Share that directory and every instance reports whichever account happened to run last.

`gemini` is refused by the script: `geminiConfigDir()` takes no env override, so two gemini instances share `~/.gemini` whatever you do to the filesystem.

#### omp and opencode: one instance = one account

`omp` (oh-my-pi) and `opencode` need no script: wick owns their account store and pins it per instance ([`accounts.go`](https://github.com/yogasw/wick/blob/master/internal/agents/provider/accounts.go)).

| | `omp` | `opencode` |
|---|---|---|
| Account store | omp profile `--profile <p>` → `~/.omp/profiles/<p>/agent` | data dir, passed as `XDG_DATA_HOME` → `<dir>/opencode/auth.json` |
| Default | `wick-<instance name>` (folded into omp's `^[a-z0-9][a-z0-9._-]{0,63}$`) | `<wick data>/providers/opencode/<instance name>`, created `0700` on first use |
| Saved as | `omp_profile` | `opencode_data_dir` |
| Override | Add form → **Override** (must be a valid profile name) | Add form → **Override** (absolute path) |

The value is written into the instance config on its **first save** and never re-derived, so renaming an instance keeps its login. Spawn, login, account status, usage and the model list all resolve the store through the same helper (`provider.AccountEnv`), and any `OMP_PROFILE` / `PI_PROFILE` / `XDG_DATA_HOME` in the instance Env is dropped so it cannot split them.

Log in **once per instance**. omp would accept a second login into the same profile and rotate between the accounts itself; wick's rule is one account per instance, so add another instance for another account.

Login flows:

| | `omp` | `opencode` |
|---|---|---|
| argv | `--profile <p> login <provider>` | `auth login -p <provider> [-m <method>]` |
| Picker | `openai-codex-device` (default, device code), `openai-codex` (browser), `anthropic` (browser, with a policy warning) | ChatGPT Plus/Pro device code (default, `-p openai -m "ChatGPT Pro/Plus (headless)"`), or pick another provider in the terminal |
| Headless callback | browser flows redirect to `localhost:1455` / `localhost:54545`, which the wick host never receives: copy the failed page's full URL from the address bar and paste it at omp's "Paste the authorization code (or full redirect URL)" prompt | the device-code method needs no callback |
| Account status | `omp usage --json` (cached 2 min) — email + provider | `auth.json` read directly (read-only); opencode stores no email, so the card shows provider + auth method |
| Usage | `omp usage --json`, mapped to the same 5-hour / 7-day rings as codex, through the shared usage cache and pace gate | not available — opencode has no usage command |

Claude Pro/Max subscriptions are not offered for opencode (opencode does not support them); for omp, `anthropic` works but carries a warning that Anthropic's terms may not allow a subscription outside its own apps.

Deleting an omp/opencode instance does **not** delete its login folder. The confirm dialog names where it lives; remove it by hand if the account is no longer needed.

### Session TTL

| | |
|---|---|
| Default duration | 5 minutes |
| **Extend +5m** button | Adds 5 minutes, clamped at the cap |
| Hard cap | 30 minutes from session start, regardless of how many times it's extended |
| On expiry | Session is killed automatically; the modal shows **Expired — session killed** |

**Stop session** in the modal ends it early. Closing the modal does not kill the session — it keeps running until it exits, expires, or is stopped, and reopening Reconnect (or reloading the page) reattaches to it.

### Provider support

| Provider | Account status | Reconnect (TTY login) |
|---|---|---|
| `claude` | ✓ | ✓ — OAuth link, paste the code back |
| `codex` | ✓ | ✓ — device code (`codex login --device-auth`) |
| `gemini` | ✓ | not yet — "Reconnect via terminal is not available for this provider type yet" |
| `omp` | ✓ (via `omp usage --json`) | ✓ — provider picker; device code or paste-redirect |
| `opencode` | ✓ (via `auth.json`) | ✓ — device code for ChatGPT, or pick in the terminal |
| `wick` | — | No Connection panel at all — `wick` authenticates per-model with API keys, not a CLI login. |

Backing endpoints:

- `GET /api/providers/{type}/{name}/logintty` — connect status: `supported`, `account`, the live `session` (if any), and the TTL constants.
- `GET /api/providers/{type}/{name}/logintty/usage` — usage windows for the connected account (`claude`, `codex`, `omp`; `supported:false` for the rest).
- `POST .../logintty/start?login_provider=<id>` — omp/opencode take the picker choice here; it is checked against an allowlist and never reaches argv unvalidated. The status response carries `login_choices`, `login_note` and `account_store` for the picker.
- `GET /api/providers/{type}/{name}/cli-models` — live model list from `omp models --json` / `opencode models`, for omp/opencode only. Read-only.
- `POST .../logintty/start`, `.../extend`, `.../kill` — session lifecycle. `extend` and `kill` return `409` once there's nothing to act on.
- `GET .../logintty/ws` — the websocket stream powering the terminal modal (PTY output, detected link/success/failure, TTL countdown, post-exit account snapshot).

All admin only, like the rest of the Providers API.

## Web UI

> **📸 Screenshot needed:** `agents-providers-list.png` — capture `/tools/agents/providers` showing the three default cards (claude / codex / gemini) with version + path resolved, plus the "Add Instance" + "Rescan all" + "Auto-rescan" header. Save to `docs/public/screenshots/agents-providers-list.png`.

> **📸 Screenshot needed:** `agents-provider-edit.png` — open Edit on one provider card, capture the form with Binary, ExtraArgs, Env (showing `ANTHROPIC_API_KEY=...` placeholder), Disabled toggle. Save to `docs/public/screenshots/agents-provider-edit.png`.

What each card shows ([Status struct](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go#L70)):

- **Path resolved** — where wick found the binary. Source label: `registry` / `path` / `scan` / `miss`.
- **Version** — first line of `<bin> --version`.
- **Last probed** — when the cache was last filled.
- **Edit / Rescan / Delete** buttons per card.
- **Add Instance** for a new named profile of the same type.

### Connection badges

Every card also shows the account it runs as and how much of its rate-limit windows are spent, so instances of the same type are distinguishable without opening each one's detail page:

- **Connect state** — `Connected` / `Not connected` badge, plus the account email when known.
- **Usage rings** — two nested arcs where present: the inner ring is the rolling 5-hour session window, the outer ring the rolling 7-day window. Both percentages are also spelled out beside the rings (`5h 42%`, `7d 18%`).
- Provider types with no usage API (`codex`, `gemini` today) still get the connect state and email, just no rings — see the [provider support table](#provider-support) above.

The badges load from a separate request after the card list paints, so the page never blocks on the remote usage probe. A failed fetch just leaves the badges off; the rest of the card list stays usable.

Backing endpoint: `GET /api/providers/connections` — account + usage for every instance in one call, keyed by `{type, name}` so the SPA can join it onto the cards it already rendered. Instances come from the same [`provider.Load()`](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go) list the detail page reads via `provider.Find()`, so a per-instance `CLAUDE_CONFIG_DIR` override carries through end to end — two instances pointed at different credential folders report their own account and their own usage instead of sharing one probe. Usage is probed once per distinct credential dir (instances sharing a `CLAUDE_CONFIG_DIR` share one probe) and cached for 60 seconds; a transient failure isn't cached, an "unsupported provider type" verdict is. Same two local/remote sources as the detail page's [Connection panel](#reconnect-login-tty) — no CLI is spawned.

### Active Processes panel

When at least one agent is running, an **Active Processes** table appears above the provider cards showing every live spawn: session ID (first 8 chars), agent name, PID, and lifecycle/substate badge. The count badge reads `N / PoolMax`. The panel is hidden when the pool is empty.

### Hook actions per provider card

Each provider card's **Command Gate** row now includes inline **Enable / Disable / Test** buttons (visible only when the master gate is enabled and bypass is not locked). The badge reflects four states:

| Badge | Meaning |
|---|---|
| `enabled ✓` | Hook is on and the last probe verified it. |
| `enabled (unverified)` | Hook is toggled on but no successful probe yet. |
| `ready` | Hook is off but a prior probe succeeded — can be re-enabled quickly. |
| `disabled` | Hook is off and has never been verified. |

**Test** fires a live probe for the `PreToolUse` hook and refreshes the card. Results are visible immediately without a page reload.

### Recent Spawns list

The page also surfaces a [Gate Status card](../command-gate#diagnostics) and a **Recent Spawns** table, grouped **per session** — one row per session (provider, spawn count, latest status, last-started time, first message) instead of one row per spawn. Search and pagination (10/page) run server-side.

Clicking a session row opens its **session detail** page: every spawn of that session, newest first, each expandable inline to the full spawn detail (crash cause, injected env, repro command, log links) without leaving the page.

Backing endpoints:

- `GET /api/providers/sessions` — grouped, paginated session summaries (scope with `?type=&name=`, search with `?q=`).
- `GET /api/providers/sessions/{id}` — every spawn of one session.
- `GET /api/providers/spawns` — the flat, searchable, paginated spawn list backing both the provider list and provider detail pages.

## Binary resolution chain

Both the UI probe and the spawn site walk the same chain. First hit wins:

| Step | What it checks | Source |
|---|---|---|
| 1. **registry** | `Instance.Binary` set in the UI form. Used as-is, no PATH lookup. | [provider.go:62](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go#L62) (`Bin()`) |
| 1b. **managed** | omp/opencode only: the wick-managed `current` version (see [Managed binaries](#managed-binaries)). Skipped when the type is disabled or nothing is installed. | [managed.go](https://github.com/yogasw/wick/blob/master/internal/agents/provider/managed.go) |
| 2. **path** | `exec.LookPath(<type>)` against `%PATH%` + `PATHEXT` (Windows). | |
| 3. **scan** | Known install locations the installer drops but doesn't always wire into PATH. | [scan_unix.go](https://github.com/yogasw/wick/blob/master/internal/agents/provider/scan_unix.go), [scan_windows.go](https://github.com/yogasw/wick/blob/master/internal/agents/provider/scan_windows.go) |
| 4. **miss** | All three failed. Probe reports `PathFound=false`; spawn falls back to bare type name and fails at `Start()`. | |

## Managed binaries

For `omp` and `opencode`, wick can download, verify and keep the CLI itself — no `curl | sh`, nothing written to PATH, nothing touched that was installed by hand. It lives in [`internal/agents/provider/managedbin`](https://github.com/yogasw/wick/blob/master/internal/agents/provider/managedbin).

```
<wick data dir>/providers/bin/<type>/
  versions/<ver>/<binary>   one folder per installed version
  current                   active version (text file, written atomically)
  state.json                sha256 + asset + host + install time per version, last job
```

An instance without a Binary path runs `current`; a Binary path always wins (manual mode). Spawn resolves the path per turn, so a switch applies to the **next** turn while a running process keeps the file it started from.

### Install / update

**Add the omp/opencode instance first. The list only flags the state (binary missing / update available); Download from GitHub, Pick a version → Install, Update, rollback and remove live in the instance Detail under Binary.** Nothing downloads unless an admin clicks; the page only flags "update available" (the newest-release answer is cached for an hour, **Check for update** refreshes it). The job runs in the background (the UI polls: download %, verify, running `--version`, switching) and a `reload` waits for it.

The order is fixed:

1. Download to `versions/<ver>.partial` — https to `github.com` / `api.github.com` / `*.githubusercontent.com` only (every redirect is checked), 600 MB cap, URL built from the repo, never from input.
2. sha256 must equal the asset `digest` in the GitHub API; omp is also checked against the release's `SHA256SUMS.txt`. A mismatch deletes the file — it is **never executed**.
3. Only then `<bin> --version` runs: 15 s timeout, empty env (no `DATABASE_URL`, tokens or real `HOME`; `HOME`/`TMPDIR`/`XDG_*` point at a scratch dir), cwd = scratch dir, inside the agent memory scope when the memory guard is on.
4. The parsed version must equal the tag (`v18.4.3` ↔ `omp/18.4.3`, `v1.18.33` ↔ `1.18.33`), else delete.
5. Rename to `versions/<ver>`, then move `current`.

Installing a version that is already on disk does not download: it re-verifies the sha256 and switches (or is a no-op when it is already active).

### Rollback, removal, retention

- **Use this version** makes an installed version current instantly. The file's sha256 is recomputed and must match `state.json`; a binary changed after install is refused.
- **Remove** is disabled for the active version and for any version a running process still uses. wick counts those from `/proc/<pid>/exe`, and the card says "2 sessions still on v18.4.2".
- Retention keeps `current` + `keep_versions` older versions (default 2); older ones go once no process uses them.
- **Re-check --version** makes wick run the active binary itself and shows the line it read.

Host detection mirrors the official installers and is shown on the card, e.g. `linux-x64 · glibc · AVX2`: `x64`/`arm64`, musl when `/etc/alpine-release` exists or `ldd --version` says musl, AVX2 from `/proc/cpuinfo` (opencode picks the `-baseline` build without it). A host with no matching asset gets a clear error, not a guess. opencode's `opencode-desktop-*` assets are never used.

Config (`providers` in the user config):

```json
"managed_binaries": { "keep_versions": 2, "omp": { "enabled": true }, "opencode": { "enabled": false } }
```

A type with no entry is enabled. Disabling a type makes its instances fall back to PATH.

### Adding a provider to the registry

One file in that provider's package plus a register call — the install/update/rollback flow, API and UI stay untouched:

```go
// internal/agents/provider/<type>/release.go
func init() { managedbin.Register("<type>", releaseSource{}) }

type releaseSource struct{}

func (releaseSource) Binary() string { return "<binary file name>" }
func (releaseSource) Repo() string   { return "<owner>/<repo>" }                      // GitHub releases
func (releaseSource) PickAsset(h managedbin.Host, as []managedbin.Asset) (managedbin.Asset, error) { … } // by h.OS/h.Arch/h.Musl/h.AVX2
func (releaseSource) Unpack(downloaded, dest string) error { … }                      // rename, or extract the member
func (releaseSource) CrossCheck(ctx context.Context, f managedbin.Fetcher, rel managedbin.Release, a managedbin.Asset, sum string) error { return nil } // extra checksum file, if any
func (releaseSource) Contract() managedbin.VersionContract {                         // also used by the status probe
	return managedbin.VersionContract{Args: []string{"--version"}, Parse: managedbin.FirstSemver}
}
```

The release's assets must carry a GitHub `digest` (all assets uploaded since mid-2025 do); wick refuses to install without one. Types that are only probed, not managed (claude/codex/gemini), register just a `VersionContract` via `managedbin.RegisterContract`, so the status probe reads every type's version the same way.

Endpoints (`/tools/agents/api/managed-binaries…`): `GET` list, `GET {type}/releases`, `POST {type}/check`, `POST {type}/install[?tag=]`, `POST {type}/activate?version=`, `POST {type}/remove?version=`, `POST {type}/verify`. Every POST is admin-only.

### Adding a web terminal for a provider

The Detail page's **Terminal** section (gotty, admin-only) is driven by a registry in `internal/agents/terminal`: one file per type calling `terminal.Register` from `init`. The API, the `has_terminal` flag on the detail payload and the UI pick the new type up with no other change:

```go
// internal/agents/terminal/provider_<type>.go
func init() {
	terminal.Register(provider.Type<Name>, terminal.Provider{
		Commands: func(ins provider.Instance) []terminal.Command { // the allowlist; required
			return []terminal.Command{{Key: "tui", Label: "<binary>"}, {Key: "login", Label: "<binary> login", Args: []string{"login"}}}
		},
		Env:     nil, // optional: adjust the env after the account env, e.g. blank config overrides
		Prepare: nil, // optional: runs before gotty starts, e.g. create a data dir
	})
}
```

The browser only ever sends a command key; argv comes from `Commands`, never from the request.

Integration test: `WICK_E2E_PROVIDER_BIN=1 go test ./internal/agents/provider/managedbin -run E2E -v` downloads the real previous + latest omp and opencode into a temp dir (or `WICK_E2E_PROVIDER_BIN_DIR`), verifies, runs `--version`, then checks a same-version update is a no-op and that rollback needs no download.

### Why scan exists

Tray-launched wick inherits `PATH` from Explorer / login session, **not from your shell**. So installer-modified `PATH` (npm prefix, claude installer) is often invisible to the tray even though `where claude` works in your terminal. The scan step closes that gap without making you edit `Binary` manually.

**Windows scan** ([scan_windows.go](https://github.com/yogasw/wick/blob/master/internal/agents/provider/scan_windows.go)): npm root list (`%APPDATA%\npm`, `C:\nvm4w\nodejs`, nvm-windows, fnm, volta, `Program Files\nodejs`) cross-product with `.cmd` / `.exe` extensions. Plus per-type installer paths — Claude: `~/.local/bin`, `LOCALAPPDATA\Programs\claude`, `Program Files\Claude`.

**macOS / Linux scan** ([scan_unix.go](https://github.com/yogasw/wick/blob/master/internal/agents/provider/scan_unix.go)): per-user bin (`~/.local/bin`, `~/.npm-global/bin`, pnpm/yarn/volta/asdf/bun) → glob versioned dirs (`~/.nvm/versions/node/*/bin`, fnm Linux + macOS, asdf shims) → system bin (homebrew Apple Silicon + Intel, MacPorts, distro `/usr/bin`).

Order: per-user bin → versioned managers → system bin. First hit wins.

## Status cache

`--version` probing on Node-shimmed CLIs (codex / gemini `.cmd`) takes 1–3 seconds because Node has to start. Three providers in sequence on a cold boot would block the Providers page for nearly 10 seconds.

Wick persists status in `~/.<app>/config.json` under `provider_statuses` (keyed `<type>/<name>`). The page render path **never** spawns `--version` — it always reads the cache. Cache misses render an empty card and trigger a background rescan; the next reload shows the result.

::: info Code reference
Cache logic: [`status_cache.go`](https://github.com/yogasw/wick/blob/master/internal/agents/provider/status_cache.go).
The `LoadCached` invariant ("page render never blocks on probe") is what stopped the page-hang race that earlier in-memory caches couldn't fix on cold boot.
:::

| Trigger | Action |
|---|---|
| Server boot | Background `RescanAll` (30s timeout) — primes the cache once. |
| Open Providers page | `LoadCached`. Miss = empty card now, fill in background. |
| Save / delete instance | Background `RescanOne` (10s) auto-fired by [Save](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go#L143). |
| **"Rescan all"** header | Sync `RescanAll` (30s) + 303 redirect. |
| **"Rescan"** per card | Sync `RescanOne` (15s) + 303 redirect. |
| Auto-rescan on + entry stale > 24h | Background `RescanOne`; current render still uses cached value. |
| `auto_rescan` off | No background refresh. Manual Rescan only. |

Toggle auto-rescan from the Providers page header. The wired closure pattern ([provider.go:`SetAutoRescanLookup`](https://github.com/yogasw/wick/blob/master/internal/agents/provider/provider.go)) keeps the provider package zero-dep on HTTP / configs stack.

## Hide console windows on Windows

Windows console-subsystem children (`claude.exe`, `codex.exe`, npm shims) spawned from a parent without an attached console (tray app) make Windows allocate a fresh console window → flash + auto-close. Solution: `SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}` (CREATE_NO_WINDOW).

Pattern lives in two spots:

- `--version` probe — [provider/hide_console_windows.go](https://github.com/yogasw/wick/blob/master/internal/agents/provider/hide_console_windows.go)
- Long-lived spawn — [provider/claude/hide_console_windows.go](https://github.com/yogasw/wick/blob/master/internal/agents/provider/claude/hide_console_windows.go)

Same pattern is used by `internal/systemtray/{editor,notify}_windows.go`. Dev mode (`go run` from a shell) has an attached console → child inherits → no flash; CREATE_NO_WINDOW is safe to apply universally.

## System prompt on Windows: argv length limit

Windows caps a process command line at 32767 UTF-16 characters. Wick's default preset alone is ~28KB, so inlining it via `--append-system-prompt` could push a `claude` spawn's argv over that limit — the process then fails to start with `CreateProcess`'s generic `The filename or extension is too long`, which names the binary and gives no hint that the argv (not the binary) is the problem.

The claude provider now writes the rendered preset to `<session dir>/.claude/system-prompt.md` (mode `0600`) and passes it with `--append-system-prompt-file` instead, keeping the argv small regardless of preset size. If the file can't be written, it falls back to the inline flag and logs a warning.

Source: [`provider/claude/prompt_file.go`](https://github.com/yogasw/wick/blob/master/internal/agents/provider/claude/prompt_file.go).

## Spawn log

Every spawn writes a JSONL file under `~/.<app>/agents/providers/spawns/`:

```
<type>__<name>__<session>__<unix-ms>.jsonl
```

Two events per spawn: `start` (with PID, argv, binary, first user message) and `exit` (status, duration). Filename encoding lets `ls` filter by type / name / session without reading file bodies. Stable across restart, friendly to `tar`.

Source: [`spawnlog.go`](https://github.com/yogasw/wick/blob/master/internal/agents/provider/spawnlog.go).

The Spawn detail page in the UI (opened from a session's spawn list) renders the start + exit events plus the resolved provider source label.

The detail page also shows an **Injected env** panel when wick added env vars to the spawn (instance env + AI-router routing overrides). Secret values (keys, tokens, passwords) are partially masked — the first and last character are visible, the middle is replaced with `*`. Non-secret routing vars (e.g. `ANTHROPIC_BASE_URL`) pass through unmasked so you can verify the routing destination.

### Crash detail and spawn window

When a spawn's process ends abnormally, the detail page surfaces **why**: the human-readable reason sentence, the OS exit code, and a tail of captured stderr — instead of a bare "error" status. A process that disappears without ever recording an `exit` event (crash, OS-kill, power loss) is called out as **"died, no exit event"** rather than being shown as still running.

Every spawn also shows a **start → end window**:

| State | Meaning |
|---|---|
| Running | No exit event yet, and the PID is still alive. |
| Clean end | An `exit` event was recorded; window ends at that timestamp. |
| Unclean end | No `exit` event, but the PID is gone — window ends at the last event's timestamp (best-effort), flagged as unclean rather than "running". |

### Log viewer

Each spawn's detail page has a **Logs** block linking to the runtime log file for each component (`server`, `mcp`, `worker`, `app`, `gate`, `daemon`) written on the day(s) the spawn ran. Opening a link goes to `/providers/logs?file=<name>`, a tail viewer for that log file with:

- **Copy path**, **copy as JSON**, and **download** for the visible tail.
- **Download bundle** to grab the full file.
- The spawn's start→end window highlighted so you know where to scroll.

Backing endpoints: `GET /api/providers/logs/{file}` (tail, admin-only) and `GET /api/providers/logs/{file}/download` (full file). Both validate the filename against path traversal and resolve strictly inside the app's `logs/` directory.

## Spawn / probe log keys

Prefix-consistent so `grep "agents."` against the server log traces one spawn end-to-end:

| Log key | Site | Fields |
|---|---|---|
| `agents.probe: resolve` | `provider.Probe` (debug) | `type, name, path, source (registry\|path\|scan\|miss), found` |
| `agents.probe: ok` | `provider.Probe` (debug) | `type, name, version` |
| `agents.probe: --version failed` | `provider.Probe` (warn) | `type, name, path, err` |
| `agents.spawn: resolve provider` | `pool.Build` (info) | `session, provider_type, provider_name, binary, source` |
| `agents.spawn: starting` | `claude.Spawn` (info) | `bin, argv, cwd, resume` |
| `agents.spawn: started` | `claude.Spawn` (info) | `pid, bin` |
| `agents.spawn: start failed` | `claude.Spawn` (error) | `bin, err` + hint to set `Binary` |

These land in `~/.<app>/logs/server-YYYY-MM-DD.log` (zerolog's global logger initialized at server boot, not the tray).

## Streaming responses

Both `claude` and `codex` stream assistant text as it generates so the UI bubble fills in character-by-character (matches the VSCode / TUI experience). The provider parsers normalize the CLI-specific stream shape into a single `TextDelta` event the rest of wick consumes.

| Provider | CLI flag / event | Wire shape | Parser path |
|---|---|---|---|
| `claude` | `--include-partial-messages` (always on) | `stream_event.content_block_delta.text_delta` per chunk (Anthropic Messages API streaming) | [claude.go](https://github.com/yogasw/wick/blob/master/internal/agents/event/claude.go) — `case "stream_event"` |
| `codex` | `item.updated` (always emitted by `codex exec --json`) | Snapshot of full text-so-far per update — parser diffs against last snapshot per `item.id` to emit only the appended tail | [codex.go](https://github.com/yogasw/wick/blob/master/internal/agents/event/codex.go) — `case "item.updated"` + `diffTail` |
| `gemini` | _(not yet wired — emits one batched `TextDelta` at end of turn)_ | — | — |

### Dedup logic

Both CLIs emit a final "complete" frame after the deltas (`assistant` for claude, `item.completed` for codex). The parser **suppresses the trailing frame's text** when partial deltas were already emitted, otherwise the UI bubble would render the full text twice.

- **claude** — `partialTextEmitted` flag tracks whether any `text_delta` fired in the current turn; reset on Done/Error. When true, the `assistant` frame's `text` block is dropped.
- **codex** — `agentMsgText[item.id]` map carries the last text snapshot per message; `item.completed` emits only the delta tail (usually empty because `item.updated` already streamed everything), then the entry is deleted.

### Adding streaming for a new provider

If the underlying CLI exposes a delta-style stream:

1. Add field(s) to the provider's `*Raw` / `*Item` struct in `internal/agents/event/<provider>.go` modelling the delta wire shape.
2. Handle the delta event type → emit `TextDelta` with the new chunk only.
3. Track per-message state if the CLI sends snapshots (codex pattern) vs. true incremental chunks (claude pattern).
4. Add dedup so the trailing complete frame doesn't double-emit.
5. Extend [`TestRealClaudePartialStreaming`](https://github.com/yogasw/wick/blob/master/internal/agents/provider/claude/real_e2e_partial_test.go)-style integration test under the provider's package — assert `> 1` `TextDelta` for a long reply.

## Lifecycle state machine

Every spawn carries a `state.Machine` ([state.go](https://github.com/yogasw/wick/blob/master/internal/agents/state/state.go)) tracking two orthogonal dimensions:

| Dimension | Values | Driven by |
|---|---|---|
| `Lifecycle` | `Spawning` → `Working` ↔ `Idle` → `Killed` | Pool (Spawning/Killed) + parser events (Working/Idle via `Apply`) |
| `State` (substate) | `Idle`, `Thinking`, `RunningTool`, `Responding` | Parser event types (`Thinking` / `ToolUse` / `TextDelta` etc.) |

The state machine is the **source of truth** for the UI lifecycle badge. Transitions fire a callback (`SetLifecycleHook`) which the pool wires to `OnLifecycle` → SSE broadcast → FE badge update. Earlier inference logic in the JS was removed — frontend only listens to `lifecycle` SSE events.

| Trigger | Method | Effect |
|---|---|---|
| Pool starts spawn | `MarkSpawning()` | Lifecycle → Spawning |
| First CLI event after spawn | `Apply(ev)` | Spawning → Working |
| `Done` / `Error` event | `Apply(ev)` | Working → Idle |
| Next event in same long-lived process | `Apply(ev)` | Idle → Working |
| Codex respawn-on-send | `agent.respawnWithMessage` → `MarkSpawning()` | Working/Idle → Spawning (badge flips to spawning on every codex turn) |
| Subprocess exits | Pool `onAgentExit` → `MarkKilled()` | any → Killed |

The state log line `lifecycle transition  from=spawning to=working source=Apply:session_start` is the canonical trace — grep one session ID to see the full spawn → exit timeline.

## In-flight persistence

Wick mirrors every in-flight event to `~/.<app>/agents/sessions/<id>/inflight.jsonl` as it arrives — provider-agnostic. The file is deleted the moment the turn flushes to `conversation.jsonl`, so its presence on disk means "a turn was killed or the server crashed mid-stream".

Why: an assistant turn lives only in RAM (`store.turnBuf` + `store.eventBuf`) until `Done` arrives. Without persistence, a refresh while the agent is mid-stream loses the bubble; a server crash loses the entire partial turn.

| Layer | Source | Cleanup |
|---|---|---|
| Live SSE replay | `pool.ActiveSnapshot()` → `entry.PartialText` + `entry.InFlightEvents` | RAM only; freed when turn done |
| Snapshot endpoint | `/stream/snapshot` reads pool first, then `inflight.jsonl` if pool has no entry | — |
| Boot recovery | `registry.Reload` → `store.RecoverInflight` merges leftover into `conversation.jsonl` as `truncated:true` assistant turn | File deleted after successful conversation append |

`InflightEntry` shape ([store.go](https://github.com/yogasw/wick/blob/master/internal/agents/store/store.go)):

```json
{"type":"text_delta",  "text":"chunk",                    "at":"..."}
{"type":"thinking",    "text":"...",                       "at":"..."}
{"type":"tool_use",    "tool_name":"Bash","tool_input":"…","tool_use_id":"...","at":"..."}
{"type":"tool_result", "tool_use_id":"...","text":"...",  "is_error":false,"at":"..."}
```

When adding a new event type at the parser level, mirror it here via `store.appendInflight` so refresh / crash recovery sees the full trace.

## Provider feature matrix

Quick cheatsheet for what each provider supports — useful when picking a default or implementing parity for a new CLI.

| Feature | claude | codex | gemini |
|---|---|---|---|
| Long-lived process (one spawn, many turns) | ✓ | _respawn per send_ | ✓ |
| Resume via session ID | `--resume <id>` | `resume <id>` | — |
| Text streaming (char-by-char) | ✓ via `stream_event` | ✓ via `item.updated` diff | ✗ |
| Thinking events | ✓ | — | ✗ |
| Built-in tools | Task, Bash, Read, Edit, Glob, Grep, WebFetch, WebSearch, MCP | function_call, mcp_tool_call, command_execution (Shell), web_search | _(provider-defined)_ |
| Tool gate hook | ✓ via PreToolUse hook | — | — |
| MCP servers | ✓ | ✓ via TOML config | ✓ |
| Account status (Connection panel) | ✓ | ✓ | ✓ |
| Reconnect via login TTY | ✓ | ✓ (device code) | not yet |

## API reference

| Method | Path | Notes |
|---|---|---|
| `GET` | `/providers/catalog/{type}` | Returns the curated env + args picker entries for `claude`, `codex`, or `gemini`. Admin only. |
| `POST` | `/providers/rename/{type}/{name}` | Renames an instance. Body: `new_name=<name>`. Migrates project defaults; live sessions unaffected. Admin only. |
| `GET` | `/providers/options/{type}/{name}/models` | Live model list for one configured instance, used by the composer's model drill-in. `?entry=<id>` expands one `wick` live model set (see [Built-in wick provider](#built-in-wick-provider)) by resolving the vendor's current models against its stored filter. |
| `GET` | `/providers/airouter/slots/{type}?router=<id>` | Returns the model slots the given router exposes for a provider type. Admin only. |
| `POST` | `/providers/detail/{type}/{name}/airouter` | Saves AI-router settings (toggle + selected router + model slots + API key) for one instance. Admin only. |
| `GET` | `/api/providers/connections` | Account + usage for every instance in one request, backing the [connection badges](#connection-badges) on the providers list. Admin only. |
| `GET` | `/api/providers/spawns?type=&name=&q=&page=` | Flat, searchable, paginated (10/page) spawn list backing the Recent Spawns table. Admin only. |
| `GET` | `/api/providers/sessions?type=&name=&q=&page=` | Per-session spawn summaries (grouped, paginated) for the Recent Spawns list. Admin only. |
| `GET` | `/api/providers/sessions/{id}` | Every spawn of one session, newest first, for the session detail page. Admin only. |
| `GET` | `/api/providers/logs/{file}?bytes=` | Tails a runtime log file (server/mcp/worker/app/gate/daemon) for the log viewer. Admin only. |
| `GET` | `/api/providers/logs/{file}/download` | Downloads the full runtime log file. Admin only. |
| `GET` | `/api/providers/{type}/{name}/logintty` | Connect status (account + live session + TTL constants) for the [Reconnect](#reconnect-login-tty) panel. Admin only. |
| `GET` | `/api/providers/{type}/{name}/logintty/usage` | Rate-limit usage windows for the connected account (`claude` only). Admin only. |
| `POST` | `/api/providers/{type}/{name}/logintty/start` | Starts (or attaches to) the login TTY session. Admin only. |
| `POST` | `/api/providers/{type}/{name}/logintty/extend` | Extends the running session by one step; `409` at the cap or with nothing running. Admin only. |
| `POST` | `/api/providers/{type}/{name}/logintty/kill` | Kills the running session. Admin only. |
| `GET` | `/api/providers/{type}/{name}/logintty/ws` | Websocket stream powering the terminal modal. Admin only. |

## CLI model picker

`claude`, `codex`, and `gemini` instances have an optional **Model selection** card on the provider detail page — off by default, since each CLI already has its own default model.

- **Allow model selection** toggle turns it on. When on, the composer shows a model level under this instance in its provider picker, and the chosen id is passed to the CLI via `--model` on spawn.
- Below the toggle, an editable id + description table (a `models` kvlist) lists the models to offer — e.g. `opus` / "Opus 4.8 with 1M context · best for everyday, complex tasks". Each model's description renders under its name in the picker.
- **Load defaults** replaces the table with the built-in catalog seed for that provider type (see below) — a quick way to start editing instead of typing ids from scratch.
- Leaving the table empty falls back to the catalog seed automatically; you only need to fill it in to trim the list or add a model the catalog doesn't know about.

`--model` is skipped when no model is pinned, when the instance routes through an [AI Router](./airouter) (the router sets the model itself), or when `ExtraArgs` already has a manual `--model` — an explicit operator choice is never overridden.

### Model catalog

The default models offered per type (`claude` / `codex` / `gemini`) come from a small catalog, since none of these CLIs can list their own models:

1. **Embedded baseline** — a `models.json` compiled into the binary, always present.
2. **Remote overlay** — the same file fetched from `raw.githubusercontent.com/yogasw/wick/master/internal/agents/provider/models.json`, refreshed lazily (every 6h, or immediately on **Rescan**). This lets the maintained list of ids/descriptions grow after a release without an upgrade.
3. **Disk cache** — the last successful remote fetch, persisted under `~/.<app>/`. An operator can hand-edit this file to change the offered defaults without redeploying — it's treated exactly like a remote fetch result.

The three layers merge per model id: whichever copy (embedded, remote, or disk cache) has the newest `updated_at` wins; a model marked disabled in any copy is hidden from the picker entirely.

## Built-in wick provider

`wick` is a fourth provider type alongside `claude` / `codex` / `gemini` — but instead of spawning a CLI subprocess, it runs the agent loop **in-process** and talks straight to a vendor's chat API: **OpenAI**, **OpenRouter**, **Anthropic**, **Gemini**, or any OpenAI-compatible endpoint (local llama.cpp, vLLM, LiteLLM, Together, Groq, …). Use it when no CLI is installed, or you want a model none of the three CLIs ship.

Unlike `claude`/`codex`/`gemini` (which allow multiple named instances), there is a single `wick` instance. Its models are managed directly on the provider detail page:

- **Add a model**: pick a kind (auto-fills the base URL for known vendors), paste the API key, save. Each model gets its own row with edit / set-default / test / duplicate / disable / delete actions.
- **Single vs Multiple**: the Add/Edit form has a **Single** / **Multiple** toggle above the model search box. Single is the classic flow — pick or type one model id. Multiple lets you register several at once from the discovered vendor list, in one of two sub-modes:
  - **Manual** — tick individual models (or **Select all matching**) and save; each ticked model becomes its own regular entry.
  - **Live** — type a filter (or leave it empty to match **all** of the vendor's models — stored as `*`), and save **one** entry that stores the filter. This is a **live model set**: no single model id is pinned. At picker time wick re-fetches the vendor's model list and narrows it by the filter live, so the set always reflects whatever the vendor currently offers instead of a fixed snapshot.
- **Sticky default within a live set**: a live set can pin one vendor model as its default — the model used when the set is picked without drilling into a specific `@vendor` model. Set it from the Add/Edit live-set form (click a row in the preview list to pin/unpin it) or via the row's **⋮ → Set default model…** action, which opens a dedicated picker over the vendor's current list. No pin (or a pinned model that has since disappeared from the vendor) falls back to the top of the freshly-fetched, filtered list.
- Filter grammar (used by the Live mode box, and shared by the picker's own filter): space-separated terms; a bare `term` must be contained in the model id or label, a `-term` / `!term` prefix excludes it. Case-insensitive. An empty filter (or `*`) matches everything — the filter is optional, not required.
- Editing an entry (plain model or live set) always updates it **in place** — switching a plain model to a live set (or back) reuses the same id instead of leaving a duplicate behind. The Add/Edit button reads "Save …" when editing an existing entry and "Add …" when creating a new one.
- **Test** sends a minimal 1-token ping to confirm the key + base URL work before relying on it in a session.
- **Disable** hides a model from the composer without deleting its config.
- Registering more than one enabled model (or a live set, even alongside a single model) surfaces the same nested provider picker (type ▸ instance ▸ model) in the composer described above — a live model set renders as one expandable row that drills into a 4th level of matching vendor models. Both the conversation composer and the new-session composer support this drill-in.

### Custom HTTP headers

Each model's Add/Edit form has a collapsed **Advanced options** section with a **Custom headers** sub-section (also collapsed by default, alongside **Raw model config**). It accepts one `Key: Value` header per line — or a `curl` fragment pasted straight from a browser's "copy as cURL" or another client's debug log (`--header 'X: y' \`, `-H "X: y"`); the flag, quotes, and trailing `\` continuation are stripped automatically, on blur, into the canonical form.

Custom headers are applied **last**, after everything an adapter builds for the request — including auth (`Authorization` / `x-api-key` / `anthropic-version`). This is deliberate: it lets a fronting proxy use its own auth scheme, or a header spoof a different client's `User-Agent`. A custom header with the same name as the adapter's auth header replaces it entirely.

They also apply to:

- **Model discovery** (the `/models` listing used by the Add/Edit form's model picker) — typed-but-unsaved headers are sent along, so a gateway that requires a header to serve `/models` works before the model row is saved.
- **Copy as curl** (see [Session interactions log](#session-interactions-log)) — the reconstructed request reflects the actual headers wick sends, including any auth override.

### Loop guards & goal mode

Unlike the CLI providers, wick's agentic loop has no subprocess to fall back on if it stalls — so it carries its own no-progress guards, configurable on the Advanced section of the provider settings card:

| Setting | Default | What it does |
|---|---|---|
| `max_turns` | `0` (unlimited) | Caps tool-call rounds in one reply. `0` means the guards below are the only brake. |
| `max_consec_errors` | `20` | Cuts the turn after this many **consecutive all-error** tool rounds. A round with at least one successful call resets the counter. |
| `max_turn_minutes` | `60` | Wall-clock ceiling for one reply. |
| `max_model_retries` | `3` | Total attempts per failing model call (incl. the first). `1` disables retries. |
| `model_call_timeout_sec` | `120` | Ceiling for one model-call attempt before it counts as failed and retries. |

When a cut fires, it's shown inline in the transcript as `[wick] turn cut: …` (max-turns cap / consecutive errors / wall-clock limit) instead of the turn silently dying.

**Goal mode** overrides the cuts for long-running jobs. The shared `todo` tool (same one used for the checklist widget) accepts an optional `goal` field — passing it opens a durable latch (`goal.json` in the session directory) with the given success criterion. While the goal is **open**:

- A plain-text reply does **not** end the turn — wick nudges the model to keep working toward the goal instead.
- Hitting the consecutive-error cap or the wall-clock cap does **not** end the turn either — wick emits a nudge (with the error/timeout context) and lets the model try a different approach, resetting that guard's window.
- A manual **Kill** always wins — it stops the session regardless of an open goal.

The model closes the latch by calling `todo` again with `goal_done: true` (success) or `goal_abandon: true` (giving up); either releases the force-continue behavior and normal turn-ending rules resume. Every provider writes the same `goal.json` file (useful for resuming after a restart), but only the in-process wick engine force-continues on it — CLI providers run their own agentic loop outside wick's control.

### Session interactions log

Every model call a wick session makes is logged to `<session>/wick-interactions.jsonl` — request (system prompt, messages, tools) and response (text, tool calls, tokens, latency, error). The session's detail page shows this in place of the CLI providers' spawn/reproduce view, with server-side search and pagination.

Each logged interaction has a **copy as curl** action that reconstructs the exact HTTP request wick sent, in four formats (single-line, Bash, raw HTTP, JSON body), with an editable body preview and per-part copy. The bearer token defaults to a `$WICK_MODEL_API_KEY` placeholder; an admin can reveal the real key inline instead of hunting for it in the provider settings.

**Live model-call observability.** While a call is in flight, the "running" row at the top of the log is no longer a static "model call in progress…" label:

- It shows whether the model is actually mid-call or a **tool is running instead** (named from the newest logged interaction's tool calls), with a live elapsed timer either way.
- A retried call shows the attempt number and a short reason (rate limited, server error, context full, …).
- **View request** reconstructs the curl for the request being sent *right now*, before it finishes and a log record exists — useful for debugging a call that looks stuck.
- **Cancel call** aborts just the in-flight model call; the turn itself keeps going (the agent sees the call as failed/cancelled and can retry or continue), rather than killing the whole session.

This is backed by every wick model adapter (OpenAI/Anthropic/OpenAI-compatible and Gemini alike) now sharing one retry policy: transient failures (timeout, connection reset, `429`, `5xx`) retry with backoff under a bounded per-attempt timeout, while fatal errors (bad key/model, other `4xx`) fail fast without retrying.

### Context compaction

A wick session's history is bounded by a context budget. When it nears the limit, wick asks the model to summarize the oldest turns (decisions, facts, file paths, done vs. pending) and continues with the summary in place of the raw turns — so long tasks don't hit a hard context-window error. This also runs a heavier pass automatically if a request still overflows the vendor's window. Type `/compact` in a session to trigger it manually.

### Long-running tool calls

Shell commands the wick agent runs don't block on a fixed wall-clock deadline — a long command (installs, builds, crawls) can run as a background job that the agent polls for status/log instead of stalling the turn. This mirrors the same command-gate and approval flow as any other Wick tool call.

### Skills

`wick` is a first-class skill provider, on equal footing with `claude`/`codex`/`gemini`: its own skill directory (`~/.<app>/skills`) is created automatically and registered alongside the others, so it shows up in the [Skills Manager](./skills-manager) UI, the sync/upload flows, and the wick session's `/` menu — no manual folder setup needed. See [Skills Manager](./skills-manager#what-are-skill-directories) for the shared sync mechanics.

Since a wick session runs in-process (no CLI to hand `--add-dir` to and let it load skills itself), wick injects a compact **skill catalog** into its own system prompt: one line per skill (name, one-line description, path to its `SKILL.md`), capped so a large skill library can't blow the prompt budget. The agent reads a skill's full `SKILL.md` on demand via its file-read tool when it actually needs to follow one — the catalog itself never contains the full skill body.

The skills that ship inside the wick binary get the same catalog treatment for `claude` and `codex`: since those skills are deliberately never copied into `~/.claude/skills` or `~/.codex/skills` (see [Skills Manager](./skills-manager#wick-s-shipped-skills)), the CLI's own skill loader would never see them otherwise. wick appends the catalog to claude's system prompt and codex's `soul.md`, and `--add-dir`'s wick's skills dir alongside the CLI's own so the paths named in the catalog are actually readable.

## See also

- [Projects](./projects) — `default_provider` field per project; how project defaults auto-migrate on rename.
- [Pool & Sessions](./pool) — how `provider_type` / `provider_name` are forwarded to the spawner.
- [Memory Guard](./memory-guard) — the per-instance memory limit field, and the global limits it can override.
- [AI Router](./airouter) — routing provider spawns through an embedded AI router (9router / OmniRoute).
- [Command Gate](../command-gate) — gate sidecar lives next to the main binary, separate from providers.
- [Skills Manager](./skills-manager) — shared skill directories, sync, and the file browser UI.
- [Web Terminal](../webtty) — general-purpose shell terminal, still the way to run `gemini` login until it gets its own Reconnect flow.
