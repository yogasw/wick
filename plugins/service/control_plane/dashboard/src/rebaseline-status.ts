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
