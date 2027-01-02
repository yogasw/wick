#!/usr/bin/env bash
# deploy-from-source.sh — build wick (the wick-agent app) or your own wick app from source
# on Linux or macOS, install it, and hot-reload it with no downtime after that. Installs
# what the build needs (git, Go, the wick CLI) when missing. Windows: deploy-from-source.ps1.
#
#   # wick itself, from branch master (install the first time, update after that)
#   curl -fsSL https://raw.githubusercontent.com/yogasw/wick/master/scripts/deploy-from-source.sh | bash
#   # … another branch or tag
#   curl -fsSL https://raw.githubusercontent.com/yogasw/wick/master/scripts/deploy-from-source.sh | bash -s -- --ref develop
#   # your own wick app + its plugins
#   curl -fsSL https://raw.githubusercontent.com/yogasw/wick/master/scripts/deploy-from-source.sh \
#     | bash -s -- all --git https://github.com/org/myapp.git
#
# See https://yogasw.github.io/wick/guide/deploy-from-source for the full guide.
set -euo pipefail
# Gate tokens are never GitHub tokens or build arguments. Refuse a misplaced
# token without including its value in usage, logs or build hook arguments.
case "${TOKEN:-}" in wickpair1.*) echo "Enter the Gate pairing token only in Wick, not as a GitHub token." >&2; exit 2;; esac
for _argument in "$@"; do
  case "$_argument" in *wickpair1.*) echo "Enter the Gate pairing token only in Wick, not as a build argument." >&2; exit 2;; esac
done
unset _argument

readonly BUILD_MIN_RAM_MIB=1850 BUILD_MIN_DISK_MIB=1536
# With --swap-mib the swap carries part of the build; RAM need drops by the
# swap size but never below this floor (host 400 MiB + build cap 850 MiB).
readonly BUILD_MIN_RAM_WITH_SWAP_MIB=1250
# plugins --low-resource: no frontend, one small module graph and a sparse checkout.
readonly PLUGIN_MIN_DISK_MIB=1024 PLUGIN_STOP_DISK_MIB=384
readonly BUILD_WAIT_SECONDS=120 BUILD_SAMPLE_SECONDS=5

