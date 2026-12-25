// Bounded public scope for the exact initial workspace recovery approval.
import {parseEnvelopeScope} from "./key-envelope-contract.ts";
import type {EnvelopeScope} from "./key-envelope-contract.ts";

export type WorkspaceRecoveryDepositProposal = {
  scope: EnvelopeScope;
  enabled: true;
  expectedRevision: 0;
};
export type WorkspaceRecoveryDepositStatus = "ready" | "approved" | "awaiting-replica" | "verified" | "blocked" | "original-not-mirrored";
export const workspaceRecoveryDepositStatuses = new Set<WorkspaceRecoveryDepositStatus>([
  "ready", "approved", "awaiting-replica", "verified", "blocked", "original-not-mirrored",
]);
const deny = () => Error("workspace_recovery_deposit_denied");
const exact = (value: unknown, keys: string[]): value is Record<string, unknown> =>
  !!value && typeof value === "object" && !Array.isArray(value) &&
  Object.keys(value).length === keys.length && keys.every(k => Object.hasOwn(value, k));

export function canonicalWorkspaceRecoveryDeposit(raw: unknown, workspace: string): WorkspaceRecoveryDepositProposal {
  if (!exact(raw, ["scope", "enabled", "expectedRevision"]) || raw.enabled !== true || raw.expectedRevision !== 0) throw deny();
  const scope = parseEnvelopeScope(raw.scope);
  if (scope.workspace !== workspace || scope.purpose !== "workspace-recovery") throw deny();
  return {scope, enabled: true, expectedRevision: 0};
}

// The ordinary chunk/envelope operations never receive this freshness seam.
export function isWorkspaceRecoveryDeposit(kind: unknown, proposal: unknown, workspace: string | undefined): boolean {
  if (kind !== "envelope" || !workspace) return false;
  try { canonicalWorkspaceRecoveryDeposit(proposal, workspace); return true; }
  catch { return false; }
}

// Public operator-supplied exact proposals, one per source device. Not a
// browser-provided grant, and never a substitute for private liveness checks.
export function configuredWorkspaceRecoveryDeposits(raw: unknown, workspace: string): WorkspaceRecoveryDepositProposal[] {
  if (raw === undefined || raw === "") return [];
  if (typeof raw !== "string" || raw.length > 16_384) throw deny();
  const list: unknown = JSON.parse(raw);
  if (!Array.isArray(list) || list.length > 16) throw deny();
  const proposals = list.map(value => canonicalWorkspaceRecoveryDeposit(value, workspace));
  if (new Set(proposals.map(p => p.scope.sender)).size !== proposals.length) throw deny();
  return proposals;
}
