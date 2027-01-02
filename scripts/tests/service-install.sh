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
mkdir -p "$HOME/.local/bin" "$HOME/.wick-agent" "$tmp/bin" "$SRC/plugins/service/fixture_service"
printf 'module github.com/yogasw/wick\n\ngo 1.26\n' > "$SRC/go.mod"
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
  'plugin list') [[ ! -e "$PLUGIN_STATE" ]] || printf '%s service 0.1.0 arch:yes signed:valid enabled\n' "$(cat "$PLUGIN_STATE")" ;;
  'plugin install --expect-service fixture_service fixture_service')
    test ! -e fixture_service
    test -z "${WICK_PLUGIN_CATALOG:-}"
    ! read -r token
    echo install-marketplace >> "$TRACE"
    [[ ${INSTALL_FAILURE:-0} == 0 ]] || exit 71
    printf "%s" "$4" > "$PLUGIN_STATE"
    ;;
  "plugin install --expect-service fixture_service $SRC/plugins/bin/fixture_service-0.1.0-linux-amd64.zip")
    test -f "$5"
    echo install-source >> "$TRACE"
    printf "%s" "$4" > "$PLUGIN_STATE"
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
  'test ./service/fixture_service/...') echo source-test >> "$TRACE" ;;
  *) exit 83 ;;
esac
MOCK
cat > "$tmp/bin/wick" <<'MOCK'
#!/bin/bash
case "$*" in 'plugin build --kind service fixture_service --target linux/amd64') ;; *) exit 84;; esac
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

rm -f "$PLUGIN_STATE"
INSTALL_FAILURE=1 run 1 sh -s -- --with-service fixture_service < "$scripts/install.sh"
test "$(cat "$TRACE")" = $'start\ninstall-marketplace'
# Wrong platform and an accidentally supplied token do not install or log it.
TERMUX_VERSION=fixture run 2 sh -s -- --with-service fixture_service < "$scripts/install.sh"
test ! -s "$TRACE"
MOCK_OS=Darwin run 2 sh -s -- --with-service fixture_service < "$scripts/install.sh"
test ! -s "$TRACE"
run 2 sh -s -- --with-service fixture_service wickpair1.fixture_secret < "$scripts/install.sh"
! grep -q fixture_secret "$tmp/output"
# Source entrypoint: dry run and low-resource refusal change nothing.
run 0 bash "$scripts/deploy-from-source.sh" --src "$SRC" --no-pull --with-service fixture_service --dry-run
test ! -s "$TRACE"
run 1 bash "$scripts/deploy-from-source.sh" --src "$SRC" --no-pull --with-service fixture_service --low-resource
test ! -s "$TRACE"
run 2 bash "$scripts/deploy-from-source.sh" --src "$SRC" --no-pull --with-service fixture_service wickpair1.fixture_secret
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
echo 'PASS: generic service handoff (release and source), no token ingress, no replacement, dry run and unsupported platforms'
