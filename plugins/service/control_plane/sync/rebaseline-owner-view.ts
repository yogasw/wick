import {envelopeReplicaStages} from "./key-envelope-contract.ts";
// Explicit signed operation window; native preparation enforces the same cap.
export const rebaselineWindowSeconds = 21600;
// Browser-safe bounded status and exact owner reference only. Never include
// signed policy/permit objects, proof material, provider paths or credentials.
const hash = /^[a-f0-9]{64}$/u,
  id = /^[A-Za-z0-9_-]{1,64}$/u;
const exact = (raw: unknown, keys: string[]) =>
  !!raw &&
  typeof raw === 'object' &&
  !Array.isArray(raw) &&
  Object.keys(raw).length === keys.length &&
  keys.every((k) => Object.hasOwn(raw, k));
const text = (v: unknown, r: RegExp): v is string => typeof v === 'string' && r.test(v);
const pos = (v: unknown, max = Number.MAX_SAFE_INTEGER) =>
  Number.isSafeInteger(v) && Number(v) > 0 && Number(v) <= max;
const nonneg = (v: unknown, max: number) =>
  Number.isSafeInteger(v) && Number(v) >= 0 && Number(v) <= max;
const deny = () => Error('rebaseline_status_invalid');
const time = (v: unknown) => pos(v, 8_640_000_000_000),
  chunkBytes = 1024 * 1024;
// Owner-only diagnostics are deliberately a closed, nonsecret vocabulary.
export const rebaselineBlockedStages = [
  'readiness-graph', 'readiness-validator', 'readiness-owner', 'readiness-envelope',
  'source-live', 'owner-retained', 'validator-live', 'owner-signature', 'prior-exact',
  'physical-current', 'physical-policy', 'physical-head', 'old-root',
  'old-root-row', 'old-root-head', 'old-root-receipt', 'old-root-envelope',
  'old-root-mirror', ...envelopeReplicaStages, 'old-root-live', 'old-root-recheck', 'current-baseline',
  'workspace-replica', 'current-receipt', 'signed-root-receipt', 'signed-current-receipt',
  'current-recheck', 'current-mismatch', 'proposal', 'final-recheck', 'candidate-row-conflict',
  'expired-recovery-checking', 'expired-preparation-renewing', 'auto-schema-disabled'
] as const;
export type RebaselineBlockedStage = typeof rebaselineBlockedStages[number];
export function isRebaselineBlockedStage(value: unknown): value is RebaselineBlockedStage {
  return rebaselineBlockedStages.some(stage => stage === value);
}
export type RebaselineSourceStage = Exclude<RebaselineBlockedStage, `readiness-${string}`>;
export function isRebaselineSourceStage(value: unknown): value is RebaselineSourceStage {
  return isRebaselineBlockedStage(value) && !value.startsWith('readiness-');
}
/** Browser-safe reference; never forwards raw authority proposal or key material. */
export type RebaselineReference = {
  operationId: string;
  sourceNode: string;
  proposalSHA256: string;
};
/** Validates the exact opaque owner action reference before triggering passkey. */
export function parseRebaselineReference(raw: unknown): RebaselineReference {
  if (!exact(raw, ['operationId', 'sourceNode', 'proposalSHA256'])) throw deny();
  const r = raw as RebaselineReference;
  if (!text(r.operationId, hash) || !text(r.sourceNode, id) || !text(r.proposalSHA256, hash))
    throw deny();
  return { operationId: r.operationId, sourceNode: r.sourceNode, proposalSHA256: r.proposalSHA256 };
}
export type ContinuationOwnerView={ref:RebaselineReference;status:'authorization-required'}|
  {ref:RebaselineReference;status:'authorized';preparationSHA256:string;continuationGrantSHA256:string;targetSchemaSHA256:string;expiresAt:number};
