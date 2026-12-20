#!/usr/bin/env bash
# Deploy the whole Wick Control Plane to Cloudflare in one go:
#   1. KMS Worker          (wick-control-plane-kms)
#   2. Private signer      (wick-control-plane-private-command-signer)
#   3. Dashboard build + management Worker (wick-control-plane-management),
#      which serves the dashboard and /v1/* from the same origin.
#
# Settings live in deploy.env next to this script (copy deploy.env.example).
# Secrets are never read from that file: put them once with wrangler, see
# deploy.env.example. The script stops at the first problem.
#
#   ./deploy.sh            deploy everything
#   ./deploy.sh --dry-run  build and validate every Worker, upload nothing
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
dry=0
case "${1:-}" in
  "") ;;
  --dry-run) dry=1 ;;
  -h|--help) sed -n '2,13p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit 0 ;;
  *) echo "unknown option: $1 (use --dry-run or nothing)" >&2; exit 2 ;;
esac

fail() { echo "deploy: $*" >&2; exit 1; }
step() { printf '\n== %s\n' "$*"; }

# --- tools -----------------------------------------------------------------
if command -v wrangler >/dev/null 2>&1; then wrangler=(wrangler)
elif command -v bunx >/dev/null 2>&1; then wrangler=(bunx wrangler@4)
elif command -v npx >/dev/null 2>&1; then wrangler=(npx --yes wrangler@4)
else fail "wrangler not found: install Node (npx) or Bun (bunx)"; fi
command -v node >/dev/null 2>&1 || fail "node is required to build the dashboard"

# --- settings --------------------------------------------------------------
env_file="$here/deploy.env"
if (( dry )) && [[ ! -f $env_file ]]; then
  env_file="$here/deploy.env.example"
fi
[[ -f $env_file ]] || fail "missing $env_file (cp deploy.env.example deploy.env and fill it in)"
# shellcheck disable=SC1090
set -a; source "$env_file"; set +a

host_re='^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,}$'
[[ ${WORKSPACE_ID:-} =~ ^[A-Za-z0-9_-]{1,64}$ ]] || fail "WORKSPACE_ID: letters, digits, _ or -, max 64"
[[ ${DASHBOARD_HOST:-} =~ $host_re ]] || fail "DASHBOARD_HOST must be a hostname, e.g. cp.example.com"
[[ ${MACHINE_HOST:-} =~ $host_re ]] || fail "MACHINE_HOST must be a hostname, e.g. cp-node.example.com"
[[ $DASHBOARD_HOST != "$MACHINE_HOST" ]] || fail "DASHBOARD_HOST and MACHINE_HOST must differ (devices cannot pass Access)"
[[ ${ACCESS_TEAM_URL:-} =~ ^https://[a-z0-9-]+\.cloudflareaccess\.com$ ]] || fail "ACCESS_TEAM_URL must be https://<team>.cloudflareaccess.com"
[[ -n ${ACCESS_AUDIENCE:-} ]] || fail "ACCESS_AUDIENCE is empty (Access application AUD tag)"
[[ -n ${ACCESS_OWNER_SUB:-} ]] || fail "ACCESS_OWNER_SUB is empty (owner identity sub, not an email)"
DASHBOARD_MODE=${DASHBOARD_MODE:-manage}
[[ $DASHBOARD_MODE == manage || $DASHBOARD_MODE == readonly ]] || fail "DASHBOARD_MODE must be manage or readonly"
origin="https://$DASHBOARD_HOST"

if (( ! dry )); then
  step "Cloudflare login"
  "${wrangler[@]}" whoami >/dev/null 2>&1 || fail "not logged in: run '${wrangler[*]} login' first"
fi

# Rendered configs live next to their base config (relative paths keep
# working), are ignored by git and removed on exit.
rendered=()
cleanup() { rm -f "${rendered[@]}"; }
trap cleanup EXIT
render() { # base output top-lines [appendix]
  local base=$1 out=$2 top=$3 tail=${4:-}
  { printf '%s\n' "$top"; cat "$base"; printf '%s\n' "$tail"; } >"$out"
  rendered+=("$out")
}
deploy() { # config vars...
  local config=$1; shift
  local args=(deploy -c "$config")
  local v; for v in "$@"; do args+=(--var "$v"); done
  if (( dry )); then args+=(--dry-run --outdir "$here/.deploy-out/$(basename "$config" .toml)"); fi
  "${wrangler[@]}" "${args[@]}"
}
access_vars=(
  "WORKSPACE_ID:$WORKSPACE_ID" "DASHBOARD_ORIGIN:$origin"
  "ACCESS_TEAM_URL:$ACCESS_TEAM_URL" "ACCESS_AUDIENCE:$ACCESS_AUDIENCE" "ACCESS_OWNER_SUB:$ACCESS_OWNER_SUB"
)

# --- 1. KMS ------------------------------------------------------------------
step "1/3 KMS Worker"
deploy "$here/kms/wrangler.toml"

# --- 2. signer ---------------------------------------------------------------
step "2/3 private command signer"
signer="$here/worker/.deploy.command-signer.toml"
render "$here/worker/wrangler.command-signer.toml" "$signer" ""
deploy "$signer" "COMMAND_SIGNER_ENABLED:true" "${access_vars[@]}"
if (( ! dry )); then
  "${wrangler[@]}" secret list -c "$signer" 2>/dev/null | grep -q '"COMMAND_SIGNING_JWK"' ||
    fail "signer secret COMMAND_SIGNING_JWK is not set. Run once:
  ${wrangler[*]} secret put COMMAND_SIGNING_JWK -c worker/wrangler.command-signer.toml
then run ./deploy.sh again. (Management is not deployed until the signer can sign.)"
fi

# --- 3. dashboard + management -----------------------------------------------
step "3/3 dashboard build"
(
  cd "$here/dashboard"
  if command -v npm >/dev/null 2>&1; then npm ci --no-audit --no-fund; npm run build
  else bun install; bun run build; fi
)
[[ -f $here/dashboard/dist/index.html ]] || fail "dashboard build produced no dist/index.html"

step "3/3 management Worker (dashboard + /v1)"
management="$here/worker/.deploy.wrangler.toml"
render "$here/worker/wrangler.toml" "$management" \
"routes = [
  { pattern = \"$DASHBOARD_HOST\", custom_domain = true },
  { pattern = \"$MACHINE_HOST\", custom_domain = true },
]" \
'
[[services]]
binding = "COMMAND_SIGNER"
service = "wick-control-plane-private-command-signer"
entrypoint = "PrivateCommandSigner"

[[services]]
binding = "KMS_REVOKER"
service = "wick-control-plane-kms"
entrypoint = "ManagementNodeRevoker"'
deploy "$management" "${access_vars[@]}" "DASHBOARD_MODE:$DASHBOARD_MODE"

if (( dry )); then
  step "dry run OK: nothing was uploaded (bundles in .deploy-out/)"
else
  step "done"
  echo "Owner dashboard: $origin (behind Cloudflare Access, mode: $DASHBOARD_MODE)"
  echo "Device endpoint: https://$MACHINE_HOST (no Access; pairing and node tokens)"
fi
