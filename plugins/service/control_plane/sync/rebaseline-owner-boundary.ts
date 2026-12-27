// Narrow private boundary: a browser reference can only resolve an independently
// reconstructed candidate, not choose its old head, validator or storage scope.
import {
  parseRebaselineReference,
  parseRebaselineNodeStatus,
  isRebaselineSourceStage,
  type RebaselineNodeStatus,
  type RebaselineBlockedStage
} from './rebaseline-owner-view.ts';
import { rebaselineProposalSHA256, rebaselineSourcePinSHA256 } from './rebaseline-approval.ts';
import type {
  RebaselineProposal,
  SignedRebaselineApproval,
  createRebaselineOwnerStepUp
} from './rebaseline-approval.ts';
import { verifyLegacyGateOwner } from './legacy-gate-passkey-policy.ts';
import type { LegacyGateOwnerEnv } from './legacy-gate-passkey-policy.ts';
import type { FetchKeys } from '../worker/src/auth.ts';
type Stepup = ReturnType<typeof createRebaselineOwnerStepUp>;
type Deps = {
  env: LegacyGateOwnerEnv;
  graph: string;
  sourceNode: string;
  sourcePin?: string;
  ready: () => Promise<boolean>;
  readinessStage?:()=>Promise<RebaselineBlockedStage|null>;
  latestStage?:()=>RebaselineBlockedStage|undefined;
  review: (w: string, n: string, g: string) => Promise<RebaselineProposal | null>;
  stepup: Stepup;
  retained?: () => Promise<SignedRebaselineApproval | null>;
  readEvidence?: (
    approval: SignedRebaselineApproval
  ) => Promise<Pick<RebaselineNodeStatus, 'status' | 'progress' | 'committed'>>;
  now?: () => number;
  fetchKeys?: FetchKeys;
};
/** Reuses existing owner passkey with the exact source/validator action reference. */
export function createRebaselineOwnerBoundary(d: Deps) {
  const now = d.now ?? Date.now,
    workspace = d.env.WORKSPACE_ID!;
  async function authorize(proof: unknown) {
    if (!workspace || (await d.ready()) !== true) throw Error('rebaseline_unavailable');
    await verifyLegacyGateOwner(d.env, proof, { now, fetchKeys: d.fetchKeys, readOnly: true });
  }
  async function exactProposal(raw: unknown, proof: unknown) {
    await authorize(proof);
    const ref = parseRebaselineReference(raw);
    if (ref.sourceNode !== d.sourceNode) throw Error('rebaseline_unavailable');
    const p = await d.review(workspace, ref.sourceNode, d.graph);
    if (
      !p ||
      p.operationId !== ref.operationId ||
      p.sourceNode !== ref.sourceNode ||
      p.workspace !== workspace ||
      p.graphId !== d.graph ||
      (await rebaselineProposalSHA256(p)) !== ref.proposalSHA256
    )
      throw Error('rebaseline_unavailable');
    return { ref, p };
  }
  async function begin(raw: unknown, proof: unknown) {
    try {
      const { p } = await exactProposal(raw, proof);
      return d.stepup.begin(p, proof);
    } catch {
      return null;
    }
  }
  async function finish(raw: unknown, proof: unknown, assertion: unknown) {
    try {
      const { ref, p } = await exactProposal(raw, proof),
        result = await d.stepup.finish(p, proof, assertion);
      return result?.witness.proposalSHA256 === ref.proposalSHA256
        ? { status: 'approved', operationId: ref.operationId, proposalSHA256: ref.proposalSHA256 }
        : null;
    } catch {
      return null;
    }
  }
  async function status(raw: unknown, proof: unknown) {
    try {
      const { ref, p } = await exactProposal(raw, proof),
        row = await d.stepup.status(p, proof);
      return row?.status === 'signed' && row.approval?.witness.proposalSHA256 === ref.proposalSHA256
        ? { status: 'approved', operationId: ref.operationId, proposalSHA256: ref.proposalSHA256 }
        : null;
    } catch {
      return null;
    }
  }
  // Interim owner states only; full stage/activation status is not inferred
  // from a signed approval. The caller must keep readiness false until the
  // complete private staged transfer, validator and CAS graph is linked.
  async function overview(proof: unknown) {
    try {
      if(!workspace)throw Error("rebaseline_unavailable");
      await verifyLegacyGateOwner(d.env,proof,{now,fetchKeys:d.fetchKeys,readOnly:true});
      const blockedStage=d.readinessStage?await d.readinessStage():
        await d.ready()===true?null:"readiness-graph";
      if(blockedStage){
        const lastSourceStage=d.latestStage?.();
        return {version:1,workspaceId:workspace,graphId:d.graph,ready:false,
          rows:[] as unknown[],blockedStage,
          ...(isRebaselineSourceStage(lastSourceStage)?{lastSourceStage}:{})};
      }
      const current = await d.review(workspace, d.sourceNode, d.graph);
      const base = {
        version: 1,
        workspaceId: workspace,
        graphId: d.graph,
        ready: true,
        rows: [] as unknown[]
      };
      const row = current ? await d.stepup.status(current, proof) : null;
      const approval =
        row?.status === 'signed' ? row.approval : !current ? await d.retained?.() : null;
      const p = current ?? approval?.proposal;
      if (!p) {const stage=d.latestStage?.();
        return stage?{...base,blockedStage:stage}:base;}
      if (current && !row) return null;
      const digest = await rebaselineProposalSHA256(p);
      let evidence: Pick<RebaselineNodeStatus, 'status' | 'progress' | 'committed'> = {
        status: approval
          ? 'approved'
          : row?.status === 'awaiting-owner'
            ? 'awaiting-owner'
            : 'blocked'
      };
      if (approval && d.readEvidence) {
        try {
          evidence = await d.readEvidence(approval);
        } catch {
          evidence = { status: p.expiresAt <= Math.floor(now() / 1000) ? 'expired' : 'blocked' };
        }
      }
      // The original schema is bound by the unchanged signed source-pin hash.
      // The target is the exact approved proposal digest, never a browser value.
      let schemaTransition: { prior: string; target: string } | undefined;
      if (d.sourcePin !== undefined) {
        const pin = JSON.parse(d.sourcePin);
        if (await rebaselineSourcePinSHA256(pin) !== p.sourcePinSHA256 ||
          typeof pin.expected_schema !== 'string' || !/^[a-f0-9]{64}$/u.test(pin.expected_schema))
          throw Error('rebaseline_unavailable');
        if (pin.expected_schema !== p.schemaSHA256)
          schemaTransition = { prior: pin.expected_schema, target: p.schemaSHA256 };
      }
      const status = evidence.status;
      const view = {
        operationId: p.operationId,
        proposalSHA256: digest,
        role: 'source',
        sourceNode: p.sourceNode,
        validatorNode: p.validator.nodeId,
        validatorMode: p.validator.mode,
        status,
        issuedAt: p.issuedAt,
        expiresAt: p.expiresAt,
        prior: {
          baselineManifestSHA256: p.prior.baselineManifestSHA256,
          baselineCurrentReceiptSHA256: p.prior.baselineCurrentReceiptSHA256,
          headGeneration: p.prior.headGeneration,
          headReceiptSHA256: p.prior.headReceiptSHA256,
          baselineKeyEpoch: p.prior.baselineKeyEpoch,
          baselinePolicyEpoch: p.prior.baselinePolicyEpoch
        },
        target: {
          snapshotId: p.target.snapshotId,
          generation: 1,
          keyEpoch: p.target.keyEpoch,
          policyEpoch: p.target.policyEpoch
        },
        ...(schemaTransition ? { schemaTransition } : {}),
        ...(evidence.progress ? { progress: evidence.progress } : {}),
        ...(evidence.committed ? { committed: evidence.committed } : {})
      };
      const t = Math.floor(now() / 1000);
      return {
        ...base,
        rows: [
          parseRebaselineNodeStatus(view, t),
          parseRebaselineNodeStatus({ ...view, role: 'validator' }, t)
        ]
      };
    } catch {
      return null;
    }
  }
  return { begin, finish, status, overview };
}
