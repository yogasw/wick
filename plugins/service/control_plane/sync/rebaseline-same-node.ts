// Same-node rebaseline validation (owner opt-in). With same-node-local
// custody and automatic mode, the source node may perform the detached R2
// restore validation itself. The mode is self-describing in every signed
// proposal so verifiers without env access can tell it apart.
/** Validator mode for distinct source/validator nodes (unchanged default). */
export const detachedValidatorMode = 'detached-r2-restore-v1';
/** Validator mode where validator.nodeId === sourceNode. */
export const sameNodeValidatorMode = 'same-node-r2-restore-v1';
export type RebaselineValidatorMode = typeof detachedValidatorMode | typeof sameNodeValidatorMode;
export type SameNodeEnv = { REBASELINE_AUTO_APPROVE?: string; REBASELINE_SAME_NODE_VALIDATION?: string };
/** Both exact Worker settings are required; either alone keeps the old two-node rule. */
export const sameNodeValidationEnabled = (e: SameNodeEnv) =>
  e.REBASELINE_AUTO_APPROVE === 'true' && e.REBASELINE_SAME_NODE_VALIDATION === 'true';
/** Configured source/validator pair: distinct always allowed, identical only with the opt-in. */
export function rebaselinePairAllowed(e: SameNodeEnv, source: unknown, validator: unknown): boolean {
  return typeof source === 'string' && typeof validator === 'string' && !!source && !!validator &&
    (source !== validator || sameNodeValidationEnabled(e));
}
/** Mode must match the node relation exactly: same node ⇔ same-node mode. */
export const validatorModeMatches = (mode: unknown, source: unknown, validator: unknown) =>
  (mode === detachedValidatorMode && source !== validator) || (mode === sameNodeValidatorMode && source === validator);
export const isValidatorMode = (mode: unknown): mode is RebaselineValidatorMode =>
  mode === detachedValidatorMode || mode === sameNodeValidatorMode;
