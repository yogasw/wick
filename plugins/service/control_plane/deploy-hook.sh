#!/usr/bin/env bash
# Service deploy hook, run by scripts/deploy-from-source.sh --with-service control_plane
# after the plugin is built/installed. Builds the control-plane Worker bundles and
# uploads only the changed ones (tools/worker-deploy.ts). --dry-run prints the plan.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
dry=0; for a in "$@"; do [ "$a" = --dry-run ] && dry=1; done
file=${CONTROL_PLANE_WORKERS_FILE:-$here/deploy.workers.json}
if [ ! -f "$file" ]; then echo "control plane Workers: skipped, no $file (copy deploy.workers.example.json)"; exit 0; fi
if [ "$dry" = 0 ] && { [ -z "${CLOUDFLARE_API_TOKEN:-}" ] || [ -z "${CLOUDFLARE_ACCOUNT_ID:-}" ]; }; then
  echo "control plane Workers: skipped, CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID are not both set in the environment"; exit 0
fi
command -v node >/dev/null 2>&1 || { echo "control plane Workers: skipped, node >= 24 is required"; exit 0; }
cd "$here"
if [ ! -d node_modules/esbuild ]; then
  command -v bun >/dev/null 2>&1 || { echo "control plane Workers: skipped, bun is required to install esbuild"; exit 0; }
  bun install --frozen-lockfile >/dev/null
fi
exec node tools/worker-deploy.ts "$@"