export function parseContinuationOwnerView(raw:unknown):ContinuationOwnerView{
  const r=raw as ContinuationOwnerView;
  if(exact(raw,['ref','status'])&&r.status==='authorization-required')return {ref:parseRebaselineReference(r.ref),status:r.status};
  if(exact(raw,['ref','status','preparationSHA256','continuationGrantSHA256','targetSchemaSHA256','expiresAt'])&&r.status==='authorized'&&
    text(r.preparationSHA256,hash)&&text(r.continuationGrantSHA256,hash)&&text(r.targetSchemaSHA256,hash)&&time(r.expiresAt))
    return {ref:parseRebaselineReference(r.ref),status:r.status,preparationSHA256:r.preparationSHA256,
      continuationGrantSHA256:r.continuationGrantSHA256,targetSchemaSHA256:r.targetSchemaSHA256,expiresAt:r.expiresAt};
  throw deny();
}
/** Allowlisted distinct evidence phases; validation is not activation. */
export const rebaselineStates = [
  'awaiting-owner',
  'approved',
  'staging',
  'staged',
  'validating',
  'validated',
  'activating',
  'active',
  'blocked',
  'expired'
] as const;
/** Nonsecret source or validator status derived from verified private authority state. */
export type RebaselineNodeStatus = RebaselineReference & {
  role: 'source' | 'validator';
  validatorNode: string;
  validatorMode: 'detached-r2-restore-v1' | 'same-node-r2-restore-v1';
  status: (typeof rebaselineStates)[number];
  issuedAt: number;
  expiresAt: number;
  prior: {
    baselineManifestSHA256: string;
    baselineCurrentReceiptSHA256: string;
    headGeneration: number;
    headReceiptSHA256: string;
    baselineKeyEpoch: number;
    baselinePolicyEpoch: number;
  };
  target: { snapshotId: string;
      generation: 1;
      keyEpoch: number;
      policyEpoch: number };
  schemaTransition?: { prior: string; target: string };
  progress?: {
    verifiedChunks: number;
    totalChunks: number;
    verifiedBytes: number;
    totalBytes: number;
    checkedAt: number;
  };
  committed?: {
    manifestSHA256: string;
    receiptSHA256: string;
    validatedAt?: number;
    activatedAt?: number;
  };
};
/** Rejects partial, stale or contradictory status, including unverified completion. */
export function parseRebaselineNodeStatus(raw: unknown, now: number): RebaselineNodeStatus {
  const r = raw as RebaselineNodeStatus;
  if (
    !time(now) ||
    !r ||
    !exact(raw, [
      'operationId',
      'proposalSHA256',
      'role',
      'sourceNode',
      'validatorNode',
      'validatorMode',
      'status',
      'issuedAt',
      'expiresAt',
      'prior',
      'target',
      ...(Object.hasOwn(r, 'schemaTransition') ? ['schemaTransition'] : []),
      ...(Object.hasOwn(r, 'progress') ? ['progress'] : []),
      ...(Object.hasOwn(r, 'committed') ? ['committed'] : [])
    ])
  )
    throw deny();
  const ref = parseRebaselineReference({
    operationId: r.operationId,
    sourceNode: r.sourceNode,
    proposalSHA256: r.proposalSHA256
  });
  if (
    !text(r.validatorNode, id) ||
    // Same node only with the explicit same-node mode (owner opt-in).
    (r.validatorNode === r.sourceNode) !== (r.validatorMode === 'same-node-r2-restore-v1') ||
    (r.validatorMode !== 'detached-r2-restore-v1' && r.validatorMode !== 'same-node-r2-restore-v1') ||
    !['source', 'validator'].includes(r.role) ||
    !rebaselineStates.includes(r.status) ||
    !time(r.issuedAt) ||
    !time(r.expiresAt) ||
    r.issuedAt > now ||
    r.expiresAt <= r.issuedAt ||
    r.expiresAt - r.issuedAt > rebaselineWindowSeconds
  )
    throw deny();
  const p = r.prior,
    t = r.target;
  if (
    !exact(p, [
      'baselineManifestSHA256',
      'baselineCurrentReceiptSHA256',
      'headGeneration',
      'headReceiptSHA256',
      'baselineKeyEpoch',
      'baselinePolicyEpoch'
    ]) ||
    ![p.baselineManifestSHA256, p.baselineCurrentReceiptSHA256, p.headReceiptSHA256].every((v) =>
      text(v, hash)
    ) ||
    !pos(p.headGeneration, 4096) ||
    !pos(p.baselineKeyEpoch, 0xffffffff) ||
    !pos(p.baselinePolicyEpoch) ||
    !exact(t, ['snapshotId', 'generation', 'keyEpoch', 'policyEpoch']) ||
    t.snapshotId !== 'rb-' + ref.operationId ||
    t.generation !== 1 ||
    !pos(t.keyEpoch, 0xffffffff) ||
    t.keyEpoch <= p.baselineKeyEpoch ||
    !pos(t.policyEpoch) ||
    t.policyEpoch <= p.baselinePolicyEpoch
  )
    throw deny();
  const schema = r.schemaTransition;
  if (Object.hasOwn(r, 'schemaTransition') &&
    (!exact(schema, ['prior', 'target']) || !schema || !text(schema.prior, hash) ||
      !text(schema.target, hash) || schema.prior === schema.target))
    throw deny();
  const progress = r.progress,
    c = r.committed;
  if (
    Object.hasOwn(r, 'progress') &&
    (!exact(progress, [
      'verifiedChunks',
      'totalChunks',
      'verifiedBytes',
      'totalBytes',
      'checkedAt'
    ]) ||
      !progress ||
      !pos(progress.totalChunks, 512) ||
      !nonneg(progress.verifiedChunks, progress.totalChunks) ||
      !pos(progress.totalBytes, 512 * chunkBytes) ||
      !nonneg(progress.verifiedBytes, progress.totalBytes) ||
      progress.totalChunks !== Math.ceil(progress.totalBytes / chunkBytes) ||
      (progress.verifiedChunks === 0) !== (progress.verifiedBytes === 0) ||
      (progress.verifiedChunks === progress.totalChunks) !==
        (progress.verifiedBytes === progress.totalBytes) ||
      progress.verifiedBytes > progress.verifiedChunks * chunkBytes ||
      !time(progress.checkedAt) ||
      progress.checkedAt < r.issuedAt ||
      progress.checkedAt > now + 5 ||
      ['awaiting-owner', 'approved'].includes(r.status))
  )
    throw deny();
  if (
    Object.hasOwn(r, 'committed') &&
    (!c ||
      !exact(c, [
        'manifestSHA256',
        'receiptSHA256',
        ...(Object.hasOwn(c, 'validatedAt') ? ['validatedAt'] : []),
        ...(Object.hasOwn(c, 'activatedAt') ? ['activatedAt'] : [])
      ]) ||
      !text(c.manifestSHA256, hash) ||
      !text(c.receiptSHA256, hash) ||
      c.manifestSHA256 === p.baselineManifestSHA256 ||
      [p.baselineCurrentReceiptSHA256, p.headReceiptSHA256].includes(c.receiptSHA256) ||
      ['awaiting-owner', 'approved', 'staging'].includes(r.status) ||
      (c.validatedAt !== undefined &&
        (!time(c.validatedAt) ||
          c.validatedAt < r.issuedAt ||
          c.validatedAt >= r.expiresAt ||
          c.validatedAt > now ||
          ['staged', 'validating'].includes(r.status))) ||
      (c.activatedAt !== undefined &&
        (!time(c.activatedAt) ||
          c.validatedAt === undefined ||
          c.activatedAt < c.validatedAt ||
          c.activatedAt >= r.expiresAt ||
          c.activatedAt > now ||
          !['active', 'blocked', 'expired'].includes(r.status))))
  )
    throw deny();
  if (
    (['staged', 'validating', 'validated', 'activating', 'active'].includes(r.status) && !c) ||
    (['validated', 'activating', 'active'].includes(r.status) && c?.validatedAt === undefined) ||
    (r.status === 'active' && c?.activatedAt === undefined) ||
    (r.status === 'awaiting-owner' && r.expiresAt <= now) ||
    (c && progress && progress.verifiedBytes !== progress.totalBytes)
  )
    throw deny();
  return {
    ...ref,
    role: r.role,
    validatorNode: r.validatorNode,
    validatorMode: r.validatorMode,
    status: r.status,
    issuedAt: r.issuedAt,
    expiresAt: r.expiresAt,
    prior: {
      baselineManifestSHA256: p.baselineManifestSHA256,
      baselineCurrentReceiptSHA256: p.baselineCurrentReceiptSHA256,
      headGeneration: p.headGeneration,
      headReceiptSHA256: p.headReceiptSHA256,
      baselineKeyEpoch: p.baselineKeyEpoch,
      baselinePolicyEpoch: p.baselinePolicyEpoch
    },
    target: {
      snapshotId: t.snapshotId,
      generation: t.generation,
      keyEpoch: t.keyEpoch,
      policyEpoch: t.policyEpoch
    },
    ...(schema ? { schemaTransition: { prior: schema.prior, target: schema.target } } : {}),
    ...(progress
      ? {
          progress: {
            verifiedChunks: progress.verifiedChunks,
            totalChunks: progress.totalChunks,
            verifiedBytes: progress.verifiedBytes,
            totalBytes: progress.totalBytes,
            checkedAt: progress.checkedAt
          }
        }
      : {}),
    ...(c
      ? {
          committed: {
            manifestSHA256: c.manifestSHA256,
            receiptSHA256: c.receiptSHA256,
            ...(c.validatedAt !== undefined ? { validatedAt: c.validatedAt } : {}),
            ...(c.activatedAt !== undefined ? { activatedAt: c.activatedAt } : {})
          }
        }
      : {})
  };
}
/** Accepts only exact correlated source/validator status from the trusted owner authority. */
export function parseRebaselineOverview(
  raw: unknown,
  workspace: string,
  graph: string,
  now: number
) {
  const continuation=!!raw&&typeof raw==='object'&&Object.hasOwn(raw,'continuation');
  const auto=!!raw&&typeof raw==='object'&&Object.hasOwn(raw,'auto');
  const blocked=!!raw&&typeof raw==='object'&&Object.hasOwn(raw,'blockedStage');
  const lastSource=!!raw&&typeof raw==='object'&&Object.hasOwn(raw,'lastSourceStage');
  if (!exact(raw, ['version', 'workspaceId', 'graphId', 'ready', 'rows',
    ...(blocked?['blockedStage']:[]), ...(lastSource?['lastSourceStage']:[]),...(continuation?['continuation']:[]),...(auto?['auto']:[])])) throw deny();
  const r = raw as {
    version: number;
    workspaceId: string;
    graphId: string;
    ready: boolean;
    rows: unknown[];
    blockedStage?:unknown;
    lastSourceStage?:unknown;
    continuation?:unknown;
    auto?:unknown;
  };
  if (
    r.version !== 1 ||
    r.workspaceId !== workspace ||
    r.graphId !== graph ||
    !text(graph, hash) ||
    typeof r.ready !== 'boolean' ||
    !Array.isArray(r.rows) ||
    r.rows.length > 32 ||
    (!r.ready && r.rows.length) ||
    (blocked && (!isRebaselineBlockedStage(r.blockedStage) || r.rows.length!==0)) ||
    (lastSource && (r.ready || !blocked || !isRebaselineSourceStage(r.lastSourceStage)))
  )
    throw deny();
  const rows = r.rows.map((v) => parseRebaselineNodeStatus(v, now));
  const roles = new Set<string>();
  for (const v of rows) {
    const k = v.role + ':' + (v.role === 'source' ? v.sourceNode : v.validatorNode);
    if (roles.has(k)) throw deny();
    roles.add(k);
    const peer = rows.find((x) => x.operationId === v.operationId && x.role !== v.role);
    if (!peer || JSON.stringify({ ...v, role: peer.role }) !== JSON.stringify(peer)) throw deny();
  }
  return { version: 1 as const, workspaceId: workspace, graphId: graph, ready: r.ready, rows,
    ...(isRebaselineBlockedStage(r.blockedStage)?{blockedStage:r.blockedStage}:{}),
    ...(isRebaselineSourceStage(r.lastSourceStage)?{lastSourceStage:r.lastSourceStage}:{}),
    ...(continuation?{continuation:parseContinuationOwnerView(r.continuation)}:{}),
    ...(auto?{auto:parseRebaselineAutoStatus(r.auto)}:{}) };
}
/** Automatic-policy outcome (reason code only, never a secret or approval). */
export function parseRebaselineAutoStatus(raw: unknown) {
  const v = raw as { operationId: string; reason: string; at: number };
  if (!exact(raw, ['operationId', 'reason', 'at']) || !text(v.operationId, hash) ||
    typeof v.reason !== 'string' || !/^[a-z0-9_:.-]{1,96}$/u.test(v.reason) || !time(v.at)) throw deny();
  return { operationId: v.operationId, reason: v.reason, at: v.at };
}
