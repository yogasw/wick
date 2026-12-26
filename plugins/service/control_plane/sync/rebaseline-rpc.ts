import {orderedPhysicalRPCChain} from './physical-delta-authority.ts';
import type {RebaselineProposal, RebaselineWitness, SignedRebaselineApproval} from './rebaseline-approval.ts';
import type {SignedRebaselineActivation, RebaselineActivationBody} from './rebaseline-activation.ts';
// Private, bounded lossless JSON transport. RPC may reorder object fields;
// the public native proof and signed contracts must retain their exact bytes.
// Callers still run the existing scoped parsers, signature and live-state
// verification. This helper does not authorize or canonicalize arbitrary data.
export function decodeRebaselineRPC<T>(raw: unknown, maxBytes: number): T {
  if (typeof raw !== 'string' || raw.length > maxBytes ||
      new TextEncoder().encode(raw).length > maxBytes) throw Error('rebaseline_rpc_denied');
  const value = JSON.parse(raw);
  if (JSON.stringify(value) !== raw) throw Error('rebaseline_rpc_denied');
  return value as T;
}

// A named RPC receiver may reconstruct a known flat record; unknown/missing
// fields deny. This never recursively sorts input and does not verify it.
function exactFields(raw: unknown, fields: readonly string[]): Record<string, unknown> {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw) ||
      Object.keys(raw).length !== fields.length ||
      !fields.every(k => Object.hasOwn(raw, k))) throw Error('rebaseline_rpc_denied');
  const r = raw as Record<string, unknown>;
  return Object.fromEntries(fields.map(k => [k, r[k]]));
}
export function orderedRebaselineRPCPrior(raw: unknown): RebaselineProposal['prior'] {
  const r = exactFields(raw, [
    'baselineManifestSHA256', 'baselineRootReceiptSHA256', 'baselineCurrentReceiptSHA256',
    'baselinePolicySHA256', 'baselineKeyId', 'baselineKeyEpoch', 'baselinePolicyEpoch',
    'physicalPolicySHA256', 'physicalChain', 'headGeneration', 'headReceiptSHA256'
  ]);
  r.physicalChain = orderedPhysicalRPCChain(r.physicalChain);
  return r as RebaselineProposal['prior'];
}
export function orderedRebaselineRPCValidator(raw: unknown): RebaselineProposal['validator'] {
  return exactFields(raw, ['nodeId', 'proofFingerprint', 'recoveryFingerprint', 'mode']) as RebaselineProposal['validator'];
}
export function orderedRebaselineRPCProposal(raw: unknown): RebaselineProposal {
  const r = exactFields(raw, [
    'version', 'signerAudience', 'operationId', 'workspace', 'sourceNode', 'dataset',
    'sender', 'receiver', 'graphId', 'prior', 'target', 'validator',
    'workspaceRecoveryFingerprint', 'sourcePinSHA256', 'schemaSHA256', 'issuedAt', 'expiresAt'
  ]);
  r.prior = orderedRebaselineRPCPrior(r.prior);
  r.target = exactFields(r.target, [
    'snapshotId', 'keyId', 'keyEpoch', 'policyEpoch', 'generation', 'envelopeSHA256',
    'sourceRecoveryFingerprint', 'workspaceEnvelopeSHA256', 'deltaKeyId', 'deltaKeyEpoch',
    'deltaEnvelopeSHA256', 'deltaLocalWrappedSHA256', 'maxChangedBytes', 'maxCipherBytes',
    'requestIntervalMillis', 'maxPlainBytes', 'maxSpoolQuotaBytes', 'maxScratchQuotaBytes'
  ]);
  r.validator = orderedRebaselineRPCValidator(r.validator);
  return r as RebaselineProposal;
}
export function orderedRebaselineRPCWitness(raw: unknown): RebaselineWitness {
  return exactFields(raw, ['proposalSHA256', 'intentDigest', 'challengeDigest', 'nonceDigest']) as RebaselineWitness;
}
export function orderedRebaselineRPCApproval(raw: unknown): SignedRebaselineApproval {
  const r = exactFields(raw, ['proposal', 'witness', 'signature']);
  return {
    proposal: orderedRebaselineRPCProposal(r.proposal),
    witness: orderedRebaselineRPCWitness(r.witness),
    signature: r.signature as string
  };
}
export function orderedRebaselineRPCActivationBody(raw: unknown): RebaselineActivationBody {
  const r = exactFields(raw, [
    'version', 'audience', 'operationId', 'proposalSHA256', 'workspace', 'sourceNode',
    'graphId', 'decision', 'freezeSHA256', 'prior', 'target', 'decidedAt'
  ]);
  r.prior = orderedRebaselineRPCPrior(r.prior);
  if (r.target !== null) {
    const t = exactFields(r.target, [
      'baselineManifestSHA256', 'baselineReceiptSHA256', 'physicalPolicySHA256',
      'physicalChain', 'detachedProofSHA256'
    ]);
    t.physicalChain = orderedPhysicalRPCChain(t.physicalChain);
    r.target = t;
  }
  return r as RebaselineActivationBody;
}
export function orderedRebaselineRPCActivation(raw: unknown): SignedRebaselineActivation {
  const r = exactFields(raw, ['body', 'signature']);
  return {body: orderedRebaselineRPCActivationBody(r.body), signature: r.signature as string};
}
// Staged validator uses only the fixed permit + approval pair. Preserve
// canonical nested validator bytes before the existing independent verifier.
export function orderedRebaselineRPCValidationAccess(raw: unknown) {
  const v = exactFields(raw, ['approval', 'permit']);
  const permit = exactFields(v.permit, ['body', 'signature']);
  const body = exactFields(permit.body, [
    'version', 'audience', 'operationId', 'proposalSHA256', 'workspace', 'sourceNode',
    'validator', 'graphId', 'manifestSHA256', 'receiptSHA256', 'snapshotId', 'keyId',
    'keyEpoch', 'policyEpoch', 'generation', 'schemaSHA256', 'recipientEnvelopeSHA256', 'expiresAt'
  ]);
  body.validator = orderedRebaselineRPCValidator(body.validator);
  return {approval: orderedRebaselineRPCApproval(v.approval), permit: {
    body,signature: permit.signature
  }} as import('./rebaseline-validation-authority.ts').StagedValidationAccess;
}
export function orderedRebaselineRPCDetachedEvidence(raw: unknown) {
  if (raw === null) return null;
  return exactFields(raw, [
    'proofSHA256', 'manifestSHA256', 'receiptSHA256', 'validatorNode',
    'validatorProofFingerprint', 'validatorRecoveryFingerprint'
  ]) as {proofSHA256:string;manifestSHA256:string;receiptSHA256:string;
    validatorNode:string;validatorProofFingerprint:string;validatorRecoveryFingerprint:string};
}
