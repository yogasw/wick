#!/usr/bin/env bash
# Runs from plugins/ and writes the release matrix to GITHUB_OUTPUT.
set -euo pipefail

fail() {
  printf '::error::%s\n' "$*" >&2
  exit 1
}

: "${GITHUB_OUTPUT:?missing GitHub output path}"
event="${EVENT:-repository_dispatch}"
name="${PLUGIN_NAME:-all}"
kind="${PLUGIN_KIND:-auto}"
force_single="${FORCE:-true}"
force_all="${FORCE_ALL:-false}"
force=false
catalog_only="${CATALOG_ONLY:-false}"
entries='[]'
full_test=false
kinds=(connector tool job service skin)
tags=
shared=
if [[ "$catalog_only" != true && -n "${CATALOG:-}" ]]; then
  shared=$(bash ../scripts/ci/plugin-shared-hash.sh)
fi

# Default checked force is only for named manual builds. Bulk and automatic
# releases are never implicitly forced.
if [[ "$event" == workflow_dispatch && "$catalog_only" != true ]]; then
  if [[ "$name" == all ]]; then force="$force_all"; else force="$force_single"; fi
fi

if [[ "$catalog_only" == true ]]; then
  [[ "$event" == workflow_dispatch && "$name" == all && "$force_all" != true ]] \
    || fail "catalog_only cannot be combined with a named plugin or force_all=true."
else
  add_plugin() {
    local category=$1 plugin=$2 path version tag
    path="$category/$plugin"
    local catalog=${CATALOG:-}
    if [[ "$category" == skin ]]; then
      version=$(jq -er --arg key "$plugin" 'select(.key==$key) | .version' "$path/manifest.json") || fail "Invalid skin manifest: $path"
      catalog=${SKIN_CATALOG:-}
    else
      [[ -f "$path/main.go" && -f "$path/VERSION" ]] \
        || fail "Plugin $path must contain main.go and VERSION."
      version=$(<"$path/VERSION")
    fi
    [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+([+-][0-9A-Za-z.+-]+)?$ ]] \
      || fail "Plugin $path has an invalid VERSION."
    tag="refs/tags/$plugin/v$version"
    if [[ "$category" == skin ]]; then tag="refs/tags/skin/$plugin@$version"; fi
    local row='' latest='' tree='' previous='' common='' notes=''
    if [[ -n "$catalog" ]]; then
      row=$(jq -c --arg key "$plugin" '.[] | select(.key==$key)' "$catalog")
      latest=$(jq -r '.version // empty' <<<"$row")
      if [[ -n "$latest" && "$latest" != "$version" ]] && [[ $(printf '%s\n' "$latest" "$version" | sort -V | tail -1) != "$version" ]]; then
        printf 'Skip downgrade %s %s -> %s\n' "$path" "$latest" "$version"
        return 0
      fi
    fi
    if [[ "$force" != true ]]; then
      if [[ -z "${tags_loaded:-}" ]]; then
        tags=$(git ls-remote --tags --refs origin)
        tags_loaded=true
      fi
      if awk -v ref="$tag" '$2 == ref { found=1 } END { exit !found }' <<<"$tags"; then
        if [[ -z "$catalog" ]]; then return 0; fi
        tree=$(git rev-parse "HEAD:plugins/$path")
        if [[ "$latest" == "$version" ]]; then
          previous=$(jq -r '.tree // empty' <<<"$row")
          common=$(jq -r '.shared // empty' <<<"$row")
        fi
        if [[ "$category" != skin && -z "$previous" && -f "${NOTES:-}" ]]; then
          notes=$(jq -r --arg tag "$plugin/v$version" '.[$tag] // ""' "$NOTES")
          previous=$(sed -n 's/^tree: *//p' <<<"$notes")
          common=$(sed -n 's/^shared: *//p' <<<"$notes")
        fi
        if [[ "$tree" == "$previous" && ( -z "$common" || "$common" == "$shared" ) ]]; then
          printf 'Skip %s v%s: unchanged\n' "$path" "$version"
          return 0
        fi
        printf 'Refresh %s v%s: changed or unknown revision\n' "$path" "$version"
      fi
    fi
    entries=$(jq -c --arg k "$category" --arg n "$plugin" '. + [{kind:$k,name:$n}]' <<<"$entries")
  }

  if [[ "$event" == workflow_dispatch && "$name" != all ]]; then
    [[ "$name" =~ ^[a-z0-9][a-z0-9_-]*$ ]] || fail "Invalid plugin name: use the folder name (e.g. tunnel)."
    case "$kind" in auto|connector|tool|job|service|skin) ;; *) fail "Invalid plugin kind: use auto, connector, tool, job, service or skin." ;; esac
    matches=()
    for k in "${kinds[@]}"; do
      if [[ -d "$k/$name" ]]; then matches+=("$k"); fi
    done
    if [[ "$kind" == auto ]]; then
      case "${#matches[@]}" in
        0) fail "Unknown plugin '$name'. Check the plugin folder name." ;;
        1) kind="${matches[0]}" ;;
        *) fail "Plugin '$name' exists in multiple kinds (${matches[*]}); select a kind explicitly." ;;
      esac
    elif [[ ! -d "$kind/$name" ]]; then
      if (("${#matches[@]}" > 0)); then
        fail "Plugin '$kind/$name' not found. Available kind(s) for '$name': ${matches[*]}."
      fi
      fail "Plugin '$kind/$name' not found. Check the plugin folder name."
    fi
    add_plugin "$kind" "$name"
  else
    if [[ "$event" != workflow_dispatch && -n "${CORE_VERSION:-}" ]]; then full_test=true; fi
    for k in "${kinds[@]}"; do
      for dir in "$k"/*/; do
        [[ -d "$dir" ]] || continue
        plugin=${dir%/}
        plugin=${plugin##*/}
        [[ "$plugin" =~ ^[a-z0-9][a-z0-9_-]*$ ]] || continue
        if [[ "$k" == skin ]]; then
          [[ -f "$dir/manifest.json" ]] || continue
        else
          [[ -f "$dir/main.go" && -f "$dir/VERSION" ]] || continue
        fi
        add_plugin "$k" "$plugin"
      done
    done
  fi
fi

any=false
if [[ "$entries" != '[]' ]]; then any=true; fi
{
  printf 'matrix={"include":%s}\n' "$entries"
  printf 'any=%s\n' "$any"
  printf 'full_test=%s\n' "$full_test"
  printf 'catalog_only=%s\n' "$catalog_only"
  printf 'force=%s\n' "$force"
} >> "$GITHUB_OUTPUT"
printf 'Selected plugin matrix: %s\n' "$entries"