usage() { cat <<'EOF'
Usage: deploy-from-source.sh [command] [flags] [plugin-key...]

  deploy-from-source.sh [--low-resource] [--deploy-plugin KEY[,KEY...]] [flags]
      wick, then the listed plugins from the same source checkout, in one run
  deploy-from-source.sh plugins [--low-resource] [flags] KEY...
      only plugins, from an app checkout (--dir / --git)

Commands
  wick      (default) build wick itself from source at --ref: the wick CLI and the
            wick-agent app (scaffolded once in ~/wick-agent, built against the source),
            installed the first time, zero-downtime reload after that
  setup     install git, Go (the version the app's go.mod asks for) and the wick CLI
  core      build the app binary and swap it in: zero-downtime reload when the app is
            running, a fresh .deb install when it is not installed yet
  plugins   build + install plugins under plugins/{connector,tool,job,service}/<key>
            (default: only those whose VERSION is newer than the installed one, or new)
  all       setup, core, then plugins
  status    app version and installed plugins

Flags
  --ref REF        wick: branch or tag to build (default: master)
  --src DIR        wick: source checkout (default: ~/wick-src). Run as ./scripts/deploy-from-source.sh
                   inside a wick checkout, or --src a checkout that is on a branch, with no --ref:
                   that checkout on its current branch, pulled first when that is safe
  --dir DIR        app checkout (default: current dir if it has wick.yml, else ~/<repo name>;
                   wick: ~/wick-agent)
  --git URL        clone this repo into --dir when it is not there yet (https recommended;
                   private GitHub repo: set TOKEN=ghp_... in the environment)
  --branch NAME    branch to clone / pull (default: the repo's default branch)
  --app NAME       installed binary name (default: name: in wick.yml)
  --wick DIR       build against a local wick checkout (temporary go.mod replace, always restored)
  --no-upgrade     keep the wick version in go.mod (default: `wick upgrade -y` to the latest release)
  --no-pull        do not git pull. wick: build --src exactly as it is — no fetch, no
                   checkout, local edits kept (you pick the commit by hand)
  --no-bump        keep wick.yml's version (default: bump the patch so reload accepts the build)
  --no-test        skip go test before building
  --all-plugins    rebuild every plugin, not only the newer ones
  --bump-plugins   bump each built plugin's VERSION patch first
  --restart        update with stop / swap / start even when a zero-downtime reload is
                   possible (picked automatically when the daemon cannot reload)
  --no-install     build only: leave the result in bin/ and install nothing
  --with-service KEY  wick: build/install this missing service from the same checkout on Linux
  --deploy-plugin KEY[,KEY...]
                   wick: after wick is built and installed, build + install these plugins
                   (plugins/{connector,tool,job,service}/KEY) from the same wick source
                   checkout, whatever their VERSION; repeatable. With --low-resource both
                   run in the same guarded build, wick first, then each plugin; every
                   install happens after the build limits are released
  --force          wick: rebuild even when the installed build is already from the newest commit
  --force-fe       rebuild every frontend workspace even when the FE source is unchanged
  --force-fe-deps  rerun npm ci even when package-lock.json and node_modules are unchanged
  --dry-run        print what would run, change nothing
  --low-resource   wick / plugins: use Linux cgroup v1 memory and disk guards; clean Go/npm
                   caches before the resource check and after a successful build;
                   remove verified installed binary duplicates and source-build installers
                   Existing Linux installs skip .deb packaging with a supported source ref.
                   Strip debug symbols from the Wick CLI and server with supported refs.
                   Release templ and npm caches before frontend bundling.
                   Host Go/npm cache cleanup precedes before-build hooks in this mode.
                   plugins: same guards with a lower disk minimum; a new --git clone is
                   shallow, blobless and sparse (root files, the selected plugin folders
                   and the root-module packages they import); an existing sparse --dir
                   checkout is reused and widened; go test/build run with GOFLAGS=-p=1;
                   plugins install outside the build limits; the build's Go caches are
                   temporary and removed afterwards. Name plugin keys for the smallest
                   checkout (without keys all of plugins/ is checked out to compare VERSION).
EOF
  printf '                   Wait up to %ss for two RAM samples >=%s MiB, %ss apart\n                   (with --swap-mib N: %s MiB minus N, at least %s MiB).\n' \
    "$BUILD_WAIT_SECONDS" "$BUILD_MIN_RAM_MIB" "$BUILD_SAMPLE_SECONDS" "$BUILD_MIN_RAM_MIB" "$BUILD_MIN_RAM_WITH_SWAP_MIB"
  cat <<'EOF'
  --swap-mib N     with --low-resource, allocate N MiB of optional temporary swap
  --clean-caches-before  wick: clear Go build/module and npm caches before checking
                         build resources (automatic with --low-resource; no app data or backups)
  --clean-caches         clear Go build/module and npm caches after a successful build
                         (default: keep caches, except in --low-resource mode)
  --before-build FILE    wick/plugins: run a trusted local executable before checks or cloning
  --after-build FILE     wick/plugins: run a trusted local executable when the build/deploy ends
                         (including failure; repeatable, no shell evaluation)
EOF
}

# Kept for the restart after a pull replaced this script (see wick_self).
ORIG_ARGS=("$@"); SELF="$(readlink -f "${BASH_SOURCE[0]:-}" 2>/dev/null || true)"
SELF_SUM="$( [ -f "$SELF" ] && cksum <"$SELF" || true)"
CMD=wick; case "${1:-}" in ""|-*) ;; *) CMD=$1; shift ;; esac
DIR=""; GIT_URL=""; BRANCH=""; APP=""; WICK_DIR=""; REF=master; SRC="$HOME/wick-src"; FORCE=""; BUILT_SHA=""; RELOAD_FORCE=""
UPGRADE=1; PULL=1; BUMP=1; TEST=1; ALL_PLUGINS=0; BUMP_PLUGINS=0; DRY=0; RESTART=0; NOINSTALL=0
CLEAN_CACHES=0; CLEAN_CACHES_BEFORE=0; LOW_RESOURCE=0; SWAP_MIB=0
BEFORE_BUILD_HOOKS=(); AFTER_BUILD_HOOKS=()
BUILD_SUCCEEDED=0; WITH_SERVICE=""
FORCE_FE=0; FORCE_FE_DEPS=0; KEYS=(); SRC_SET=0; REF_SET=0; LOCAL=0; DEPLOY_PLUGINS=()
while [ $# -gt 0 ]; do
  case "$1" in
    --dir) DIR="$2"; shift 2 ;;
    --ref) REF="$2"; REF_SET=1; shift 2 ;;
    --src) SRC="$2"; SRC_SET=1; shift 2 ;;
    --git) GIT_URL="$2"; shift 2 ;;
    --branch) BRANCH="$2"; shift 2 ;;
    --app) APP="$2"; shift 2 ;;
    --wick) WICK_DIR="$(cd "$2" && pwd)"; shift 2 ;;
    --restart) RESTART=1; shift ;;
    --no-install) NOINSTALL=1; shift ;;
    --with-service)
      [[ -z "$WITH_SERVICE" && ${2:-} =~ ^[a-z0-9_][a-z0-9_-]{0,63}$ && ${2:-} != *- ]] ||
        { echo "supply one valid service key" >&2; exit 2; }
      WITH_SERVICE="$2"; shift 2 ;;
    --deploy-plugin)
      [[ -n ${2:-} && $2 != -* ]] || { echo "--deploy-plugin needs KEY[,KEY...]" >&2; exit 2; }
      IFS=, read -r -a _keys <<<"$2"
      for _key in "${_keys[@]}"; do
        [[ $_key =~ ^[A-Za-z0-9_][A-Za-z0-9_-]{0,63}$ ]] ||
          { echo "--deploy-plugin: invalid plugin key '$_key' (letters, digits, _ and -)" >&2; exit 2; }
        [[ " ${DEPLOY_PLUGINS[*]} " == *" $_key "* ]] || DEPLOY_PLUGINS+=("$_key")
      done
      unset _keys _key; shift 2 ;;
    --force) FORCE=1; shift ;;
    --force-fe) FORCE_FE=1; shift ;;
    --force-fe-deps) FORCE_FE_DEPS=1; shift ;;
    --no-upgrade) UPGRADE=0; shift ;;
    --no-pull) PULL=0; shift ;;
    --no-bump) BUMP=0; shift ;;
    --no-test) TEST=0; shift ;;
    --all-plugins) ALL_PLUGINS=1; shift ;;
    --bump-plugins) BUMP_PLUGINS=1; shift ;;
    --dry-run) DRY=1; shift ;;
    --low-resource) LOW_RESOURCE=1; shift ;;
    --swap-mib)
      [[ ${2:-} =~ ^(0|[1-9][0-9]{0,3})$ ]] || { echo "invalid --swap-mib" >&2; exit 2; }
      SWAP_MIB=$2; shift 2 ;;
    --before-build|--after-build)
      [[ ${2:-} = /* && -f "$2" && -x "$2" ]] || {
        echo "$1 requires an absolute executable file path" >&2
        exit 2
      }
      if [[ $1 == --before-build ]]; then BEFORE_BUILD_HOOKS+=("$2")
      else AFTER_BUILD_HOOKS+=("$2"); fi
      shift 2 ;;
    --clean-caches-before) CLEAN_CACHES_BEFORE=1; shift ;;
    --clean-caches) CLEAN_CACHES=1; shift ;;
    -h|--help) usage; exit 0 ;;
    -*) echo "unknown flag: $1" >&2; usage >&2; exit 2 ;;
    *) KEYS+=("$1"); shift ;;
  esac
done

# Run from a wick checkout (./scripts/deploy-from-source.sh) with no --src / --ref: build
# that checkout, on whatever branch it has checked out. It is pulled first when that is safe
# (see local_pull); otherwise, or with --no-pull, it is built as it is. Piped from curl
# there is no script file, so the defaults above stay.
# --src DIR with no --ref means the same for that checkout: a script fetched
# from a URL (the deploy connector) can still build the operator's checkout.
here=""
if [ "$CMD" = wick ] && [ "$REF_SET" = 0 ]; then
  if [ "$SRC_SET" = 1 ]; then
    # Only a checkout on a branch: a detached build dir (~/wick-src after an
    # earlier run) keeps the old meaning, fetch --ref (master) into it.
    here="$(cd "$SRC" 2>/dev/null && pwd || true)"
    git -C "$here" symbolic-ref -q HEAD >/dev/null 2>&1 || here=""
  elif [ -f "${BASH_SOURCE[0]:-}" ]; then
    here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." 2>/dev/null && pwd || true)"
  fi
fi
if [ -n "$here" ]; then
  if [ -e "$here/.git" ] && grep -qx 'module github.com/yogasw/wick' "$here/go.mod" 2>/dev/null; then
    SRC="$here"; LOCAL=1
    REF="$(git -C "$here" rev-parse --abbrev-ref HEAD 2>/dev/null || echo HEAD)"
  fi
fi

say() { printf '\n== %s\n' "$*"; }
die() { printf '!! %s\n' "$*" >&2; exit 1; }
run() { printf '   $ %s\n' "$*"; [ "$DRY" = 1 ] || "$@"; }
if [ "$CMD" != wick ] && [ "$CMD" != plugins ] && [[ -n "${BEFORE_BUILD_HOOKS[0]:-}${AFTER_BUILD_HOOKS[0]:-}" ]]; then
  die "build hooks support only the wick and plugins commands"
fi
if [ "$CLEAN_CACHES_BEFORE" = 1 ] && [ "$CMD" != wick ]; then
  die "--clean-caches-before supports the wick build only"
fi
if [ -n "$WITH_SERVICE" ]; then
  [ "$CMD" = wick ] || die "optional service handoff is available for the wick command only"
  [ "${#KEYS[@]}" = 0 ] || die "optional service handoff does not accept positional arguments"
  [ "$LOW_RESOURCE" = 0 ] || die "optional service handoff cannot use --low-resource; build Wick first, then use the separate plugins command"
  [ "$NOINSTALL" = 0 ] || die "optional service handoff requires installation"
  [[ "$(uname -s)" = Linux && -z "${TERMUX_VERSION:-}" && "${PREFIX:-}" != *com.termux* ]] || die "optional service handoff is not verified on this platform"
fi
if [ ${#DEPLOY_PLUGINS[@]} -gt 0 ]; then
  [ "$CMD" = wick ] || die "--deploy-plugin is for the wick build; use: deploy-from-source.sh plugins KEY..."
  [ "$NOINSTALL" = 0 ] || die "--deploy-plugin installs the plugins into the new wick build; drop --no-install"
fi
if [ "$LOW_RESOURCE" = 1 ]; then
  case "$CMD" in
    wick) FORCE=1; CLEAN_CACHES_BEFORE=1; CLEAN_CACHES=1 ;;
    # Plugin builds use the supervisor's temporary Go caches, removed afterwards;
    # no FE build, so the host caches are left alone before the build.
    plugins) CLEAN_CACHES=1 ;;
    *) die "--low-resource supports the wick and plugins commands only" ;;
  esac
elif [ "$SWAP_MIB" != 0 ]; then
  die "--swap-mib requires --low-resource"
fi
# sudo only when not root and the machine has it: Termux and many containers have none, and
# a `sudo` that is not there fails a step that never needed it.
SUDO=""; [ "$(id -u)" = 0 ] || ! command -v sudo >/dev/null 2>&1 || SUDO="sudo"
# priv TARGET: the sudo to use for replacing TARGET, empty when this user can write its
# directory (Termux $PREFIX/bin, ~/.local/bin). Without it every update of a user-owned
# install went through `sudo -n` and failed where sudo asks a password or does not exist.
priv() { [ -w "$(dirname "$1")" ] || echo "$SUDO"; }
# heavy runs a build/test through buildq when the host has one (a shared-host build
# queue), else at low priority.
limited_build_step() {
  local stage=$1 workspace name
  shift
  if [[ $stage == wick-cli ]]; then
    local deps="$SRC/fe/node_modules"
    if [[ -f "$deps/.wick-lock-sha" && ! -L "$deps" ]]; then
      du -sh "$deps"
      rm -rf -- "$deps"
      # Only remove nested workspace dependencies in a checkout we created.
      # Existing checkouts may contain operator-owned files or mounts.
      if [[ ${FRESH_WICK_CHECKOUT:-0} == 1 ]]; then
        find "$SRC/fe" -xdev -type d -name node_modules -prune \
          -exec rm -rf --one-file-system -- {} +
      fi
      echo "Released frontend dependencies after frontend preparation"
    fi
    # These caches belong solely to this limited build, not the host runtime.
    rm -rf --one-file-system -- "$NPM_CONFIG_CACHE" "$BUN_INSTALL_CACHE_DIR" "$NODE_COMPILE_CACHE"
  fi
  if [[ $stage != wick-fe-build ]]; then
    run nice -n 10 "$@" || return $?
    # Release temporary data as soon as each producer finishes. Keep the
    # installed generators, frontend dependencies and Go modules for later.
    case "$stage" in
      wick-templ) go clean -cache || echo "Could not clear templ compilation cache" >&2 ;;
      wick-fe-deps)
        if [[ -n ${work_dir:-} && $NPM_CONFIG_CACHE == "$work_dir/npm" ]]; then
          rm -rf --one-file-system -- "$NPM_CONFIG_CACHE"
        fi ;;
    esac
    return
  fi
  [[ $# -gt 5 && $1 == env && $2 == NODE_OPTIONS=* && $3 == npm && $4 == run && $5 == build ]] || exit 2
  shift 5
  for workspace in "$@"; do
    [[ $workspace == --workspace=* ]] || exit 2
    name=${workspace#--workspace=}
    echo "Building $name"
    npm run --if-present prebuild "$workspace"
    nice -n 10 env NODE_OPTIONS="--max-old-space-size=${WICK_LIMITED_NODE_MIB:?} --max-semi-space-size=4" \
      node --optimize-for-size --input-type=module - "$name" <<'JS'
import { createRequire } from 'node:module';
import { dirname, join, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

const root = resolve(process.argv[2]);
const require = createRequire(join(root, 'package.json'));
const vite = dirname(require.resolve('vite/package.json'));
process.chdir(root);
const { build } = await import(pathToFileURL(join(vite, 'dist/node/index.js')).href);
await build({
  build: {
    reportCompressedSize: false,
    minify: false,
    cssMinify: false,
    rollupOptions: { maxParallelFileOps: 8 },
  },
});
JS
    npm run --if-present postbuild "$workspace"
  done
}

heavy() { local label=$1; shift
  if [ "$LOW_RESOURCE" = 1 ] && [ "$DRY" = 0 ]; then limited_build_step "$label" "$@"; return; fi
  if command -v buildq >/dev/null 2>&1; then run buildq -n "$label" -m 2100M -- "$@"; else run nice -n 10 "$@"; fi; }

case "$(uname -m)" in x86_64|amd64) ARCH=amd64 ;; aarch64|arm64) ARCH=arm64 ;; *) die "unsupported arch $(uname -m)" ;; esac
case "$(uname -s)" in Linux) OS=linux ;; Darwin) OS=darwin ;; *) die "unsupported OS $(uname -s) — on Windows use deploy-from-source.ps1" ;; esac
TARGET="$OS/$ARCH"
sedi() { local f=${*: -1}; sed -i.bak "$@" && rm -f "$f.bak"; }   # sed -i on GNU and BSD (macOS)
export PATH="/usr/local/go/bin:/usr/local/node/bin:$HOME/go/bin:$PATH"

# git with TOKEN as a header, so the token never lands in .git/config or the process list.
git_auth() {
  if [ -n "${TOKEN:-}" ]; then
    git -c "http.extraHeader=Authorization: Basic $(printf 'x-access-token:%s' "$TOKEN" | base64 | tr -d '\n')" "$@"
  else git "$@"; fi
}

resolve_dir() {
  if [ -z "$DIR" ]; then
    if [ -f wick.yml ]; then DIR="$PWD"
    elif [ -n "$GIT_URL" ]; then DIR="$HOME/$(basename "${GIT_URL%.git}")"
    else die "no app here: run inside the app checkout, or pass --dir / --git"; fi
  fi
  if [ ! -d "$DIR/.git" ]; then
    [ -n "$GIT_URL" ] || die "$DIR is not a git checkout (pass --git URL to clone it)"
    say "clone $GIT_URL -> $DIR"
    if [ "$LOW_RESOURCE" = 1 ] && [ "$CMD" = plugins ]; then
      # Latest commit only, blobs on demand, root files only until plugins() picks
      # the folders it builds (sparse_plugin_checkout / sparse_plugin_deps).
      run git_auth clone --quiet --depth 1 --single-branch --no-tags --filter=blob:none --sparse \
        ${BRANCH:+--branch "$BRANCH"} "$GIT_URL" "$DIR"
    else
      run git_auth clone ${BRANCH:+--branch "$BRANCH"} "$GIT_URL" "$DIR"
    fi
    PULL=0
  fi
  [ "$DRY" = 1 ] && [ ! -d "$DIR" ] && return 0
  [ -f "$DIR/wick.yml" ] || die "$DIR has no wick.yml — not a wick app"
  [ -n "$APP" ] || APP="$(awk '/^name:/{print $2; exit}' "$DIR/wick.yml")"
  [ -n "$APP" ] || die "no name: in $DIR/wick.yml (pass --app)"
}

pull() {
  [ "$PULL" = 1 ] || return 0
  say "git pull"
  if [ -n "$BRANCH" ]; then run git_auth -C "$DIR" pull --ff-only origin "$BRANCH"; else run git_auth -C "$DIR" pull --ff-only; fi
  PULL=0
}

# ---------------------------------------------------------------- setup
need_pkgs() { # install missing OS packages (apt/dnf/apk, brew on macOS)
  local miss=() p; for p in "$@"; do command -v "$p" >/dev/null 2>&1 || miss+=("$p"); done
  [ ${#miss[@]} -gt 0 ] || return 0
  say "install ${miss[*]}"
  if [ "$OS" = darwin ]; then
    command -v brew >/dev/null || die "install ${miss[*]} (or Homebrew: https://brew.sh) first"
    run brew install "${miss[@]}"
  elif command -v apt-get >/dev/null; then run $SUDO apt-get update -qq; run $SUDO apt-get install -y -qq "${miss[@]}"
  elif command -v dnf >/dev/null; then run $SUDO dnf install -y "${miss[@]}"
  elif command -v apk >/dev/null; then run $SUDO apk add "${miss[@]}"
  else die "install ${miss[*]} by hand (no apt/dnf/apk)"; fi
}

go_wanted() { # GOMOD -> the Go version it asks for (toolchain wins), else the latest
  local v="" m=$1
  if [ -f "$m" ]; then
    v="$(awk '/^toolchain go/{sub("go","",$2); print $2; exit}' "$m")"
    [ -n "$v" ] || v="$(awk '/^go [0-9]/{print $2; exit}' "$m")"
  fi
  [ -n "$v" ] || v="$(curl -fsSL 'https://go.dev/VERSION?m=text' | head -1 | sed 's/^go//')"
  echo "$v"
}

ver_ge() { [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | head -1)" = "$2" ]; }   # ver_ge A B: A >= B

setup_go() { # GOMOD
  local want have=""; want="$(go_wanted "$1")"
  command -v go >/dev/null 2>&1 && have="$(GOTOOLCHAIN=local go env GOVERSION | sed 's/^go//')"
  # An existing Go is never replaced: other projects on the machine use it. Go 1.21+
  # fetches the toolchain a go.mod asks for by itself (GOTOOLCHAIN=auto), so an older
  # one only needs that switch left on. Install only when there is no Go, or one too
  # old to auto-switch.
  if [ -n "$have" ] && ! ver_ge "$have" "$want" && ver_ge "$have" 1.21; then
    echo "   Go $have, go.mod asks $want: Go downloads that toolchain itself (GOTOOLCHAIN=auto)"
    [ "$(go env GOTOOLCHAIN)" != local ] || export GOTOOLCHAIN=auto
  elif [ -z "$have" ] || ! ver_ge "$have" "$want"; then
    [ -z "$have" ] || [ -n "${FORCE_GO:-}" ] || die "Go $have is too old to auto-switch (< 1.21) and is not replaced on its own. Upgrade it, or rerun with FORCE_GO=1 to replace /usr/local/go with Go $want."
    say "install Go $want (have: ${have:-none}) -> /usr/local/go"
    local tgz="go$want.$OS-$ARCH.tar.gz" tmp; tmp="$(mktemp -d)"
    run curl -fsSL -o "$tmp/$tgz" "https://go.dev/dl/$tgz"
    run $SUDO rm -rf /usr/local/go
    run $SUDO tar -C /usr/local -xzf "$tmp/$tgz"
    rm -rf "$tmp"
    grep -qs '/usr/local/go/bin' "$HOME/.profile" || [ "$DRY" = 1 ] || \
      echo 'export PATH="/usr/local/go/bin:$HOME/go/bin:$PATH"' >>"$HOME/.profile"
  else
    echo "   Go $have ok (need $want)"
  fi
  # go install puts tools (wick, templ from `wick setup`) in GOPATH/bin: it must be on PATH
  # for the rest of this run, or `wick build` fails on "templ: executable file not found".
  command -v go >/dev/null 2>&1 && export PATH="${GOBIN:+$GOBIN:}$(go env GOPATH)/bin:$PATH"
}

setup() {
  need_pkgs git curl tar
  setup_go "$DIR/go.mod"
  if ! command -v wick >/dev/null 2>&1; then
    # the CLI version the app already depends on, so `wick build` matches the module
    local wv=""; [ -f "$DIR/go.mod" ] && wv="$(awk '$1=="github.com/yogasw/wick"{print $2; exit}' "$DIR/go.mod")"
    say "install wick CLI ${wv:-latest}"
    run go install "github.com/yogasw/wick@${wv:-latest}"
  else
    echo "   wick CLI ok ($(command -v wick))"
  fi
}

# ---------------------------------------------------------------- core
GOMOD_SAVED=""
save_gomod()    { GOMOD_SAVED="$(mktemp -d)"; cp "$DIR/go.mod" "$DIR/go.sum" "$GOMOD_SAVED/" 2>/dev/null || true; }
restore_gomod() { [ -n "$GOMOD_SAVED" ] || return 0; cp "$GOMOD_SAVED"/go.* "$DIR/" 2>/dev/null || true; rm -rf "$GOMOD_SAVED"; GOMOD_SAVED=""; }
trap restore_gomod EXIT

point_at_wick() {
  if [ -n "$WICK_DIR" ]; then
    [ -f "$WICK_DIR/go.mod" ] || die "--wick $WICK_DIR is not a wick checkout"
    save_gomod; run go mod edit -replace "github.com/yogasw/wick=$WICK_DIR"
  elif grep -q '^replace github.com/yogasw/wick' go.mod; then
    die "go.mod has a replace for wick ($(grep '^replace github.com/yogasw/wick' go.mod)). Pass --wick DIR to build with it, or drop it: go mod edit -dropreplace github.com/yogasw/wick"
  elif [ "$UPGRADE" = 1 ]; then
    run wick upgrade -y
  fi
}

not_cloned() { # dry-run of a fresh server: nothing to build until the clone exists
  [ -d "$DIR" ] && return 1
  echo "   (dry-run: $DIR is not cloned yet, nothing more to show)"; }

core() {
  not_cloned && return 0
  cd "$DIR"; pull
  local cur new bin installed=0
  command -v "$APP" >/dev/null 2>&1 && installed=1
  cur="$(awk '/^version:/{print $2; exit}' wick.yml)"; [ -n "$cur" ] || die "no version: in wick.yml"
  # Never build a candidate older than the installed daemon. Wick correctly
  # blocks downgrades, but that left the UI stuck on an old pending swap.
  if [ "$installed" = 1 ]; then
    live_ver="$($APP version 2>/dev/null | grep -Eo '[0-9]+(\.[0-9]+){2}([.-][0-9A-Za-z.-]+)?' | head -1 || true)"
    if [ -n "$live_ver" ] && [ "$(printf '%s\n%s\n' "$cur" "$live_ver" | sort -V | tail -1)" != "$cur" ]; then
      cur="$live_ver"
      run sedi "s/^version:.*/version: $cur/" wick.yml
    fi
  fi
  if [ "$BUMP" = 1 ] && [ "$installed" = 1 ]; then
    new="$(echo "$cur" | awk -F. -v OFS=. '{$NF=$NF+1; print}')"
    say "version $cur -> $new"; run sedi "s/^version:.*/version: $new/" wick.yml
  fi
  say "wick source: ${WICK_DIR:-release (go.mod)}"; point_at_wick
  run rm -f bin/"$APP"-linux-* bin/"$APP"-darwin-*   # a stale build must never be the one installed
  [ "$TEST" = 1 ] && { say "test"; heavy "$APP-test" env GOFLAGS= go test -p 1 ./...; }
  say "build ($TARGET)"; heavy "$APP-build" wick build --target "$TARGET"
  if [ "$DRY" = 0 ]; then BUILD_SUCCEEDED=1; fi
  restore_gomod
  install_build "$installed"
}

# start_app: as a systemd user service when the machine has one — the packaged unit runs
# with WICK_GRACEFUL_UPGRADE=1, which is what makes every later update a zero-downtime
# reload, and it survives a reboot — else as a plain daemon (`<app> start`).
start_app() {
  # a unit that already exists (system-wide, or the user one from an earlier run) is reused
  if [ "$OS" = linux ] && systemctl cat "$APP.service" >/dev/null 2>&1; then
    say "restart system service $APP"; run $SUDO systemctl restart "$APP.service"
  elif [ "$OS" = linux ] && systemctl --user cat "$APP.service" >/dev/null 2>&1; then
    say "restart user service $APP"; run systemctl --user restart "$APP.service"
  elif [ "$OS" = linux ] && systemctl --user show-environment >/dev/null 2>&1; then
    say "start $APP as a systemd user service (boot start + zero-downtime updates)"
    # DISPLAY/WAYLAND_DISPLAY unset: with them `service install` picks the desktop autostart
    # entry (a tray app at login) instead of the systemd user unit a server needs.
    run env -u DISPLAY -u WAYLAND_DISPLAY "$APP" service install
    run systemctl --user restart "$APP.service"
  else
    # no DISPLAY: on a server with a desktop session `start` would launch the tray app
    say "start $APP (daemon)"
    # Graceful handover is on by default; passing it keeps that explicit for the plain daemon
    # (Termux has no systemd unit) while an operator's WICK_GRACEFUL_UPGRADE=0 still wins.
    run env -u DISPLAY -u WAYLAND_DISPLAY WICK_GRACEFUL_UPGRADE="${WICK_GRACEFUL_UPGRADE:-1}" "$APP" start || echo "   start failed — run '$APP all' to see it in the foreground"
  fi
}

# graceful: is the running daemon able to take a zero-downtime reload? Graceful handover is
# on by default; only a daemon started with WICK_GRACEFUL_UPGRADE=0/false/no/off refuses it.
# Prints running/graceful/stopped.
daemon_mode() {
  local pid env pidfile="$HOME/.$APP/run.pid"
  pid="$(pgrep -x "$APP" 2>/dev/null | head -1 || true)"
  # Termux / Android: pgrep can miss the daemon (no procps, or a process name it does not
  # match), which turned every update into "not running" + a second `start` next to the
  # live daemon. The pid file `<app> start` writes is the fallback.
  if [ -z "$pid" ] && [ -r "$pidfile" ]; then
    pid="$(tr -dc '0-9' <"$pidfile")"
    [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null || pid=""
  fi
  [ -n "$pid" ] || { echo stopped; return; }
  env="$(tr '\0' '\n' <"/proc/$pid/environ" 2>/dev/null || $SUDO tr '\0' '\n' <"/proc/$pid/environ" 2>/dev/null || true)"
  if printf '%s\n' "$env" | grep -qiE '^WICK_GRACEFUL_UPGRADE=(0|false|no|off)$'; then echo running; else echo graceful; fi
}

# done_note: what to do once wick-agent is up — the questions a first run leaves.
done_note() {
  # Informational only, so it must never fail the run: Termux's hostname has no -I and
  # exits 64 (argp usage error), which under `set -euo pipefail` ended a finished deploy.
  local ip; ip="$( { hostname -I 2>/dev/null || ip -4 -o addr show scope global 2>/dev/null | awk '{sub(/\/.*/,"",$4); print $4}'; } | awk 'NF{print $1; exit}' || true)"
  cat <<EOF

== done — $APP is installed${1:+ ($1)}
   open      http://${ip:-<this-host>}:9425   (first admin login: ~/.$APP/INITIAL_CREDENTIALS.txt)
   status    $APP status            logs: $APP status shows the daemon log tail
   stop/run  systemctl --user stop|start $APP   (or $APP stop|start without the service)
   update    run this same command again — it skips the build when nothing changed
   foreground  $APP all   (bare '$APP' is the desktop tray app, not the server)
   note      'wick' is the dev CLI (build/init); the server is '$APP'
EOF
}

# A service may ship its own deploy step for remote components
# (plugins/service/<key>/deploy-hook.sh). It runs from the same checkout, gets
# --dry-run in dry-run mode, and skips itself when its settings/credentials are absent.
service_deploy_hook() {
  local hook="$SRC/plugins/service/$WITH_SERVICE/deploy-hook.sh"
  [ -f "$hook" ] || return 0
  say "Service $WITH_SERVICE deploy hook"
  if [ "$DRY" = 1 ]; then bash "$hook" --dry-run || die "Service deploy hook failed"
  else bash "$hook" || die "Service deploy hook failed"; fi
}

# An opt-in, matching-source build for one missing service only.
source_service_handoff() {
  [ -n "$WITH_SERVICE" ] || return 0
  if [ "$DRY" = 1 ]; then
    echo "   (dry-run: build service only if absent; setup remains a separate operator action)"
    service_deploy_hook
    return 0
  fi
  local service_help service_list service_count service_ver service_zip
  service_list=$("$APP" plugin list </dev/null 2>/dev/null) || die "Cannot inspect installed plugin state"
  service_count=$(printf '%s\n' "$service_list" | awk -v key="$WITH_SERVICE" '$1==key && $2=="service" {n++} END {print n+0}')
  if [ "$service_count" = 0 ]; then
    [ -f "$SRC/plugins/service/$WITH_SERVICE/VERSION" ] || die "Selected source does not include the service"
    service_ver=$(tr -d '[:space:]' <"$SRC/plugins/service/$WITH_SERVICE/VERSION")
    [[ "$service_ver" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "Unexpected service plugin version"
    service_zip="$SRC/plugins/bin/$WITH_SERVICE-$service_ver-$OS-$ARCH.zip"
    say "Service $WITH_SERVICE from the same Wick checkout"
    setup_go "$SRC/go.mod"
    command -v wick >/dev/null 2>&1 || die "Missing wick build CLI; rebuild Wick with --force or install the matching CLI"
    (cd "$SRC/plugins" && heavy service-test env GOWORK=off GOFLAGS= go test "./service/$WITH_SERVICE/..." &&
      heavy service-build env CGO_ENABLED=0 GOWORK=off GOFLAGS= wick plugin build --kind service "$WITH_SERVICE" --target "$TARGET")
    [ -f "$service_zip" ] || die "Expected service bundle was not built"
    run "$APP" plugin install --expect-service "$WITH_SERVICE" "$service_zip"
    rm -f "$service_zip"
  fi
  service_deploy_hook
    printf '%s\n' "Review service $WITH_SERVICE in Wick Admin. Setup is a separate local operator action."
}

# mark_built records the source commit the installed binary was built from (wick mode),
# so a rerun on the same commit skips the build. Written once the binary is in place.
mark_built() {
  [ "$DRY" = 0 ] || return 0
  mkdir -p "$HOME/.$APP" || return 0
  [ -z "$BUILT_SHA" ] || echo "$BUILT_SHA" >"$HOME/.$APP/built-commit" || true
}

# install_build INSTALLED — put the build (cwd = the app) in place: a first install + start,
# else the zero-downtime reload when the daemon supports it, else stop / swap / start.
install_build() {
  # the build is named after wick.yml's name:, which --app (the installed command) may differ from
  local installed=$1 name bin mode target sudo
  name="$(awk '/^name:/{print $2; exit}' wick.yml 2>/dev/null)"; bin="bin/${name:-$APP}-$OS-$ARCH"
  [ "$DRY" = 1 ] || [ -f "$bin" ] || die "build produced no $bin"
  if [ "$NOINSTALL" = 1 ]; then say "built $PWD/$bin (--no-install: nothing installed)"; return 0; fi
  if [ "$installed" = 0 ]; then
    local deb; deb="$(ls -t bin/"${name:-$APP}"-*-linux-"$ARCH".deb 2>/dev/null | head -1 || true)"
    if [ "$OS" = linux ] && command -v dpkg >/dev/null && { [ -n "$deb" ] || [ "$DRY" = 1 ]; }; then
      say "first install (.deb)"; run $SUDO dpkg -i "${deb:-bin/$APP-<version>-linux-$ARCH.deb}"
    else
      say "first install (/usr/local/bin/$APP)"; run $SUDO install -m 755 "$bin" "/usr/local/bin/$APP"
    fi
    mark_built
    start_app
    echo "   web UI: http://<this-host>:9425 · first-boot admin login: ~/.$APP/INITIAL_CREDENTIALS.txt"
    echo "   update later: run this same command again   (the 'wick' command is the dev CLI, not the server)"
    return 0
  fi
  mode="$(daemon_mode)"; [ "$RESTART" = 1 ] && [ "$mode" != stopped ] && mode=running
  # The first numbered build after a date-stamped one is numerically older.
  # A handover successor refuses that even when the CLI is told --force, so
  # this one step goes through stop / swap / start instead.
  if [ "$RELOAD_FORCE" = 1 ] && [ "$mode" = graceful ]; then
    echo "   switching from a date-stamped build: stop / swap / start this once (a few seconds down)"
    mode=running
  fi
  target="$(command -v "$APP")"; sudo="$(priv "$target")"
  case "$mode" in
    graceful)
      if [ -d /data/data/com.termux/files/usr ]; then
        say "stage + Termux auto-detect handover"
        # The daemon owns the trigger: it waits for a stable binary and for
        # unresumable work to clear before it calls tableflip. Do not wait
        # here. The source-deploy RPC is itself active work, so --wait would
        # keep that gate closed until its own timeout.
        run "$PWD/$bin" reload --binary "$PWD/$bin" ${sudo:+--sudo} -y --stage || \
          die "could not stage the candidate for the admin auto-detect gate"
        INSTALL_DEFERRED=1
        echo "   candidate staged; the daemon will hand over after this deploy call returns"
      else
        say "swap + zero-downtime reload"
        # reload checks the candidate (wick module, app, arch, version direction), swaps it
        # in atomically, hands the socket over and rolls back if the successor never serves.
        # --sudo only when the install dir is not ours: root, Termux and ~/.local/bin swap
        # without it.
        run "$APP" reload --binary "$PWD/$bin" ${sudo:+--sudo} -y --wait || \
          die "reload refused or failed — the running binary is unchanged (reason above). A daemon from before graceful was on by default ignores reload: rerun with --restart once."
      fi
      mark_built
      ;;
    running)
      say "update with stop / swap / start (short downtime: $APP was started without graceful upgrade)"
      run "$APP" stop || true
      run $sudo install -m 755 "$PWD/$bin" "$target"; mark_built
      start_app
      ;;
    stopped)
      say "update $target ($APP is not running)"
      run $sudo install -m 755 "$PWD/$bin" "$target"; mark_built
      start_app
      ;;
  esac
  say "now running"
  # Version is informational; a transient daemon status/verification error
  # must not turn a completed build+install into exit 64. The next status
  # check/callback reports the actual runtime state.
  run "$APP" version || echo "   warning: version check failed; build/install completed"
}

# Low-resource installs do not need a second copy of the installed binary
# or old source-build installers. Verify the live executable rather than
# command -v: a launcher on PATH can point to an old or different binary.
cleanup_installed_build_artifacts() {
  [[ "$LOW_RESOURCE" == 1 && "$NOINSTALL" == 0 && "$DRY" == 0 && "$OS" == linux ]] || return 0
  [[ ${INSTALL_DEFERRED:-0} == 0 ]] || return 0
  local name version candidate pid live="" path package_version

  name=$(awk '/^name:/{print $2; exit}' wick.yml)
  name=${name:-$APP}
  version=$(awk '/^version:/{print $2; exit}' wick.yml)
  # Limit this operation to the Wick-generated source-build output names.
  [[ $name =~ ^[a-zA-Z0-9_-]+$ && $APP =~ ^[a-zA-Z0-9_-]+$ && $ARCH =~ ^[a-z0-9]+$ &&
     $version =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+-source-build$ ]] || return 0
  [[ -d bin && ! -L bin && -O bin ]] || return 0
  candidate="$(pwd -P)/bin/$name-$OS-$ARCH"
  [[ -f $candidate && ! -L $candidate && -O $candidate &&
     $(stat -c %h -- "$candidate") == 1 ]] || return 0

  # Only remove staging if a running app has the same bytes in a distinct
  # installed file. Refuse to remove in-place, symlinked or unverified builds.
  for pid in $(pgrep -x "$APP" 2>/dev/null || true); do
    path=$(readlink -f "/proc/$pid/exe" 2>/dev/null || true)
    [[ -n $path && -f $path && $path != "$(dirname "$candidate")/"* &&
       ! "$candidate" -ef "$path" ]] || continue
    if cmp -s -- "$candidate" "/proc/$pid/exe" && cmp -s -- "$candidate" "$path"; then
      live=$path
      break
    fi
  done
  if [[ -z $live ]]; then
    echo "   retaining build artifacts: installed executable not verified"
    return 0
  fi

  # Another process could be executing the build-directory binary itself.
  # Retain it rather than removing an in-use executable.
  for path in /proc/[0-9]*/exe; do
    if [[ "$candidate" -ef "$path" ]]; then
      echo "   retaining build artifacts: candidate executable is still in use"
      return 0
    fi
  done

  say "cleanup verified source-build artifacts"
  # Restrict deletions to regular, singly-linked files in this build's bin/.
  # dpkg-deb verifies the package identity; unknown or newer packages remain.
  if command -v dpkg-deb >/dev/null 2>&1; then
    for path in "$(dirname "$candidate")/$name"-*-source-build-linux-"$ARCH".deb; do
      [[ -f $path && ! -L $path && -O $path &&
         $(stat -c %h -- "$path") == 1 ]] || continue
      package_version=${path##*/}
      package_version=${package_version#"$name"-}
      package_version=${package_version%-linux-"$ARCH".deb}
      [[ $package_version =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+-source-build$ ]] || continue
      [[ $(printf '%s\n%s\n' "$version" "$package_version" | sort -V | tail -1) == "$version" ]] || continue
      [[ $(dpkg-deb -f "$path" Package 2>/dev/null) == "$name" &&
         $(dpkg-deb -f "$path" Version 2>/dev/null) == "$package_version" &&
         $(dpkg-deb -f "$path" Architecture 2>/dev/null) == "$ARCH" ]] || continue
      rm -f -- "$path" && echo "   removed installer: $path" || echo "   warning: could not remove $path" >&2
    done
  fi
  # A gate sidecar and other build tools may still be needed: leave them.
  rm -f -- "$candidate" && echo "   removed installed binary duplicate: $candidate" || echo "   warning: could not remove $candidate" >&2
  return 0
}

# ---------------------------------------------------------------- wick itself
setup_node() { # Node 20+ for the FE build (the release CI uses 20)
  local have=""; command -v node >/dev/null 2>&1 && have="$(node -v | sed 's/^v//')"
  if [ -n "$have" ] && ver_ge "$have" 20.0.0; then echo "   Node $have ok"; return 0; fi
  local na=x64; [ "$ARCH" = arm64 ] && na=arm64
  local tgz; tgz="$(curl -fsSL https://nodejs.org/dist/latest-v20.x/SHASUMS256.txt | grep -o "node-v[0-9.]*-$OS-$na\.tar\.gz" | head -1)"
  [ -n "$tgz" ] || die "could not resolve a Node 20 download for $OS-$na"
  say "install Node ${tgz%%-$OS*} (have: ${have:-none}) -> /usr/local/node"
  local tmp; tmp="$(mktemp -d)"
  run curl -fsSL -o "$tmp/$tgz" "https://nodejs.org/dist/latest-v20.x/$tgz"
  run $SUDO rm -rf /usr/local/node
  run $SUDO mkdir -p /usr/local/node
  run $SUDO tar -C /usr/local/node --strip-components=1 -xzf "$tmp/$tgz"
  rm -rf "$tmp"
  export PATH="/usr/local/node/bin:$PATH"
  grep -qs '/usr/local/node/bin' "$HOME/.profile" || [ "$DRY" = 1 ] || \
    echo 'export PATH="/usr/local/node/bin:$PATH"' >>"$HOME/.profile"
}

# prep_wick_source generates what master/develop do not carry in git and a release tag
# does (release.yml bundles them into the tag commit): templ's *_templ.go, and every
# Vite SPA under fe/ (embedded from internal/**/dist). Without it the build fails on
# "no required module provides package …/view".
prep_wick_source() {
  (
    cd "$SRC" 2>/dev/null || exit 0
    local tv; tv="$(GOWORK=off GOFLAGS= go list -m -f '{{.Version}}' github.com/a-h/templ 2>/dev/null || echo latest)"
    say "templ $tv: generate"
    run env GOWORK=off GOFLAGS= go install "github.com/a-h/templ/cmd/templ@$tv"
    heavy wick-templ templ generate ./...
    local fe_key lock_key fe_stamp lock_stamp
    fe_key="$(git rev-parse HEAD:fe 2>/dev/null || git rev-parse HEAD)"
    lock_key="$(git hash-object fe/package-lock.json)"
    fe_stamp="$SRC/.wick-fe-build-stamp"
    lock_stamp="$SRC/fe/node_modules/.wick-lock-sha"

    if [ "$FORCE_FE_DEPS" = 1 ] || [ ! -d fe/node_modules ] || [ "$(cat "$lock_stamp" 2>/dev/null || true)" != "$lock_key" ]; then
      say "FE dependencies (package-lock changed or --force-fe-deps)"
      (cd fe && heavy wick-fe-deps npm ci --no-audit --no-fund)
      [ "$DRY" = 1 ] || printf '%s\n' "$lock_key" >"$lock_stamp"
    else
      say "FE dependencies unchanged — reuse node_modules"
    fi

    # Termux does not provide /usr/bin/env. npm's Vite shim points at
    # /usr/bin/env node, so the workspace build reports "vite: not found"
    # even when node_modules is complete. Use Termux's actual node binary
    # as the interpreter; this is safe to repeat after npm ci or on reuse.
    if [ -f fe/node_modules/vite/bin/vite.js ] && [ -n "$(command -v node 2>/dev/null || true)" ] && [ ! -e /usr/bin/env ]; then
      local node_bin; node_bin="$(command -v node)"
      sed -i "1c#!$node_bin" fe/node_modules/vite/bin/vite.js
    fi

    # One stamp per workspace: only the SPAs whose source, or a workspace they depend on,
    # changed are built again. A build from the old single-stamp script seeds them all.
    local stamps="$SRC/.wick-fe-stamps" plan ws key todo=()
    plan="$(fe_build_plan "$lock_key")" || die "FE: cannot read the workspace graph under fe/"
    write_stamps() { [ "$DRY" = 1 ] && return; mkdir -p "$stamps"
      while read -r ws key; do [ -z "$ws" ] || printf '%s\n' "$key" >"$stamps/${ws//\//_}"; done <<<"$plan"; }
    if [ "$(cat "$fe_stamp" 2>/dev/null || true)" = "$fe_key" ]; then write_stamps; [ "$DRY" = 1 ] || rm -f "$fe_stamp"; fi
    while read -r ws key; do
      [ -n "$ws" ] || continue
      if [ "$FORCE_FE" = 1 ] || [ "$(cat "$stamps/${ws//\//_}" 2>/dev/null || true)" != "$key" ]; then todo+=("$ws"); fi
    done <<<"$plan"

    if [ ${#todo[@]} -gt 0 ]; then
      say "FE build: ${todo[*]} (source changed or --force-fe)"
      (cd fe && heavy wick-fe-build env NODE_OPTIONS=--max-old-space-size=2048 npm run build "${todo[@]/#/--workspace=}")
      write_stamps
    else
      say "FE unchanged — reuse existing dist output (--force-fe to rebuild)"
    fi
  )
}

# fe_build_plan LOCK_KEY prints "<dir> <key>" for every fe/ workspace with a build script.
# The key hashes the workspace folder, each workspace it depends on (package.json, followed
# transitively), the fe/ root files and the lockfile, so a change to a shared common/*
# package rebuilds exactly the SPAs that bundle it. Runs in $SRC.
fe_build_plan() {
  node - "$1" <<'JS'
const fs = require("fs"), path = require("path"), { execFileSync } = require("child_process");
const git = (...a) => execFileSync("git", a, { encoding: "utf8" }).trim();
const root = JSON.parse(fs.readFileSync("fe/package.json", "utf8"));
const dirs = [], groups = new Set();
for (const w of root.workspaces || []) {
  const [base, star] = w.split("/");
  groups.add(base);
  if (star !== "*") { dirs.push(w); continue; }
  for (const d of fs.readdirSync(path.join("fe", base)).sort()) dirs.push(base + "/" + d);
}
const pkgs = {}, byName = {};
for (const d of dirs) {
  const f = path.join("fe", d, "package.json");
  if (!fs.existsSync(f)) continue;
  const p = JSON.parse(fs.readFileSync(f, "utf8"));
  pkgs[d] = p; byName[p.name] = d;
}
const deps = (d) => Object.keys({ ...pkgs[d].dependencies, ...pkgs[d].devDependencies, ...pkgs[d].peerDependencies })
  .filter((n) => byName[n] && byName[n] !== d).map((n) => byName[n]);
const tree = (p) => { try { return git("rev-parse", "HEAD:" + p); } catch { return "none"; } };
const rootKey = git("ls-tree", "HEAD", "fe/").split("\n").filter((l) => !groups.has(l.split("\t")[1].slice(3))).join("\n");
for (const d of Object.keys(pkgs)) {
  if (!(pkgs[d].scripts || {}).build) continue;
  const seen = new Set([d]), stack = [d];
  while (stack.length) for (const n of deps(stack.pop())) if (!seen.has(n)) { seen.add(n); stack.push(n); }
  const parts = [rootKey, process.argv[2], ...[...seen].sort().map((s) => s + " " + tree("fe/" + s))];
  console.log(d, require("crypto").createHash("sha1").update(parts.join("\n")).digest("hex"));
}
JS
}

# wick-agent is what the release ships: `wick init wick-agent` from the wick CLI, built
# with `wick build`. From source the same app is scaffolded once and built against the
# checkout at --ref, so a branch with unreleased commits installs like a release.
# local_pull: fast-forward the checkout the script runs from to its upstream. It never fails
# the run and never touches local work: a dirty tree, a detached HEAD, no upstream, no
# network or a diverged branch all mean "build it as it is", said in one line.
local_pull() {
  local why=""
  # The FE build rewrites these committed build outputs (web/embed.go) in place,
  # so every build left the tree "dirty" and the next pull was skipped. They are
  # regenerated from source on every build, so the committed copy goes back first.
  git -C "$SRC" checkout -- web/public/css/app.css web/public/lib/wick-markdown.js 2>/dev/null || true
  if [ "$PULL" = 0 ]; then why="--no-pull"
  elif [ "$REF" = HEAD ]; then why="detached HEAD"
  elif [ -n "$(git -C "$SRC" status --porcelain --untracked-files=no 2>/dev/null)" ]; then
    # Untracked files (build stamps, notes) never block a fast-forward; only
    # edits to tracked files do. Name them, so the skip is not a mystery.
    why="local changes: $(git -C "$SRC" status --porcelain --untracked-files=no 2>/dev/null | awk '{print $NF}' | head -3 | paste -sd, -)"
  else
    # Pull the branch of the same name from origin: that is where the
    # checkout's commits come from. Not @{u}: a branch made from FETCH_HEAD has
    # none, and a hand-set one can point at another branch ("Already up to
    # date" while origin moved on). A local-only branch falls back to @{u}.
    local from=(origin "$REF")
    if ! git -C "$SRC" ls-remote --exit-code --heads origin "$REF" >/dev/null 2>&1; then
      if git -C "$SRC" rev-parse --abbrev-ref --symbolic-full-name '@{u}' >/dev/null 2>&1; then
        from=()
      else
        echo "   not pulled (origin has no branch $REF and none is set upstream) — building it as it is"
        return 0
      fi
    fi
    printf '   $ git -C %s pull --ff-only %s\n' "$SRC" "${from[*]:-}"
    [ "$DRY" = 1 ] && return 0
    local out; if out="$(git -C "$SRC" pull --ff-only --quiet "${from[@]}" 2>&1)"; then return 0; fi
    why="pull failed: $(printf '%s' "$out" | tail -1)"
  fi
  echo "   not pulled ($why) — building it as it is"
}

wick_self() {
  FRESH_WICK_CHECKOUT=0
  DIR="${DIR:-$HOME/wick-agent}"; APP="${APP:-$(basename "$DIR")}"
  need_pkgs git curl tar
  if [ "$LOCAL" = 1 ]; then
    say "wick source: this checkout $SRC ($REF)"
    local_pull
    # Run from inside this checkout, the pull may have just replaced this very
    # script. Bash goes on with the copy it already read, so the old deploy
    # logic would build the new source; start once more with the new script.
    if [ "$DRY" = 0 ] && [ -z "${WICK_DEPLOY_REEXEC:-}" ] && [ -n "$SELF_SUM" ] && \
       [ "$SELF" = "$(readlink -f "$SRC/scripts/deploy-from-source.sh" 2>/dev/null)" ] && \
       [ "$(cksum <"$SELF" 2>/dev/null)" != "$SELF_SUM" ]; then
      say "the pull updated this script — restarting with the new version"
      WICK_DEPLOY_REEXEC=1 exec bash "$SELF" "${ORIG_ARGS[@]}"
    fi
    echo "   building $(git -C "$SRC" log -1 --format='%h %s' 2>/dev/null)"
  elif [ "$PULL" = 0 ] && [ -e "$SRC/.git" ]; then
    # Locked by hand: whatever is checked out (and edited) in --src is what gets built.
    say "wick source $SRC as it is (--no-pull: no fetch, local changes kept)"
  elif [ -e "$SRC/.git" ]; then
    say "wick source $SRC -> $REF"
    run git -C "$SRC" fetch --quiet origin "$REF"
    if git -C "$SRC" show-ref --verify --quiet "refs/heads/$REF"; then
      # Keep local commits on the requested branch. Fast-forward only: never
      # replace a branch with FETCH_HEAD and silently discard local history.
      run git -C "$SRC" checkout --quiet "$REF"
      run git -C "$SRC" merge --ff-only --quiet FETCH_HEAD
    else
      run git -C "$SRC" checkout --quiet --detach FETCH_HEAD
    fi
  else
    say "clone wick ($REF) -> $SRC"
    if [ "$LOW_RESOURCE" = 1 ]; then
      run git clone --quiet --depth 1 --single-branch --no-tags --branch "$REF" https://github.com/yogasw/wick.git "$SRC"
    else
      run git clone --quiet --branch "$REF" https://github.com/yogasw/wick.git "$SRC"
    fi
    FRESH_WICK_CHECKOUT=1
    if [ "$DRY" = 1 ]; then
      echo "   (dry-run: source checkout is not available; nothing cloned)"
      echo "   planned: prepare toolchain and frontend, build Wick CLI and app"
      if [ "$NOINSTALL" = 0 ]; then
        echo "   planned: install/reload the resulting app"
      else
        echo "   planned: leave the result in bin/ (--no-install)"
      fi
      echo "   source-dependent checks and exact build commands require a real checkout"
      return 0
    fi
  fi
  # Same commit as the installed build: nothing to rebuild, only make sure it runs.
  local sha="" stamp="$HOME/.$APP/built-commit"   # next to the app's own data (~/.wick-agent)
  [ -e "$SRC/.git" ] && sha="$(git -C "$SRC" rev-parse HEAD 2>/dev/null || true)"
  # Uncommitted edits are not in the commit id: a dirty tree always rebuilds.
  [ -n "$sha" ] && [ -n "$(git -C "$SRC" status --porcelain --untracked-files=no 2>/dev/null)" ] && sha=""
  if [ -n "$sha" ] && [ -z "$FORCE" ] && command -v "$APP" >/dev/null 2>&1 && \
     [ "$(cat "$stamp" 2>/dev/null)" = "$sha" ]; then
    say "$APP is already built from ${sha:0:12} ($REF) — nothing to rebuild (--force to rebuild anyway)"
    case "$(daemon_mode)" in
      stopped) start_app ;;
      running) echo "   running without graceful upgrade: the next update restarts it once and moves it onto the service" ;;
      graceful) echo "   running (zero-downtime updates on)" ;;
    esac
    done_note "${sha:0:12}"
    return 0
  fi
  BUILT_SHA="$sha"
  setup_go "$SRC/go.mod"
  setup_node
  prep_wick_source
  say "wick CLI from source"
  # Termux's Go toolchain reports GOOS=android even though uname reports Linux.
  # The desktop tray dependency has no Android implementation, so a native
  # `go install .` must use Wick's headless stub there.  Keep GOFLAGS empty on
  # regular Linux/macOS so an inherited shell flag cannot change the build.
  local cli_goflags=""
  local -a cli_flags=()
  if [[ $LOW_RESOURCE == 1 ]]; then cli_flags+=("-ldflags=-s -w"); fi
  [ "$(go env GOOS)" = android ] && cli_goflags="-tags=headless"
  (cd "$SRC" 2>/dev/null || cd "$HOME"; heavy wick-cli env GOWORK=off GOFLAGS="$cli_goflags" go install "${cli_flags[@]}" .)
  local installed=0 base ver
  command -v "$APP" >/dev/null 2>&1 && installed=1
  if [ ! -f "$DIR/wick.yml" ]; then
    say "scaffold $DIR"
    run mkdir -p "$(dirname "$DIR")"
    if [ "$DRY" = 1 ]; then echo "   \$ (cd $(dirname "$DIR") && wick init $(basename "$DIR") --skip-setup)"
    else (cd "$(dirname "$DIR")" && run wick init "$(basename "$DIR")" --skip-setup); fi
  fi
  [ "$DRY" = 1 ] && [ ! -d "$DIR" ] && { echo "   (dry-run: $DIR is not scaffolded yet, nothing more to show)"; return 0; }
  cd "$DIR"
  run go mod edit -replace "github.com/yogasw/wick=$SRC"
  # Keep the scaffold's templ runtime aligned with the generator installed from
  # the Wick source checkout. A stale template/go.mod.tmpl otherwise lets templ
  # rewrite generated files and the later go generate fails in readonly mode.
  local templ_version
  templ_version="$(cd "$SRC" && GOWORK=off GOFLAGS= go list -m -f '{{.Version}}' github.com/a-h/templ)"
  run go mod edit -require "github.com/a-h/templ@$templ_version"
  # `wick init` may scaffold with an older template (currently Tailwind 3.4.0),
  # whose download URL is gone. Align the generated app config with the source
  # checkout before running `wick setup`, so the next deploy does not fail at
  # the missing tailwindcss binary.
  local tw_version
  tw_version="$(awk '/^[[:space:]]*TAILWIND_VERSION:/{print $2; exit}' "$SRC/wick.yml" 2>/dev/null || true)"
  if [ -n "$tw_version" ] && grep -q '^[[:space:]]*TAILWIND_VERSION:' wick.yml; then
    run sedi "s/^[[:space:]]*TAILWIND_VERSION:.*/  TAILWIND_VERSION: $tw_version/" wick.yml
  fi
  say "setup (tailwind, templ, go mod tidy)"; heavy "$APP-setup" env GOFLAGS= wick setup
  # Some wick CLI versions resolve Tailwind to an npm shim. The scaffold has no
  # package.json, so that shim cannot run on Termux. Replace it with the native
  # release binary used by the source checkout.
  local tw_asset=linux-x64
  [ "$ARCH" = arm64 ] && tw_asset=linux-arm64
  if [ "$DRY" = 0 ] && [ -f bin/tailwindcss ] && head -1 bin/tailwindcss 2>/dev/null | grep -q '^#!'; then
    say "replace Tailwind npm shim with native $TARGET binary"
    run curl -fsSL -o bin/tailwindcss "https://github.com/tailwindlabs/tailwindcss/releases/download/v${tw_version:-3.4.17}/tailwindcss-$tw_asset"
    run chmod +x bin/tailwindcss
  fi
  # setup may regenerate Go sources, so tidy once more after generation before
  # wick build invokes go generate with the module required to be clean.
  heavy "$APP-tidy" env GOFLAGS= go mod tidy
  # Version: preserve the source semver and add a build number. Do not bump
  # major/minor/patch on every local deploy; the fourth component makes the build
  # newer for reload comparisons without turning 1.x into 2.x.
  base="$(tr -d '[:space:]' <"$SRC/VERSION" 2>/dev/null || echo 0.0.0)"
  base="$(echo "${base#v}" | awk -F. -v OFS=. '{print $1,$2,$3}')"
  # Never generate a candidate older than the daemon that is currently running.
  # The command on PATH can be a stale launcher distinct from the binary serving
  # requests; on Linux, prefer the actual process executable when choosing the
  # next source-build number.
  local running_bin="" running_pid="" running_base="" cur_ver="" n=1
  running_bin="$(command -v "$APP" 2>/dev/null || true)"
  if [ "$OS" = linux ]; then
    running_pid="$(pgrep -x "$APP" 2>/dev/null | head -1 || true)"
    if [ -n "$running_pid" ]; then
      local proc_bin=""
      proc_bin="$(readlink -f "/proc/$running_pid/exe" 2>/dev/null || true)"
      [ -x "$proc_bin" ] && running_bin="$proc_bin"
    fi
  fi
  if [ -n "$running_bin" ]; then
    cur_ver="$("$running_bin" version 2>/dev/null | awk -v app="$APP" '$1 == app && $2 == "version" {print $3; exit}' || true)"
  fi
  running_base="$(printf '%s\n' "$cur_ver" | sed -nE 's/^([0-9]+\.[0-9]+\.[0-9]+).*/\1/p')"
  if [ -n "$running_base" ] && [ "$(printf '%s\n%s\n' "$base" "$running_base" | sort -V | tail -1)" = "$running_base" ]; then
    base="$running_base"
  fi
  # The fourth part counts local builds of that semver, marked as local:
  # 1.18.1.1-source-build, .2-source-build, … The running build says where to go
  # on: a local build of the same semver gets +1, anything else (a release, a
  # newer semver, the old date stamp) starts again at 1. reload compares only
  # the numbers before "-", so the mark changes nothing there.
  case "$cur_ver" in
    "$base".*-source-build)
      local cur_n="${cur_ver#"$base".}"; cur_n="${cur_n%-source-build}"
      case "$cur_n" in ''|*[!0-9]*) ;; *) n=$((cur_n + 1)) ;; esac ;;
    "$base".*)
      # A date-stamped build (1.18.1.20261108174539) is numerically above
      # 1.18.1.1: a one-time step down, installed with stop / swap / start.
      RELOAD_FORCE=1
      echo "   running $cur_ver predates build numbers: this update restarts once" ;;
  esac
  ver="${base}.${n}-source-build"
  say "version $ver"; run sedi "s/^version:.*/version: $ver/" wick.yml
  run rm -f bin/"$APP"-linux-* bin/"$APP"-darwin-*
  say "build ($TARGET)"
  local skip_deb=0
  if [[ $LOW_RESOURCE == 1 && $NOINSTALL == 0 && $installed == 1 && $OS == linux ]]; then
    skip_deb=1
  fi
  # Stamp the Wick source revision, not the scaffold's (usually absent) VCS.
  # A dirty checkout must not masquerade as an exact committed build.
  local build_commit="${BUILT_SHA:-dirty}" build_ref=""
  # Only claim a requested ref for detached builds that actually fetched it.
  [ "$PULL" = 1 ] && [ "$LOCAL" = 0 ] && build_ref="$REF"
  if [ "$(go env GOOS 2>/dev/null || true)" = android ]; then
    # Termux's cgo headers are for Android and fail when Wick cross-builds a
    # linux/arm64 binary. Wick has a pure-Go path, so disable cgo for this build.
    heavy "$APP-build" env WICK_DEPLOY_SKIP_DEB="$skip_deb" WICK_BUILD_SOURCE_DIR="$SRC" WICK_DEPLOY_STRIP="$LOW_RESOURCE" WICK_BUILD_REF="$build_ref" WICK_BUILD_COMMIT="$build_commit" CGO_ENABLED=0 GOFLAGS= wick build --target "$TARGET"
  else
    heavy "$APP-build" env WICK_DEPLOY_SKIP_DEB="$skip_deb" WICK_BUILD_SOURCE_DIR="$SRC" WICK_DEPLOY_STRIP="$LOW_RESOURCE" WICK_BUILD_REF="$build_ref" WICK_BUILD_COMMIT="$build_commit" GOFLAGS= wick build --target "$TARGET"
  fi
  if [ "$DRY" = 0 ]; then BUILD_SUCCEEDED=1; fi
  if [ -n "${LIMITED_INSTALL_RECORD:-}" ]; then
    # Hand off to the supervisor so a daemon reload is outside the build cgroup.
    printf '%s\0' "$PWD" "$APP" "$installed" "$RELOAD_FORCE" "$BUILT_SHA" > "$LIMITED_INSTALL_RECORD"
    return
  fi
  install_build "$installed"
  [ "$NOINSTALL" = 1 ] || done_note "${BUILT_SHA:0:12}"
}

# ---------------------------------------------------------------- plugins
plugin_dirs() { local d
  for d in "$DIR"/plugins/{connector,tool,job,service}/*/; do
    [ -f "$d/VERSION" ] || continue; case "$d" in */_template/) continue ;; esac
    echo "$(basename "$(dirname "$d")")/$(basename "$d")"
  done; }
