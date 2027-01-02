import {validatorModeMatches} from "./rebaseline-same-node.ts";
import {parseRebaselineCandidateAckIntent,type RebaselineCandidateAck} from "./rebaseline-candidate-ack.ts";
import {consumeContinuationGrant,readContinuationGrant,validContinuationScope,continuationRootKey,type Grant,type ContinuationScope} from "./rebaseline-continuation.ts";
import {parseRebaselineReference} from "./rebaseline-owner-view.ts";
import {isRebaselineBlockedStage,type RebaselineBlockedStage} from "./rebaseline-owner-view.ts";
import { rebaselineWindowSeconds } from './rebaseline-owner-view.ts';
// Private candidate evidence composer. It stages signed *metadata* only, no
// provider grant, key deposit, generic public route or root activation. Private
// machine and owner access requires the exact verified graph readiness.
import type { Store } from '../worker/src/types.ts';
import { digest } from '../worker/src/auth.ts';
import { baselineSourcePinMatches, canonicalBaselineProposal } from './baseline-policy-contract.ts';
import {
  canonicalPhysicalOwnerProposal,
  physicalDER,
  physicalLocalDomain,
  physicalProposalDigest
} from './physical-owner-contract.ts';
import { canonicalPhysicalChain, physicalGenerationLimit } from './physical-delta-authority.ts';
import type { PhysicalChain } from './physical-delta-authority.ts';
import { physicalHex, physicalPolicyDomain, physicalSignature } from './physical-delta-policy.ts';
import {
  canonicalRebaselineProposal,
  configuredRebaselineSchema,
  canAbandonUnsignedRebaseline,
  isExpiredSignedAutoRebaseline,
  canonicalRebaselineValidator,
  rebaselineAudience,
  rebaselineProposalSHA256,
  rebaselineSourcePinSHA256
} from './rebaseline-approval.ts';
import type {
  RebaselineProposal,
  RebaselineCurrentEvidence,
  RebaselineValidator
} from './rebaseline-approval.ts';
import type { createPhysicalRuntime } from './physical-delta-runtime.ts';
import type { createLegacyOwnerPolicyStepUp } from './owner-policy-legacy-stepup.ts';
const deny = () => Error('rebaseline_candidate_denied'),
  hash = /^[a-f0-9]{64}$/u,
  id = /^[A-Za-z0-9_-]{1,64}$/u;
const enc = new TextEncoder(),
  eq = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
const plainRecord = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === 'object' && !Array.isArray(v) &&
  (Object.getPrototypeOf(v) === Object.prototype || Object.getPrototypeOf(v) === null);
const exact = (v: unknown, k: string[]) =>
  !!v &&
  typeof v === 'object' &&
  !Array.isArray(v) &&
  Object.keys(v).length === k.length &&
  k.every((x) => Object.hasOwn(v, x));
const hex = (v: unknown): v is string => typeof v === 'string' && hash.test(v);
const positive = (v: unknown, max = Number.MAX_SAFE_INTEGER) =>
  Number.isSafeInteger(v) && Number(v) > 0 && Number(v) <= max;
const base64 = (b: Uint8Array) => btoa(String.fromCharCode(...b));
export type NativePreparation = {
  format: string;
  operationId: string;
  workspace: string;
  sourceNode: string;
  graphId: string;
  priorManifestSHA256: string;
  priorPhysicalProvisionSHA256: string;
  priorChain: PhysicalChain;
  priorHead: { generation: number;
      receiptSHA256: string };
  snapshotId: string;
  keyId: string;
  keyEpoch: number;
  policyEpoch: number;
  deltaKeyId: string;
  deltaKeyEpoch: number;
  localRecoveryFingerprint: string;
  workspaceRecoveryFingerprint: string;
  issuedAt: number;
  expiresAt: number;
};
/** Carries opaque candidate metadata and digest pins before any approved upload. */
export type NativePreparedEnvelopes = {
  preparation: NativePreparation;
  localEnvelopeSHA256: string;
  workspaceEnvelopeSHA256: string;
  deltaEnvelopeSHA256: string;
  deltaLocalWrappedSHA256: string;
  // Automatic mode only: schema digest the source verified offline on the
  // staged snapshot. Rejected unless the owner enabled REBASELINE_AUTO_APPROVE.
  targetSchemaSHA256?: string;
};
/** Existing independently verified owner packages retained for rebaseline continuity. */
export type RebaselineOwnerPackages = NonNullable<
  ReturnType<ReturnType<typeof createLegacyOwnerPolicyStepUp>['readRebaselineOwnerPackages']>
