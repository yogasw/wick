// Device version match + one-command Fix / Update.
// The build report is advisory display data from a proof-bound heartbeat,
// never authorization. The install script is a fixed template: only values
// that passed the validators below are interpolated, and the one-time token
// (hashed at rest, bound to one node, 15 minutes, single use) is the only
// credential it carries.
import type { WorkerEnv } from './types.ts'

export interface DeviceBuild { coreVersion: string | null; coreCommit: string | null; pluginCommit: string | null; capabilities: string[]; observedAt: number }
export interface DeviceTargets { coreRef: string | null; pluginRef: string | null; repo: string | null }
export type VersionStatus = 'match' | 'update' | 'unsupported'

const commit = /^[0-9a-f]{7,40}(-dirty)?$/
const ref = /^(?:[0-9a-f]{7,40}|v?\d{1,6}\.\d{1,6}\.\d{1,6}(?:[-+][0-9A-Za-z.-]{1,40})?)$/
const repoURL = /^https:\/\/[A-Za-z0-9.-]{1,253}(?::\d{1,5})?(?:\/[A-Za-z0-9._-]{1,100}){1,6}$/
const capability = /^[a-z][a-z0-9_-]{0,31}$/
export const nodeIdPattern = /^[a-zA-Z0-9_-]{1,64}$/

/** Tolerant: unknown keys are ignored and an invalid field is dropped, so a
 * newer node never has its heartbeat refused because of the build report. */
export function parseDeviceBuild(raw: unknown, now: number): DeviceBuild | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null
  const v = raw as Record<string, unknown>
  const text = (x: unknown, ok: (s: string) => boolean) => typeof x === 'string' && x.length <= 80 && ok(x) ? x : null
  const coreVersion = text(v.coreVersion, s => /^[\x20-\x7e]{1,80}$/.test(s))
  const caps = Array.isArray(v.capabilities) ? v.capabilities.filter((c): c is string => typeof c === 'string' && capability.test(c)).slice(0, 16) : []
  return { coreVersion, coreCommit: text(v.coreCommit, s => commit.test(s)), pluginCommit: text(v.pluginCommit, s => commit.test(s)), capabilities: [...new Set(caps)], observedAt: now }
}

/** Gate settings TARGET_CORE_REF / TARGET_PLUGIN_REF (a version tag or a
 * commit) and TARGET_REPO (https URL). An invalid value counts as unset. */
export function deviceTargets(env: WorkerEnv): DeviceTargets {
  const pick = (x: unknown, re: RegExp) => typeof x === 'string' && re.test(x.trim()) ? x.trim() : null
  return { coreRef: pick(env.TARGET_CORE_REF, ref), pluginRef: pick(env.TARGET_PLUGIN_REF, ref), repo: pick(env.TARGET_REPO, repoURL) }
}

function refMatches(target: string | null, version: string | null, reported: string | null): boolean {
  if (!target) return true
  const t = target.toLowerCase()
  const c = reported?.toLowerCase().replace(/-dirty$/, '') ?? ''
  if (/^[0-9a-f]{7,40}$/.test(t) && c) return c.startsWith(t) || t.startsWith(c)
  const v = (version ?? '').toLowerCase().replace(/^v/, ''), tv = t.replace(/^v/, '')
  return v !== '' && (v === tv || v.startsWith(tv + '+'))
}

/** Match | Update needed | Not supported (the node reports no build). */
export function versionStatus(build: DeviceBuild | undefined | null, targets: DeviceTargets): VersionStatus {
  if (!build) return 'unsupported'
  return refMatches(targets.coreRef, build.coreVersion, build.coreCommit) && refMatches(targets.pluginRef, null, build.pluginCommit) ? 'match' : 'update'
}

export const supportsRepair = (build: DeviceBuild | undefined | null) => build?.capabilities.includes('repair') === true

// ---- One-time install token ----
export const INSTALL_TOKEN_TTL = 15 * 60_000
export const INSTALL_REPORT_TTL = 2 * 60 * 60_000
export const installTokenPrefix = 'install-token:'
export interface InstallTokenRecord { nodeId: string; createdAt: number; expiresAt: number; usedAt: number | null; reportUntil: number | null; report: InstallReport | null }
export interface InstallReport { state: InstallState; reason: string | null; at: number }
export const installStates = ['started', 'upgraded', 'needs_pairing', 'completed', 'failed'] as const
export type InstallState = typeof installStates[number]

