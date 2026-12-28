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
