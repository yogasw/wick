#!/usr/bin/env bash
# Tests the release entry point with a synthetic plugin tree and remote tags.
set -euo pipefail
selector=$(cd -- "$(dirname -- "$0")" && pwd)/select-release-plugins.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/plugins/tool/tunnel" "$tmp/plugins/connector/no-version" "$tmp/bin"
touch "$tmp/plugins/tool/tunnel/main.go" "$tmp/plugins/connector/no-version/main.go"
printf '0.1.1\n' > "$tmp/plugins/tool/tunnel/VERSION"
cat > "$tmp/bin/git" <<'MOCK'
#!/usr/bin/env bash
if [[ "$*" != 'ls-remote --tags --refs origin' ]]; then exit 99; fi
printf 'queried\n' >> "$TAG_CALLS"
if [[ -n "${TAGS:-}" ]]; then printf '%s\n' "$TAGS"; fi
MOCK
chmod +x "$tmp/bin/git"
export PATH="$tmp/bin:$PATH"
cd "$tmp/plugins"
export GITHUB_OUTPUT="$tmp/output" TAG_CALLS="$tmp/tag-calls"
run() {
  : > "$GITHUB_OUTPUT"
  : > "$TAG_CALLS"
  env EVENT=workflow_dispatch PLUGIN_NAME=all PLUGIN_KIND=auto FORCE=true FORCE_ALL=false CATALOG_ONLY=false CORE_VERSION= TAGS= \
    "$@" bash "$selector" > "$tmp/log" 2>&1
}
output_has() { grep -Fxq "$1" "$GITHUB_OUTPUT"; }
run PLUGIN_NAME=tunnel
output_has 'matrix={"include":[{"kind":"tool","name":"tunnel"}]}'
output_has 'full_test=false'
if run PLUGIN_KIND=connector PLUGIN_NAME=tunnel; then exit 1; fi
grep -Fq "Available kind(s) for 'tunnel': tool" "$tmp/log"
test ! -s "$TAG_CALLS"
if run PLUGIN_NAME=no-version; then exit 1; fi
grep -Fq 'must contain main.go and VERSION' "$tmp/log"
test ! -s "$TAG_CALLS"
if run PLUGIN_NAME=../tunnel; then exit 1; fi
test ! -s "$TAG_CALLS"
if run PLUGIN_NAME=tunnel PLUGIN_KIND=../../tool; then exit 1; fi
test ! -s "$TAG_CALLS"
if run PLUGIN_NAME=missing; then exit 1; fi
test ! -s "$TAG_CALLS"
run PLUGIN_NAME=tunnel TAGS=$'oid\trefs/tags/tunnel/v0.1.1'
output_has 'any=true'
output_has 'force=true'
test ! -s "$TAG_CALLS"
run PLUGIN_NAME=tunnel FORCE=false TAGS=$'oid\trefs/tags/tunnel/v0.1.1'
output_has 'any=false'
output_has 'force=false'
run TAGS=$'oid\trefs/tags/tunnel/v0.1.1'
output_has 'any=false'
output_has 'force=false'
run FORCE_ALL=true TAGS=$'oid\trefs/tags/tunnel/v0.1.1'
output_has 'any=true'
output_has 'force=true'
run EVENT=repository_dispatch FORCE_ALL=true TAGS=$'oid\trefs/tags/tunnel/v0.1.1'
output_has 'any=false'
output_has 'force=false'
run PLUGIN_NAME=tunnel FORCE=false TAGS=$'oid\trefs/tags/other-tunnel/v0.1.1\noid\trefs/tags/tunnel/v0x1x1'
output_has 'any=true'
run PLUGIN_NAME=tunnel FORCE=true TAGS=$'oid\trefs/tags/tunnel/v0.1.1'
output_has 'any=true'
test ! -s "$TAG_CALLS"
run CATALOG_ONLY=true
output_has 'catalog_only=true'
output_has 'any=false'
test ! -s "$TAG_CALLS"
if run CATALOG_ONLY=true FORCE_ALL=true; then exit 1; fi
if run CATALOG_ONLY=true PLUGIN_NAME=tunnel; then exit 1; fi
run EVENT=repository_dispatch CORE_VERSION=v1.2.3
output_has 'full_test=true'
run EVENT=repository_dispatch
output_has 'full_test=false'
run
output_has 'full_test=false'
mkdir -p connector/tunnel
touch connector/tunnel/main.go
printf '0.1.1\n' > connector/tunnel/VERSION
if run PLUGIN_NAME=tunnel; then exit 1; fi
grep -Fq 'exists in multiple kinds' "$tmp/log"
test ! -s "$TAG_CALLS"
printf 'Release selection regressions passed.\n'
