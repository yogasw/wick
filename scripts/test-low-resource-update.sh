#!/usr/bin/env bash
# Exercise the actual deployment decisions without invoking a live reload.
set -euo pipefail
cd "$(dirname "$0")/.."
script=scripts/deploy-from-source.sh
bash -n "$script"
order=$(sed -n '/^run_limited_build() (/,/^  available_mib()/p' "$script" |
  grep -E '^  (preflight_cache_cleanup|run_before_build_hooks)$')
[[ $order == $'  preflight_cache_cleanup\n  run_before_build_hooks' ]]
policy=$(sed -n '/^  local skip_deb=0$/,/^  fi$/p' "$script")
[[ -n $policy ]]
check_policy() {
  local LOW_RESOURCE=$1 NOINSTALL=$2 installed=$3 OS=$4
  eval "$policy"
  [[ $skip_deb == "$5" ]]
}
check_policy 1 0 1 linux 1
check_policy 1 0 0 linux 0
check_policy 1 1 1 linux 0
check_policy 0 0 1 linux 0
check_policy 1 0 1 darwin 0
grep -Fq 'env WICK_DEPLOY_SKIP_DEB="$skip_deb" WICK_BUILD_SOURCE_DIR=' "$script"
grep -Fq 'os.Getenv("WICK_DEPLOY_SKIP_DEB") == "1" && !cfg.Installer' internal/builder/builder.go
