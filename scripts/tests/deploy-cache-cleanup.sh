#!/usr/bin/env bash
# Exercise the real deploy script with mock cache tools and a low-disk
# preflight. No network, install, swap, or actual cache deletion occurs.
set -euo pipefail

deploy="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/deploy-from-source.sh"
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export HOME="$tmp/home" XDG_STATE_HOME="$tmp/state" TMPDIR="$tmp/scratch"
export TRACE="$tmp/trace"
unset WICK_DEPLOY_PREFLIGHT_CLEANED
mkdir -p "$HOME" "$TMPDIR" "$tmp/bin" "$tmp/src"
printf 'module github.com/yogasw/wick\n\ngo 1.26\n' >"$tmp/src/go.mod"
export PATH="$tmp/bin:$PATH"

cat >"$tmp/bin/go" <<'MOCK'
#!/bin/bash
if [[ ${1:-} == clean ]]; then
  printf 'go %s\n' "$*" >>"$TRACE"
  exit "${MOCK_CLEAN_EXIT:-0}"
fi
# End the dry-run before dependency resolution; no real Go is invoked.
exit 19
MOCK
cat >"$tmp/bin/npm" <<'MOCK'
#!/bin/bash
printf 'npm %s\n' "$*" >>"$TRACE"
exit "${MOCK_CLEAN_EXIT:-0}"
MOCK
cat >"$tmp/bin/df" <<'MOCK'
#!/bin/bash
echo df >>"$TRACE"
printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\nfake 3000000 2500000 512000 84%% /\n'
MOCK
chmod +x "$tmp/bin/"{go,npm,df}

run_deploy() {
  : >"$TRACE"
  local rc=0
  bash "$deploy" "$@" >"$tmp/output" 2>&1 || rc=$?
  test "$rc" = 75
  grep -q 'Not enough headroom' "$tmp/output"
}
args=(--src "$tmp/src" --ref develop --low-resource)
expected=$'go clean -cache -modcache\nnpm --logs-max=0 cache clean --force\ndf'
# Low-resource mode implies both pre- and post-clean, with no extra flags.
run_deploy "${args[@]}"
test "$(cat "$TRACE")" = "$expected"

# Explicit legacy flags are still accepted and do not duplicate cleanup.
run_deploy "${args[@]}" --clean-caches-before --clean-caches
test "$(cat "$TRACE")" = "$expected"

# Cache cleanup errors are warnings, not permission to bypass the guard.
export MOCK_CLEAN_EXIT=1
run_deploy "${args[@]}" --clean-caches-before
grep -q 'warning: could not clear Go caches' "$tmp/output"
grep -q 'warning: could not clear npm cache' "$tmp/output"
test "$(cat "$TRACE")" = "$expected"
unset MOCK_CLEAN_EXIT

# An existing low-resource run holds the lock: no cache mutations.
exec 8>"$XDG_STATE_HOME/wick-build/limited.lock"
flock -n 8
: >"$TRACE"
rc=0
bash "$deploy" "${args[@]}" --clean-caches-before >"$tmp/output" 2>&1 || rc=$?
test "$rc" = 75
grep -q 'A limited build is already running' "$tmp/output"
test ! -s "$TRACE"
flock -u 8
exec 8>&-

# Dry-run previews implicit and explicit cleanup without cache mutations.
for flags in --low-resource --clean-caches-before; do
  : >"$TRACE"
  bash "$deploy" --src "$tmp/src" --ref develop "$flags" --dry-run >"$tmp/output" 2>&1 || true
  grep -q 'dry-run: no caches removed' "$tmp/output"
  test ! -s "$TRACE"
done

# A standard dry-run without pre-clean does not opt in.
: >"$TRACE"
bash "$deploy" --src "$tmp/src" --ref develop --clean-caches --dry-run >"$tmp/output" 2>&1 || true
! grep -q 'pre-build cache cleanup' "$tmp/output"
test ! -s "$TRACE"

# Unsupported commands must reject the pre-clean flag before any mutation.
: >"$TRACE"
rc=0
bash "$deploy" status --clean-caches-before >"$tmp/output" 2>&1 || rc=$?
test "$rc" = 1
grep -q 'supports the wick build only' "$tmp/output"
test ! -s "$TRACE"

echo 'PASS: automatic low-resource pre-clean, explicit flags, low-disk guard, lock, cache errors and dry-run'

