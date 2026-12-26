// Independently verified active successor pin from the existing Owner State.
// This canonical equality check is not a grant or a replacement static pin.
import type { JoinRestoreIntent } from '../sync/join-r2-restore-policy.ts';
export function matchesActiveRebaselineJoinPin(
  i: JoinRestoreIntent,
  raw: unknown,
  priorSchemaDigest: string
) {
  if (
    !raw ||
    typeof raw !== 'object' ||
    Array.isArray(raw) ||
    !/^[a-f0-9]{64}$/u.test(priorSchemaDigest) ||
    !i.workspaceRecoveryFingerprint ||
    !i.workspaceRecoveryEnvelopeSHA256 ||
    !i.workspaceRecoveryKeyId
  )
    return false;
  const value = raw as Record<string, unknown>;
  const schemaDigest = value.schemaDigest;
  if (typeof schemaDigest !== 'string' || !/^[a-f0-9]{64}$/u.test(schemaDigest)) return false;
  const transition = schemaDigest !== priorSchemaDigest;
  if (transition && value.priorSchemaDigest !== priorSchemaDigest) return false;
  const expected = {
    workspace: i.workspace,
    sourceNode: i.sourceNode,
    graphId: i.graphId,
    manifestDigest: i.manifestDigest,
    receiptDigest: i.receiptDigest,
    keyId: i.workspaceRecoveryKeyId,
    keyEpoch: i.keyEpoch,
    policyEpoch: i.policyEpoch,
    recoveryFingerprint: i.sourceRecoveryFingerprint,
    schemaDigest,
    ...(transition ? { priorSchemaDigest } : {}),
    workspaceRecoveryFingerprint: i.workspaceRecoveryFingerprint,
    workspaceRecoveryEnvelopeSHA256: i.workspaceRecoveryEnvelopeSHA256
  };
  return (
    Object.keys(value).length === Object.keys(expected).length &&
    Object.entries(expected).every(([k, v]) => Object.hasOwn(value, k) && value[k] === v)
  );
}