export function newInstallTokenRecord(nodeId: string, now: number): InstallTokenRecord {
  return { nodeId, createdAt: now, expiresAt: now + INSTALL_TOKEN_TTL, usedAt: null, reportUntil: null, report: null }
}

/** Specific deny reason, or null when the token may be consumed now. */
export function installTokenDenial(r: InstallTokenRecord | null | undefined, now: number): string | null {
  if (!r) return 'install_token_unknown'
  if (r.usedAt !== null) return 'install_token_used'
  if (now > r.expiresAt) return 'install_token_expired'
  return null
}

export function parseInstallReport(body: Record<string, unknown>, now: number): InstallReport | null {
  const state = installStates.find(s => s === body.state)
  if (!state) return null
  const reason = typeof body.reason === 'string' && /^[\x20-\x7e]{1,200}$/.test(body.reason) ? body.reason : null
  return { state, reason, at: now }
}

// ---- Install script ----
export interface InstallScriptInput { gate: string; token: string; nodeId: string; targets: DeviceTargets }

const shellSafe = (s: string) => /^[A-Za-z0-9._:/+-]*$/.test(s)

/** Renders the fixed template, or throws when an input is not validated. */
export function renderInstallScript(i: InstallScriptInput): string {
  const origin = new URL(i.gate).origin
  const values = { GATE: origin, TOKEN: i.token, NODE_ID: i.nodeId, CORE_REF: i.targets.coreRef ?? '', PLUGIN_REF: i.targets.pluginRef ?? '', PLUGIN_REPO: i.targets.repo ?? '' }
  if (!/^https:\/\/[A-Za-z0-9.-]+(?::\d{1,5})?$/.test(origin) || !/^[A-Za-z0-9_-]{43}$/.test(i.token) || !nodeIdPattern.test(i.nodeId) ||
      (values.CORE_REF && !ref.test(values.CORE_REF)) || (values.PLUGIN_REF && !ref.test(values.PLUGIN_REF)) || (values.PLUGIN_REPO && !repoURL.test(values.PLUGIN_REPO)) ||
      !Object.values(values).every(shellSafe)) throw new Error('install_script_input_invalid')
  const header = Object.entries(values).map(([k, v]) => `readonly ${k}='${v}'`).join('\n')
  return INSTALL_TEMPLATE.replace('#@VALUES@', header)
}

export async function scriptSHA256(script: string): Promise<string> {
  return [...new Uint8Array(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(script)))].map(b => b.toString(16).padStart(2, '0')).join('')
}

export function installCommand(gate: string, token: string): string {
  return `curl -fsSL ${new URL(gate).origin}/install/${token} | sudo bash`
}

/** Plain instructions to paste into an assistant on the device. */
export function installLLMText(nodeId: string, command: string, targets: DeviceTargets, status: VersionStatus): string {
  return [
    `Goal: bring Wick Control Plane device ${nodeId} to the owner's target versions and make its backup healthy.`,
    `Targets: core ${targets.coreRef ?? '(unset)'}, plugin ${targets.pluginRef ?? '(unset)'}${targets.repo ? ` (repo ${targets.repo})` : ""}. Current status: ${status}.`,
    'Steps:',
    `1. On the device, run exactly: ${command}`,
    '   (one-time link, valid 15 minutes; it prints its plan first and exits non-zero with a "REPAIR FAILED:" line on failure).',
    '2. If it says the device must be paired again: open Wick > Control Plane and pair with a new Gate token. Never copy or recreate device keys by hand.',
    '3. Verify with: control_plane doctor (exit 0 = healthy; each FAIL line names its fix).',
    '4. If only the backup or two-way sync is behind, run: control_plane resync',
    'Do not edit Gate settings, do not print tokens or credentials, and stop to ask the owner on any unexpected error.',
  ].join('\n')
}

