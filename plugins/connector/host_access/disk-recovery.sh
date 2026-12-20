#!/usr/bin/env bash
# Local recovery only. Never register this script as a remote Wick operation.
set -euo pipefail

usage() {
  printf '%s\n' 'Usage: disk-recovery.sh status | clean-go-build-cache [--apply] | run-deploy /absolute/path/to/deploy-script [args...]'
}

case "${1-}" in
  status) [[ $# == 1 ]] || { usage >&2; exit 2; } ;;
  clean-go-build-cache)
    [[ $# == 1 || ( $# == 2 && ${2-} == --apply ) ]] || { usage >&2; exit 2; } ;;
  run-deploy)
    [[ $# -ge 2 && $2 == /* && -f $2 && -x $2 ]] || { usage >&2; exit 2; } ;;
  -h|--help) usage; exit 0 ;;
  *) usage >&2; exit 2 ;;
esac

[[ ${HOME-} == /* ]] || { echo 'An absolute HOME is required.' >&2; exit 2; }
home=$(realpath -e -- "$HOME")
[[ $home != / && -d $home && -O $home ]] || { echo 'Run as the account that owns the home directory.' >&2; exit 2; }

disk_status() {
  df -Pk -- "$home" /tmp
  df -Pi -- "$home" /tmp
}

if [[ $1 == status ]]; then disk_status; exit; fi
if [[ $1 == run-deploy ]]; then
  shift
  echo 'Before run:'
  disk_status
  result=0
  "$@" || result=$?
  printf 'After run (deploy exit %s):\n' "$result"
  disk_status || echo 'Could not read disk usage after deploy.' >&2
  exit "$result"
fi

# Intentionally ignore GOCACHE and XDG_CACHE_HOME: they can point at shared
# storage or other data. Do not clean modules, source, databases, or keys.
cache=$home/.cache/go-build
if [[ -L $home/.cache || -L $cache ]]; then
  echo 'Refusing symlinked cache paths.' >&2; exit 2
fi
if [[ ! -e $cache ]]; then
  printf 'Default Go build cache not found: %s\n' "$cache"
  exit 0
fi
[[ -d $cache && -O $cache ]] || { echo 'Expected a user-owned cache directory.' >&2; exit 2; }
[[ -f $cache/README && ! -L $cache/README ]] &&
  grep -Fxq 'This directory holds cached build artifacts from the Go build system.' "$cache/README" ||
  { echo 'Missing the Go build cache marker; refusing cleanup.' >&2; exit 2; }

printf 'Go build cache: %s\n' "$cache"
if [[ $# == 1 ]]; then
  echo 'Preview only. When builds are idle, use --apply to clean this cache.'
  exit 0
fi

go_bin=$(type -P go) || { echo 'Go is not installed on PATH.' >&2; exit 2; }
[[ $go_bin == /* ]] || { echo 'Go must be on an absolute PATH entry.' >&2; exit 2; }
disk_status
(
  cd /
  GOENV=off GOTOOLCHAIN=local GOWORK=off GOFLAGS= GOCACHE="$cache" "$go_bin" clean -cache
)
echo 'Go build cache cleanup finished.'
disk_status