>;
type Current = Awaited<ReturnType<ReturnType<typeof createPhysicalRuntime>['rebaselineCurrent']>>;
/** Private authority dependencies for independently verified current candidate evidence. */
export interface CandidateDeps {
  store: Store;
  workspace: string;
  graphId: string;
  ownerPublicJWK: string;
  ownerFingerprint: string;
  sourcePin: string;
  targetSchema?: string;
  // Owner opt-in automatic mode: accept the source-verified target schema and
  // retry expired attempts without the bounded owner continuation.
  autoApprove?: boolean;
  // Owner opt-in (auto + REBASELINE_SAME_NODE_VALIDATION): the configured
  // validator may be the source node itself (same-node-local custody).
  sameNodeValidation?: boolean;
  // Only existing identity authority consumes this exact intent. Never store
  // a token, proof or sequence. Read-current dependencies are private.
  authenticate: (
    workspace: string,
    node: string,
    intent: string,
    credential: unknown
  ) => Promise<boolean>;
  live: (workspace: string, node: string) => Promise<boolean>;
  ownerPackages: (workspace: string, node: string) => Promise<RebaselineOwnerPackages | null>;
  // Independently configured exact already-enrolled validation recipient.
  // Never accept a device choice or public key from source candidate data.
  validatorIdentity: (
    workspace: string,
    sourceNode: string,
    graph: string
  ) => Promise<RebaselineValidator | null>;
  current: (chain: PhysicalChain) => Promise<Current>;
  // Auto mode only: independent evidence that an expired auto-signed
  // operation never started activation (no chunk decision, no envelope
  // freeze). Lets the expired-attempt recovery release it like an unsigned
  // one; absent or false keeps the retained activation/abort flow.
  signedNeverActivated?: (operationId: string, proposalSHA256: string) => Promise<boolean>;
  now?: () => number;
}
/** Exact native preparation metadata, independently scoped and time bounded. */
export function canonicalNativePreparation(raw: unknown, workspace: string, graph: string, now: number): NativePreparation {
  if (!plainRecord(raw)) throw deny();
  const v = raw as unknown as NativePreparation;
  if (!plainRecord(v.priorChain) || !plainRecord(v.priorHead)) throw deny();
  const p: NativePreparation = {
    format: v.format,
    operationId: v.operationId,
    workspace: v.workspace,
    sourceNode: v.sourceNode,
    graphId: v.graphId,
    priorManifestSHA256: v.priorManifestSHA256,
    priorPhysicalProvisionSHA256: v.priorPhysicalProvisionSHA256,
    priorChain: canonicalPhysicalChain(v.priorChain),
    priorHead: { generation: v.priorHead.generation, receiptSHA256: v.priorHead.receiptSHA256 },
    snapshotId: v.snapshotId,
    keyId: v.keyId,
    keyEpoch: v.keyEpoch,
    policyEpoch: v.policyEpoch,
    deltaKeyId: v.deltaKeyId,
    deltaKeyEpoch: v.deltaKeyEpoch,
    localRecoveryFingerprint: v.localRecoveryFingerprint,
    workspaceRecoveryFingerprint: v.workspaceRecoveryFingerprint,
    issuedAt: v.issuedAt,
    expiresAt: v.expiresAt
  };

  const c=p.priorChain;
  if (!exact(raw,Object.keys(p)) || !exact(v.priorChain,Object.keys(c)) ||
    !exact(v.priorHead,Object.keys(p.priorHead)) || !eq(raw,p) ||
    p.format !== 'wick-control-plane-rebaseline-preparation-v1' ||
    !hex(p.operationId) ||
    p.workspace !== workspace ||
    p.graphId !== graph ||
    !hex(graph) ||
    !id.test(p.sourceNode) ||
    c.workspace !== workspace ||
    c.graphId !== graph ||
    c.sender !== p.sourceNode ||
    c.receiver !== p.sourceNode ||
    c.dataset !== 'sqlite-db' ||
    ![
      p.priorManifestSHA256,
      p.priorPhysicalProvisionSHA256,
      p.priorHead.receiptSHA256,
      p.localRecoveryFingerprint,
      p.workspaceRecoveryFingerprint
    ].every(hex) ||
    p.localRecoveryFingerprint === p.workspaceRecoveryFingerprint ||
    !positive(p.priorHead.generation, physicalGenerationLimit) ||
    (p.priorHead.generation === 1 && p.priorHead.receiptSHA256 !== c.rootReceiptSHA256) ||
    p.snapshotId !== 'rb-' + p.operationId ||
    p.keyId !== 'rb-data-' + p.operationId ||
    p.deltaKeyId !== 'rb-delta-' + p.operationId ||
    p.deltaKeyEpoch !== p.keyEpoch ||
    !positive(p.keyEpoch, 0xffffffff) ||
    !positive(p.policyEpoch) ||
    !positive(p.issuedAt) ||
    !positive(p.expiresAt) ||
    p.issuedAt > now ||
    p.expiresAt <= now ||
    p.expiresAt - p.issuedAt > rebaselineWindowSeconds
  )
    throw deny();

  return p;
}
/** Historical parsing is confined to expired-attempt recovery; never grants a fresh lease. */
export function canonicalExpiredNativePreparation(raw: unknown, workspace: string, graph: string, now: number): NativePreparation {
  const issuedAt=(raw as {issuedAt?:unknown}|null)?.issuedAt;
  if (!positive(issuedAt)||typeof issuedAt!=='number') throw deny();
  const p=canonicalNativePreparation(raw,workspace,graph,issuedAt);
  if(p.expiresAt>now)throw deny();
  return p;
}
/** Identifies exact preparation even if encrypted candidate envelopes were not created. */
export const nativeRebaselinePreparationDigest=(p:NativePreparation)=>
  physicalHex('wick/control-plane-rebaseline-preparation/v1\0'+JSON.stringify(p));
/** Rejects candidate-controlled old scope, limits and arbitrary target identifiers. */
export function canonicalNativePreparedEnvelopes(raw:unknown,workspace:string,graph:string,now:number):NativePreparedEnvelopes{
  const keys=['preparation','localEnvelopeSHA256','workspaceEnvelopeSHA256','deltaEnvelopeSHA256','deltaLocalWrappedSHA256'];
  const withSchema=plainRecord(raw)&&Object.hasOwn(raw,'targetSchemaSHA256');
  if(!exact(raw,withSchema?[...keys,'targetSchemaSHA256']:keys))throw deny();
  const r=raw as NativePreparedEnvelopes;
  const canonical:NativePreparedEnvelopes={preparation:canonicalNativePreparation(r.preparation,workspace,graph,now),
    localEnvelopeSHA256:r.localEnvelopeSHA256,workspaceEnvelopeSHA256:r.workspaceEnvelopeSHA256,
    deltaEnvelopeSHA256:r.deltaEnvelopeSHA256,deltaLocalWrappedSHA256:r.deltaLocalWrappedSHA256,
    ...(withSchema?{targetSchemaSHA256:r.targetSchemaSHA256}:{})};
  const digests=[r.localEnvelopeSHA256,r.workspaceEnvelopeSHA256,r.deltaEnvelopeSHA256,r.deltaLocalWrappedSHA256];
  if(!eq(raw,canonical)||!digests.every(hex)||new Set(digests).size!==4||(withSchema&&!hex(r.targetSchemaSHA256)))throw deny();
  return canonical;
}
/** Identifies exact prepared envelopes without exposing their contents. */
export const nativeRebaselineCandidateDigest = (p: NativePreparedEnvelopes) =>
  physicalHex('wick/control-plane-rebaseline-candidate/v1\0' + JSON.stringify(p));