# The frontend cleanup step uses build-private caches and only removes nested
# dependencies from a checkout the current invocation created. Load the real
# helper without running the deploy entry point or requiring a writable cgroup.
(
  eval "$(sed -n '/^limited_build_step() {/,/^}$/p' "$deploy")"
  run() { "$@"; }
  export SRC="$tmp/cleanup-src"
  export NPM_CONFIG_CACHE="$tmp/private/npm" BUN_INSTALL_CACHE_DIR="$tmp/private/bun" NODE_COMPILE_CACHE="$tmp/private/node"
  mkdir -p "$tmp/private" "$tmp/host-node-cache" "$SRC/fe/node_modules" "$SRC/fe/manager/node_modules" "$SRC/fe/manager/dist"
  touch "$SRC/fe/node_modules/.wick-lock-sha" "$SRC/fe/manager/dist/index.html"
  for cache in "$NPM_CONFIG_CACHE" "$BUN_INSTALL_CACHE_DIR" "$NODE_COMPILE_CACHE"; do
    mkdir -p "$cache"
    touch "$cache/temporary"
  done
  : >"$TRACE"
  work_dir="$tmp/private"
  limited_build_step wick-templ true
  grep -Fxq 'go clean -cache' "$TRACE"
  if limited_build_step wick-fe-deps false; then exit 1; fi
  test -f "$NPM_CONFIG_CACHE/temporary"
  NPM_CONFIG_CACHE="$tmp/host-node-cache" limited_build_step wick-fe-deps true
  test -d "$tmp/host-node-cache"
  limited_build_step wick-fe-deps true
  test ! -e "$NPM_CONFIG_CACHE"
  test -f "$SRC/fe/node_modules/.wick-lock-sha"
  test -f "$NODE_COMPILE_CACHE/temporary"
  FRESH_WICK_CHECKOUT=0
  limited_build_step wick-cli true
  test ! -e "$SRC/fe/node_modules"
  test -d "$SRC/fe/manager/node_modules"
  test -f "$SRC/fe/manager/dist/index.html"
  test -d "$tmp/host-node-cache"
  for cache in "$NPM_CONFIG_CACHE" "$BUN_INSTALL_CACHE_DIR" "$NODE_COMPILE_CACHE"; do test ! -e "$cache"; done
  grep -Fxq 'go clean -cache' "$TRACE"

  mkdir -p "$SRC/fe/node_modules"
  touch "$SRC/fe/node_modules/.wick-lock-sha"
  FRESH_WICK_CHECKOUT=1
  limited_build_step wick-cli true
  test ! -e "$SRC/fe/manager/node_modules"
  test -f "$SRC/fe/manager/dist/index.html"
)
echo 'PASS: frontend dependency and isolated cache cleanup, existing checkout and dist preservation'

