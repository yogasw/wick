#!/usr/bin/env bash
# Run synthetic review checks only. No install, Cloudflare login or deployment.
set -euo pipefail

usage() {
  printf '%s\n' "Usage: bash plugins/service/control_plane/check-local.sh [--workerd] [--browser]" \
    "Go 1.26+ and Node 24+ are required; optional runtime dependencies must already be installed."
}

workerd=0
browser=0
while (( $# )); do
  case "$1" in
    --workerd) workerd=1 ;;
    --browser) browser=1 ;;
    -h|--help) usage; exit 0 ;;
    *) usage >&2; exit 2 ;;
  esac
  shift
done

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
cd "$root"

if (( workerd )); then
  bin=${WORKERD_BIN:-workerd}
  if ! resolved=$(command -v "$bin"); then
    echo "Set WORKERD_BIN to a local Workerd executable." >&2
    exit 2
  fi
  export WORKERD_BIN=$(cd "$(dirname "$resolved")" && pwd)/$(basename "$resolved")
fi
if (( browser )) && [[ ! -x plugins/service/control_plane/dashboard/node_modules/.bin/playwright ]]; then
  echo "Install locked dashboard dependencies and Chromium before --browser." >&2
  exit 2
fi

go test -race -count=1 ./plugins/service/control_plane/...
go vet ./plugins/service/control_plane/...
if [[ -x plugins/service/control_plane/node_modules/.bin/tsc ]]; then
  (cd plugins/service/control_plane && node_modules/.bin/tsc -p tsconfig.json)
else
  echo "skip typecheck: run 'bun install' in plugins/service/control_plane first" >&2
fi
node --test plugins/service/control_plane/worker/test/*.test.ts plugins/service/control_plane/{kms,sync,tools}/*.test.ts
dashboard=plugins/service/control_plane/dashboard
if find "$dashboard/src" "$dashboard/test" "$dashboard/e2e" -type f -name '*.js' -print -quit | grep -q .; then
  echo "Dashboard source and tests must use TypeScript, not JavaScript." >&2
  exit 1
fi
if [[ -x "$dashboard/node_modules/.bin/tsc" ]]; then
  (cd "$dashboard" && npm run typecheck && npm run build)
else
  echo "skip dashboard typecheck/build: run npm ci in $dashboard first" >&2
fi
node --test "$dashboard"/test/*.test.ts
bash plugins/service/control_plane/tools/complete-local-baseline-test.sh

if (( workerd )); then
  node plugins/service/control_plane/sync/staging-smoke.ts
  node plugins/service/control_plane/sync/key-envelope-smoke.ts
  node plugins/service/control_plane/sync/chunk-progress-smoke.ts
  node plugins/service/control_plane/worker/smoke/baseline-policy-workerd.ts
  node plugins/service/control_plane/worker/smoke/workerd.ts
fi
if (( browser )); then
  cd plugins/service/control_plane/dashboard
  npm run e2e -- --workers=1 --timeout=90000
fi
