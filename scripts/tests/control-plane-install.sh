#!/usr/bin/env bash
# Run the actual installer entrypoints in a fixture, with no network, daemon,
# real plugin installation, build, pairing token prompt or user DB.
set -euo pipefail
scripts="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export HOME="$tmp/home" TRACE="$tmp/trace" PLUGIN_STATE="$tmp/plugin-state" SRC="$tmp/source"
export PATH="$tmp/bin:$PATH" VERSION=v1.0.0
unset TERMUX_VERSION PREFIX TOKEN APP REPO WICK_PLUGIN_CATALOG WICK_DEPLOY_BEFORE_HOOKS_DONE WICK_DEPLOY_PREFLIGHT_CLEANED
mkdir -p "$HOME/.local/bin" "$HOME/.wick-agent" "$tmp/bin" "$SRC/plugins/service/control_plane" "$SRC/plugins/service/fixture_service"
printf 'module github.com/yogasw/wick\n\ngo 1.26\n' > "$SRC/go.mod"
printf '0.1.0\n' > "$SRC/plugins/service/control_plane/VERSION"
printf '0.1.0\n' > "$SRC/plugins/service/fixture_service/VERSION"
git -C "$SRC" init -q
git -C "$SRC" add .
git -C "$SRC" -c user.name=Fixture -c user.email=fixture@example.test commit -qm fixture
git -C "$SRC" rev-parse HEAD > "$HOME/.wick-agent/built-commit"

cat > "$tmp/bin/uname" <<'MOCK'
#!/bin/sh
case "${1:-}" in -s) echo "${MOCK_OS:-Linux}";; -m) echo x86_64;; *) echo Linux;; esac
MOCK
cat > "$tmp/bin/curl" <<'MOCK'
#!/bin/sh
case "$*" in *github.com/repos/sorenisanerd/gotty/releases/latest*) echo '{"tag_name": "v1.0.0"}';; *) echo "unexpected network" >&2; exit 80;; esac
MOCK
cat > "$HOME/.local/bin/gotty" <<'MOCK'
#!/bin/sh
echo 'gotty 1.0.0'
MOCK
ln -s "$HOME/.local/bin/gotty" "$tmp/bin/gotty"
cat > "$tmp/bin/wick-agent-gate" <<'MOCK'
#!/bin/sh
exit 81
MOCK
cat > "$tmp/bin/wick-agent" <<'MOCK'
#!/bin/bash
set -e
case "$*" in
  --version|version) echo 'wick-agent version 1.0.0 (wick test)' ;;
  start) echo start >> "$TRACE" ;;
  'plugin --help') [[ ${OLD_CORE:-0} == 0 ]] && echo 'control-plane-status'; true ;;
  'plugin list') [[ ! -e "$PLUGIN_STATE" ]] || printf '%s service 0.1.0 arch:yes signed:valid enabled\n' "$(cat "$PLUGIN_STATE")" ;;
  'plugin install --expect-service control_plane control_plane'|'plugin install --expect-service fixture_service fixture_service')
    test ! -e control_plane
    test -z "${WICK_PLUGIN_CATALOG:-}"
    ! read -r token
    echo install-marketplace >> "$TRACE"
    [[ ${INSTALL_FAILURE:-0} == 0 ]] || exit 71
    printf "%s" "$4" > "$PLUGIN_STATE"
    ;;
  "plugin install --expect-service control_plane $SRC/plugins/bin/control_plane-0.1.0-linux-amd64.zip"|"plugin install --expect-service fixture_service $SRC/plugins/bin/fixture_service-0.1.0-linux-amd64.zip")
    test -f "$5"
    echo install-source >> "$TRACE"
    printf "%s" "$4" > "$PLUGIN_STATE"
    ;;
  'plugin control-plane-status')
    echo check >> "$TRACE"
    ! read -r token
    test -e "$PLUGIN_STATE"
    [[ ${UNSUPPORTED_PLUGIN:-0} == 0 ]]
    ;;
  *) echo "unexpected Wick command" >&2; exit 82 ;;
esac
MOCK
cat > "$tmp/bin/pgrep" <<'MOCK'
#!/bin/sh
echo $$
MOCK
cat > "$tmp/bin/go" <<'MOCK'
#!/bin/bash
case "$*" in
  'env GOVERSION') echo go1.26.0 ;;
  'env GOPATH') echo "$HOME/go" ;;
  'test ./service/control_plane/...'|'test ./service/fixture_service/...') echo source-test >> "$TRACE" ;;
  *) exit 83 ;;
