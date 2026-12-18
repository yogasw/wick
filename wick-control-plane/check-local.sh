#!/usr/bin/env bash
# Run synthetic review checks only. No install, Cloudflare login or deployment.
set -euo pipefail

usage() {
  printf '%s\n' "Usage: bash wick-control-plane/check-local.sh [--workerd] [--browser]" \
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

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
export GOWORK=off

if (( workerd )); then
  bin=${WORKERD_BIN:-workerd}
  if ! resolved=$(command -v "$bin"); then
    echo "Set WORKERD_BIN to a local Workerd executable." >&2
    exit 2
  fi
  export WORKERD_BIN=$(cd "$(dirname "$resolved")" && pwd)/$(basename "$resolved")
fi
if (( browser )) && [[ ! -x wick-control-plane/dashboard/node_modules/.bin/playwright ]]; then
  echo "Install locked dashboard dependencies and Chromium before --browser." >&2
  exit 2
fi

go test -race -count=1 ./internal/controlplane/...
go vet ./internal/controlplane/...
node --test wick-control-plane/worker/test/*.test.mjs wick-control-plane/{kms,sync}/*.test.mjs
node --test wick-control-plane/dashboard/test/*.test.js

if (( workerd )); then
  node wick-control-plane/sync/staging-smoke.mjs
  node wick-control-plane/worker/smoke/workerd.mjs
fi
if (( browser )); then
  cd wick-control-plane/dashboard
  npm run e2e -- --workers=1 --timeout=90000
fi
