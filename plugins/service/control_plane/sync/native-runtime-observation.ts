// A proof-bound heartbeat may report only these bounded advisory states.
// Never use a runtime observation as authorization, a restore receipt or a data-match assertion.
// The legacy receipt-verified label remains compatible but denotes only a successful cycle.
// Single source of the codes and their owner labels: runtime-status.json,
// also embedded by the Go node (node_runtime_observation_linux.go).
import runtimeStatus from './runtime-status.json' with {type: 'json'};
type Labels<K extends keyof typeof runtimeStatus> = Readonly<Record<keyof typeof runtimeStatus[K], string>>;
export const physicalRuntimeLabels: Labels<'physicalDelta'> = runtimeStatus.physicalDelta;
export const restoreRuntimeLabels: Labels<'r2Restore'> = runtimeStatus.r2Restore;
const codes = <T extends object>(labels: T) => Object.keys(labels) as (keyof T & string)[];
export const physicalRuntimeStates = codes(physicalRuntimeLabels);
export const restoreRuntimeStates = codes(restoreRuntimeLabels);
// Logical sync was removed: nodes send 'off'; legacy codes stay accepted so an older node's heartbeat is not rejected during rollout.
export const logicalRuntimeStates = codes(runtimeStatus.logicalSync);
// legacySync: optional "on"|"off" switch of the old physical/rebaseline loop.
// Tolerant: a missing or unknown value is dropped, never a rejection.
export const legacySyncStates = ['on', 'off'] as const;
export type NativeRuntimeObservation = {physicalDelta: typeof physicalRuntimeStates[number]; r2Restore: typeof restoreRuntimeStates[number]; logicalSync: typeof logicalRuntimeStates[number]; legacySync?: typeof legacySyncStates[number]};
export type NativeRuntimeState = NativeRuntimeObservation & {observedAt: number};

export function parseNativeRuntime(raw: unknown): NativeRuntimeObservation | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const v = raw as Record<string, unknown>;
  const keys = Object.keys(v).filter(k => k !== 'legacySync');
  if (keys.length !== 3 || !Object.hasOwn(v,'physicalDelta') || !Object.hasOwn(v,'r2Restore') || !Object.hasOwn(v,'logicalSync') ||
      !physicalRuntimeStates.includes(v.physicalDelta as NativeRuntimeObservation['physicalDelta']) ||
      !restoreRuntimeStates.includes(v.r2Restore as NativeRuntimeObservation['r2Restore']) ||
      !logicalRuntimeStates.includes(v.logicalSync as NativeRuntimeObservation['logicalSync'])) return null;
  const legacy = legacySyncStates.includes(v.legacySync as 'on') ? {legacySync: v.legacySync as 'on'|'off'} : {};
  return {physicalDelta:v.physicalDelta, r2Restore:v.r2Restore, logicalSync:v.logicalSync, ...legacy} as NativeRuntimeObservation;
}
export function parseNativeRuntimeState(raw: unknown): NativeRuntimeState | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const {observedAt,...observation} = raw as Record<string,unknown>;
  const v = parseNativeRuntime(observation);
  if (!v || typeof observedAt !== 'number' || !Number.isSafeInteger(observedAt) || observedAt < 0) return null;
  return {...v, observedAt};
}
