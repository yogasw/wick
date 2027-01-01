import type {RebaselineBlockedStage} from "../../sync/rebaseline-owner-view.ts";
// The same browser-safe bounded summary/reference contract is used by the
// private Gate owner inventory and dashboard; the browser only attaches its
// own device-row identity check and display helpers.
import {
  parseRebaselineNodeStatus,
  parseRebaselineReference,
  rebaselineStates
} from '../../sync/rebaseline-owner-view.ts';
import type {
  RebaselineNodeStatus,
  RebaselineReference
} from '../../sync/rebaseline-owner-view.ts';
export type RebaselineStatus = RebaselineNodeStatus;
export type RebaselineOwnerRef = RebaselineReference;
export type RebaselineState = (typeof rebaselineStates)[number];
export function parseRebaselineOwnerRef(raw: unknown): RebaselineOwnerRef | null {
  try {
    return parseRebaselineReference(raw);
  } catch {
    return null;
  }
}
export function parseRebaselineStatus(
  raw: unknown,
  nodeId: string,
  now = Math.floor(Date.now() / 1000)
): RebaselineStatus | null {
  try {
    const s = parseRebaselineNodeStatus(raw, now);
    return nodeId === (s.role === 'source' ? s.sourceNode : s.validatorNode) ? s : null;
  } catch {
    return null;
  }
}
export const rebaselineLabels: Record<RebaselineState, string> = {
  'awaiting-owner': 'Owner approval required',
  approved: 'Approved · awaiting staging',
  staging: 'Preparing encrypted snapshot',
  staged: 'R2 snapshot verified',
  validating: 'Independent validator checking snapshot',
  validated: 'Detached validation verified',
  activating: 'Activation pending',
  active: 'Activation verified',
  blocked: 'Blocked · check status',
  expired: 'Approval window expired'
};
export const rebaselineRef = (s: RebaselineStatus): RebaselineOwnerRef => ({
  operationId: s.operationId,
  sourceNode: s.sourceNode,
  proposalSHA256: s.proposalSHA256
});
export const rebaselineRefKey = (s: RebaselineStatus) => s.operationId + ':' + s.proposalSHA256;

export function rebaselineWindowEnded(s: RebaselineStatus, now: number) {
  return !['active', 'blocked', 'expired'].includes(s.status) && s.expiresAt * 1000 <= now;
}
export function rebaselineObservedLabel(s: RebaselineStatus, now: number) {
  return rebaselineWindowEnded(s, now)
    ? 'Approval window ended · refresh'
    : rebaselineLabels[s.status];
}

// Closed owner-only stage labels; not proof that a backup or sync succeeded.
const stageLabels:Record<RebaselineBlockedStage,string>={
  "readiness-graph":"Private control graph not ready",
  "readiness-validator":"Validator authority not ready",
  "readiness-owner":"Owner signing authority not ready",
  "readiness-envelope":"Key envelope authority not ready",
  "source-live":"Source enrollment is not current",
  "owner-retained":"Original owner package unavailable",
  "validator-live":"Validator identity unavailable",
  "owner-signature":"Original owner package validation blocked",
  "prior-exact":"Previous signed scope does not match",
  "physical-current":"Physical authority unavailable",
  "physical-policy":"Physical policy is not current",
  "physical-head":"Physical head evidence unavailable",
  "old-root":"Historical baseline root verification blocked",
  "old-root-row":"Historical baseline record or signed scope does not match",
  "old-root-head":"Historical verified baseline head unavailable",
  "old-root-receipt":"Historical baseline receipt or committed claims do not match",
  "old-root-envelope":"Historical snapshot envelope registry verification blocked",
  "old-root-mirror":"Historical snapshot envelope replica verification blocked",
  "old-root-mirror-readiness-rpc":"Historical replica readiness service unavailable",
  "old-root-mirror-registry-precommit":"Historical replica registry authorization blocked",
  "old-root-mirror-storage-rpc":"Historical replica Storage service unavailable",
  "old-root-mirror-storage-scope":"Historical replica Storage scope invalid",
  "old-root-mirror-storage-precommit":"Historical replica Storage authorization blocked",
  "old-root-mirror-provider-get":"Historical replica provider read unavailable",
  "old-root-mirror-provider-missing":"Historical replica ciphertext missing",
  "old-root-mirror-provider-metadata":"Historical replica metadata mismatch",
  "old-root-mirror-provider-body":"Historical replica ciphertext read or digest mismatch",
  "old-root-mirror-storage-postcommit":"Historical replica Storage authorization changed",
  "old-root-mirror-registry-postcommit":"Historical replica registry authorization changed",
  "old-root-live":"Historical source enrollment is not current",
  "old-root-recheck":"Historical baseline evidence changed during verification",
  "current-baseline":"Current baseline evidence unavailable",
  "workspace-replica":"Workspace recovery replica verification blocked",
  "current-receipt":"Current baseline receipt verification blocked",
  "signed-root-receipt":"Historical receipt signature not verified",
  "signed-current-receipt":"Current receipt signature not verified",
  "current-recheck":"Current evidence changed during verification",
  "current-mismatch":"Verified current scope does not match",
  "proposal":"New proposal validation blocked",
  "final-recheck":"Final source or validator evidence changed",
  "candidate-row-conflict":"Another retained candidate prevents replacement",
  "expired-recovery-checking":"Authenticated expired-preparation check started; result not confirmed",
  "expired-preparation-renewing":"Expired unsigned attempt released; awaiting fresh proposal",
  "auto-schema-disabled":"Schema changed — source sent a new schema but automatic rebaseline is off"
};
// Automatic-policy outcome line (REBASELINE_AUTO_APPROVE). Reason codes come
// from the signer/step-up deny paths; unknown codes are shown verbatim.
const autoLabels:Record<string,string>={
  signed:"Schema changed — automatic rebaseline approved, staging in progress",
  auto_approval_in_progress:"Schema changed — automatic rebaseline in progress",
  candidate_not_current:"Automatic rebaseline waiting: candidate evidence changed, re-proposing",
  proposal_invalid_or_expired:"Automatic rebaseline attempt expired — retrying automatically",
  owner_ceremony_in_progress:"Automatic rebaseline paused: owner passkey approval in progress",
  auto_sign_outcome_unknown:"Automatic rebaseline outcome unknown — next attempt will retry",
  signer_unavailable:"Automatic rebaseline blocked: signer unavailable",
  signer_auto_rpc_missing:"Automatic rebaseline blocked: signer Worker lacks the automatic path"
};
export function rebaselineAutoLabel(reason:string){
  if(autoLabels[reason])return autoLabels[reason];
  if(reason.startsWith("signer:"))return "Automatic rebaseline denied by signer: "+reason.slice(7);
  return "Automatic rebaseline blocked: "+reason;
}
export function rebaselineBlockedLabel(stage:RebaselineBlockedStage){return stageLabels[stage];}
