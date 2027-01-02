# Build & Deploy from Source

Install or update **wick** (the `wick-agent` app) from source, at any branch or tag, with
one command, the same way the normal installer works but without waiting for a release.
On a fresh machine the script first installs what the build needs: Git, Go (the version
wick's `go.mod` asks for) and the wick CLI, so nothing has to be set up by hand.

The same script also builds **your own wick app** (a project made with `wick init`) and its
plugins from your repo: see [Your own app](#your-own-app).

For release builds (no Go needed) use the normal installer: [Wick Agent quick install](/guide/agents-only#quick-install).

## Install wick from source

::: code-group

```bash [Linux / macOS]
# branch master: install the first time, update (zero downtime) every time after
curl -fsSL https://yogasw.github.io/wick/deploy-from-source.sh | bash

# another branch or tag
curl -fsSL https://yogasw.github.io/wick/deploy-from-source.sh | bash -s -- --ref develop
```

```powershell [Windows]
# branch master: install the first time, update every time after
& ([scriptblock]::Create((iwr -useb https://yogasw.github.io/wick/deploy-from-source.ps1)))

# another branch or tag
& ([scriptblock]::Create((iwr -useb https://yogasw.github.io/wick/deploy-from-source.ps1))) -Ref develop
```

:::

What it does:

1. Clones `https://github.com/yogasw/wick.git` at `--ref` into `~/wick-src` (later runs fetch
   and check out the ref again).
2. Installs Go if it is missing or older than the source needs, and Node 20 if missing
   (`/usr/local/node`; `%LOCALAPPDATA%\Programs\node` on Windows).
3. Generates what a branch does not carry in git but a release tag does: `templ generate`
   for the `*_templ.go` views, and the FE apps under `fe/` (`npm ci && npm run build`).
   Then the wick CLI from that source (`go install .`).
4. Scaffolds `~/wick-agent` once with `wick init wick-agent`, the same scaffold the release
   builds, and points its `go.mod` at `~/wick-src`.
5. `wick setup`, sets the version to the source's next patch plus the build time
   (`1.17.2.202610191030`, so every build is newer than the release before it and than the
   previous build), `wick build`.
6. Installs it the first time as a package (`.deb` on Linux, else `/usr/local/bin`;
   `%LOCALAPPDATA%\Programs\wick-agent` on Windows) and starts it. On Linux with systemd it
   becomes a user service (`wick-agent service install`): it starts at boot, and its unit runs
   with `WICK_GRACEFUL_UPGRADE=1`, which every later update needs for a zero-downtime reload.

**To update, run the same command again.** It fetches the newest commit of `--ref`. If the
installed build already comes from that commit (recorded in `~/.wick-agent/built-commit`) it
only makes sure wick-agent is running and stops there; `--force` rebuilds anyway. Otherwise it
rebuilds and swaps the build in: a zero-downtime `reload` when the daemon supports it,
otherwise (a daemon started with a plain `wick-agent start`) stop / swap / start, which also
moves it onto the service so the next update is zero-downtime. Windows always uses stop /
swap / start.

::: tip `wick-agent` is the server, `wick` is the dev CLI
After the install, manage the server with `wick-agent start | stop | status`, and
`wick-agent service install` to start it at boot. The web UI is on port `9425`; the first
admin login is in `~/.wick-agent/INITIAL_CREDENTIALS.txt`. The `wick` command the script also
installs is the developer CLI (`wick build`, `wick init`, …): `wick server` there means "run
the project in the current folder" and fails outside one.
:::

`--src DIR`, `--dir DIR` and `--app NAME` (`-Src`, `-Dir`, `-App`) change those locations.

::: tip Script URL before a release
`yogasw.github.io/wick/…` is published with the docs on every wick release. Until a release
includes these scripts, use the raw files from a branch:
`https://raw.githubusercontent.com/yogasw/wick/master/scripts/deploy-from-source.sh`
(`.ps1` for Windows; `/develop/` for the newest version).
:::

## Build on a low-memory Linux host

Pass `--low-resource` to the existing source-build script on Linux hosts
with a writable cgroup v1 memory controller.

```bash
bash scripts/deploy-from-source.sh --src "$PWD" --ref develop --low-resource --swap-mib 640
```

In **Deploy from Source**, save `--low-resource` and, optionally,
`--swap-mib 640` in the profile args. Use the official script URL for your
chosen branch (for example, `develop`).

For a single run, **args_mode** defaults to `auto`: the official Unix Wick
script replaces matching saved flags with run arguments and adds new flags
without duplicating them. Supplying a before/after hook replaces that phase's
saved hook list; distinct hooks in the new list still run in order. The
saved profile is unchanged. Use `merge` to opt a compatible local wrapper
into the same behavior, `append` for literal concatenation (the default for
custom scripts and PowerShell), or `replace` to replace all profile args,
including the command. Unknown flags in merge mode require append or replace.

This mode reserves system memory, stops the build if memory or disk headroom
runs low, and uses a shallow single-branch clone for a fresh checkout.
Go modules and intermediates use `TMPDIR` (or `/tmp`); the isolated compiler
cache uses the Wick build state directory, spreading disk pressure when
these are separate filesystems. Both remain under the disk guard. It
builds frontend workspaces one at a time without minifying assets, releases
generated npm dependencies (including nested directories in fresh checkouts),
private npm/Bun/Node caches, and the templ compiler cache before compiling Go.
Build logs report filesystem headroom every 30 seconds. The optional swap file
requires permission to enable swap. It is removed at normal exit along with
the temporary Go cache. After cleanup, the script installs the result using the usual reload flow.
After successful installation, low-resource mode verifies that a live app is
running from a separate installed executable matching the candidate bytes.
It then removes the redundant build binary and, when package metadata can be
verified, the current and older matching source-build Debian installers in
the app's `bin/` directory. It does not delete installed binaries, rollback
copies, newer or unrelated packages, sidecars, or build tools. A failed or
deferred install, or an unverifiable running executable, leaves the build
artifacts intact. Use `--no-install` to keep the candidate without installing it.

Low-resource mode automatically cleans the host's Go build/module and npm
caches **before** the resource check, and cleans build caches after a
successful build. It also removes the isolated temporary build directory
on exit once build processes have stopped, including after a guarded build
failure. No additional flags are
required. Outside low-resource mode, opt in with `--clean-caches-before`
and/or `--clean-caches`. These flags do not delete databases, backups,
service binaries, working trees, or application files.

```bash
bash scripts/deploy-from-source.sh --src "$PWD" --ref develop \
  --low-resource --swap-mib 640
```

Save the low-resource arguments in your Deploy from Source profile.

### Plugins on a low-memory host

`plugins --low-resource` builds plugins under the same memory and disk guards
with a lower disk minimum (1024 MiB instead of 1536 MiB), since no frontend
is built. A new `--git` clone is shallow, blobless and sparse: it checks out
the root files (`go.mod`, `go.sum`, `wick.yml`), `pkg/`, the plugin folders
named on the command line and, found with `go list`, the other root-module
packages those plugins import. An existing `--dir` checkout is reused; a
sparse one is widened the same way, a full one is left as it is. Tests and
builds run with `GOFLAGS=-p=1`, `GOMAXPROCS=1` and `GOMEMLIMIT=750MiB`
against temporary Go caches that are removed afterwards, and each plugin is
installed after the build limits are released.

```bash
bash scripts/deploy-from-source.sh plugins --low-resource \
  --git https://github.com/yogasw/wick.git --branch develop --dir ~/wick-plugins loki
```

Name the plugin keys for the smallest checkout. Without keys the whole
`plugins/` folder is checked out so every `VERSION` can be compared.

### Wick and plugins in one run

`--deploy-plugin KEY[,KEY...]` (repeatable) adds plugins to the normal wick
build: wick is built and installed first, then each listed plugin is built
from the same wick source checkout and installed into the new app, whatever
its `VERSION`. A key with no `plugins/<kind>/<key>/VERSION` in that checkout
stops the run. With `--low-resource` the plugins are built in the same
guarded build right after wick, under the same limits, and every install
(wick first, then the plugins) happens after the limits are released.

```bash
bash scripts/deploy-from-source.sh --src "$PWD" --ref develop \
  --low-resource --deploy-plugin control_plane
```

`--deploy-plugin` cannot be combined with `--no-install`. To build only
plugins, keep using `deploy-from-source.sh plugins ... KEY...`.
Cache cleanup is for the Unix Wick build and can make dependency
downloads slower on the next build.
The disk and memory guards still stop a build if there is not enough
headroom after cleanup. `--dry-run` previews cleanup without removing caches.

## Local build hooks (Unix)

For instance-specific tasks, pass executable local script paths using
`--before-build FILE` and `--after-build FILE`. Keep those scripts and
their server-specific paths outside the Wick source repository.

```bash
bash scripts/deploy-from-source.sh --ref develop --low-resource \
  --before-build /usr/local/bin/my-prebuild \
  --after-build /usr/local/bin/my-postbuild
```

For targeted plugin builds, the same Unix script and flags work with the
`plugins` command. Use `--dir` for a dedicated, disposable checkout and
`--branch` to select the repository branch. For example:

```bash
bash scripts/deploy-from-source.sh plugins --dir /path/to/disposable-checkout \
  --git https://github.com/yogasw/wick.git --branch develop --app wick-agent \
  --before-build /usr/local/bin/my-prebuild \
  --after-build /usr/local/bin/my-postbuild control_plane
```

For `plugins`, the before hook runs before checkout resolution or cloning;
the after hook runs after test/build/install and temporary `go.mod` restoration,
including ordinary failures. The operator's hook owns any checkout cleanup:
only remove a workspace you created for that run. `--low-resource` still applies
only to the core `wick` command.

Both flags are repeatable and run their respective hooks in argument order.
**Before build** (`--before-build`) runs after the deploy script starts,
before cache cleanup and resource checks (under the low-resource build
lock when enabled). It does not run before Wick records a Deploy from
Source job. If Wick cannot record the job, neither hook runs.

**After build** (`--after-build`) runs at the end of the deploy attempt,
including a refused or failed build, after temporary resources are released. They receive `WICK_BUILD_PHASE=after` and
`WICK_BUILD_EXIT_CODE` (the original status); before hooks receive
`WICK_BUILD_PHASE=before`. A failing before hook stops the build. Failing
after hooks are logged and return a failure when the build itself succeeded;
they never mask a failing build's original exit code. After hooks cannot
roll back an already-installed candidate. They are not guaranteed after
an uncatchable kill or when build processes remain active. A dry-run
prints the hooks but never executes them. If the source checkout does not exist,
a Wick dry run previews the clone and remaining stages, then stops without
cloning or trying to read the missing checkout. Source-dependent checks and
exact commands require an existing checkout.

Use absolute paths to trusted executable files, not shell command strings.
Hooks run with the deploy user's privileges. Only trusted administrators
should configure deploy profiles and hooks. The same arguments can be saved
in the Deploy from Source profile (use a JSON argument array for paths with
spaces). No hooks run by default.

## Your own app

For a project made with `wick init`, in its own repo:

::: code-group

```bash [Linux / macOS]
# fresh machine: Go + wick CLI, clone, build, install, plugins
curl -fsSL https://yogasw.github.io/wick/deploy-from-source.sh \
  | bash -s -- all --git https://github.com/org/myapp.git

# every update after that, from inside the checkout
cd ~/myapp && curl -fsSL https://yogasw.github.io/wick/deploy-from-source.sh | bash -s -- all
```

```powershell [Windows]
& ([scriptblock]::Create((iwr -useb https://yogasw.github.io/wick/deploy-from-source.ps1))) all -Git https://github.com/org/myapp.git

# every update after that, from inside the checkout
cd ~\myapp; & ([scriptblock]::Create((iwr -useb https://yogasw.github.io/wick/deploy-from-source.ps1))) all
```

:::

Private repo: set a token first. It is sent as a header, never written to `.git/config`:

::: code-group

```bash [Linux / macOS]
curl -fsSL https://yogasw.github.io/wick/deploy-from-source.sh \
  | TOKEN=ghp_xxx bash -s -- all --git https://github.com/org/myapp.git
```

```powershell [Windows]
$env:TOKEN = 'ghp_xxx'
& ([scriptblock]::Create((iwr -useb https://yogasw.github.io/wick/deploy-from-source.ps1))) all -Git https://github.com/org/myapp.git
```

:::

Add `--dry-run` (`-DryRun` on Windows) to print every step without changing anything.

| | Linux | macOS | Windows |
|---|---|---|---|
| Installs Git / Go / wick CLI | apt, dnf or apk · Go in `/usr/local/go` | Homebrew for Git · Go in `/usr/local/go` | winget for Git · Go in `%LOCALAPPDATA%\Programs\Go` (no admin) |
| First install | `.deb` (`dpkg -i`), else `/usr/local/bin/<app>` | `/usr/local/bin/<app>` | `%LOCALAPPDATA%\Programs\<app>\<app>.exe`, added to your PATH |
| Update | zero-downtime `reload` | zero-downtime `reload` | stop, swap the `.exe`, start (Windows has no socket handover) |

## Commands

| Command | What it does |
|---|---|
| `wick` (default) | Build and install wick itself from source at `--ref`, see [above](#install-wick-from-source). |
| `setup` | Installs git/curl/tar (apt, dnf or apk), Go into `/usr/local/go` when missing or older than `go.mod` needs, and the wick CLI at the version your app depends on. |
| `core` | `git pull`, bumps the patch `version:` in `wick.yml`, `wick upgrade -y` (latest wick release), `go test`, `wick build`, then installs the build (below). |
| `plugins` | Builds and installs every plugin under `plugins/{connector,tool,job,service}/<key>/` whose `VERSION` is newer than the installed one, or not installed yet. Name keys to force: `plugins my_tool other_tool`. |
| `all` | `setup`, `core`, `plugins`. |
| `status` | App version and `plugin list`. |

How `core` installs the build (Linux / macOS):

- **App already installed and running**: `<app> reload --binary bin/<app>-linux-<arch> --sudo -y --wait`.
  The new binary is checked (same wick app, arch, newer version), swapped in atomically, takes
  over the listening socket while the old process finishes its in-flight work, and is rolled
  back if it never starts serving. Graceful handover is on by default; a daemon started with
  `WICK_GRACEFUL_UPGRADE=0` (or an older build from before that default) refuses the reload and nothing changes. Rerun with
  `--restart` to stop, swap and start instead (a short downtime).
- **Not installed yet**: installs the `.deb` from `bin/` (Linux with dpkg) or copies the binary
  to `/usr/local/bin/<app>`. Start it with `<app> start`.

Plugins are hot-loaded by the running app; the script waits until `plugin list` shows the new
version. A plugin is never downgraded, so one installed from another source with a higher
version is left alone.

## Flags

| Flag | Default | |
|---|---|---|
| `--ref REF` | `master` | wick: branch or tag to build |
| `--src DIR` | `~/wick-src` | wick: source checkout |
| `--dir DIR` | current dir if it has `wick.yml`, else `~/<repo name>` | app checkout |
| `--git URL` | | clone into `--dir` when it is not there yet (https recommended) |
| `--branch NAME` | repo default | branch to clone / pull |
| `--app NAME` | `name:` in `wick.yml` | installed binary name |
| `--wick DIR` | | build against a local wick checkout (temporary `go.mod` replace, always restored) |
| `--no-upgrade` | | keep the wick version in `go.mod` |
| `--no-pull` / `--no-bump` / `--no-test` | | skip that step |
| `--all-plugins` | | rebuild every plugin |
| `--bump-plugins` | | bump each built plugin's `VERSION` patch first |
| `--restart` | | force stop / swap / start even when a zero-downtime `reload` is possible |
| `--no-install` | | build only, leave the result in `bin/` |
| `--force` | | wick: rebuild even when the installed build is from the newest commit |
| `--dry-run` | | print, change nothing |

On Windows the same flags are PowerShell switches: `-Ref`, `-Src`, `-Dir`, `-Git`, `-Branch`, `-App`, `-Wick`,
`-NoUpgrade`, `-NoPull`, `-NoBump`, `-NoTest`, `-AllPlugins`, `-BumpPlugins`, `-DryRun`.

## Build by hand

What the script runs, if you prefer the steps yourself:

```bash
# 1. toolchain
curl -fsSL -o go.tgz https://go.dev/dl/go1.26.0.linux-amd64.tar.gz   # the version in go.mod
sudo rm -rf /usr/local/go && sudo tar -C /usr/local -xzf go.tgz
export PATH=/usr/local/go/bin:$HOME/go/bin:$PATH
go install github.com/yogasw/wick@v1.22.0                          # the wick CLI

# 2. app
git clone https://github.com/org/myapp.git && cd myapp
wick upgrade -y                     # latest wick release into go.mod
wick build --target linux/amd64     # bin/myapp-linux-amd64 + bin/myapp-<ver>-linux-amd64.deb

# 3. install: first time / every update after that
sudo dpkg -i bin/myapp-*-linux-amd64.deb && myapp start
myapp reload --binary bin/myapp-linux-amd64 --sudo -y --wait

# 4. a plugin
cd plugins && GOWORK=off wick plugin build --kind tool my_tool --target linux/amd64
myapp plugin install bin/my_tool-0.1.0-linux-amd64.zip
```

Bump `version:` in `wick.yml` before every update: `reload` refuses a build that is not newer
than the running one. `GOWORK=off` matters when the repo has a `go.work`; without it the plugin
build fails with "-mod may only be set to readonly or vendor".

## Shared build hosts

If the machine has a `buildq` command on `PATH` (a host-wide build queue), tests and builds
run through it, one heavy job at a time; otherwise they run at low priority (`nice`).

### Optional service deployment hooks

Set `WICK_RUN_SERVICE_DEPLOY_HOOKS=1` with `--deploy-plugin` to run a selected service’s `deploy-hook.sh` after installation. Hooks are opt-in, run outside low-resource build limits, and are only printed in dry-run mode. Services without a hook are skipped. Hooks may perform external deployment; review the source before enabling them.

```bash
WICK_RUN_SERVICE_DEPLOY_HOOKS=1 bash scripts/deploy-from-source.sh --deploy-plugin demo
```