function boundedJSON(raw: unknown) {
  if (typeof raw !== 'string' || raw.length > 65536) throw deny();
  const parsed = JSON.parse(raw);
  if (JSON.stringify(parsed) !== raw) throw deny();
  return parsed;
}
/** Reuses existing signed owner packages and independent source pins. */
export async function verifyRebaselineOwnerPackages(
  saved: RebaselineOwnerPackages,
  d: Pick<
    CandidateDeps,
    'workspace' | 'graphId' | 'ownerPublicJWK' | 'ownerFingerprint' | 'sourcePin'
  >,
  node: string,
  now: number
) {
  const b = saved.baseline,
    s = saved.physical;
  if (
    !exact(b, ['trust', 'policy', 'owner_public_der']) ||
    !exact(s, ['proposalSHA256', 'workspace', 'actor_node', 'provisioning']) ||
    s.workspace !== d.workspace ||
    s.actor_node !== node
  )
    throw deny();
  const t = boundedJSON(b.trust),
    p = boundedJSON(b.policy),
    local = boundedJSON(s.provisioning);
  if (
    !exact(t, ['trust', 'signature']) ||
    !exact(p, ['policy', 'signature']) ||
    !exact(local, ['owner_public_der', 'policy', 'signature']) ||
    !p.policy ||
    !positive(p.policy.issued_at) ||
    p.policy.issued_at > now
  )
    throw deny();
  const canonical = canonicalBaselineProposal(
    { trust: t.trust, policy: p.policy },
    d.workspace,
    p.policy.issued_at
  );
  if (
    !eq(canonical.trust, t.trust) ||
    !eq(canonical.policy, p.policy) ||
    canonical.policy.node_id !== node ||
    canonical.policy.graph_id !== d.graphId ||
    canonical.trust.custody_mode !== 'same-node-local' ||
    canonical.policy.local_loss_accepted !== true
  )
    throw deny();
  const j = JSON.parse(d.ownerPublicJWK);
  if (
    !exact(j, ['crv', 'kty', 'x', 'y']) ||
    j.crv !== 'P-256' ||
    j.kty !== 'EC' ||
    (await digest(JSON.stringify({ crv: j.crv, kty: j.kty, x: j.x, y: j.y }))) !==
      d.ownerFingerprint ||
    canonical.trust.owner_fingerprint !== d.ownerFingerprint ||
    canonical.trust.receipt_fingerprint === d.ownerFingerprint
  )
    throw deny();
  const key = await crypto.subtle.importKey(
      'jwk',
      j,
      { name: 'ECDSA', namedCurve: 'P-256' },
      true,
      ['verify']
    ),
    exported = await crypto.subtle.exportKey('spki', key);
  if (!(exported instanceof ArrayBuffer)) throw deny();
  const der = base64(new Uint8Array(exported));
  if (b.owner_public_der !== der || local.owner_public_der !== der) throw deny();
  const verify = (domain: string, body: unknown, signature: Uint8Array) =>
    crypto.subtle.verify(
      { name: 'ECDSA', hash: 'SHA-256' },
      key,
      signature,
      enc.encode(domain + JSON.stringify(body))
    );
  if (
    !(await verify(
      'wick/control-plane/baseline-trust/v1\0',
      canonical.trust,
      physicalDER(t.signature)
    )) ||
    !(await verify(
      'wick/control-plane-local-baseline-policy/v1\0',
      canonical.policy,
      physicalDER(p.signature)
    ))
  )
    throw deny();
  if (
    !exact(local.policy, [
      'format',
      'remote',
      'remote_signature',
      'source',
      'receipt_public_path',
      'local_wrapped_sha256',
      'journal_dir',
      'max_changed_bytes',
      'request_interval_millis'
    ]) ||
    !eq(local.policy.source, canonical.policy)
  )
    throw deny();
  const { remote_signature, ...unsigned } = local.policy,
    proposal = canonicalPhysicalOwnerProposal(
      {
        trust: canonical.trust,
        trust_signature: t.signature,
        source_signature: p.signature,
        policy: unsigned
      },
      d.workspace,
      now
    );
  if (
    (await physicalProposalDigest(proposal)) !== s.proposalSHA256 ||
    !eq(proposal.policy, unsigned) ||
    !(await verify(physicalLocalDomain, local.policy, physicalDER(local.signature))) ||
    !(await verify(
      physicalPolicyDomain,
      proposal.policy.remote,
      physicalSignature(remote_signature)
    ))
  )
    throw deny();
  const pin = JSON.parse(d.sourcePin);
  if (!baselineSourcePinMatches(canonical, pin)) throw deny();
  return {
    trust: canonical.trust,
    policy: canonical.policy,
    journalDir: proposal.policy.journal_dir,
    remote: proposal.policy.remote,
    remoteSignature: remote_signature,
    maxChangedBytes: proposal.policy.max_changed_bytes,
    maxCipherBytes: proposal.policy.remote.maxCipherBytes,
    requestIntervalMillis: proposal.policy.request_interval_millis,
    oldLocalWrappedSHA256: proposal.policy.local_wrapped_sha256,
    baselinePolicySHA256: await physicalHex(b.policy),
    physicalPolicySHA256: await physicalHex(s.provisioning),
    sourcePinSHA256: await rebaselineSourcePinSHA256(pin)
  };
}
const candidateKey = (w: string, n: string) => 'rebaseline:candidate:' + JSON.stringify([w, n]);
const diagnosticKey = 'rebaseline:latest-source-stage';
const expiredKey=(operationId:string)=>'rebaseline:abandoned-preparation:'+operationId;
type ExpiredRootScope=Pick<NativePreparation,'workspace'|'sourceNode'|'priorPhysicalProvisionSHA256'>;
const expiredCountKey=(p:ExpiredRootScope)=>
  'rebaseline:abandoned-count:'+JSON.stringify([p.workspace,p.sourceNode,p.priorPhysicalProvisionSHA256]);
