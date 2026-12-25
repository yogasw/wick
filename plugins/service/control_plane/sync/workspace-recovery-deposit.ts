// Short, one-use owner witness and private readback helpers for workspace custody.
import {digest, token} from "../worker/src/auth.ts";
import type {Store} from "../worker/src/types.ts";
import {canonicalWorkspaceRecoveryDeposit} from "./workspace-recovery-deposit-contract.ts";
import type {WorkspaceRecoveryDepositProposal,WorkspaceRecoveryDepositStatus} from "./workspace-recovery-deposit-contract.ts";
import {parseEnvelopeScope} from "./key-envelope-contract.ts";
import type {EnvelopeScope} from "./key-envelope-contract.ts";
export * from "./workspace-recovery-deposit-contract.ts";
const deny = () => Error("workspace_recovery_deposit_denied");

export async function workspaceRecoveryDepositDigest(proposal: unknown, workspace: string): Promise<string> {
  return digest(JSON.stringify(["wick:workspace-recovery-deposit-owner:v1", canonicalWorkspaceRecoveryDeposit(proposal, workspace)]));
}

type Witness = {nonce: string; proposalDigest: string; owner: string; expiresAt: number};
const witnessKey = "owner-policy:workspace-recovery-deposit-witness";

export async function createWorkspaceRecoveryDepositWitness(proposal: unknown, workspace: string, owner: string, expiresAt: number, now: number): Promise<Witness> {
  return {nonce: token(), proposalDigest: await workspaceRecoveryDepositDigest(proposal, workspace), owner, expiresAt: Math.min(expiresAt, now + 15_000)};
}

export function retainWorkspaceRecoveryDepositWitness(tx: Store, witness: Witness, now: number): void {
  const prior = tx.get<Witness>(witnessKey);
  if (witness.expiresAt <= now || (prior && prior.expiresAt > now)) throw deny();
  tx.put(witnessKey, witness);
}

export function consumeWorkspaceRecoveryDepositWitness(store: Store, nonce: unknown, proposalDigest: unknown, owner: unknown, now: number): boolean {
  try {
    return store.atomic(tx => {
      const witness = tx.get<Witness>(witnessKey);
      if (!witness || witness.expiresAt <= now || witness.nonce !== nonce ||
        witness.proposalDigest !== proposalDigest || witness.owner !== owner) return false;
      tx.remove(witnessKey);
      return true;
    });
  } catch { return false; }
}

type OriginalSourceState = "ready" | "original-not-mirrored" | "blocked";

// Re-read the current exact committed original after checking its independent
// R2 replica. No change to the original snapshot or its approval is implied.
export async function verifyOriginalWorkspaceRecoverySource(scope: EnvelopeScope, deps: {
  live(workspace:string,node:string):Promise<boolean>;
  resolveCommitted(query: Omit<EnvelopeScope,"recoveryFingerprint"|"envelopeSHA256">):Promise<EnvelopeScope|null>;
  verifyReplica(scope:EnvelopeScope):Promise<boolean>;
}): Promise<OriginalSourceState> {
  try {
    if (scope.purpose !== "workspace-recovery" || await deps.live(scope.workspace,scope.sender) !== true) return "blocked";
    const query = {purpose:"snapshot" as const,workspace:scope.workspace,dataset:scope.dataset,sender:scope.sender,
      receiver:scope.sender,keyId:scope.keyId,keyEpoch:scope.keyEpoch};
    const committed = await deps.resolveCommitted(query);
    if (!committed) return "blocked";
    const original = parseEnvelopeScope(committed);
    if (Object.entries(query).some(([k,v])=>original[k as keyof EnvelopeScope] !== v) ||
      original.recoveryFingerprint === scope.recoveryFingerprint ||
      original.envelopeSHA256 === scope.envelopeSHA256) return "blocked";
    try {
      if (await deps.verifyReplica(original) !== true) return "original-not-mirrored";
    } catch { return "original-not-mirrored"; }
    const current = await deps.resolveCommitted(query);
    return current && JSON.stringify(parseEnvelopeScope(current)) === JSON.stringify(original) &&
      await deps.live(scope.workspace,scope.sender) === true ? "ready" : "blocked";
  } catch { return "blocked"; }
}
// The replica binding must exist before any approval. It is checked only
// after the exact ciphertext commitment, and verified again before success.
export async function workspaceRecoveryDepositState(proposal: WorkspaceRecoveryDepositProposal, deps: {
  sourceState(scope: EnvelopeScope): Promise<OriginalSourceState>;
  policyState(scope: EnvelopeScope): "ready" | "approved" | "blocked";
  committed(scope: EnvelopeScope): Promise<boolean>;
  verifyReplica?: (scope: EnvelopeScope) => Promise<boolean>;
}): Promise<WorkspaceRecoveryDepositStatus> {
  try {
    const scope = proposal.scope;
    if (!deps.verifyReplica) return "blocked";
    const original = await deps.sourceState(scope);
    if (original !== "ready") return original;
    const policy = deps.policyState(scope);
    if (policy !== "approved") return policy;
    if (await deps.committed(scope) !== true) return "approved";
    if (await deps.verifyReplica(scope) !== true) return "awaiting-replica";
    return await deps.committed(scope) === true ? "verified" : "blocked";
  } catch { return "blocked"; }
}

export async function approveWorkspaceRecoveryWithWitness(raw: unknown, owner: unknown, nonce: unknown, workspace: string, expectedOwner: string | undefined, deps: {
  status(proposal: WorkspaceRecoveryDepositProposal): Promise<WorkspaceRecoveryDepositStatus>;
  consume(nonce: string, proposalDigest: string, owner: string): Promise<boolean>;
  commit(proposal: WorkspaceRecoveryDepositProposal): {revision: number};
}) {
  try {
    const proposal = canonicalWorkspaceRecoveryDeposit(raw, workspace);
    if (typeof owner !== "string" || !owner || owner !== expectedOwner ||
      typeof nonce !== "string" || !/^[A-Za-z0-9_-]{43}$/u.test(nonce) ||
      await deps.status(proposal) !== "ready") return null;
    if (await deps.consume(nonce, await workspaceRecoveryDepositDigest(proposal, workspace), owner) !== true) return null;
    if (await deps.status(proposal) !== "ready") return null;
    const result = deps.commit(proposal);
    return result?.revision === 1 ? {revision: 1} : null;
  } catch { return null; }
}
