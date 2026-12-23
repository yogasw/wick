#!/usr/bin/env bash
# Exercise the orchestration with synthetic native commands, never real data.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/complete-local-baseline.sh"
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
state="$tmp/state"
custody="$tmp/custody"
mkdir "$state" "$custody"
digest=$(printf '%064d' 1)
fixture_proposal="$state/baseline-setup-$digest.json"
touch "$fixture_proposal"
trace="$tmp/calls"
prepare_only=false
fail_on=
native() {
  echo "$1" >> "$trace"
  if [[ $1 == "$fail_on" ]]; then return 1; fi
  case "$1" in
    fetch-baseline-setup) printf '%s\n' "$fixture_proposal";;
    attest-local-baseline-custody) touch "$5";;
    import-baseline) printf '{"policy":{"policy":{"envelope_sha256":"%s"}}}' "$digest" > "$state/baseline-provisioning.json";;
  esac
}

fail_on=publish-baseline-envelope
if complete; then exit 1; fi
[[ $(cat "$trace") == publish-baseline-envelope ]]
: > "$trace"
fail_on=fetch-baseline-setup
rc=0
complete || rc=$?
[[ $rc == 75 && $(cat "$trace") == $'publish-baseline-envelope\nfetch-baseline-setup' ]]
: > "$trace"
fail_on=
prepare_only=true
complete
[[ $(cat "$trace") == $'publish-baseline-envelope\nfetch-baseline-setup\nattest-local-baseline-custody\nimport-baseline' ]]
: > "$trace"
prepare_only=false
complete
[[ $(cat "$trace") == backup-baseline ]]
: > "$trace"
digest=$(printf '%064d' 2)
if complete; then exit 1; fi
[[ ! -s $trace ]]
echo "Local baseline runner regression checks passed."
