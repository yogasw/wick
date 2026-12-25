// A proof-bound heartbeat may report only these bounded advisory states.
// Never use a runtime observation as authorization, a restore receipt or a data-match assertion.
// The legacy receipt-verified label remains compatible but denotes only a successful cycle.
export const physicalRuntimeStates = ['off','starting','waiting-approval','setup-unavailable','installing','verifying-recovery','syncing','cycle-verified','receipt-verified','paused','layout-review'] as const;
export const restoreRuntimeStates = ['off','starting','waiting-owner','waiting-trust','waiting-envelope','waiting-manifest','waiting-disk','waiting-scratch','downloading','validating','awaiting-ack','snapshot-validated','retry','scope-mismatch','source-preparing'] as const;
export const logicalRuntimeStates = ['off','waiting-restore','waiting-mapping','starting','syncing','waiting-cohort','retry','conflict','waiting-match','attested'] as const;
export type NativeRuntimeObservation = {physicalDelta: typeof physicalRuntimeStates[number]; r2Restore: typeof restoreRuntimeStates[number]; logicalSync: typeof logicalRuntimeStates[number]};
export type NativeRuntimeState = NativeRuntimeObservation & {observedAt: number};

export function parseNativeRuntime(raw: unknown): NativeRuntimeObservation | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const v = raw as Record<string, unknown>;
  if (Object.keys(v).length !== 3 || !Object.hasOwn(v,'physicalDelta') || !Object.hasOwn(v,'r2Restore') || !Object.hasOwn(v,'logicalSync') ||
      !physicalRuntimeStates.includes(v.physicalDelta as NativeRuntimeObservation['physicalDelta']) ||
      !restoreRuntimeStates.includes(v.r2Restore as NativeRuntimeObservation['r2Restore']) ||
      !logicalRuntimeStates.includes(v.logicalSync as NativeRuntimeObservation['logicalSync'])) return null;
  return {physicalDelta:v.physicalDelta, r2Restore:v.r2Restore, logicalSync:v.logicalSync} as NativeRuntimeObservation;
}
export function parseNativeRuntimeState(raw: unknown): NativeRuntimeState | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const {observedAt,...observation} = raw as Record<string,unknown>;
  const v = parseNativeRuntime(observation);
  if (!v || typeof observedAt !== 'number' || !Number.isSafeInteger(observedAt) || observedAt < 0) return null;
  return {...v, observedAt};
}
