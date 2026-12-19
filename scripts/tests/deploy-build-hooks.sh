#!/usr/bin/env bash
# Exercise hook scheduling and exit status without building or installing Wick.
set -euo pipefail

deploy="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/deploy-from-source.sh"
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export HOME="$tmp/home" XDG_STATE_HOME="$tmp/state" TMPDIR="$tmp/scratch"
export TRACE="$tmp/trace"
unset WICK_DEPLOY_BEFORE_HOOKS_DONE WICK_DEPLOY_PREFLIGHT_CLEANED
mkdir -p "$HOME/.wick-agent" "$TMPDIR" "$tmp/bin" "$tmp/src"
printf 'module github.com/yogasw/wick\n\ngo 1.26\n' >"$tmp/src/go.mod"
git -C "$tmp/src" init -q
git -C "$tmp/src" add go.mod
git -C "$tmp/src" -c user.name=Test -c user.email=test@example.test commit -qm test
git -C "$tmp/src" rev-parse HEAD > "$HOME/.wick-agent/built-commit"
export PATH="$tmp/bin:$PATH"

cat >"$tmp/bin/go" <<'MOCK'
#!/bin/bash
if [[ ${1:-} == clean ]]; then echo go >> "$TRACE"; exit 0; fi
exit 19
MOCK
cat >"$tmp/bin/npm" <<'MOCK'
#!/bin/bash
echo npm >> "$TRACE"
MOCK
cat >"$tmp/bin/df" <<'MOCK'
#!/bin/bash
echo df >> "$TRACE"
printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\nfake 3000000 2500000 512000 84%% /\n'
MOCK
cat >"$tmp/bin/pgrep" <<'MOCK'
#!/bin/bash
echo "$$"
MOCK
cat >"$tmp/bin/wick-agent" <<'MOCK'
#!/bin/bash
exit 0
MOCK
cat >"$tmp/bin/pre hook" <<'MOCK'
#!/bin/bash
test "$WICK_BUILD_PHASE" = before || exit 99
echo before >> "$TRACE"
exit "${PRE_EXIT:-0}"
MOCK
cat >"$tmp/bin/post hook" <<'MOCK'
#!/bin/bash
test "$WICK_BUILD_PHASE" = after || exit 99
echo "after:$WICK_BUILD_EXIT_CODE" >> "$TRACE"
exit "${POST_EXIT:-0}"
MOCK
chmod +x "$tmp/bin/"*
pre="$tmp/bin/pre hook"
post="$tmp/bin/post hook"
args=(--src "$tmp/src" --ref develop --no-pull)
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
run_deploy 75 "${args[@]}" --low-resource --before-build "$pre" --before-build "$pre" --after-build "$post" --after-build "$post"
test "$(cat "$TRACE")" = $'before\nbefore\ngo\nnpm\ndf\nafter:75\nafter:75'
PRE_EXIT=23 run_deploy 23 "${args[@]}" --low-resource --before-build "$pre" --after-build "$post"
test "$(cat "$TRACE")" = $'before\nafter:23'
POST_EXIT=31 run_deploy 75 "${args[@]}" --low-resource --after-build "$post"
test "$(cat "$TRACE")" = $'go\nnpm\ndf\nafter:75'

exec 8>"$XDG_STATE_HOME/wick-build/limited.lock"
flock -n 8
run_deploy 75 "${args[@]}" --low-resource --before-build "$pre" --after-build "$post"
test ! -s "$TRACE"
grep -q 'A limited build is already running' "$tmp/output"
flock -u 8
exec 8>&-

run_deploy 0 "${args[@]}" --before-build "$pre" --after-build "$post"
test "$(cat "$TRACE")" = $'before\nafter:0'
POST_EXIT=31 run_deploy 31 "${args[@]}" --before-build "$pre" --after-build "$post"
test "$(cat "$TRACE")" = $'before\nafter:0'
run_deploy 0 "${args[@]}" --dry-run --before-build "$pre" --after-build "$post"
test ! -s "$TRACE"
grep -q 'dry-run: hook not executed' "$tmp/output"
run_deploy 0 "${args[@]}"
test ! -s "$TRACE"
run_deploy 2 "${args[@]}" --before-build 'echo unsafe'
test ! -s "$TRACE"
run_deploy 2 "${args[@]}" --after-build
test ! -s "$TRACE"
run_deploy 1 status --after-build "$post"
test ! -s "$TRACE"
echo 'PASS: ordered hooks, failures, lock, dry-run, validation and standard success'
