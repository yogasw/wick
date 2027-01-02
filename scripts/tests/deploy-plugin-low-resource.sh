#!/usr/bin/env bash
# plugins --low-resource and --deploy-plugin: flag validation, the shallow/sparse clone preview, the
# lower disk minimum, and the sparse folder selection against a local fixture.
# No network, no build, no install, no cgroup is created.
set -euo pipefail

deploy="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/deploy-from-source.sh"
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export HOME="$tmp/home" XDG_STATE_HOME="$tmp/state" TMPDIR="$tmp/scratch"
export TRACE="$tmp/trace"
# Keep any real cache tool that wins over the mocks inside this temporary tree.
export GOCACHE="$tmp/go-build" GOMODCACHE="$tmp/go-mod" npm_config_cache="$tmp/npm-cache"
unset WICK_DEPLOY_BEFORE_HOOKS_DONE WICK_DEPLOY_PREFLIGHT_CLEANED
mkdir -p "$HOME" "$TMPDIR" "$tmp/bin"
export PATH="$tmp/bin:$PATH"

# Fixture app: root module, a nested plugins module, one plugin importing pkg/,
# pkg/ importing internal/, and a folder no plugin needs.
origin="$tmp/origin"
mkdir -p "$origin/pkg/a" "$origin/internal/x/y" "$origin/docs" \
  "$origin/plugins/service/demo" "$origin/plugins/connector/other"
printf 'module example.test/app\n\ngo 1.26\n' >"$origin/go.mod"
printf 'name: demo-app\nversion: 1.0.0\n' >"$origin/wick.yml"
printf 'module example.test/app/plugins\n\ngo 1.26\n\nreplace example.test/app => ..\n' >"$origin/plugins/go.mod"
printf 'package demo\n' >"$origin/plugins/service/demo/demo.go"
printf '0.1.0\n' >"$origin/plugins/service/demo/VERSION"
printf '0.2.0\n' >"$origin/plugins/connector/other/VERSION"
printf 'package a\n' >"$origin/pkg/a/a.go"
printf 'package x\n' >"$origin/internal/x/x.go"
printf 'package y\n' >"$origin/internal/x/y/y.go"
printf 'not needed\n' >"$origin/docs/big.txt"
git -C "$origin" init -q -b develop
git -C "$origin" add .
git -C "$origin" -c user.name=Test -c user.email=test@example.test commit -qm fixture

cat >"$tmp/bin/df" <<'MOCK'
#!/bin/bash
echo df >> "$TRACE"
printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\nfake 3000000 2500000 %s 84%% /\n' "${MOCK_DISK_KB:-512000}"
MOCK
cat >"$tmp/bin/go" <<'MOCK'
#!/bin/bash
if [[ ${1:-} == clean ]]; then echo go-clean >> "$TRACE"; exit 0; fi
exit 19
MOCK
cat >"$tmp/bin/npm" <<'MOCK'
#!/bin/bash
echo npm >> "$TRACE"
MOCK
chmod +x "$tmp/bin/"*

run_deploy() {
  local expected=$1 rc=0
  shift
  : >"$TRACE"
  bash "$deploy" "$@" >"$tmp/output" 2>&1 || rc=$?
  if [[ $rc != "$expected" ]]; then
    cat "$tmp/output" >&2
    printf 'expected %s, got %s\n' "$expected" "$rc" >&2
    return 1
  fi
}

# Validation: only wick and plugins take --low-resource; --swap-mib still needs it.
run_deploy 1 core --low-resource
grep -q -- '--low-resource supports the wick and plugins commands only' "$tmp/output"
run_deploy 1 plugins --swap-mib 64
grep -q -- '--swap-mib requires --low-resource' "$tmp/output"
run_deploy 1 plugins --low-resource --clean-caches-before
grep -q -- '--clean-caches-before supports the wick build only' "$tmp/output"

# Dry-run preview of a new checkout: shallow, blobless, sparse; nothing cloned.
work="$tmp/work/app"
run_deploy 0 plugins --low-resource --dry-run --git "$origin" --branch develop --dir "$work" demo
grep -Fq -- "git_auth clone --quiet --depth 1 --single-branch --no-tags --filter=blob:none --sparse --branch develop $origin $work" "$tmp/output"
test ! -e "$tmp/work"
# Without --low-resource the clone stays a normal full clone.
run_deploy 0 plugins --dry-run --git "$origin" --branch develop --dir "$work" demo
grep -Fq -- "git_auth clone --branch develop $origin $work" "$tmp/output"
! grep -q -- '--sparse' "$tmp/output"
test ! -e "$tmp/work"

