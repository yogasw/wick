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
test "$(cat "$TRACE")" = $'go\nnpm\nbefore\nbefore\ndf\nafter:75\nafter:75'
PRE_EXIT=23 run_deploy 23 "${args[@]}" --low-resource --before-build "$pre" --after-build "$post"
test "$(cat "$TRACE")" = $'go\nnpm\nbefore\nafter:23'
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
# The default connector profile uses a fresh --src with a pre-hook that
# creates its parent only on an actual run. An existing app scaffold exposed
# an unconditional cd into the nonexistent dry-run checkout.
mkdir -p "$HOME/wick-agent"
printf 'name: wick-agent\nversion: 1.0.0\n' > "$HOME/wick-agent/wick.yml"
# Toolchain probes in the old path are mocked to reproduce the actual
# missing-directory failure without downloads or installed-tool dependencies.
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
test "$*" = '-fsSL https://go.dev/VERSION?m=text' || exit 96
echo go1.26.4
MOCK
cat >"$tmp/bin/node" <<'MOCK'
#!/bin/bash
test "$1" = -v || exit 96
echo v20.0.0
MOCK
chmod +x "$tmp/bin/go" "$tmp/bin/curl" "$tmp/bin/node"
fresh="$tmp/never-cloned/source"
run_deploy 0 --src "$fresh" --ref test-feature --low-resource --swap-mib 640 --dry-run --before-build "$pre" --after-build "$post"
test ! -e "$tmp/never-cloned"
test ! -s "$TRACE"
grep -Fq "clone wick (test-feature) -> $fresh" "$tmp/output"
grep -Fq "git clone --quiet --depth 1 --single-branch --no-tags --branch test-feature" "$tmp/output"
grep -q 'source-dependent checks and exact build commands require a real checkout' "$tmp/output"
grep -q 'planned: install/reload' "$tmp/output"
grep -q 'dry-run: hook not executed' "$tmp/output"
run_deploy 0 --src "$fresh" --ref test-feature --low-resource --dry-run --no-install
test ! -e "$tmp/never-cloned"
test ! -s "$TRACE"
grep -q 'planned: leave the result in bin/' "$tmp/output"
! grep -q 'planned: install/reload' "$tmp/output"
run_deploy 0 --src "$fresh" --ref test-feature --dry-run --no-install
grep -Fq "git clone --quiet --branch test-feature" "$tmp/output"
! grep -q -- '--depth 1' "$tmp/output"
test ! -e "$tmp/never-cloned"
echo 'PASS: ordered hooks, failures, lock, dry-run, validation, shallow and standard clone preview'

# Exercise the same CLI entry point as a Deploy from Source plugin profile.
# Build/test/install are stubbed; Git really clones an isolated local fixture.
mkdir -p "$tmp/plugin-origin/plugins/service/control_plane"
printf 'name: wick-agent\n' >"$tmp/plugin-origin/wick.yml"
printf 'module fixture\n\ngo 1.26\n' >"$tmp/plugin-origin/go.mod"
printf '0.1.0\n' >"$tmp/plugin-origin/plugins/service/control_plane/VERSION"
git -C "$tmp/plugin-origin" init -q -b develop
git -C "$tmp/plugin-origin" add .
git -C "$tmp/plugin-origin" -c user.name=Test -c user.email=test@example.test commit -qm fixture
export PLUGIN_WORK="$tmp/plugin-checkout"
export REAL_GIT
REAL_GIT=$(command -v git)
cat >"$tmp/bin/git" <<'MOCK'
#!/bin/bash
if [[ ${1:-} == clone ]]; then
  test -f "$PLUGIN_WORK/.owned-by-hook" || exit 96
  echo clone >> "$TRACE"
  # Real Git requires an empty destination.
  rm -- "$PLUGIN_WORK/.owned-by-hook"
elif [[ ${1:-} == -C && ${3:-} == pull ]]; then
  exit 96
fi
exec "$REAL_GIT" "$@"
MOCK
cat >"$tmp/bin/go" <<'MOCK'
#!/bin/bash
case "${1:-}" in
  test)
    test "$2" = ./plugins/service/control_plane/... || exit 96
    echo test >> "$TRACE"
    exit "${TEST_EXIT:-0}" ;;
  mod)
    test "$2" = edit && test "$3" = -replace || exit 96
    printf 'temporary replace\n' > go.mod ;;
  env) echo linux ;;
  clean) echo go >> "$TRACE" ;;
  *) exit 96 ;;
esac
MOCK
cat >"$tmp/bin/wick" <<'MOCK'
#!/bin/bash
set -e
test "$1 $2 $3 $4 $5 $6" = 'plugin build --kind service control_plane --target'
printf 'build\n' >> "$TRACE"
mkdir -p bin
printf 'fixture\n' >"bin/control_plane-0.1.0-${7//\//-}.zip"
MOCK
cat >"$tmp/bin/wick-agent" <<'MOCK'
#!/bin/bash
set -e
case "$1 $2" in
  'plugin install') test -f "$3"; echo install >> "$TRACE" ;;
  'plugin list') echo 'control_plane service 0.1.0' ;;
  *) exit 96 ;;
esac
MOCK
cat >"$tmp/bin/plugin-pre" <<'MOCK'
#!/bin/bash
set -e
test "$WICK_BUILD_PHASE" = before
test ! -e "$PLUGIN_WORK"
mkdir -- "$PLUGIN_WORK"
touch -- "$PLUGIN_WORK/.owned-by-hook"
echo before >> "$TRACE"
exit "${PRE_EXIT:-0}"
MOCK
cat >"$tmp/bin/plugin-post" <<'MOCK'
#!/bin/bash
set -e
test "$WICK_BUILD_PHASE" = after
echo "after:$WICK_BUILD_EXIT_CODE" >> "$TRACE"
if test -f "$PLUGIN_WORK/go.mod"; then
  grep -qx 'module fixture' "$PLUGIN_WORK/go.mod"
fi
rm -rf -- "$PLUGIN_WORK"
exit "${POST_EXIT:-0}"
MOCK
chmod +x "$tmp/bin/"*
plugin_args=(plugins --dir "$PLUGIN_WORK" --git "$tmp/plugin-origin" --branch develop
  --wick "$tmp/src" --app wick-agent --clean-caches
  --before-build "$tmp/bin/plugin-pre" --after-build "$tmp/bin/plugin-post" control_plane)
run_deploy 0 "${plugin_args[@]}"
test "$(cat "$TRACE")" = $'before\nclone\ntest\nbuild\ninstall\ngo\nnpm\nafter:0'
test ! -e "$PLUGIN_WORK"
TEST_EXIT=24 POST_EXIT=31 run_deploy 24 "${plugin_args[@]}"
test "$(cat "$TRACE")" = $'before\nclone\ntest\nafter:24'
test ! -e "$PLUGIN_WORK"
PRE_EXIT=23 run_deploy 23 "${plugin_args[@]}"
test "$(cat "$TRACE")" = $'before\nafter:23'
test ! -e "$PLUGIN_WORK"
POST_EXIT=31 run_deploy 31 "${plugin_args[@]}"
test "$(cat "$TRACE")" = $'before\nclone\ntest\nbuild\ninstall\ngo\nnpm\nafter:0'
test ! -e "$PLUGIN_WORK"
run_deploy 0 "${plugin_args[@]}" --dry-run
test ! -s "$TRACE"
test ! -e "$PLUGIN_WORK"
grep -q 'dry-run: hook not executed' "$tmp/output"
echo 'PASS: plugin profile ordering, install verification, failure cleanup, and dry-run'