esac
MOCK
cat > "$tmp/bin/wick" <<'MOCK'
#!/bin/bash
case "$*" in 'plugin build --kind service control_plane --target linux/amd64'|'plugin build --kind service fixture_service --target linux/amd64') ;; *) exit 84;; esac
echo source-build >> "$TRACE"
mkdir -p bin
touch "bin/$5-0.1.0-linux-amd64.zip"
MOCK
chmod +x "$tmp/bin/"* "$HOME/.local/bin/gotty"
run() {
  local expected=$1 rc=0; shift
  : > "$TRACE"
  "$@" > "$tmp/output" 2>&1 || rc=$?
  if [[ $rc != "$expected" ]]; then cat "$tmp/output" >&2; echo "expected $expected got $rc" >&2; return 1; fi
}

# Official release entrypoint, same pipeline the Gate prints.
WICK_PLUGIN_CATALOG=https://example.invalid/catalog run 0 sh -s -- --control-plane < "$scripts/install.sh"
test "$(cat "$TRACE")" = $'start\ninstall-marketplace\ncheck'
grep -q 'control-plane-pair --confirm-exclusions' "$tmp/output"
# Existing plugin is never replaced. Unsupported existing plugin stops.
run 0 sh -s -- --control-plane < "$scripts/install.sh"
test "$(cat "$TRACE")" = $'start\ncheck'
UNSUPPORTED_PLUGIN=1 run 1 sh -s -- --control-plane < "$scripts/install.sh"
test "$(cat "$TRACE")" = $'start\ncheck'
OLD_CORE=1 run 1 sh -s -- --control-plane < "$scripts/install.sh"
test "$(cat "$TRACE")" = start
rm -f "$PLUGIN_STATE"
INSTALL_FAILURE=1 run 1 sh -s -- --control-plane < "$scripts/install.sh"
test "$(cat "$TRACE")" = $'start\ninstall-marketplace'
# Wrong platform and accidentally supplied Gate token do not install or log it.
TERMUX_VERSION=fixture run 2 sh -s -- --control-plane < "$scripts/install.sh"
test ! -s "$TRACE"
MOCK_OS=Darwin run 2 sh -s -- --control-plane < "$scripts/install.sh"
test ! -s "$TRACE"
TOKEN=wickpair1.fixture_secret run 2 sh -s -- --control-plane < "$scripts/install.sh"
test ! -s "$TRACE"
! grep -q fixture_secret "$tmp/output"
run 2 sh -s -- --control-plane wickpair1.fixture_secret < "$scripts/install.sh"
! grep -q fixture_secret "$tmp/output"

# Source entrypoint: already-current core means no actual core build or daemon.
run 0 bash "$scripts/deploy-from-source.sh" --src "$SRC" --no-pull --control-plane
test "$(cat "$TRACE")" = $'source-test\nsource-build\ninstall-source\ncheck'
run 0 bash "$scripts/deploy-from-source.sh" --src "$SRC" --no-pull --control-plane
test "$(cat "$TRACE")" = check
run 0 bash "$scripts/deploy-from-source.sh" --src "$SRC" --no-pull --control-plane --dry-run
test ! -s "$TRACE"
run 1 bash "$scripts/deploy-from-source.sh" --src "$SRC" --no-pull --control-plane --low-resource
test ! -s "$TRACE"
run 2 bash "$scripts/deploy-from-source.sh" --src "$SRC" --no-pull --control-plane wickpair1.fixture_secret
! grep -q fixture_secret "$tmp/output"
rm -f "$PLUGIN_STATE"
run 0 sh -s -- --with-service fixture_service < "$scripts/install.sh"
test "$(cat "$TRACE")" = $'start\ninstall-marketplace'
test "$(cat "$PLUGIN_STATE")" = fixture_service
run 0 sh -s -- --with-service fixture_service < "$scripts/install.sh"
test "$(cat "$TRACE")" = start
run 2 sh -s -- --with-service ../fixture_service < "$scripts/install.sh"
test ! -s "$TRACE"
rm -f "$PLUGIN_STATE"
run 0 bash "$scripts/deploy-from-source.sh" --src "$SRC" --no-pull --with-service fixture_service
test "$(cat "$TRACE")" = $'source-test\nsource-build\ninstall-source'
test "$(cat "$PLUGIN_STATE")" = fixture_service
run 1 bash "$scripts/deploy-from-source.sh" --src "$SRC" --no-pull --with-service fixture_service --no-install
test ! -s "$TRACE"
run 0 sh -s -- < "$scripts/install.sh"
test "$(cat "$TRACE")" = start
echo 'PASS: release/source handoff, no token ingress, capability check, no replacement, dry run and unsupported platforms'