# Disk minimum: plugins need 1024 MiB, the wick build still needs 1536 MiB.
MOCK_DISK_KB=921600 run_deploy 75 plugins --low-resource --git "$origin" --dir "$work" demo
grep -q 'Not enough headroom: .*disk free 900 MiB (need 1024)' "$tmp/output"
test ! -e "$tmp/work"
printf 'module github.com/yogasw/wick\n\ngo 1.26\n' >"$tmp/go.mod.src"
mkdir -p "$tmp/src" && cp "$tmp/go.mod.src" "$tmp/src/go.mod"
MOCK_DISK_KB=1228800 run_deploy 75 --src "$tmp/src" --ref develop --no-pull --low-resource
grep -q 'Not enough headroom: .*disk free 1200 MiB (need 1536)' "$tmp/output"
if [[ ! -w /sys/fs/cgroup/memory ]]; then
  # 1200 MiB passes the plugin disk check; this host then refuses for lack of cgroup v1.
  MOCK_DISK_KB=1228800 run_deploy 75 plugins --low-resource --git "$origin" --dir "$work" demo
  grep -q 'A writable cgroup v1 memory controller is required' "$tmp/output"
  ! grep -q 'Not enough headroom' "$tmp/output"
  test ! -e "$tmp/work"
fi
echo 'PASS: plugins --low-resource validation, sparse clone preview, lower disk minimum'

# Sparse selection: run the script's own functions against a real sparse clone.
funcs=$(sed -n '/^sparse_cone() {$/,/^}$/p; /^sparse_plugin_checkout() {$/,/^}$/p; /^sparse_plugin_deps() {$/,/^}$/p' "$deploy")
[[ $(grep -c '^}$' <<<"$funcs") == 3 ]]
say() { printf '== %s\n' "$*"; }
die() { printf '!! %s\n' "$*" >&2; return 1; }
git_auth() { git "$@"; }
eval "$funcs"
# go list stand-in: report example.test/app/internal/x as missing until it is checked out.
cat >"$tmp/bin/go" <<'MOCK'
#!/bin/bash
test "$1 $2 $3 $4" = 'list -e -deps -test' || exit 96
test "${@: -1}" = ./service/demo/... || exit 96
echo "list $PWD" >> "$TRACE"
[ -d ../internal/x ] || echo 'example.test/app/internal/x'
echo 'example.test/other/missing'
MOCK
chmod +x "$tmp/bin/go"
clone="$tmp/clone"
git clone -q --depth 1 --single-branch --no-tags --filter=blob:none --sparse "file://$origin" "$clone" 2>/dev/null
(
  cd "$clone"
  KEYS=(demo '../escape') TEST=1
  sparse_plugin_checkout >/dev/null
  : >"$TRACE"
  sparse_plugin_deps plugins ./service/demo/... >/dev/null
  test "$(grep -c '^list ' "$TRACE")" = 2
  files=$(git ls-files -t | awk '$1=="H" {print $2}' | LC_ALL=C sort | paste -sd' ' -)
  test "$files" = 'go.mod internal/x/x.go internal/x/y/y.go pkg/a/a.go plugins/go.mod plugins/service/demo/VERSION plugins/service/demo/demo.go wick.yml'
  test ! -e docs
  test ! -e plugins/connector
)
# A full checkout is never narrowed.
full="$tmp/full"
git clone -q "$origin" "$full"
(
  cd "$full"
  KEYS=(demo) TEST=1
  sparse_plugin_checkout >/dev/null
  test -f docs/big.txt
  test "$(git config --bool core.sparseCheckout || echo unset)" = unset
)
echo 'PASS: sparse checkout keeps root files, selected plugins and their root-module imports only'

# --deploy-plugin: validation.
run_deploy 1 core --deploy-plugin demo
grep -q -- '--deploy-plugin is for the wick build; use: deploy-from-source.sh plugins KEY...' "$tmp/output"
run_deploy 2 --deploy-plugin 'demo;other'
grep -q -- "--deploy-plugin: invalid plugin key 'demo;other'" "$tmp/output"
run_deploy 2 --deploy-plugin
grep -q -- '--deploy-plugin needs KEY\[,KEY...\]' "$tmp/output"
run_deploy 1 --deploy-plugin demo --no-install
grep -q -- '--deploy-plugin installs the plugins into the new wick build; drop --no-install' "$tmp/output"

# Dry-run of a fresh low-resource wick build with plugins: wick, then the plugins.
fresh="$tmp/never-cloned/source"
cat >"$tmp/bin/go" <<'MOCK'
#!/bin/bash
case "${1:-}:${2:-}" in
  env:GOVERSION) echo go1.26.4 ;;
  env:GOPATH) echo "$HOME/go" ;;
  env:GOOS) echo linux ;;
  *) exit 19 ;;