const maximumExpiredAttempts=4;
/** Internal counter reservation, only inside the already authenticated owner transaction. */
export function reserveExpiredRebaselineAttempt(store:Pick<Store,'get'|'put'>,p:ExpiredRootScope,unbounded=false):boolean {
  if(typeof p.workspace!=='string'||!id.test(p.workspace)||typeof p.sourceNode!=='string'||
    !id.test(p.sourceNode)||!hex(p.priorPhysicalProvisionSHA256))return false;
  const key=expiredCountKey(p),count=store.get<number>(key)??0;
  // Automatic mode: keep counting for audit, but never require the one
  // final owner continuation. Manual mode keeps the bounded counter.
  if(!Number.isSafeInteger(count)||count<0||(!unbounded&&count>=maximumExpiredAttempts))return false;
  store.put(key,count+1);
  return true;
}
type ExpiredDisposition={
  status:'expired-unsigned-abandoned'|'retained';
  operationId:string;
  preparationSHA256:string;
  proposalSHA256?:string;
  continuationGrantSHA256?:string;
  continuationGrantExpiresAt?:number;
};
type ExpiredArchive={preparation:NativePreparation;disposition:ExpiredDisposition;candidate?:Row;released?:'expired-signed-never-activated'};
type StageObservation = {stage: RebaselineBlockedStage; observedAt:number; sourceNode:string};
/** Internal fixed-stage failure; never carries raw errors or identifying data. */
export class RebaselineStageDenied extends Error {
  readonly stage:RebaselineBlockedStage;
  constructor(stage:RebaselineBlockedStage) {
    super('rebaseline_candidate_denied');
    this.stage=stage;
  }
}
type Row = { native: NativePreparedEnvelopes;
    proposal: RebaselineProposal;
    digest: string };