// Fixed template. Only the readonly values line is substituted.
export const INSTALL_TEMPLATE = `#!/usr/bin/env bash
# Wick Control Plane: Fix / Update (one-time script from Gate).
set -euo pipefail
#@VALUES@
report() { curl -fsS -m 20 -X POST -H 'content-type: application/json' --data "{\\"state\\":\\"$1\\",\\"reason\\":\\"$2\\"}" "$GATE/install/$TOKEN/report" >/dev/null 2>&1 || true; }
fail() { echo "REPAIR FAILED: $1" >&2; report failed "$1"; exit 1; }
trap 'fail "unexpected error at line $LINENO"' ERR
RUN_AS="\${SUDO_USER:-$(id -un)}"
as_user() { if [ "$RUN_AS" != "$(id -un)" ]; then sudo -u "$RUN_AS" -H "$@"; else "$@"; fi; }
USER_HOME="$(getent passwd "$RUN_AS" | cut -d: -f6)"
[ -n "$USER_HOME" ] || fail "cannot resolve the home of $RUN_AS"
mem_kb="$(awk '/^MemTotal:/ {print $2}' /proc/meminfo 2>/dev/null || echo 0)"
LOW=()
[ "\${mem_kb:-0}" -lt 3145728 ] && LOW=(--low-resource --swap-mib 2048)
echo "Plan for device $NODE_ID (runs as $RUN_AS):"
echo "  1. check OS/arch"
echo "  2. core -> \${CORE_REF:-unchanged}\${LOW:+ (low-resource, swap)}"
echo "  3. plugin control_plane -> \${PLUGIN_REF:-unchanged}\${PLUGIN_REPO:+ from $PLUGIN_REPO}"
echo "  4. restart plugin, re-pair only when unpaired/revoked, force backup, report to Gate"
[ "$(uname -s)" = Linux ] || fail "unsupported OS $(uname -s): Linux only"
case "$(uname -m)" in x86_64|amd64|aarch64|arm64) ;; *) fail "unsupported architecture $(uname -m)";; esac
command -v git >/dev/null || fail "git is required"
report started ""
WORK="$(as_user mktemp -d)"
cleanup() { rm -rf "$WORK"; }
trap cleanup EXIT
fetch_ref() { # repo ref dir: fetch exactly one ref and verify what was checked out
  as_user git init -q "$3"
  as_user git -C "$3" fetch -q --depth 1 "$1" "$2" || fail "cannot fetch $2 from $1"
  as_user git -C "$3" checkout -q FETCH_HEAD
  local head; head="$(as_user git -C "$3" rev-parse HEAD)"
  case "$2" in
    [0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]*) case "$head" in "$2"*) ;; *) fail "integrity: fetched $head, expected $2";; esac ;;
  esac
  [ -f "$3/scripts/deploy-from-source.sh" ] || fail "integrity: $1@$2 has no scripts/deploy-from-source.sh"
  echo "  verified $1@$2 = $head"
}
if [ -n "$CORE_REF" ]; then
  case "$CORE_REF" in [0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]*) fail "TARGET_CORE_REF must be a version tag to install (a commit can only be compared)";; esac
  fetch_ref https://github.com/yogasw/wick.git "$CORE_REF" "$WORK/core"
  as_user bash "$WORK/core/scripts/deploy-from-source.sh" --ref "$CORE_REF" "\${LOW[@]}" || fail "core upgrade to $CORE_REF failed (see output above)"
fi
if [ -n "$PLUGIN_REF" ]; then
  [ -n "$PLUGIN_REPO" ] || fail "TARGET_REPO is not set in Gate settings"
  fetch_ref "$PLUGIN_REPO" "$PLUGIN_REF" "$WORK/plugin"
  as_user bash "$WORK/plugin/scripts/deploy-from-source.sh" plugins --dir "$WORK/plugin" "\${LOW[@]}" control_plane || fail "plugin upgrade to $PLUGIN_REF failed (see output above)"
fi
report upgraded ""
BIN="$(as_user bash -c 'ls -1t "$HOME"/.*/plugins/service/control_plane/control_plane "$HOME"/.*/plugins/service/control_plane/*/control_plane 2>/dev/null | head -n 1' || true)"
[ -n "$BIN" ] || fail "control_plane plugin binary not found under $USER_HOME"
rc=0
as_user "$BIN" repair || rc=$?
if [ "$rc" = 3 ]; then
  report needs_pairing "device unpaired or revoked"
  echo "REPAIR FAILED: device must be paired again: open Wick > Control Plane and pair with a new Gate token, then run: $BIN repair" >&2
  exit 1
fi
[ "$rc" = 0 ] || fail "control_plane repair exited $rc (run: $BIN doctor)"
report completed ""
echo "Fix / Update completed for $NODE_ID"
`
