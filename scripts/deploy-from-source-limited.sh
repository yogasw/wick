#!/usr/bin/env bash
# Build on Linux hosts with a writable cgroup v1 memory controller.
set -euo pipefail

build_step() {
  [[ $# -ge 6 && $1 == -n && $3 == -m && $5 == -- ]] || exit 2
  local stage=$2 workspace name
  shift 5
  if [[ $stage == wick-cli ]]; then
    local deps="${WICK_LIMITED_SOURCE:?}/fe/node_modules"
    if [[ -f "$deps/.wick-lock-sha" && ! -L "$deps" ]]; then
      du -sh "$deps"
      rm -rf -- "$deps"
      echo "Released frontend dependencies after frontend preparation"
    fi
    npm --logs-max=0 cache clean --force || echo "Could not clear npm cache" >&2
  fi
  if [[ $stage != wick-fe-build ]]; then
    exec nice -n 10 "$@"
  fi
  [[ $# -gt 5 && $1 == env && $2 == NODE_OPTIONS=* && $3 == npm && $4 == run && $5 == build ]] || exit 2
  shift 5
  for workspace in "$@"; do
    [[ $workspace == --workspace=* ]] || exit 2
    name=${workspace#--workspace=}
    echo "Building $name"
    npm run --if-present prebuild "$workspace"
    nice -n 10 env NODE_OPTIONS="--max-old-space-size=${WICK_LIMITED_NODE_MIB:?} --max-semi-space-size=4" \
      node --optimize-for-size --input-type=module - "$name" <<'JS'
import { createRequire } from 'node:module';
import { dirname, join, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

const root = resolve(process.argv[2]);
const require = createRequire(join(root, 'package.json'));
const vite = dirname(require.resolve('vite/package.json'));
process.chdir(root);
const { build } = await import(pathToFileURL(join(vite, 'dist/node/index.js')).href);
await build({
  build: {
    reportCompressedSize: false,
    minify: false,
    cssMinify: false,
    rollupOptions: { maxParallelFileOps: 8 },
  },
});
JS
    npm run --if-present postbuild "$workspace"
  done
}

if [[ ${1:-} == --build-step ]]; then
  shift
  build_step "$@"
  exit
fi

usage() {
  echo "Usage: $0 --src DIR [--ref BRANCH] [--swap-mib N] [--check]"
}

src= ref=develop swap_mib=0 check=0
while (($#)); do
  case "$1" in
    --src|--ref|--swap-mib)
      [[ $# -ge 2 && -n "$2" ]] || { usage >&2; exit 2; }
      case "$1" in
        --src) src=$2 ;;
        --ref) ref=$2 ;;
        --swap-mib) swap_mib=$2 ;;
      esac
      shift 2 ;;
    --check) check=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) usage >&2; exit 2 ;;
  esac
done
[[ -n "$src" && $swap_mib =~ ^(0|[1-9][0-9]{0,3})$ ]] || { usage >&2; exit 2; }
src=$(realpath -- "$src")
git check-ref-format --branch "$ref" >/dev/null
[[ $(git -C "$src" symbolic-ref --short HEAD) == "$ref" ]] || {
  echo "The source checkout must already be on $ref" >&2
  exit 2
}
[[ -f "$src/scripts/deploy-from-source.sh" ]] || exit 2

state="${XDG_STATE_HOME:-$HOME/.local/state}/wick-build"
scratch=${TMPDIR:-/tmp}
mkdir -p "$state"
exec 9>"$state/limited.lock"
flock -n 9 || { echo "A limited build is already running" >&2; exit 75; }

available_mib() { awk '/^MemAvailable:/ {print int($2/1024)}' /proc/meminfo; }
disk_mib() { df -Pk -- "$src" "$state" "$scratch" | awk 'NR>1 && (!n || $4<n) {n=$4} END {print int(n/1024)}'; }
available=$(available_mib)
disk=$(disk_mib)
memory_mib=$((available - 400))
if ((memory_mib > 1700)); then memory_mib=1700; fi
if ((memory_mib < 1300 || disk < 1536 + swap_mib)); then
  echo "Not enough headroom: RAM available ${available} MiB, disk free ${disk} MiB" >&2
  exit 75
fi
if ((swap_mib)); then
  export WICK_LIMITED_NODE_MIB=$((memory_mib + swap_mib - 500))
else
  export WICK_LIMITED_NODE_MIB=$((memory_mib * 79 / 100))
fi
printf 'RAM available %s MiB, build cap %s MiB, swap %s MiB, Node heap %s MiB, disk free %s MiB\n' \
  "$available" "$memory_mib" "$swap_mib" "$WICK_LIMITED_NODE_MIB" "$disk"
controller=/sys/fs/cgroup/memory
[[ -w "$controller" && -r "$controller/memory.limit_in_bytes" ]] || {
  echo "A writable cgroup v1 memory controller is required" >&2
  exit 75
}
if ((check)); then exit 0; fi

cgroup="$controller/wick-build-$$"
work_dir=
swap_file=
cleanup() {
  local result=$?
  rmdir "$cgroup" || result=1
  if [[ -n "$work_dir" ]]; then rm -rf -- "$work_dir" || result=1; fi
  if [[ -n "$swap_file" ]]; then
    if awk -v file="$swap_file" '$1==file {found=1} END {exit !found}' /proc/swaps; then
      swapoff "$swap_file" || { echo "Temporary swap still active at $swap_file" >&2; exit 1; }
    fi
    rm -f -- "$swap_file" || result=1
  fi
  exit "$result"
}
mkdir "$cgroup"
trap cleanup EXIT
printf '%s\n' "$((memory_mib * 1024 * 1024))" > "$cgroup/memory.limit_in_bytes"
if ((swap_mib)); then
  printf '%s\n' "$(((memory_mib + swap_mib) * 1024 * 1024))" > "$cgroup/memory.memsw.limit_in_bytes"
  printf '100\n' > "$cgroup/memory.swappiness"
  swap_file=$(mktemp "$state/build-swap.XXXXXX")
  fallocate -l "${swap_mib}M" "$swap_file"
  mkswap "$swap_file" >/dev/null
  swapon "$swap_file"
fi

work_dir=$(mktemp -d "$scratch/wick-build.XXXXXX")
mkdir "$work_dir/bin" "$work_dir/mod" "$work_dir/cache" "$work_dir/go-tmp"
export GOMAXPROCS=1 GOMEMLIMIT=750MiB
export GOMODCACHE="$work_dir/mod" GOCACHE="$work_dir/cache" GOTMPDIR="$work_dir/go-tmp"
export WICK_LIMITED_SOURCE="$src" WICK_LIMITED_SCRIPT
WICK_LIMITED_SCRIPT=$(realpath -- "$0")
export PATH="$work_dir/bin:$PATH"
cat > "$work_dir/bin/buildq" <<'SH'
#!/usr/bin/env bash
exec bash "$WICK_LIMITED_SCRIPT" --build-step "$@"
SH
chmod 700 "$work_dir/bin/buildq"

stop_build() {
  echo "Stopping build: $1"
  local pid attempt
  for attempt in 1 2 3 4; do
    while read -r pid; do kill -KILL "$pid" 2>/dev/null || true; done < "$cgroup/cgroup.procs"
    [[ -z $(cat "$cgroup/cgroup.procs") ]] && break
    sleep 0.2
  done
}
(
  printf '%s\n' "$BASHPID" > "$cgroup/cgroup.procs"
  git -C "$src" fetch origin "$ref"
  git -C "$src" merge --ff-only FETCH_HEAD
  exec bash "$src/scripts/deploy-from-source.sh" --src "$src" --no-pull --force --no-install --clean-caches
) &
build_pid=$!
trap 'stop_build "wrapper interrupted"' INT TERM
while kill -0 "$build_pid" 2>/dev/null; do
  disk=$(disk_mib)
  available=$(available_mib)
  committed=$(awk '$1=="total_rss" || $1=="total_swap" {n+=$2} END {print int(n/1048576)}' "$cgroup/memory.stat")
  if ((disk < 768)); then stop_build "only ${disk} MiB free on a build filesystem"; break; fi
  if ((available < 384)); then stop_build "only ${available} MiB system RAM available"; break; fi
  if ((committed >= memory_mib + swap_mib - 96)); then stop_build "build RAM plus swap near the combined cap"; break; fi
  sleep 2
done
result=0
wait "$build_pid" || result=$?
printf 'Peak memory: %s bytes\n' "$(cat "$cgroup/memory.max_usage_in_bytes")"
cat "$cgroup/memory.oom_control"
printf 'Build exit: %s\n' "$result"
exit "$result"
