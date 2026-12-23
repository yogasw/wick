#!/usr/bin/env bash
# One explicitly authorized attempt. Native commands retain the same enrolled
# identity, validate owner signatures/custody, and enforce the exact R2 scope.
set -euo pipefail

usage() {
  echo "Usage: $0 /absolute/control_plane /private/state /private/credential /private/local-custody <approved-envelope-sha256> [--prepare-only]" >&2
}

native() {
  local operation=$1
  shift
  "$binary" node "$operation" --state "$state" --credential "$credential" "$@"
}

installed_matches_digest() {
  # Only a selector check; the native backup independently verifies every
  # signature, root pin, expiry and current authority. Never print the bundle.
  python3 - "$1" "$digest" <<'PY'
import json
import os
import stat
import sys
try:
    path, expected = sys.argv[1:]
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as f:
        st = os.fstat(f.fileno())
        if not stat.S_ISREG(st.st_mode) or st.st_size > 256 * 1024:
            sys.exit(1)
        bundle = json.load(f)
    policy = bundle["policy"]["policy"]
    if policy["envelope_sha256"] != expected:
        sys.exit(1)
except (OSError, ValueError, KeyError, TypeError):
    sys.exit(1)
PY
}

complete() {
  local installed="$state/baseline-provisioning.json"
  if [[ -e $installed || -L $installed ]]; then
    if ! installed_matches_digest "$installed"; then
      echo "A different or unreadable baseline package exists. Stop for reviewed recovery; nothing was overwritten." >&2
      return 1
    fi
    echo "Existing exact policy package found. Native runtime will revalidate it; setup steps are not repeated."
  else
    echo "Stage 1: publish exact retained encrypted recovery envelope."
    if ! native publish-baseline-envelope --approved-envelope-sha256 "$digest"; then
      echo "Envelope not acknowledged. Check exact Gate approval, device enrollment and machine ingress before retrying." >&2
      return 1
    fi

    echo "Stage 2: retrieve the signed policy from Gate."
    local proposal name package
    if ! proposal=$(native fetch-baseline-setup); then
      echo "Signed policy not confirmed. Keep the approved Gate setup open, check its status, then retry this same command. No database was uploaded." >&2
      return 75
    fi
    # Fetch prints exactly one protected content-addressed path; never evaluate
    # it or accept arbitrary paths, multiline output or an unrelated proposal.
    name=${proposal##*/}
    if [[ ! $name =~ ^baseline-setup-[a-f0-9]{64}\.json$ || $proposal != "$state/$name" || ! -f $proposal || -L $proposal ]]; then
      echo "Unexpected native proposal output; refusing to proceed." >&2
      return 1
    fi
    package="$custody/${name%.json}-custody.json"

    echo "Stage 3: verify same-device recovery custody."
    if [[ ! -e $package && ! -L $package ]]; then
      native attest-local-baseline-custody --proposal "$proposal" --package-out "$package" || return 1
    fi

    echo "Stage 4: import the exact signed package."
    native import-baseline --package "$package" || return 1
  fi
  if [[ $prepare_only == true ]]; then
    echo "Policy package present. No database upload requested."
    return 0
  fi

  echo "Stage 5: capture, encrypt and deliver the authorized full SQLite baseline."
  echo "The integrated source lifecycle and scratch mount must already be provisioned; this command never creates them or stops Wick."
  if ! native backup-baseline; then
    echo "Backup not verified. Check the native error and retry only the same approved identity after resolving it. Existing spool/receipt are retained." >&2
    return 1
  fi
  echo "Native baseline command succeeded; verify the current baseline receipt and R2 authority in Gate."
}

main() {
  if (( $# < 5 || $# > 6 )) || [[ ${6:-} != "" && ${6:-} != "--prepare-only" ]]; then
    usage
    return 2
  fi
  binary=$1
  state=$2
  credential=$3
  custody=$4
  digest=$5
  prepare_only=false
  [[ ${6:-} == "--prepare-only" ]] && prepare_only=true
  if [[ $EUID != 0 || ! -x $binary || ! $digest =~ ^[a-f0-9]{64}$ ]] || ! command -v python3 >/dev/null; then
    usage
    return 2
  fi
  local path
  for path in "$binary" "$state" "$credential" "$custody"; do
    if [[ $path != /* || $(realpath -e -- "$path") != "$path" ]]; then
      echo "Setup requires existing absolute canonical paths." >&2
      return 2
    fi
  done
  if [[ ! -d $state || ! -d $custody || ! -f $credential ]]; then
    echo "Setup requires the existing protected state, credential and local custody." >&2
    return 2
  fi
  # The CLI independently validates protected root anchor, state and custody.
  # No local path or digest argument itself grants permission to upload.
  complete
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  main "$@"
fi