/** Builds canonical candidate evidence from trusted prior state before owner approval. */
export function createRebaselineCandidateAuthority(d: CandidateDeps) {
  const now = () => Math.floor((d.now ?? Date.now)() / 1000);
  // Manual mode keeps the independently configured env target. Automatic mode
  // takes the source-verified staged schema; a source-sent schema without the
  // owner opt-in is refused rather than silently ignored. Automatic mode never
  // reads REBASELINE_TARGET_SCHEMA_SHA256: a candidate without a schema keeps
  // the signed prior schema (delta-budget rebaseline), so a stale pin left
  // from an earlier manual retarget cannot wedge it.
  const autoSchemaTarget = (native: NativePreparedEnvelopes) =>
    d.autoApprove === true ? native.targetSchemaSHA256 : d.targetSchema;
  function candidateSchema(native: NativePreparedEnvelopes, prior: unknown) {
    if (native.targetSchemaSHA256 === undefined) return configuredRebaselineSchema(prior, autoSchemaTarget(native));
    if (d.autoApprove !== true) throw deny();
    configuredRebaselineSchema(prior);
    return configuredRebaselineSchema(prior, native.targetSchemaSHA256);
  }
  async function derive(native: NativePreparedEnvelopes,observe:(stage:RebaselineBlockedStage)=>void=()=>{}) {
    const n = native.preparation,
      source = n.sourceNode;
    observe("source-live");
    if ((await d.live(d.workspace, source)) !== true) throw deny();
    observe("owner-retained");
    const saved = await d.ownerPackages(d.workspace, source);
    if(!saved)throw deny();
    observe("validator-live");
    const validator = canonicalRebaselineValidator(
        await d.validatorIdentity(d.workspace, source, d.graphId)
      );
    if (
      !saved ||
      !validatorModeMatches(validator.mode, source, validator.nodeId) ||
      (validator.nodeId === source && (d.sameNodeValidation !== true || d.autoApprove !== true)) ||
      (await d.live(d.workspace, validator.nodeId)) !== true
    )
      throw deny();
    observe("owner-signature");
    const verified = await verifyRebaselineOwnerPackages(saved, d, source, now()),
      p = verified.policy,
      r = verified.remote,
      c = r.chain;
    observe("prior-exact");
    if (
      !eq(n.priorChain, c) ||
      n.priorPhysicalProvisionSHA256 !== verified.physicalPolicySHA256 ||
      n.priorManifestSHA256 !== r.baselineManifestSHA256 ||
      n.localRecoveryFingerprint !== r.recoveryFingerprint ||
      n.keyEpoch !== Math.max(r.baselineKeyEpoch, c.keyEpoch) + 1 ||
      n.policyEpoch !== Math.max(r.baselinePolicyEpoch, c.policyEpoch) + 1 ||
      n.expiresAt > r.expiresAt ||
      native.localEnvelopeSHA256 === r.baselineEnvelopeSHA256 ||
      native.localEnvelopeSHA256 === r.deltaEnvelopeSHA256 ||
      native.deltaEnvelopeSHA256 === r.baselineEnvelopeSHA256 ||
      native.deltaEnvelopeSHA256 === r.deltaEnvelopeSHA256 ||
      native.deltaLocalWrappedSHA256 === verified.oldLocalWrappedSHA256
    )
      throw deny();
    observe("physical-current");
    let e:Current;
    try{e=await d.current(c);}catch(error){
      if(error instanceof RebaselineStageDenied)observe(error.stage);
      throw deny();
    }
    observe("current-mismatch");
    if (
      !eq(e.physicalPolicy, { policy: r, signature: verified.remoteSignature }) ||
      !eq(e.head, n.priorHead) ||
      n.workspaceRecoveryFingerprint !== e.workspaceRecoveryFingerprint ||
      [
        native.localEnvelopeSHA256,
        native.workspaceEnvelopeSHA256,
        native.deltaEnvelopeSHA256,
        native.deltaLocalWrappedSHA256
      ].includes(e.workspaceRecoveryEnvelopeSHA256) ||
      !hex(e.baselineCurrentReceiptSHA256)
    )
      throw deny();
    if (native.targetSchemaSHA256 !== undefined && d.autoApprove !== true) {
      observe("auto-schema-disabled");
      throw deny();
    }
    observe("proposal");
    const proposal = canonicalRebaselineProposal(
      {
        version: 1,
        signerAudience: rebaselineAudience,
        operationId: n.operationId,
        workspace: d.workspace,
        sourceNode: source,
        dataset: 'all',
        sender: source,
        receiver: source,
        graphId: d.graphId,
        prior: {
          baselineManifestSHA256: r.baselineManifestSHA256,
          baselineRootReceiptSHA256: c.rootReceiptSHA256,
          baselineCurrentReceiptSHA256: e.baselineCurrentReceiptSHA256,
          baselinePolicySHA256: verified.baselinePolicySHA256,
          baselineKeyId: r.baselineKeyId,
          baselineKeyEpoch: r.baselineKeyEpoch,
          baselinePolicyEpoch: r.baselinePolicyEpoch,
          physicalPolicySHA256: verified.physicalPolicySHA256,
          physicalChain: c,
          headGeneration: e.head.generation,
          headReceiptSHA256: e.head.receiptSHA256
        },
        target: {
          snapshotId: n.snapshotId,
          keyId: n.keyId,
          keyEpoch: n.keyEpoch,
          policyEpoch: n.policyEpoch,
          generation: 1,
          envelopeSHA256: native.localEnvelopeSHA256,
          sourceRecoveryFingerprint: n.localRecoveryFingerprint,
          workspaceEnvelopeSHA256: native.workspaceEnvelopeSHA256,
          deltaKeyId: n.deltaKeyId,
          deltaKeyEpoch: n.deltaKeyEpoch,
          deltaEnvelopeSHA256: native.deltaEnvelopeSHA256,
          deltaLocalWrappedSHA256: native.deltaLocalWrappedSHA256,
          maxChangedBytes: verified.maxChangedBytes,
          maxCipherBytes: verified.maxCipherBytes,
          requestIntervalMillis: verified.requestIntervalMillis,
          maxPlainBytes: p.capture.MaxPlainBytes,
          maxSpoolQuotaBytes: p.capture.SpoolQuotaBytes,
          maxScratchQuotaBytes: p.capture.ScratchQuotaBytes
        },
        validator,
        workspaceRecoveryFingerprint: n.workspaceRecoveryFingerprint,
        sourcePinSHA256: verified.sourcePinSHA256,
        schemaSHA256: candidateSchema(native, p.capture.ExpectedSchema),
        issuedAt: n.issuedAt,
        expiresAt: n.expiresAt
      },
      d.workspace,
      now()
    );
    observe("final-recheck");
    // After cross-service reads, require the exact owner packages, authority
    // head/receipt and registered source still current. No provider writes.
    if (
      (await d.live(d.workspace, source)) !== true ||
      !eq(await d.ownerPackages(d.workspace, source), saved) ||
      !eq(await d.current(c), e) ||
      !eq(await d.validatorIdentity(d.workspace, source, d.graphId), validator) ||
      (await d.live(d.workspace, validator.nodeId)) !== true ||
      (await d.live(d.workspace, source)) !== true
    )
      throw deny();
    return proposal;
  }
  /** Exact durable ACK lookup. No current authorization, provider reads or state writes. */
  async function lookupAck(raw:unknown,credential:unknown):Promise<RebaselineCandidateAck|null>{
    try{
      const i=parseRebaselineCandidateAckIntent(raw),source=i.actor_node;
      if(i.workspace!==d.workspace||!await d.authenticate(d.workspace,source,JSON.stringify(i),credential)||!await d.live(d.workspace,source))throw deny();
      const key=candidateKey(d.workspace,source),archive=expiredKey(i.operationId),row=d.store.get<Row>(key);
      if(d.store.get(archive)!==undefined)throw deny(); // retired attempts are never a fresh ACK
      if(row===undefined){
        if(!await d.live(d.workspace,source)||d.store.get(key)!==undefined||d.store.get(archive)!==undefined)throw deny();
        return {status:'not-recorded'};
      }
      if(!row||!positive(row.native?.preparation?.issuedAt))throw deny();
      // Historical parsing checks exact structure at its original issuance only.
      const n=canonicalNativePreparedEnvelopes(row.native,d.workspace,d.graphId,row.native.preparation.issuedAt),p=n.preparation;
      if(p.sourceNode!==source||p.operationId!==i.operationId||p.priorPhysicalProvisionSHA256!==i.priorPhysicalProvisionSHA256||
        await nativeRebaselinePreparationDigest(p)!==i.preparationSHA256||await nativeRebaselineCandidateDigest(n)!==i.candidateSHA256||
        row.proposal.sourceNode!==source||row.proposal.workspace!==d.workspace||row.proposal.graphId!==d.graphId||row.proposal.operationId!==p.operationId||
        row.proposal.prior.physicalPolicySHA256!==p.priorPhysicalProvisionSHA256||await rebaselineProposalSHA256(row.proposal)!==row.digest||
        !await d.live(d.workspace,source)||!eq(d.store.get(key),row)||d.store.get(archive)!==undefined)throw deny();
      return {status:p.expiresAt>now()&&row.proposal.expiresAt>now()?'recorded-current':'recorded-expired',proposalSHA256:row.digest};
    }catch{return null;}
  }
  async function expiredCurrent(p:NativePreparation,observe:(stage:RebaselineBlockedStage)=>void=()=>{}){
      const source=p.sourceNode;
      observe('owner-retained');
      const saved=await d.ownerPackages(d.workspace,source);
      if(!saved)throw deny();
      observe('owner-signature');
      const v=await verifyRebaselineOwnerPackages(saved,d,source,now()),r=v.remote,c=r.chain;
      observe('prior-exact');
      if(!eq(p.priorChain,c)||p.priorPhysicalProvisionSHA256!==v.physicalPolicySHA256||
        p.priorManifestSHA256!==r.baselineManifestSHA256||p.localRecoveryFingerprint!==r.recoveryFingerprint||
        p.keyEpoch!==Math.max(r.baselineKeyEpoch,c.keyEpoch)+1||
        p.policyEpoch!==Math.max(r.baselinePolicyEpoch,c.policyEpoch)+1||p.expiresAt>r.expiresAt)throw deny();
      observe('physical-current');
      let evidence:Current;
      try{evidence=await d.current(c);}
      catch(error){if(error instanceof RebaselineStageDenied)observe(error.stage);throw deny();}
      observe('current-mismatch');
      if(!eq(evidence.physicalPolicy,{policy:r,signature:v.remoteSignature})||!eq(evidence.head,p.priorHead)||
        evidence.workspaceRecoveryFingerprint!==p.workspaceRecoveryFingerprint||!hex(evidence.baselineCurrentReceiptSHA256))throw deny();
      observe('final-recheck');
      if(!eq(await d.ownerPackages(d.workspace,source),saved)||!eq(await d.current(c),evidence)||
        !await d.live(d.workspace,source))throw deny();
      return {evidence,priorSchema:v.policy.capture.ExpectedSchema};
  }
  async function continuationScope(p:NativePreparation,row:Row,current:Awaited<ReturnType<typeof expiredCurrent>>):Promise<ContinuationScope>{
    const s:ContinuationScope={workspace:p.workspace,sourceNode:p.sourceNode,graphId:p.graphId,operationId:p.operationId,
      preparationSHA256:await nativeRebaselinePreparationDigest(p),candidateSHA256:await nativeRebaselineCandidateDigest(row.native),
      proposalSHA256:row.digest,priorPhysicalProvisionSHA256:p.priorPhysicalProvisionSHA256,headGeneration:p.priorHead.generation,
      headReceiptSHA256:p.priorHead.receiptSHA256,baselineCurrentReceiptSHA256:current.evidence.baselineCurrentReceiptSHA256,
      targetSchemaSHA256:configuredRebaselineSchema(current.priorSchema,autoSchemaTarget(row.native)),currentEvidenceSHA256:await physicalHex(JSON.stringify(current.evidence))};
    if(!validContinuationScope(s)||row.proposal.operationId!==p.operationId||row.proposal.workspace!==p.workspace||row.proposal.sourceNode!==p.sourceNode||row.proposal.graphId!==p.graphId||!eq(row.native.preparation,p)||row.proposal.schemaSHA256!==s.targetSchemaSHA256)throw deny();
    return s;
  }
  function continuationStillCurrent(tx:Store,s:ContinuationScope){
    const old=tx.get<Row>(candidateKey(s.workspace,s.sourceNode)),p=old?.native.preparation;
    return !!p&&s.workspace===d.workspace&&s.graphId===d.graphId&&p.operationId===s.operationId&&old?.digest===s.proposalSHA256&&
      p.priorPhysicalProvisionSHA256===s.priorPhysicalProvisionSHA256&&p.expiresAt<=now()&&tx.get<number>(expiredCountKey(p))===maximumExpiredAttempts&&
      tx.get(expiredKey(p.operationId))===undefined&&tx.get('rebaseline:source-custody:'+p.operationId)===undefined&&
      canAbandonUnsignedRebaseline(tx,p.operationId,old.digest,now());
  }
  // Cheap owner-visible reference only: no provider calls and no authority.
  function continuationReference(source:string){
    try{
      const old=d.store.get<Row>(candidateKey(d.workspace,source)),p=old?.native.preparation;
      if(!p||p.sourceNode!==source||p.workspace!==d.workspace||p.graphId!==d.graphId||
        p.expiresAt>now()||d.store.get<number>(expiredCountKey(p))!==maximumExpiredAttempts||
        d.store.get(expiredKey(p.operationId))!==undefined||d.store.get('rebaseline:source-custody:'+p.operationId)!==undefined||
        !canAbandonUnsignedRebaseline(d.store,p.operationId,old.digest,now()))return null;
      const g=d.store.get<Grant>(continuationRootKey(p));
      const ref=parseRebaselineReference({operationId:p.operationId,sourceNode:source,proposalSHA256:old.digest});
      if(g===undefined)return {ref,status:'authorization-required' as const};
      if(!g||!validContinuationScope(g.scope)||g.scope.operationId!==p.operationId||g.scope.proposalSHA256!==old.digest||g.consumed)return null;
      return {ref,status:'authorized' as const,preparationSHA256:g.scope.preparationSHA256,continuationGrantSHA256:g.continuationGrantSHA256,
        targetSchemaSHA256:g.scope.targetSchemaSHA256,expiresAt:Math.floor(g.expiresAt/1000)};
    }catch{return null;}
  }
  async function continuationReview(raw:unknown):Promise<ContinuationScope|null>{
    try{
      const ref=parseRebaselineReference(raw),key=candidateKey(d.workspace,ref.sourceNode),old=d.store.get<Row>(key);
      if(!old||old.digest!==ref.proposalSHA256||old.native.preparation.operationId!==ref.operationId||
        await rebaselineProposalSHA256(old.proposal)!==old.digest)throw deny();
      const p=canonicalExpiredNativePreparation(old.native.preparation,d.workspace,d.graphId,now());
      if(p.sourceNode!==ref.sourceNode||!await d.live(d.workspace,p.sourceNode))throw deny();
      const scope=await continuationScope(p,old,await expiredCurrent(p));
      return d.store.atomic(tx=>eq(tx.get(key),old)&&continuationStillCurrent(tx,scope)?scope:null);
    }catch{return null;}
  }
  /** Resolve exact expired authenticated metadata only. No activation, key, or write grant. */
  async function recoverExpired(raw:unknown,credential:unknown,continuationGrantSHA256?:string):Promise<ExpiredDisposition|null>{
    let authenticatedNode:string|undefined,stage:RebaselineBlockedStage='source-live';
    try{
      const p=canonicalExpiredNativePreparation(raw,d.workspace,d.graphId,now());
      const source=p.sourceNode,preparationSHA256=await nativeRebaselinePreparationDigest(p);
      if(continuationGrantSHA256!==undefined&&!hex(continuationGrantSHA256))throw deny();
      const intent=JSON.stringify({action:continuationGrantSHA256?'recover_rebaseline_continuation':'recover_expired_rebaseline_preparation',
        workspace:d.workspace,actor_node:source,operationId:p.operationId,preparationSHA256,
        priorPhysicalProvisionSHA256:p.priorPhysicalProvisionSHA256,expiresAt:p.expiresAt,...(continuationGrantSHA256?{continuationGrantSHA256}:{})});
      if(!await d.authenticate(d.workspace,source,intent,credential))throw deny();
      authenticatedNode=source;
      if(!await d.live(d.workspace,source))throw deny();
      stage='candidate-row-conflict';
      const key=candidateKey(d.workspace,source),archive=expiredKey(p.operationId);
      const prior=d.store.get<ExpiredArchive>(archive);
      if(prior!==undefined){
        if(!prior||!eq(prior.preparation,p)||prior.disposition.preparationSHA256!==preparationSHA256||
          prior.disposition.operationId!==p.operationId||prior.disposition.continuationGrantSHA256!==continuationGrantSHA256||prior.disposition.status!=='expired-unsigned-abandoned')throw deny();
        return prior.disposition;
      }
      const old=d.store.get<Row>(key);
      if(old!==undefined&&(!old||!eq(old.native.preparation,p)||
        await rebaselineProposalSHA256(old.proposal)!==old.digest||old.proposal.operationId!==p.operationId))throw deny();
      // A potentially approved or ambiguous operation must retain its exact
      // reference and use the existing activation/abort flow, never rotate.
      // Expired auto-signed operation whose activation never started: the
      // approval can no longer be used (expired), so release it through the
      // same bounded abandon/linked-retry path. Owner-signed rows, a live
      // continuation grant or any started activation keep "retained".
      const release=async(tx:Store)=>d.autoApprove===true&&!continuationGrantSHA256&&!!old&&
        isExpiredSignedAutoRebaseline(tx,p.operationId,old.digest,now());
      const released=!canAbandonUnsignedRebaseline(d.store,p.operationId,old?.digest,now())&&await release(d.store)&&
        await d.signedNeverActivated?.(p.operationId,old!.digest)===true;
      if(!released&&!canAbandonUnsignedRebaseline(d.store,p.operationId,old?.digest,now())){
        // An owner row without its exact candidate has no recoverable reference.
        // Deny early; the final transaction also preserves this guard against races.
        if(!old||!await d.live(d.workspace,source)||!eq(d.store.get<Row>(key),old))throw deny();
        let grant:Grant|null=null;
        if(continuationGrantSHA256){
          const scope=await continuationScope(p,old,await expiredCurrent(p));
          if(!(grant=readContinuationGrant(d.store,scope,continuationGrantSHA256,(d.now??Date.now)()))||!eq(d.store.get(key),old))throw deny();
        }
        return {status:'retained',operationId:p.operationId,preparationSHA256,proposalSHA256:old.digest,...(grant?{continuationGrantSHA256,continuationGrantExpiresAt:Math.floor(grant.expiresAt/1000)}:{})};
      }
      // One bounded owner-only observation after exact enrolled proof and live source.
      // A lost response may leave this checking marker; it is never authority.
      try{
        d.store.atomic(tx=>tx.put(diagnosticKey,{stage:'expired-recovery-checking',
          observedAt:now(),sourceNode:source} satisfies StageObservation));
      }catch{/* diagnostics never change authorization */}
      const expired=await expiredCurrent(p,x=>stage=x);
      const scope=continuationGrantSHA256&&old?await continuationScope(p,old,expired):null;
      const grant=continuationGrantSHA256&&scope?readContinuationGrant(d.store,scope,continuationGrantSHA256,(d.now??Date.now)()):null;
      if(continuationGrantSHA256&&!grant)throw deny();
      stage='candidate-row-conflict';
      return d.store.atomic(tx=>{
        if(!eq(tx.get<Row>(key),old)||tx.get(archive)!==undefined||(released?
          !isExpiredSignedAutoRebaseline(tx,p.operationId,old?.digest,now()):
          tx.get('rebaseline:source-custody:'+p.operationId)!==undefined||
          !canAbandonUnsignedRebaseline(tx,p.operationId,old?.digest,now())))throw deny();
        if(continuationGrantSHA256){
          if(!scope||!continuationStillCurrent(tx,scope)||!consumeContinuationGrant(tx,scope,continuationGrantSHA256,(d.now??Date.now)()))throw deny();
        }else if(!reserveExpiredRebaselineAttempt(tx,p,d.autoApprove===true))throw deny();
        const disposition:ExpiredDisposition={status:'expired-unsigned-abandoned',operationId:p.operationId,
          preparationSHA256,...(old?{proposalSHA256:old.digest}:{}),...(grant?{continuationGrantSHA256,continuationGrantExpiresAt:Math.floor(grant.expiresAt/1000)}:{})};
        // Atomic owner row fence; preserve old exact candidate and disposition.
        tx.put(archive,{preparation:p,disposition,...(old?{candidate:old}:{}),
          ...(released?{released:'expired-signed-never-activated' as const}:{})} satisfies ExpiredArchive);
        if(old)tx.remove(key);
        tx.put(diagnosticKey,{stage:'expired-preparation-renewing',observedAt:now(),sourceNode:source} satisfies StageObservation);
        return disposition;
      });
    }catch{
      if(authenticatedNode)try{
        d.store.atomic(tx=>tx.put(diagnosticKey,{stage,observedAt:now(),sourceNode:authenticatedNode!} satisfies StageObservation));
      }catch{/* diagnosis must never affect denial */}
      return null;
    }
  }
  async function enroll(raw: unknown, credential: unknown) {
    let authenticatedNode:string|undefined,stage:RebaselineBlockedStage="source-live";
    try {
      const native = canonicalNativePreparedEnvelopes(raw, d.workspace, d.graphId, now()),
        n = native.preparation;
      const candidateSHA256 = await nativeRebaselineCandidateDigest(native);
      const intent = JSON.stringify({
        action: 'propose_rebaseline_candidate',
        workspace: d.workspace,
        actor_node: n.sourceNode,
        candidateSHA256
      });
      if ((await d.authenticate(d.workspace, n.sourceNode, intent, credential)) !== true)
        throw deny();
      authenticatedNode=n.sourceNode;
      const proposal = await derive(native,value=>{stage=value;}),
        digest = await rebaselineProposalSHA256(proposal),
        row = { native, proposal, digest };
      const key = candidateKey(d.workspace, n.sourceNode);
      if (
        (await d.live(d.workspace, n.sourceNode)) !== true ||
        (await d.live(d.workspace, proposal.validator.nodeId)) !== true ||
        n.expiresAt <= now()
      )
        throw deny();
      stage="candidate-row-conflict";
      return d.store.atomic((tx) => {
        const old = tx.get<Row>(key);
        const grant=tx.get<Grant>(continuationRootKey(n));
        if(grant!==undefined){
          if(!grant||!validContinuationScope(grant.scope))throw deny();
          if(grant.consumed){
            if(n.operationId!==grant.nextOperationId||proposal.schemaSHA256!==grant.scope.targetSchemaSHA256||
              n.priorHead.generation!==grant.scope.headGeneration||n.priorHead.receiptSHA256!==grant.scope.headReceiptSHA256||
              proposal.prior.baselineCurrentReceiptSHA256!==grant.scope.baselineCurrentReceiptSHA256)throw deny();
          }else if(!old||!eq(old,row)||n.operationId!==grant.scope.operationId)throw deny();
        }
        if (tx.get(expiredKey(n.operationId))!==undefined || old!==undefined&&!eq(old,row)) throw deny();
        if (!old) tx.put(key, row);
        tx.remove(diagnosticKey);
        return { proposalSHA256: digest, status: 'awaiting-owner' as const };
      });
    } catch {
      if(authenticatedNode)try{const sourceNode=authenticatedNode;
        d.store.atomic(tx=>tx.put(diagnosticKey,{stage,observedAt:now(),sourceNode} satisfies StageObservation));}catch{/* diagnosis must never affect denial */}
      return null;
    }
  }
  function latestStage(sourceNode:string):RebaselineBlockedStage|undefined{
    const v=d.store.get<StageObservation>(diagnosticKey);
    return v&&v.sourceNode===sourceNode&&isRebaselineBlockedStage(v.stage)&&Number.isSafeInteger(v.observedAt)&&
      v.observedAt<=now()&&now()-v.observedAt<=rebaselineWindowSeconds?v.stage:undefined;
  }
  // Feed the exact same independently recomputed proposal to the existing
  // private signer. A stale, revoked, lost or changed candidate is unusable.
  async function current(
    workspace: string,
    node: string,
    graph: string
  ): Promise<RebaselineCurrentEvidence | null> {
    try {
      if (workspace !== d.workspace || graph !== d.graphId || !id.test(node)) throw deny();
      const key = candidateKey(workspace, node),
        row = d.store.get<Row>(key);
      if (!row) throw deny();
      const native = canonicalNativePreparedEnvelopes(row.native, workspace, graph, now());
      if (native.preparation.sourceNode !== node) throw deny();
      const proposal = await derive(native),
        digest = await rebaselineProposalSHA256(proposal);
      if (
        !eq(proposal, row.proposal) ||
        digest !== row.digest ||
        (await d.live(workspace, node)) !== true ||
        (await d.live(workspace, proposal.validator.nodeId)) !== true ||
        proposal.expiresAt <= now() ||
        !eq(d.store.get<Row>(key), row)
      )
        throw deny();
      return {
        active: true,
        prior: proposal.prior,
        candidateProposalSHA256: digest,
        validator: proposal.validator,
        workspaceRecoveryFingerprint: proposal.workspaceRecoveryFingerprint,
        sourcePinSHA256: proposal.sourcePinSHA256,
        schemaSHA256: proposal.schemaSHA256,
        maxPlainBytes: proposal.target.maxPlainBytes,
        maxSpoolQuotaBytes: proposal.target.maxSpoolQuotaBytes,
        maxScratchQuotaBytes: proposal.target.maxScratchQuotaBytes,
        maxChangedBytes: proposal.target.maxChangedBytes,
        maxCipherBytes: proposal.target.maxCipherBytes,
        requestIntervalMillis: proposal.target.requestIntervalMillis
      };
    } catch {
      return null;
    }
  }
  async function review(workspace: string, node: string, graph: string) {
    const evidence = await current(workspace, node, graph);
    if (!evidence) return null;
    const row = d.store.get<Row>(candidateKey(workspace, node));
    return row &&
      row.digest === evidence.candidateProposalSHA256 &&
      (await rebaselineProposalSHA256(row.proposal)) === row.digest &&
      row.proposal.expiresAt > now() &&
      (await d.live(workspace, node)) === true &&
      eq(d.store.get<Row>(candidateKey(workspace, node)), row)
      ? row.proposal
      : null;
  }
  // Metadata-only exact retained reference for historical owner status and
  // signed activation replay. It is never current candidate authorization.
  async function retainedReference(workspace: string, node: string, graph: string) {
    try {
      if (workspace !== d.workspace || graph !== d.graphId || !id.test(node)) return null;
      const key = candidateKey(workspace, node),
        row = d.store.get<Row>(key);
      if (
        !row ||
        row.proposal.sourceNode !== node ||
        row.proposal.workspace !== workspace ||
        row.proposal.graphId !== graph ||
        (await rebaselineProposalSHA256(row.proposal)) !== row.digest ||
        !eq(d.store.get(key), row)
      )
        return null;
      return {
        operationId: row.proposal.operationId,
        sourceNode: node,
        proposalSHA256: row.digest
      };
    } catch {
      return null;
    }
  }
  return { enroll, lookupAck, recoverExpired, current, review, retainedReference, latestStage,continuationReference,continuationReview,continuationStillCurrent };
}