# KEY KIND -> installed version. A connector and a tool may share a key. No early awk
# exit: under pipefail the writer's SIGPIPE would abort the script.
installed_version() { "$APP" plugin list 2>/dev/null | awk -v k="$1" -v t="$2" '$1==k && $2==t && !f {print $3; f=1}' || true; }
newer() { [ "$1" != "$2" ] && [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | tail -1)" = "$1" ]; }

# sparse_cone: is the checkout in cwd a cone-mode sparse checkout (the low-resource
# plugins clone, or one reused through --dir)? Full checkouts are never narrowed.
sparse_cone() {
  [ "$(git config --bool core.sparseCheckout 2>/dev/null || true)" = true ] &&
    [ "$(git config --bool core.sparseCheckoutCone 2>/dev/null || true)" = true ]
}

# sparse_plugin_checkout: add the plugin folders this run may build (cone mode also
# brings plugins/go.mod and go.sum), plus pkg/ which every plugin imports.
sparse_plugin_checkout() {
  sparse_cone || return 0
  local dirs=() key kind
  if git cat-file -e HEAD:pkg 2>/dev/null; then dirs+=(pkg); fi
  if [ ${#KEYS[@]} -gt 0 ]; then
    for key in "${KEYS[@]}"; do
      [[ $key =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ && $key != *..* ]] || continue
      for kind in connector tool job service; do
        if git cat-file -e "HEAD:plugins/$kind/$key" 2>/dev/null; then dirs+=("plugins/$kind/$key"); fi
      done
    done
  else
    dirs+=(plugins)   # every VERSION is compared: the whole plugins/ folder
  fi
  say "sparse checkout: ${dirs[*]:-root files only}"
  [ ${#dirs[@]} -eq 0 ] || git_auth sparse-checkout add "${dirs[@]}"
}

# sparse_plugin_deps MODDIR PATTERN...: add the root-module packages the selected
# plugins import, directly or not (their tests too unless --no-test), until go list
# finds none missing. A package that is present but broken is left to the build.
sparse_plugin_deps() {
  sparse_cone || return 0
  local moddir=$1 root round missing pkg dir lt=() added=(); shift
  root="$(awk '/^module /{print $2; exit}' go.mod 2>/dev/null)"
  [ -n "$root" ] || return 0
  if [ "$TEST" = 1 ]; then lt=(-test); fi
  for round in $(seq 1 20); do
    missing="$( (cd "$moddir" && GOWORK=off GOFLAGS= go list -e -deps "${lt[@]}" \
      -f '{{if .Error}}{{.ImportPath}}{{end}}' "$@" 2>/dev/null) | sed 's/ .*//' | sort -u || true)"
    added=()
    while read -r pkg; do
      case "$pkg" in "$root"/*) dir=${pkg#"$root"/} ;; *) continue ;; esac
      [[ $dir =~ ^[A-Za-z0-9_][A-Za-z0-9_./-]*$ && $dir != *..* ]] || continue
      [ ! -d "$dir" ] || continue
      git cat-file -e "HEAD:$dir" 2>/dev/null || continue
      added+=("$dir")
    done <<<"$missing"
    [ ${#added[@]} -gt 0 ] || return 0
    echo "   sparse checkout (imports, round $round): + ${added[*]}"
    git_auth sparse-checkout add "${added[@]}"
  done
  die "sparse checkout: root-module imports still missing after 20 rounds"
}

# install_plugin_zip APP KIND KEY VER ZIP: install one built plugin and confirm that
# the running app lists the new version.
install_plugin_zip() {
  local APP=$1 kind=$2 key=$3 ver=$4 zip=$5
  run "$APP" plugin install "$zip"
  if [ "$DRY" = 0 ]; then # the running app hot-loads it; confirm by version
    for _ in $(seq 1 15); do [ "$(installed_version "$key" "$kind")" = "$ver" ] && break; sleep 2; done
    [ "$(installed_version "$key" "$kind")" = "$ver" ] || die "$key installed but plugin list does not show $ver"
    echo "   ok $kind/$key $ver"; rm -f "$zip"
  fi
}

plugins() {
  not_cloned && return 0
  cd "$DIR"; pull
  if [ "$LOW_RESOURCE" = 1 ] && [ "$DRY" = 0 ]; then sparse_plugin_checkout; fi
  # A guarded build installs after the build limits are released (and, with
  # --deploy-plugin, after the new wick build itself).
  command -v "$APP" >/dev/null 2>&1 || [ "$DRY" = 1 ] || [ -n "${LIMITED_PLUGIN_RECORD:-}" ] ||
    die "$APP is not installed — run core first"
  local todo=() kk kind key ver have zip plugin_goflags=""
  for kk in $(plugin_dirs); do
    kind=${kk%/*}; key=${kk#*/}
    if [ ${#KEYS[@]} -gt 0 ]; then [[ " ${KEYS[*]} " == *" $key "* ]] || continue
    elif [ "$ALL_PLUGINS" = 0 ]; then
      ver="$(tr -d '[:space:]' <"plugins/$kind/$key/VERSION")"; have="$(installed_version "$key" "$kind")"
      # never downgrade a plugin installed from another source
      [ -z "$have" ] || newer "$ver" "$have" || continue
    fi
    todo+=("$kk")
  done
  [ ${#todo[@]} -gt 0 ] || { say "plugins: nothing newer than what is installed (--all-plugins or name keys to force)"; return 0; }
  say "plugins: ${todo[*]}"
  [ -n "$WICK_DIR" ] && { save_gomod; run go mod edit -replace "github.com/yogasw/wick=$WICK_DIR"; }
  if [ "$LOW_RESOURCE" = 1 ] && [ "$DRY" = 0 ]; then
    plugin_goflags=-p=1
    local pats=()
    if [ -f plugins/go.mod ]; then
      for kk in "${todo[@]}"; do pats+=("./$kk/..."); done
      sparse_plugin_deps plugins "${pats[@]}"
    else
      for kk in "${todo[@]}"; do pats+=("./plugins/$kk/..."); done
      sparse_plugin_deps . "${pats[@]}"
    fi
  fi
  for kk in "${todo[@]}"; do
    kind=${kk%/*}; key=${kk#*/}
    if [ "$BUMP_PLUGINS" = 1 ] && [ "$DRY" = 0 ]; then
      ver="$(tr -d '[:space:]' <"plugins/$kind/$key/VERSION")"
      echo "$ver" | awk -F. -v OFS=. '{$NF=$NF+1; print}' >"plugins/$kind/$key/VERSION"   # file rewrite, no sed -i
    fi
    ver="$(tr -d '[:space:]' <"plugins/$kind/$key/VERSION")"
    if [ "$TEST" = 1 ] && [ -n "$plugin_goflags" ] && [ -f plugins/go.mod ]; then
      # A sparse checkout has no complete go.work: test inside the plugins module.
      (cd plugins && heavy "plugin-test-$key" env GOWORK=off GOFLAGS="$plugin_goflags" go test "./$kind/$key/...")
    else
      [ "$TEST" = 1 ] && heavy "plugin-test-$key" env GOFLAGS= go test "./plugins/$kind/$key/..."
    fi
    # GOWORK=off: a go.work would put plugins/ in workspace mode and break -mod=mod.
    # Like the core cross-build, Termux must not use Android cgo headers for Linux.
    # Shipped plugins are pure Go; keep an explicit override on other hosts.
    local plugin_cgo="${CGO_ENABLED:-0}"
    if [ "$(go env GOOS 2>/dev/null || true)" = android ] || [ -n "${TERMUX_VERSION:-}" ]; then
      plugin_cgo=0
    fi
    (cd plugins && heavy "plugin-build-$key" env CGO_ENABLED="$plugin_cgo" GOWORK=off GOFLAGS="$plugin_goflags" wick plugin build --kind "$kind" "$key" --target "$TARGET")
    if [ "$DRY" = 0 ]; then BUILD_SUCCEEDED=1; fi
    zip="plugins/bin/$key-$ver-$OS-$ARCH.zip"
    [ "$DRY" = 1 ] || [ -f "$zip" ] || die "build produced no $zip"
    if [ -n "${LIMITED_PLUGIN_RECORD:-}" ]; then
      # Installed by the supervisor once the build cgroup is gone (run_limited_build).
      printf '%s\0' "$APP" "$kind" "$key" "$ver" "$PWD/$zip" >>"$LIMITED_PLUGIN_RECORD"
      continue
    fi
    install_plugin_zip "$APP" "$kind" "$key" "$ver" "$zip"
  done
  restore_gomod
}

# deploy_plugins_from_source: --deploy-plugin after wick_self. The plugins come from
# the wick source checkout that was just built ($SRC, plugins/go.mod replaces wick
# with ..), as the same app ($APP); named keys are built whatever their VERSION.
deploy_plugins_from_source() {
  [ ${#DEPLOY_PLUGINS[@]} -gt 0 ] || return 0
  say "plugins from the same wick checkout: ${DEPLOY_PLUGINS[*]}"
  local key
  if [ -d "$SRC" ]; then
    for key in "${DEPLOY_PLUGINS[@]}"; do
      compgen -G "$SRC/plugins/*/$key/VERSION" >/dev/null ||
        die "--deploy-plugin: no plugin '$key' with a VERSION under $SRC/plugins/{connector,tool,job,service}"
    done
  fi
  local DIR="$SRC" PULL=0 WICK_DIR="" KEYS=("${DEPLOY_PLUGINS[@]}")
  plugins
}

purge_build_caches() {
  say "clean Go build/module and npm caches"
  if [ "$DRY" = 1 ]; then
    echo "   (dry-run: no caches removed)"
    return 0
  fi
  if command -v go >/dev/null 2>&1; then
    if GOTOOLCHAIN=local go clean -cache -modcache; then
      echo "   Go build and module caches cleared"
    else
      echo "   warning: could not clear Go caches"
    fi
  fi
  if command -v npm >/dev/null 2>&1; then
    if npm --logs-max=0 cache clean --force; then
      echo "   npm cache cleared"
    else
      echo "   warning: could not clear npm cache"
    fi
  fi
}

# Keep this explicit: the host cache cleanup is different from the temporary
# Go caches that the low-resource supervisor creates and removes itself.
preflight_cache_cleanup() {
  [ "$CLEAN_CACHES_BEFORE" = 1 ] || return 0
  [ -z "${WICK_DEPLOY_PREFLIGHT_CLEANED:-}" ] || return 0
  say "pre-build cache cleanup"
  purge_build_caches
  # A checkout pull can re-exec the script. Do not clean the host cache twice.
  export WICK_DEPLOY_PREFLIGHT_CLEANED=1
}

cleanup_build_caches() {
  [ "$BUILD_SUCCEEDED" = 1 ] || return 0
  [ "$CLEAN_CACHES" = 1 ] || return 0
  [ "$DRY" = 0 ] || return 0
  purge_build_caches
}

# Only execute a local executable path; never interpret an argument as shell
# text. Hooks have the deploy user's privileges (use trusted files only).
run_before_build_hooks() {
  [ -z "${WICK_DEPLOY_BEFORE_HOOKS_DONE:-}" ] || return 0
  local hook
  for hook in "${BEFORE_BUILD_HOOKS[@]+"${BEFORE_BUILD_HOOKS[@]}"}"; do
    say "before-build hook: $hook"
    if [ "$DRY" = 1 ]; then
      echo "   (dry-run: hook not executed)"
    else
      WICK_BUILD_PHASE=before "$hook" || return $?
    fi
  done
  # A successful checkout pull can re-exec the script: do not repeat hooks.
  export WICK_DEPLOY_BEFORE_HOOKS_DONE=1
}

run_after_build_hooks() {
  local build_status=$1 hook hook_status result=0
  for hook in "${AFTER_BUILD_HOOKS[@]+"${AFTER_BUILD_HOOKS[@]}"}"; do
    say "after-build hook: $hook (build/deploy exit $build_status)"
    if [ "$DRY" = 1 ]; then
      echo "   (dry-run: hook not executed)"
    else
      hook_status=0
      WICK_BUILD_PHASE=after WICK_BUILD_EXIT_CODE="$build_status" "$hook" || hook_status=$?
      if ((hook_status)); then
        echo "   after-build hook failed (exit $hook_status)" >&2
        ((result)) || result=$hook_status
      fi
    fi
  done
  return "$result"
}

# Finalizers must preserve the failing build status. After hooks still run
# when a pre-hook or resource check refuses a build.
finish_build_hooks() {
  local result=$1 hook_result=0
  run_after_build_hooks "$result" || hook_result=$?
  if ((result == 0)); then result=$hook_result; fi
  return "$result"
}

finish_standard_build() {
  local result=$1 final_status=0
  trap - EXIT
  restore_gomod
  finish_build_hooks "$result" || final_status=$?
  exit "$final_status"
}

# A graceful reload can leave two daemons resident briefly. A single low
# sample otherwise fixes a small cgroup cap for the entire frontend build.
# Keep 400 MiB for the host and at least 1450 MiB for the build.
wait_for_build_memory() {
  local attempt ready=0 attempts=$((BUILD_WAIT_SECONDS / BUILD_SAMPLE_SECONDS))
  local required_disk=$((${min_disk:-$BUILD_MIN_DISK_MIB} + swap_mib))
  local required_ram=$BUILD_MIN_RAM_MIB
  if ((swap_mib > 0)); then
    required_ram=$((BUILD_MIN_RAM_MIB - swap_mib))
    ((required_ram >= BUILD_MIN_RAM_WITH_SWAP_MIB)) || required_ram=$BUILD_MIN_RAM_WITH_SWAP_MIB
  fi
  for ((attempt=0; attempt<=attempts; attempt++)); do
    available=$(available_mib) || return 75
    disk=$(disk_mib) || return 75
    if ((disk < required_disk)); then break; fi
    # Keep low-disk failures immediate, even on unsupported hosts.
    if ((attempt == 0)) && [[ ! -w "$controller" || ! -r "$controller/memory.limit_in_bytes" ]]; then
      echo "A writable cgroup v1 memory controller is required" >&2
      return 75
    fi
    if ((available >= required_ram)); then
      ready=$((ready + 1))
      if ((ready == 2)); then return 0; fi
    else
      ready=0
    fi
    if ((attempt == attempts)); then break; fi
    if ((attempt % 3 == 0)); then
      echo "Waiting for stable RAM: ${available} MiB available, need $required_ram MiB ($((attempt * BUILD_SAMPLE_SECONDS))/$BUILD_WAIT_SECONDS s)"
    fi
    sleep "$BUILD_SAMPLE_SECONDS" || return 75
  done
  echo "Not enough headroom: RAM available ${available} MiB (need stable $required_ram), disk free ${disk} MiB (need $required_disk)" >&2
  return 75
}

run_limited_build() (
  state="${XDG_STATE_HOME:-$HOME/.local/state}/wick-build"
  scratch=${TMPDIR:-/tmp}
  swap_mib=$SWAP_MIB
  build_dir=${DIR:-$HOME}
  while [[ ! -d "$build_dir" ]]; do build_dir=$(dirname -- "$build_dir"); done
  min_disk=$BUILD_MIN_DISK_MIB stop_disk=768
  if [ "$CMD" = plugins ]; then min_disk=$PLUGIN_MIN_DISK_MIB stop_disk=$PLUGIN_STOP_DISK_MIB; fi
  mkdir -p "$state"
  exec 9>"$state/limited.lock"
  flock -n 9 || { echo "A limited build is already running" >&2; exit 75; }

  # Hooks and cache cleanup run only after taking the build lock. Install
  # the finalizer before preflight so a refused build still runs after hooks.
  release_required=0
  finish_limited_build() {
    local result=$1 final_status=0
    trap - EXIT
    if ((release_required)) && ! release_build_resources; then
      ((result)) || result=1
    fi
    if ((release_required)); then
      # Do not let operator cleanup run against live build processes.
      if [[ -d "${cgroup:-}" ]]; then exit "$result"; fi
    fi
    finish_build_hooks "$result" || final_status=$?
    exit "$final_status"
  }
  trap 'finish_limited_build $?' EXIT
  # Host hooks can enforce their own disk minimum before checkout.
  preflight_cache_cleanup
  run_before_build_hooks
  available_mib() { awk '/^MemAvailable:/ {print int($2/1024)}' /proc/meminfo; }
  source_disk=$SRC
  if [ "$CMD" = plugins ]; then source_disk=$build_dir; fi
  while [[ ! -d "$source_disk" ]]; do source_disk=$(dirname -- "$source_disk"); done
  disk_mib() { df -Pk -- "$source_disk" "$state" "$scratch" "$build_dir" | awk 'NR>1 && (!n || $4<n) {n=$4} END {print int(n/1024)}'; }
  controller=/sys/fs/cgroup/memory
  wait_for_build_memory || exit 75
  memory_mib=$((available - 400))
  if ((memory_mib > 1700)); then memory_mib=1700; fi
  if ((swap_mib)); then
    export WICK_LIMITED_NODE_MIB=$((memory_mib + swap_mib - 500))
  else
    export WICK_LIMITED_NODE_MIB=$((memory_mib * 79 / 100))
  fi
  printf 'RAM available %s MiB, build cap %s MiB, swap %s MiB, Node heap %s MiB, disk free %s MiB\n' \
    "$available" "$memory_mib" "$swap_mib" "$WICK_LIMITED_NODE_MIB" "$disk"
  cgroup="$controller/wick-build-$$"
  work_dir=
  go_cache_dir=
  swap_file=
  release_build_resources() {
    local result=0
    if rmdir "$cgroup"; then
      if [[ -n "$work_dir" ]]; then rm -rf --one-file-system -- "$work_dir" || result=1; fi
      if [[ -n "$go_cache_dir" ]]; then rm -rf --one-file-system -- "$go_cache_dir" || result=1; fi
    else
      echo "Build processes still present in $cgroup; retaining temporary files" >&2
      return 1
    fi
    if [[ -n "$swap_file" ]]; then
      if awk -v file="$swap_file" '$1==file {found=1} END {exit !found}' /proc/swaps; then
        swapoff "$swap_file" || { echo "Temporary swap still active at $swap_file" >&2; return 1; }
      fi
      rm -f -- "$swap_file" || result=1
    fi
    return "$result"
  }
  mkdir "$cgroup"
  release_required=1
  trap 'exit 130' INT
  trap 'exit 143' TERM
  printf '%s\n' "$((memory_mib * 1024 * 1024))" > "$cgroup/memory.limit_in_bytes"
  if ((swap_mib)); then
    printf '%s\n' "$(((memory_mib + swap_mib) * 1024 * 1024))" > "$cgroup/memory.memsw.limit_in_bytes"
    printf '100\n' > "$cgroup/memory.swappiness"
    swap_file=$(mktemp "$state/build-swap.XXXXXX")
    fallocate -l "${swap_mib}M" "$swap_file"
    mkswap "$swap_file" >/dev/null
    swapon "$swap_file"
  fi

  work_dir=$(mktemp -d "$scratch/wick-build.XXXXXX")
  # Separate compiler objects from module downloads when state and scratch
  # live on different filesystems. Both are covered by the disk guard.
  go_cache_dir=$(mktemp -d "$state/go-cache.XXXXXX")
  mkdir "$work_dir/mod" "$work_dir/go-tmp" "$work_dir/npm" "$work_dir/bun" "$work_dir/node"
  stop_build() {
    echo "Stopping build: $1"
    local pid attempt
    for attempt in 1 2 3 4; do
      while read -r pid; do kill -KILL "$pid" 2>/dev/null || true; done < "$cgroup/cgroup.procs"
      [[ -z $(cat "$cgroup/cgroup.procs") ]] && break
      sleep 0.2
    done
  }
  (
    export GOMAXPROCS=1 GOMEMLIMIT=750MiB
    export GOMODCACHE="$work_dir/mod" GOCACHE="$go_cache_dir" GOTMPDIR="$work_dir/go-tmp"
    export NPM_CONFIG_CACHE="$work_dir/npm" BUN_INSTALL_CACHE_DIR="$work_dir/bun" NODE_COMPILE_CACHE="$work_dir/node"
    printf '%s\n' "$BASHPID" > "$cgroup/cgroup.procs"
    # A pull may update the script on disk. Keep the already parsed build
    # inside this cgroup so it cannot add a second supervisor or swap file.
    WICK_DEPLOY_REEXEC=1
    # plugins installs whatever it builds (no --no-install there); keep that.
    LIMITED_PLUGIN_RECORD="$work_dir/plugins"; : >"$LIMITED_PLUGIN_RECORD"
    trap restore_gomod EXIT   # a subshell does not inherit the EXIT trap
    if [ "$CMD" = plugins ]; then
      resolve_dir
      plugins
    else
      if [ "$NOINSTALL" = 0 ]; then LIMITED_INSTALL_RECORD="$work_dir/install"; fi
      wick_self
      # Same cgroup, one after the other: wick first, then each listed plugin.
      deploy_plugins_from_source
    fi
    cleanup_build_caches
  ) &
  build_pid=$!
  trap 'stop_build "wrapper interrupted"' INT TERM
  next_disk_report=0
  while kill -0 "$build_pid" 2>/dev/null; do
    disk=$(disk_mib)
    if ((SECONDS >= next_disk_report)); then
      echo "Build disk headroom (MiB):"
      df -Pm -- "$work_dir" "$go_cache_dir" || true
      next_disk_report=$((SECONDS + 30))
    fi
    available=$(available_mib)
    committed=$(awk '$1=="total_rss" || $1=="total_swap" {n+=$2} END {print int(n/1048576)}' "$cgroup/memory.stat")
    if ((disk < stop_disk)); then stop_build "only ${disk} MiB free on a build filesystem"; break; fi
    if ((available < 384)); then stop_build "only ${available} MiB system RAM available"; break; fi
    if ((committed >= memory_mib + swap_mib - 96)); then stop_build "build RAM plus swap near the combined cap"; break; fi
    sleep 2
  done
  result=0
  wait "$build_pid" || result=$?
  printf 'Peak memory: %s bytes\n' "$(cat "$cgroup/memory.max_usage_in_bytes")"
  cat "$cgroup/memory.oom_control"
  printf 'Build exit: %s\n' "$result"
  if ((result)); then exit "$result"; fi
  mapfile -d '' -t plugin_record < "$work_dir/plugins"
  (( ${#plugin_record[@]} % 5 == 0 )) || die "incomplete plugin install record from limited build"
  if [ "$CMD" = wick ] && [ "$NOINSTALL" = 0 ]; then
    mapfile -d '' -t install_record < "$work_dir/install"
    [ "${#install_record[@]}" = 5 ] || die "incomplete install record from limited build"
  fi
  trap - INT TERM
  release_build_resources || die "could not release limited build resources"
  release_required=0
  if [ "$CMD" = wick ] && [ "$NOINSTALL" = 0 ]; then
    cd "${install_record[0]}"
    APP=${install_record[1]}
    RELOAD_FORCE=${install_record[3]}
    BUILT_SHA=${install_record[4]}
    say "install outside build limits"
    install_build "${install_record[2]}"
    cleanup_installed_build_artifacts
    done_note "${BUILT_SHA:0:12}"
  fi
  # Plugins after the app they load into (plugins command, or --deploy-plugin).
  local i
  for ((i = 0; i < ${#plugin_record[@]}; i += 5)); do
    say "install ${plugin_record[i+1]}/${plugin_record[i+2]} outside build limits"
    install_plugin_zip "${plugin_record[@]:i:5}"
  done
)

if [ "$LOW_RESOURCE" = 1 ] && [ "$DRY" = 0 ]; then
  run_limited_build
  exit
fi

case "$CMD" in
  wick)
    trap 'finish_standard_build $?' EXIT
    run_before_build_hooks
    preflight_cache_cleanup
    wick_self
    source_service_handoff
    deploy_plugins_from_source ;;
  setup)   resolve_dir; setup ;;
  core)    resolve_dir; core ;;
  plugins)
    # Arm cleanup before the pre-hook and checkout so clone/test/install errors
    # can leave a disposable workspace to the operator\'s after hook.
    trap 'finish_standard_build $?' EXIT
    run_before_build_hooks
    resolve_dir
    plugins ;;
  all)     resolve_dir; setup; core; plugins ;;
  status)  resolve_dir; "$APP" version; "$APP" plugin list ;;
  -h|--help|help) usage ;;
  *) usage >&2; exit 2 ;;
esac

cleanup_build_caches