esac
MOCK
cat >"$tmp/bin/curl" <<'MOCK'
#!/bin/bash
echo go1.26.4
MOCK
chmod +x "$tmp/bin/go" "$tmp/bin/curl"
run_deploy 0 --src "$fresh" --ref test-feature --low-resource --dry-run --deploy-plugin demo,other --deploy-plugin demo
grep -Fq 'git clone --quiet --depth 1 --single-branch --no-tags --branch test-feature' "$tmp/output"
grep -Fq '== plugins from the same wick checkout: demo other' "$tmp/output"
grep -Fq "(dry-run: $fresh is not cloned yet" "$tmp/output"
test ! -e "$tmp/never-cloned"

# Standard run: wick is already built from this commit, then the plugin is built
# from the same source checkout and installed into the app. Build/install are mocks.
src="$tmp/wick-src"
mkdir -p "$src/plugins/service/demo" "$HOME/.wick-agent" "$HOME/wick-agent"
printf 'module github.com/yogasw/wick\n\ngo 1.26\n' >"$src/go.mod"
printf 'module github.com/yogasw/wick/plugins\n\ngo 1.26\n\nreplace github.com/yogasw/wick => ..\n' >"$src/plugins/go.mod"
printf '0.1.0\n' >"$src/plugins/service/demo/VERSION"
git -C "$src" init -q -b develop
git -C "$src" add .
git -C "$src" -c user.name=Test -c user.email=test@example.test commit -qm fixture
git -C "$src" rev-parse HEAD >"$HOME/.wick-agent/built-commit"
printf 'name: wick-agent\nversion: 1.0.0\n' >"$HOME/wick-agent/wick.yml"
cat >"$tmp/bin/wick" <<'MOCK'
#!/bin/bash
set -e
test "$1 $2 $3 $4 $5 $6" = 'plugin build --kind service demo --target'
echo build >> "$TRACE"
mkdir -p bin
printf 'fixture\n' >"bin/demo-0.1.0-${7//\//-}.zip"
MOCK
cat >"$tmp/bin/wick-agent" <<'MOCK'
#!/bin/bash
case "$1 ${2:-}" in
  'plugin install') test -f "$3" && echo install >> "$TRACE" ;;
  'plugin list') echo 'demo service 0.1.0' ;;
  *) exit 0 ;;
esac
MOCK
cat >"$tmp/bin/pgrep" <<'MOCK'
#!/bin/bash
exit 1
MOCK
cat >"$tmp/bin/systemctl" <<'MOCK'
#!/bin/bash
exit 1
MOCK
chmod +x "$tmp/bin/"*
run_deploy 0 --src "$src" --ref develop --no-pull --no-test --deploy-plugin demo
# A host build queue may also call the df mock: only the plugin steps count here.
test "$(grep -vx df "$TRACE")" = $'build\ninstall'
grep -q 'wick-agent is already built from' "$tmp/output"
grep -q 'ok service/demo 0.1.0' "$tmp/output"
test ! -e "$src/plugins/bin/demo-0.1.0-linux-amd64.zip"
run_deploy 1 --src "$src" --ref develop --no-pull --no-test --deploy-plugin nope
grep -q -- "--deploy-plugin: no plugin 'nope' with a VERSION under" "$tmp/output"
test ! -s "$TRACE"
echo 'PASS: --deploy-plugin validation, low-resource dry-run order, same-checkout plugin build and install'

# Service hooks are opt-in and execute only after plugin installation.
cat >"$src/plugins/service/demo/deploy-hook.sh" <<'MOCK'
#!/bin/bash
echo hook >> "$TRACE"
MOCK
run_deploy 0 --src "$src" --ref develop --no-pull --no-test --deploy-plugin demo
! grep -q "^hook$" "$TRACE"
WICK_RUN_SERVICE_DEPLOY_HOOKS=1 run_deploy 0 --src "$src" --ref develop --no-pull --no-test --deploy-plugin demo
test "$(grep -vx df "$TRACE")" = $'build\ninstall\nhook'
WICK_RUN_SERVICE_DEPLOY_HOOKS=1 run_deploy 0 --src "$src" --ref develop --no-pull --no-test --dry-run --deploy-plugin demo
! grep -q "^hook$" "$TRACE"
grep -Fq "deploy-hook.sh --dry-run" "$tmp/output"
echo "PASS: optional service hooks run after install, never during dry-run"