# Installed artifacts are disposable only after a distinct running copy is
# byte-identical. Exercise the real helper with an isolated sleeping executable
# and real Debian package metadata; never install a package.
(
  eval "$(sed -n '/^cleanup_installed_build_artifacts() {/,/^}$/p' "$deploy")"
  say() { printf '== %s\n' "$*"; }
  LOW_RESOURCE=1 NOINSTALL=0 DRY=0 OS=linux ARCH=amd64 APP=wick-test-clean
  build="$tmp/artifact-build"
  installed="$tmp/installed"
  mkdir -p "$build/bin" "$installed" "$tmp/pkg/DEBIAN"
  cd "$build"
  printf 'name: %s\nversion: 1.21.0.27-source-build\n' "$APP" >wick.yml
  candidate="bin/$APP-linux-$ARCH"
  # Ubuntu's multicall coreutils dispatches by argv[0]; renaming sleep
  # can fail with "unknown program". Build a tiny standalone executable.
  cc -x c -o "$installed/$APP" - <<'C'
#include <unistd.h>
int main(void) {
    sleep(120);
    return 0;
}
C
  cp "$installed/$APP" "$candidate"
  "$installed/$APP" 120 &
  live_pid=$!
  trap 'kill "$live_pid" 2>/dev/null || true; wait "$live_pid" 2>/dev/null || true' EXIT
  for i in 1 2 3 4 5; do
    [[ $(readlink -f "/proc/$live_pid/exe") == "$installed/$APP" ]] && break
    sleep 0.1
  done
  test "$(readlink -f "/proc/$live_pid/exe")" = "$installed/$APP"

  make_package() {
    printf 'Package: %s\nVersion: %s\nArchitecture: amd64\nMaintainer: Test <test@example.test>\nDescription: test fixture\n' "$1" "$2" >"$tmp/pkg/DEBIAN/control"
    dpkg-deb --root-owner-group --build "$tmp/pkg" "$3" >/dev/null
  }
  old="bin/$APP-1.21.0.26-source-build-linux-amd64.deb"
  current="bin/$APP-1.21.0.27-source-build-linux-amd64.deb"
  future="bin/$APP-1.21.0.28-source-build-linux-amd64.deb"
  wrong="bin/$APP-1.21.0.25-source-build-linux-amd64.deb"
  hard="bin/$APP-1.21.0.24-source-build-linux-amd64.deb"
  release="bin/$APP-1.21.0-linux-amd64.deb"
  make_package "$APP" 1.21.0.26-source-build "$old"
  make_package "$APP" 1.21.0.27-source-build "$current"
  make_package "$APP" 1.21.0.28-source-build "$future"
  make_package other-app 1.21.0.25-source-build "$wrong"
  make_package "$APP" 1.21.0.24-source-build "$hard"
  ln "$hard" "$tmp/hardlink"
  make_package "$APP" 1.21.0 "$release"
  ln -s "$tmp/hardlink" "bin/$APP-1.21.0.23-source-build-linux-amd64.deb"
  touch bin/tailwindcss bin/wick-test-clean-gate-linux-amd64

  # No-install, dry-run, deferred handover and mismatched candidate retain everything.
  NOINSTALL=1 cleanup_installed_build_artifacts
  DRY=1 cleanup_installed_build_artifacts
  INSTALL_DEFERRED=1 cleanup_installed_build_artifacts
  for file in "$candidate" "$old" "$current"; do test -f "$file"; done
  printf 'not the installed binary' > "$candidate"
  cleanup_installed_build_artifacts
  test -f "$candidate"
  test -f "$current"
  cp "$installed/$APP" "$candidate"

  "$candidate" 120 &
  candidate_pid=$!
  trap 'kill "$live_pid" "$candidate_pid" 2>/dev/null || true; wait "$live_pid" "$candidate_pid" 2>/dev/null || true' EXIT
  for i in 1 2 3 4 5; do
    [[ "/proc/$candidate_pid/exe" -ef "$candidate" ]] && break
    sleep 0.1
  done
  test "/proc/$candidate_pid/exe" -ef "$candidate"
  cleanup_installed_build_artifacts
  test -f "$candidate"
  kill "$candidate_pid"
  wait "$candidate_pid" 2>/dev/null || true
  trap 'kill "$live_pid" 2>/dev/null || true; wait "$live_pid" 2>/dev/null || true' EXIT

  cleanup_installed_build_artifacts
  for file in "$candidate" "$old" "$current"; do test ! -e "$file"; done
  test -f "$installed/$APP"
  kill -0 "$live_pid"
  for file in "$future" "$wrong" "$hard" "$release"; do test -f "$file"; done
  test -L "bin/$APP-1.21.0.23-source-build-linux-amd64.deb"
  test -f bin/tailwindcss
  test -f bin/wick-test-clean-gate-linux-amd64
)
echo 'PASS: verified install artifact cleanup, deferred/no-install/failure retention, package identity and unrelated files'

# Simulate back-to-back reloads without changing the host or sleeping.
(
  eval "$(sed -n '/^wait_for_build_memory() {/,/^}$/p' "$deploy")"
  eval "$(grep '^readonly BUILD_' "$deploy")"
  controller="$tmp/mock-controller"
  swap_mib=0
  tick=0
  sleep() { test "$1" = 5; tick=$((tick + 1)); }
  samples=(1731 1872 1800 1850 1860)
  available_mib() { echo "${samples[tick]:-1731}"; }
  disk_mib() { echo 2507; }
  rc=0
  wait_for_build_memory >"$tmp/no-controller" 2>&1 || rc=$?
  test "$rc:$tick" = 75:0
  grep -q 'writable cgroup v1' "$tmp/no-controller"
  mkdir "$controller"
  touch "$controller/memory.limit_in_bytes"
  wait_for_build_memory
  test "$tick:$available:$disk" = 4:1860:2507
  tick=0
  samples=()
  rc=0
  wait_for_build_memory >/dev/null 2>&1 || rc=$?
  test "$rc:$tick" = 75:24
  tick=0
  swap_mib=640
  samples=(1900 1900)
  disk_mib() { echo "$((2176 - tick))"; }
  rc=0
  wait_for_build_memory >/dev/null 2>&1 || rc=$?
  test "$rc:$tick" = 75:1
  # --swap-mib lowers the RAM need (1850 - 640 -> floor 1250), disk need rises.
  swap_mib=640
  tick=0
  samples=(1731 1731)
  disk_mib() { echo 2507; }
  wait_for_build_memory
  test "$tick:$available" = 1:1731
  tick=0
  available_mib() { echo 1200; }
  rc=0
  wait_for_build_memory >"$tmp/swap-low" 2>&1 || rc=$?
  test "$rc:$tick" = 75:24
  grep -q 'need stable 1250' "$tmp/swap-low"
)
echo 'PASS: stable RAM, transient dip, bounded timeout and disk recheck'
