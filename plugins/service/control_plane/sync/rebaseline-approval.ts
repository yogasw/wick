import {isValidatorMode,sameNodeValidationEnabled,sameNodeValidatorMode,validatorModeMatches,
  type RebaselineValidatorMode,type SameNodeEnv} from './rebaseline-same-node.ts';
import { rebaselineWindowSeconds } from './rebaseline-owner-view.ts';
// Private, source-only rebaseline approval contract. This increment creates
// no route, Worker binding, data grant, lineage state or root transition.
import { bytes, digest, encode, fetchAccessKeys, isToken, token } from '../worker/src/auth.ts';
import type { FetchKeys } from '../worker/src/auth.ts';
import type { Store } from '../worker/src/types.ts';
import {
  canonicalPhysicalChain,
  physicalGenerationLimit,
  physicalCipherLimit
} from './physical-delta-authority.ts';
import type { PhysicalChain } from './physical-delta-authority.ts';
import { physicalHex, physicalSignature, physicalSignatureText } from './physical-delta-policy.ts';
import {
  legacyAssertion,
  legacyClientOptions,
  verifyLegacyGateOwner
} from './legacy-gate-passkey-policy.ts';
import type { LegacyGateOwnerEnv } from './legacy-gate-passkey-policy.ts';

const deny = () => Error('rebaseline_approval_denied');
const hash = /^[a-f0-9]{64}$/u;
const id = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/u;
const enc = new TextEncoder();
/** Restricts owner approvals to the dedicated rebaseline signer audience. */
export const rebaselineAudience = 'wick-control-plane-rebaseline-signer-v1';
/** Domain separates rebaseline approval signatures from all other owner policy grants. */
export const rebaselineDomain = 'wick/control-plane-rebaseline-approval/v1\0';

type Prior = {
  baselineManifestSHA256: string;
  baselineRootReceiptSHA256: string;
  baselineCurrentReceiptSHA256: string;
  baselinePolicySHA256: string;
  baselineKeyId: string;
  baselineKeyEpoch: number;
  baselinePolicyEpoch: number;
  physicalPolicySHA256: string;
  physicalChain: PhysicalChain;
  headGeneration: number;
  headReceiptSHA256: string;
};
type Limits = { maxPlainBytes: number;
    maxSpoolQuotaBytes: number;
    maxScratchQuotaBytes: number };
type PhysicalLimits = {
  maxChangedBytes: number;
  maxCipherBytes: number;
  requestIntervalMillis: number;
};
type Target = Limits &
  PhysicalLimits & {
    snapshotId: string;
    keyId: string;
    keyEpoch: number;
    policyEpoch: number;
    generation: 1;
    envelopeSHA256: string;
    sourceRecoveryFingerprint: string;
    workspaceEnvelopeSHA256: string;
    deltaKeyId: string;
    deltaKeyEpoch: number;
    deltaEnvelopeSHA256: string;
    deltaLocalWrappedSHA256: string;
  };
/** Pins the separately enrolled staged-only verifier and recovery proof identity. */
export type RebaselineValidator = {
  nodeId: string;
  proofFingerprint: string;
  recoveryFingerprint: string;
  mode: RebaselineValidatorMode;
};
/** Pins old lineage/head and immutable new candidate scope under unchanged workspace limits. */
export type RebaselineProposal = {
  version: 1;
  signerAudience: typeof rebaselineAudience;
  operationId: string;
  workspace: string;
  sourceNode: string;
  dataset: 'all';
  sender: string;
  receiver: string;
  graphId: string;
  prior: Prior;
  target: Target;
  validator: RebaselineValidator;
  workspaceRecoveryFingerprint: string;
  sourcePinSHA256: string;
  schemaSHA256: string;
  issuedAt: number;
  expiresAt: number;
};
/** Exact one-use owner passkey witness bound to the canonical proposal. */
export type RebaselineWitness = {
  proposalSHA256: string;
  intentDigest: string;
  challengeDigest: string;
  nonceDigest: string;
};
/** Contains the approved immutable source and validator operation, not unrestricted storage authority. */
export type SignedRebaselineApproval = {
  proposal: RebaselineProposal;
  witness: RebaselineWitness;
  signature: string;
};
/** Independently reconstructed current evidence used to reject stale proposals. */
export type RebaselineCurrentEvidence = Limits &
  PhysicalLimits & {
    prior: Prior;
    active: true;
    candidateProposalSHA256: string;
    validator: RebaselineValidator;
    workspaceRecoveryFingerprint: string;
    sourcePinSHA256: string;
    schemaSHA256: string;
  };
type Proof = { jwt: string;
    origin: string };
/** Loads trusted current authority state without caller-controlled scope. */
export type RebaselineCurrentReader = (
  workspace: string,
  node: string,
  graph: string
) => Promise<RebaselineCurrentEvidence | null>;
type Current = RebaselineCurrentReader;
type Options = { now?: () => number;
    fetchKeys?: FetchKeys };
const exact = (raw: unknown, canonical: unknown) =>
  JSON.stringify(raw) === JSON.stringify(canonical);
const positive = (v: number) => Number.isSafeInteger(v) && v > 0;
const uint32 = (v: number) => positive(v) && v <= 0xffffffff;
function record(raw: unknown): Record<string, unknown> {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) throw deny();
  return raw as Record<string, unknown>;
}
function validHashes(...values: unknown[]) {
  return values.every((v) => typeof v === 'string' && hash.test(v));
}
function validIds(...values: unknown[]) {
  return values.every((v) => typeof v === 'string' && id.test(v));
}
function canonicalPrior(raw: unknown): Prior {
  record(raw);
  const v = raw as Prior;
  const p: Prior = {
    baselineManifestSHA256: v.baselineManifestSHA256,
    baselineRootReceiptSHA256: v.baselineRootReceiptSHA256,
    baselineCurrentReceiptSHA256: v.baselineCurrentReceiptSHA256,
    baselinePolicySHA256: v.baselinePolicySHA256,
    baselineKeyId: v.baselineKeyId,
    baselineKeyEpoch: v.baselineKeyEpoch,
    baselinePolicyEpoch: v.baselinePolicyEpoch,
    physicalPolicySHA256: v.physicalPolicySHA256,
    physicalChain: canonicalPhysicalChain(v.physicalChain),
    headGeneration: v.headGeneration,
    headReceiptSHA256: v.headReceiptSHA256
  };
  if (
    !exact(raw, p) ||
    !validHashes(
      p.baselineManifestSHA256,
      p.baselineRootReceiptSHA256,
      p.baselineCurrentReceiptSHA256,
      p.baselinePolicySHA256,
      p.physicalPolicySHA256,
      p.headReceiptSHA256
    ) ||
    !validIds(p.baselineKeyId) ||
    !uint32(p.baselineKeyEpoch) ||
    !positive(p.baselinePolicyEpoch) ||
    !positive(p.headGeneration) ||
    p.headGeneration > physicalGenerationLimit ||
    p.baselineRootReceiptSHA256 !== p.physicalChain.rootReceiptSHA256 ||
    p.baselineKeyId === p.physicalChain.keyId ||
    (p.headGeneration === 1) !== (p.headReceiptSHA256 === p.baselineRootReceiptSHA256)
  )
    throw deny();
  return p;
}
function canonicalTarget(raw: unknown): Target {
  record(raw);
  const v = raw as Target;
  const t: Target = {
    snapshotId: v.snapshotId,
    keyId: v.keyId,
    keyEpoch: v.keyEpoch,
    policyEpoch: v.policyEpoch,
    generation: v.generation,
    envelopeSHA256: v.envelopeSHA256,
    sourceRecoveryFingerprint: v.sourceRecoveryFingerprint,
    workspaceEnvelopeSHA256: v.workspaceEnvelopeSHA256,
    deltaKeyId: v.deltaKeyId,
    deltaKeyEpoch: v.deltaKeyEpoch,
    deltaEnvelopeSHA256: v.deltaEnvelopeSHA256,
    deltaLocalWrappedSHA256: v.deltaLocalWrappedSHA256,
    maxChangedBytes: v.maxChangedBytes,
    maxCipherBytes: v.maxCipherBytes,
    requestIntervalMillis: v.requestIntervalMillis,
    maxPlainBytes: v.maxPlainBytes,
    maxSpoolQuotaBytes: v.maxSpoolQuotaBytes,
    maxScratchQuotaBytes: v.maxScratchQuotaBytes
  };
  if (
    !exact(raw, t) ||
    !validIds(t.snapshotId, t.keyId, t.deltaKeyId) ||
    !uint32(t.keyEpoch) ||
    !uint32(t.deltaKeyEpoch) ||
    t.deltaKeyEpoch !== t.keyEpoch ||
    t.deltaKeyId === t.keyId ||
    !positive(t.policyEpoch) ||
    t.generation !== 1 ||
    !validHashes(
      t.envelopeSHA256,
      t.sourceRecoveryFingerprint,
      t.workspaceEnvelopeSHA256,
      t.deltaEnvelopeSHA256,
      t.deltaLocalWrappedSHA256
    ) ||
    new Set([
      t.envelopeSHA256,
      t.workspaceEnvelopeSHA256,
      t.deltaEnvelopeSHA256,
      t.deltaLocalWrappedSHA256
    ]).size !== 4 ||
    ![t.maxChangedBytes, t.maxCipherBytes, t.requestIntervalMillis].every(positive) ||
    t.maxChangedBytes < 512 ||
    t.maxCipherBytes < 1024 ||
    t.maxCipherBytes > physicalCipherLimit ||
    t.maxChangedBytes > t.maxCipherBytes / 2 ||
    t.maxChangedBytes > t.maxPlainBytes ||
    t.requestIntervalMillis < 4000 ||
    t.requestIntervalMillis > 60000 ||
    ![t.maxPlainBytes, t.maxSpoolQuotaBytes, t.maxScratchQuotaBytes].every(positive) ||
    t.maxPlainBytes > t.maxSpoolQuotaBytes ||
    t.maxPlainBytes > t.maxScratchQuotaBytes
  )
    throw deny();
  return t;
}
/** Accepts only exact staged-only separately enrolled validator metadata. */
export function canonicalRebaselineValidator(raw: unknown): RebaselineValidator {
  record(raw);
  const v = raw as RebaselineValidator;
  const out: RebaselineValidator = {
    nodeId: v.nodeId,
    proofFingerprint: v.proofFingerprint,
    recoveryFingerprint: v.recoveryFingerprint,
    mode: v.mode
  };
  if (
    !exact(raw, out) ||
    typeof v.nodeId !== 'string' ||
    !/^[A-Za-z0-9_-]{1,64}$/u.test(v.nodeId) ||
    !isToken(v.proofFingerprint) ||
    encode(bytes(v.proofFingerprint)) !== v.proofFingerprint ||
    !validHashes(v.recoveryFingerprint) ||
    !isValidatorMode(v.mode)
  )
    throw deny();
  return out;
}
/** Canonicalizes the tightly scoped proposal and validates current policy limits. */
export function canonicalRebaselineProposal(
  raw: unknown,
  workspace: string,
  now: number
): RebaselineProposal {
  record(raw);
  const v = raw as RebaselineProposal;
  const p: RebaselineProposal = {
    version: v.version,
    signerAudience: v.signerAudience,
    operationId: v.operationId,
    workspace: v.workspace,
    sourceNode: v.sourceNode,
    dataset: v.dataset,
    sender: v.sender,
    receiver: v.receiver,
    graphId: v.graphId,
    prior: canonicalPrior(v.prior),
    target: canonicalTarget(v.target),
    validator: canonicalRebaselineValidator(v.validator),
    workspaceRecoveryFingerprint: v.workspaceRecoveryFingerprint,
    sourcePinSHA256: v.sourcePinSHA256,
    schemaSHA256: v.schemaSHA256,
    issuedAt: v.issuedAt,
    expiresAt: v.expiresAt
  };
  const c = p.prior.physicalChain,
    t = p.target;
  if (
    !exact(raw, p) ||
    p.version !== 1 ||
    p.signerAudience !== rebaselineAudience ||
    p.workspace !== workspace ||
    p.dataset !== 'all' ||
    !validatorModeMatches(p.validator.mode, p.sourceNode, p.validator.nodeId) ||
    p.validator.recoveryFingerprint === p.workspaceRecoveryFingerprint ||
    p.validator.recoveryFingerprint === t.sourceRecoveryFingerprint ||
    !validIds(p.workspace, p.sourceNode) ||
    p.sender !== p.sourceNode ||
    p.receiver !== p.sourceNode ||
    !validHashes(
      p.operationId,
      p.graphId,
      p.workspaceRecoveryFingerprint,
      p.sourcePinSHA256,
      p.schemaSHA256
    ) ||
    c.workspace !== p.workspace ||
    c.sender !== p.sourceNode ||
    c.receiver !== p.sourceNode ||
    c.dataset !== 'sqlite-db' ||
    c.graphId !== p.graphId ||
    t.snapshotId !== 'rb-' + p.operationId ||
    t.keyId !== 'rb-data-' + p.operationId ||
    t.deltaKeyId !== 'rb-delta-' + p.operationId ||
    t.deltaKeyId === p.prior.baselineKeyId ||
    t.deltaKeyId === c.keyId ||
    t.keyId === p.prior.baselineKeyId ||
    t.keyId === c.keyId ||
    t.keyEpoch <= Math.max(p.prior.baselineKeyEpoch, c.keyEpoch) ||
    t.policyEpoch <= Math.max(p.prior.baselinePolicyEpoch, c.policyEpoch) ||
    !positive(p.issuedAt) ||
    !positive(p.expiresAt) ||
    p.issuedAt > now ||
    p.expiresAt <= now ||
    p.expiresAt - p.issuedAt > rebaselineWindowSeconds
  )
    throw deny();
  return p;
}
/** Selects the independently configured target without accepting candidate-proposed schema. */
export function configuredRebaselineSchema(prior: unknown, target: unknown = undefined): string {
  if (typeof prior !== 'string' || !/^[a-f0-9]{64}$/u.test(prior)) throw deny();
  if (target === undefined) return prior;
  if (typeof target !== 'string' || !/^[a-f0-9]{64}$/u.test(target)) throw deny();
  return target;
}
/** Hashes canonical exact proposal for one-passkey challenge binding. */
export const rebaselineProposalSHA256 = (p: RebaselineProposal) =>
  physicalHex('wick/control-plane-rebaseline-proposal/v1\0' + JSON.stringify(p));

/** Explicit audit marker for approvals signed by the owner-configured automatic policy. */
export const rebaselineAutoActor = 'auto-policy';
const autoDomain = 'wick:rebaseline-auto-policy:v1';
/** Owner opt-in: only the exact Worker setting enables automatic rebaseline approval. */
export const rebaselineAutoApprovalEnabled = (env: { REBASELINE_AUTO_APPROVE?: string }) =>
  env.REBASELINE_AUTO_APPROVE === 'true';
/** Specific deny reason for automatic approval paths; manual paths keep their generic deny. */
export class RebaselineAutoDenied extends Error {
  readonly reason: string;
  constructor(reason: string) {
    super(reason);
    this.reason = reason;
  }
}
const autoDeny = (reason: string) => new RebaselineAutoDenied(reason);
/** Stable stand-in for the owner JWT digest so the one-use consume stays bound to the proposal. */
export const rebaselineAutoJwtDigest = (proposalSHA256: string) =>
  physicalHex(autoDomain + '\0jwt\0' + proposalSHA256);
/** Deterministic witness whose intent and challenge digests name the auto-policy actor. */
export async function autoRebaselineWitness(
  p: RebaselineProposal,
  nonce: string
): Promise<RebaselineWitness> {
  const proposalSHA256 = await rebaselineProposalSHA256(p);
  return {
    proposalSHA256,
    intentDigest: await digest(JSON.stringify([autoDomain, p.workspace, rebaselineAutoActor, p])),
    challengeDigest: await physicalHex(autoDomain + '\0challenge\0' + proposalSHA256),
    nonceDigest: await physicalHex(nonce)
  };
}
/** Audit helper: true only when a witness was produced by the auto-policy path. */
export async function isAutoRebaselineWitness(p: RebaselineProposal, w: RebaselineWitness) {
  const proposalSHA256 = await rebaselineProposalSHA256(p);
  return (
    w.proposalSHA256 === proposalSHA256 &&
    w.intentDigest ===
      (await digest(JSON.stringify([autoDomain, p.workspace, rebaselineAutoActor, p]))) &&
    w.challengeDigest === (await physicalHex(autoDomain + '\0challenge\0' + proposalSHA256))
  );
}
// The existing source pin is a flat record of provisioned public identifiers,
// paths and limits. Bind a sorted canonical encoding, independent of JSON
// property order in the provisioning environment.
export function rebaselineSourcePinSHA256(raw: unknown) {
  const pin = record(raw);
  if (
    Object.values(pin).some(
      (v) =>
        typeof v !== 'string' &&
        typeof v !== 'boolean' &&
        !(typeof v === 'number' && Number.isSafeInteger(v))
    )
  )
    throw deny();
  return physicalHex(
    JSON.stringify(
      Object.fromEntries(Object.entries(pin).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)))
    )
  );
}
function canonicalWitness(raw: unknown): RebaselineWitness {
  record(raw);
  const w = raw as RebaselineWitness;
  const canonical = {
    proposalSHA256: w.proposalSHA256,
    intentDigest: w.intentDigest,
    challengeDigest: w.challengeDigest,
    nonceDigest: w.nonceDigest
  };
  if (
    !exact(raw, canonical) ||
    !validHashes(canonical.proposalSHA256, canonical.challengeDigest, canonical.nonceDigest) ||
    !isToken(canonical.intentDigest) ||
    encode(bytes(canonical.intentDigest)) !== canonical.intentDigest
  )
    throw deny();
  return canonical;
}

async function requireCurrent(p: RebaselineProposal, current: Current) {
  const e = await current(p.workspace, p.sourceNode, p.graphId);
  if (
    !e ||
    e.active !== true ||
    e.candidateProposalSHA256 !== (await rebaselineProposalSHA256(p)) ||
    !exact(e.prior, p.prior) ||
    !exact(e.validator, p.validator) ||
    e.workspaceRecoveryFingerprint !== p.workspaceRecoveryFingerprint ||
    e.sourcePinSHA256 !== p.sourcePinSHA256 ||
    e.schemaSHA256 !== p.schemaSHA256 ||
    ![e.maxPlainBytes, e.maxSpoolQuotaBytes, e.maxScratchQuotaBytes].every(positive) ||
    p.target.maxPlainBytes > e.maxPlainBytes ||
    p.target.maxSpoolQuotaBytes > e.maxSpoolQuotaBytes ||
    p.target.maxScratchQuotaBytes > e.maxScratchQuotaBytes ||
    p.target.maxChangedBytes !== e.maxChangedBytes ||
    p.target.maxCipherBytes !== e.maxCipherBytes ||
    p.target.requestIntervalMillis !== e.requestIntervalMillis
  )
    throw deny();
}

interface BoundaryEnv extends LegacyGateOwnerEnv {
  REBASELINE_OWNER_APPROVAL_ENABLED?: string;
  OWNER_POLICY_STEPUP_ENABLED?: string;
  OWNER_POLICY_PASSKEY_MODE?: string;
  OWNER_PASSKEY_PIN?: string;
  SYNC_AUTHORITY_STATUS_MODE?: string;
  SYNC_AUTHORITY_GRAPH_ID?: string;
  REBASELINE_AUTO_APPROVE?: string;
}
interface SignerEnv extends BoundaryEnv {
  BASELINE_POLICY_SIGNER_ENABLED?: string;
  BASELINE_POLICY_SIGNING_PRIVATE_JWK?: string;
  BASELINE_POLICY_OWNER_FINGERPRINT?: string;
  BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT?: string;
  BASELINE_POLICY_DEVICE_PIN?: string;
  REBASELINE_TARGET_SCHEMA_SHA256?: string;
}
type Consume = (
  operationId: string,
  nonce: string,
  witness: RebaselineWitness,
  jwtDigest: string
) => boolean | Promise<boolean>;
type Sign = (
  p: RebaselineProposal,
  proof: Proof,
  nonce: string,
  witness: RebaselineWitness
) => Promise<SignedRebaselineApproval | null>;
type VerifyResult = (
  raw: unknown,
  workspace: string,
  now: number
) => Promise<SignedRebaselineApproval>;
function enabled(env: BoundaryEnv) {
  return (
    env.REBASELINE_OWNER_APPROVAL_ENABLED === 'true' &&
    env.OWNER_POLICY_STEPUP_ENABLED === 'true' &&
    env.OWNER_POLICY_PASSKEY_MODE === 'legacy-gate' &&
    env.OWNER_PASSKEY_PIN === undefined &&
    env.SYNC_AUTHORITY_STATUS_MODE === 'production' &&
    validHashes(env.SYNC_AUTHORITY_GRAPH_ID) &&
    !!env.WORKSPACE_ID
  );
}
// The independent signer checks the exact enrolled current evidence again
// after token consumption, then signs a distinct purpose. Merely signing
// this approval cannot advance any head or authorize a storage operation.
export async function signRebaselineApproval(
  raw: unknown,
  proof: unknown,
  nonce: string,
  witness: RebaselineWitness,
  env: SignerEnv,
  current: Current,
  consume: Consume,
  { now = Date.now, fetchKeys = fetchAccessKeys }: Options = {}
): Promise<SignedRebaselineApproval | null> {
  try {
    if (
      !enabled(env) ||
      env.BASELINE_POLICY_SIGNER_ENABLED !== 'true' ||
      !env.BASELINE_POLICY_SIGNING_PRIVATE_JWK ||
      !env.BASELINE_POLICY_DEVICE_PIN ||
      !isToken(nonce)
    )
      throw deny();
    witness = canonicalWitness(witness);
    const p = canonicalRebaselineProposal(raw, env.WORKSPACE_ID!, Math.floor(now() / 1000));
    if (
      p.graphId !== env.SYNC_AUTHORITY_GRAPH_ID ||
      p.validator.mode !== 'detached-r2-restore-v1' ||
      witness.proposalSHA256 !== (await rebaselineProposalSHA256(p)) ||
      witness.nonceDigest !== (await physicalHex(nonce))
    )
      throw deny();
    const auth = async () => verifyLegacyGateOwner(env, proof, { now, fetchKeys, readOnly: true });
    const before = await auth();
    const expectedIntent = await digest(
      JSON.stringify([
        'wick:rebaseline-passkey:v1',
        p.workspace,
        before.actor,
        before.email,
        before.proof.origin,
        p
      ])
    );
    if (expectedIntent !== witness.intentDigest) throw deny();
    const pin = JSON.parse(env.BASELINE_POLICY_DEVICE_PIN);
    // Bind the old independently configured source pin. A schema transition
    // is allowed only to a separately configured exact target digest.
    if (
      (await rebaselineSourcePinSHA256(pin)) !== p.sourcePinSHA256 ||
      pin.node_id !== p.sourceNode ||
      pin.graph_id !== p.graphId ||
      configuredRebaselineSchema(pin.expected_schema, env.REBASELINE_TARGET_SCHEMA_SHA256) !==
        p.schemaSHA256 ||
      pin.recovery_fingerprint !== p.target.sourceRecoveryFingerprint ||
      ![pin.max_plain_bytes, pin.max_spool_quota_bytes, pin.max_scratch_quota_bytes].every(
        positive
      ) ||
      p.target.maxPlainBytes > pin.max_plain_bytes ||
      p.target.maxSpoolQuotaBytes > pin.max_spool_quota_bytes ||
      p.target.maxScratchQuotaBytes > pin.max_scratch_quota_bytes
    )
      throw deny();
    const jwk = JSON.parse(env.BASELINE_POLICY_SIGNING_PRIVATE_JWK) as JsonWebKey;
    if (
      !exact(jwk, { kty: jwk.kty, crv: jwk.crv, x: jwk.x, y: jwk.y, d: jwk.d }) ||
      jwk.kty !== 'EC' ||
      jwk.crv !== 'P-256' ||
      ![jwk.x, jwk.y, jwk.d].every((v) => isToken(v) && encode(bytes(v)) === v)
    )
      throw deny();
    const pub = { crv: 'P-256', kty: 'EC', x: jwk.x, y: jwk.y };
    const fp = await digest(JSON.stringify(pub));
    if (
      fp !== env.BASELINE_POLICY_OWNER_FINGERPRINT ||
      !isToken(env.BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT) ||
      env.BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT === fp
    )
      throw deny();
    const key = await crypto.subtle.importKey(
      'jwk',
      jwk,
      { name: 'ECDSA', namedCurve: 'P-256' },
      false,
      ['sign']
    );
    await requireCurrent(p, current);
    if (
      (await auth()).jwtDigest !== before.jwtDigest ||
      (await consume(p.operationId, nonce, witness, before.jwtDigest)) !== true
    )
      throw deny();
    canonicalRebaselineProposal(p, p.workspace, Math.floor(now() / 1000));
    await requireCurrent(p, current);
    if ((await auth()).jwtDigest !== before.jwtDigest) throw deny();
    const signed = { proposal: p, witness };
    const signature = physicalSignatureText(
      new Uint8Array(
        await crypto.subtle.sign(
          { name: 'ECDSA', hash: 'SHA-256' },
          key,
          enc.encode(rebaselineDomain + JSON.stringify(signed))
        )
      )
    );
    await requireCurrent(p, current);
    canonicalRebaselineProposal(p, p.workspace, Math.floor(now() / 1000));
    if ((await auth()).jwtDigest !== before.jwtDigest) throw deny();
    return { ...signed, signature };
  } catch {
    return null;
  }
}
/** Result of the automatic signer: a signed approval or one specific deny reason. */
export type AutoSignResult = { approval: SignedRebaselineApproval } | { denied: string };
// Automatic policy path. Identical scope, pin, recovery, key and limit checks
// as the owner path, minus the passkey. The target schema is taken from the
// proposal (the source verified the staged snapshot schema offline) instead
// of REBASELINE_TARGET_SCHEMA_SHA256. Only active with REBASELINE_AUTO_APPROVE.
export async function signRebaselineAutoApproval(
  raw: unknown,
  nonce: string,
  witness: RebaselineWitness,
  env: SignerEnv & SameNodeEnv & { REBASELINE_SOURCE_NODE_ID?: string },
  current: Current,
  consume: Consume,
  { now = Date.now }: Options = {}
): Promise<AutoSignResult> {
  try {
    if (!rebaselineAutoApprovalEnabled(env)) throw autoDeny('auto_approval_disabled');
    if (
      !enabled(env) ||
      env.BASELINE_POLICY_SIGNER_ENABLED !== 'true' ||
      !env.BASELINE_POLICY_SIGNING_PRIVATE_JWK ||
      !env.BASELINE_POLICY_DEVICE_PIN
    )
      throw autoDeny('signer_not_configured');
    if (!isToken(nonce)) throw autoDeny('auto_nonce_invalid');
    const sec = () => Math.floor(now() / 1000);
    let p: RebaselineProposal;
    try {
      witness = canonicalWitness(witness);
      p = canonicalRebaselineProposal(raw, env.WORKSPACE_ID!, sec());
    } catch {
      throw autoDeny('proposal_invalid_or_expired');
    }
    if (p.graphId !== env.SYNC_AUTHORITY_GRAPH_ID) throw autoDeny('graph_mismatch');
    if (env.REBASELINE_SOURCE_NODE_ID !== undefined && env.REBASELINE_SOURCE_NODE_ID !== p.sourceNode)
      throw autoDeny('source_node_not_configured');
    if (p.validator.mode === sameNodeValidatorMode && !sameNodeValidationEnabled(env))
      throw autoDeny('same_node_validation_disabled');
    if (!exact(witness, await autoRebaselineWitness(p, nonce))) throw autoDeny('auto_witness_mismatch');
    const reason = await sourcePinReason(p, env.BASELINE_POLICY_DEVICE_PIN);
    if (reason) throw autoDeny(reason);
    const key = await signerKey(env);
    const fresh = async () => {
      try {
        canonicalRebaselineProposal(p, p.workspace, sec());
      } catch {
        throw autoDeny('proposal_expired');
      }
      try {
        await requireCurrent(p, current);
      } catch {
        throw autoDeny('candidate_not_current');
      }
    };
    await fresh();
    const jwtDigest = await rebaselineAutoJwtDigest(witness.proposalSHA256);
    if ((await consume(p.operationId, nonce, witness, jwtDigest)) !== true)
      throw autoDeny('auto_consume_denied');
    await fresh();
    const signed = { proposal: p, witness };
    const signature = physicalSignatureText(
      new Uint8Array(
        await crypto.subtle.sign(
          { name: 'ECDSA', hash: 'SHA-256' },
          key,
          enc.encode(rebaselineDomain + JSON.stringify(signed))
        )
      )
    );
    await fresh();
    return { approval: { ...signed, signature } };
  } catch (e) {
    return { denied: e instanceof RebaselineAutoDenied ? e.reason : 'auto_sign_failed' };
  }
}
async function sourcePinReason(p: RebaselineProposal, rawPin: string): Promise<string | null> {
  let pin: Record<string, unknown>;
  try {
    pin = record(JSON.parse(rawPin));
    if ((await rebaselineSourcePinSHA256(pin)) !== p.sourcePinSHA256) return 'source_pin_mismatch';
  } catch {
    return 'source_pin_invalid';
  }
  if (pin.node_id !== p.sourceNode) return 'source_node_mismatch';
  if (pin.graph_id !== p.graphId) return 'graph_mismatch';
  // Auto mode: prior pin must still be well formed; the target comes from the proposal.
  if (typeof pin.expected_schema !== 'string' || !hash.test(pin.expected_schema))
    return 'source_pin_schema_invalid';
  if (pin.recovery_fingerprint !== p.target.sourceRecoveryFingerprint)
    return 'recovery_fingerprint_mismatch';
  const limits = [pin.max_plain_bytes, pin.max_spool_quota_bytes, pin.max_scratch_quota_bytes];
  if (!limits.every((v) => typeof v === 'number' && positive(v))) return 'source_pin_limits_invalid';
  if (
    p.target.maxPlainBytes > (pin.max_plain_bytes as number) ||
    p.target.maxSpoolQuotaBytes > (pin.max_spool_quota_bytes as number) ||
    p.target.maxScratchQuotaBytes > (pin.max_scratch_quota_bytes as number)
  )
    return 'size_limit_exceeded';
  return null;
}
async function signerKey(env: SignerEnv) {
  try {
    const jwk = JSON.parse(env.BASELINE_POLICY_SIGNING_PRIVATE_JWK!) as JsonWebKey;
    if (
      !exact(jwk, { kty: jwk.kty, crv: jwk.crv, x: jwk.x, y: jwk.y, d: jwk.d }) ||
      jwk.kty !== 'EC' ||
      jwk.crv !== 'P-256' ||
      ![jwk.x, jwk.y, jwk.d].every((v) => isToken(v) && encode(bytes(v)) === v)
    )
      throw deny();
    const fp = await digest(JSON.stringify({ crv: 'P-256', kty: 'EC', x: jwk.x, y: jwk.y }));
    if (
      fp !== env.BASELINE_POLICY_OWNER_FINGERPRINT ||
      !isToken(env.BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT) ||
      env.BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT === fp
    )
      throw deny();
    return await crypto.subtle.importKey('jwk', jwk, { name: 'ECDSA', namedCurve: 'P-256' }, false, [
      'sign'
    ]);
  } catch {
    throw autoDeny('signer_key_invalid');
  }
}
/** Validates signature, exact scope and bounded owner approval lifetime. */
export async function verifyRebaselineApproval(
  raw: unknown,
  workspace: string,
  pin: CryptoKey,
  now: number
): Promise<SignedRebaselineApproval> {
  record(raw);
  const v = raw as SignedRebaselineApproval;
  const p = canonicalRebaselineProposal(v.proposal, workspace, now);
  const witness = canonicalWitness(v.witness);
  if (
    witness.proposalSHA256 !== (await rebaselineProposalSHA256(p)) ||
    !exact(raw, { proposal: p, witness, signature: v.signature }) ||
    !(await crypto.subtle.verify(
      { name: 'ECDSA', hash: 'SHA-256' },
      pin,
      physicalSignature(v.signature),
      enc.encode(rebaselineDomain + JSON.stringify({ proposal: p, witness }))
    ))
  )
    throw deny();
  return { proposal: p, witness, signature: v.signature };
}

type Pending = {
  proposalSHA256: string;
  intentDigest: string;
  actor: string;
  jwtDigest: string;
  nonce?: string;
  expiresAt: number;
  phase: 'challenge' | 'approved' | 'consumed' | 'signed';
  challengeDigest?: string;
  credentialId?: string;
  witness?: RebaselineWitness;
  signed?: SignedRebaselineApproval;
};
const operationKey = (id: string) => 'owner-policy:rebaseline-operation:' + id;
/** Same owner transaction: only absent or exact expired unsigned challenge is disposable.
 * `nowUnixSeconds` is the authority's Unix seconds; pending rows store expiry in milliseconds.
 * The uint32 epoch bound rejects a milliseconds value accidentally supplied by a future caller.
 */
/** Auto-policy row whose signed approval has expired (activation window over).
 * Only the caller's independent "activation never started" evidence may turn
 * this into a release; by itself it grants nothing. */
export function isExpiredSignedAutoRebaseline(store:Store,operationId:string,proposalSHA256:string|undefined,
  nowUnixSeconds:number):boolean {
  if(!validHashes(operationId)||!validHashes(proposalSHA256)||!Number.isSafeInteger(nowUnixSeconds)||nowUnixSeconds<=0)return false;
  const row=store.get<Pending>(operationKey(operationId));
  return !!row&&typeof row==='object'&&row.actor===rebaselineAutoActor&&row.phase==='signed'&&
    row.proposalSHA256===proposalSHA256&&!!row.signed&&row.signed.witness?.proposalSHA256===proposalSHA256&&
    row.signed.proposal?.operationId===operationId&&Number.isSafeInteger(row.signed.proposal?.expiresAt)&&
    row.signed.proposal.expiresAt<=nowUnixSeconds;
}
export function canAbandonUnsignedRebaseline(store:Store,operationId:string,
  proposalSHA256:string|undefined,nowUnixSeconds:number):boolean {
  if(!validHashes(operationId)||!Number.isSafeInteger(nowUnixSeconds)||nowUnixSeconds<=0||
    nowUnixSeconds>0xffffffff||(proposalSHA256!==undefined&&!validHashes(proposalSHA256)))return false;
  const row=store.get<Pending>(operationKey(operationId));
  if(row===undefined)return true;
  // Automatic policy rows never carry an owner credential. Once expired and
  // never signed (approved = signer denied, consumed = outcome lost), they
  // are disposable exactly like an expired owner challenge.
  if(row&&typeof row==='object'&&row.actor===rebaselineAutoActor&&(row.phase==='approved'||row.phase==='consumed')&&
    validHashes(proposalSHA256,row.proposalSHA256)&&row.proposalSHA256===proposalSHA256&&
    Number.isSafeInteger(row.expiresAt)&&row.expiresAt>0&&row.expiresAt<=nowUnixSeconds*1000&&row.signed===undefined)return true;
  if(!row||typeof row!=='object'||!validHashes(proposalSHA256,row.proposalSHA256)||row.proposalSHA256!==proposalSHA256||
    row.phase!=='challenge'||!Number.isSafeInteger(row.expiresAt)||row.expiresAt<=0||
    row.expiresAt>nowUnixSeconds*1000||!isToken(row.nonce)||!isToken(row.intentDigest)||
    !validHashes(row.jwtDigest)||typeof row.actor!=='string'||!row.actor||row.actor.length>256)return false;
  const expected=['proposalSHA256','intentDigest','actor','jwtDigest','nonce','expiresAt','phase'];
  const sameKeys=(allowed:string[])=>Object.keys(row).length===allowed.length&&allowed.every(k=>Object.hasOwn(row,k));
  const base=sameKeys(expected);
  const prepared=sameKeys([...expected,'challengeDigest','credentialId'])&&
    validHashes(row.challengeDigest)&&typeof row.credentialId==='string'&&
    row.credentialId.length>0&&row.credentialId.length<=1024;
  return base||prepared;
}

type Passkey = {
  beginMapping(intent: string, nonce: string, proof: unknown): Promise<unknown>;
  finishMapping(
    intent: string,
    nonce: string,
    proof: unknown,
    assertion: unknown
  ): Promise<boolean>;
};
// Reuses the private Gate passkey ceremony in the synthetic integration
// harness. No HTTP route or Worker entrypoint exposes this factory yet.
// Trusted private staging callers must verify the exact owner signature and
// independently enrolled current candidate; a signed object alone is no grant.
export async function verifyCurrentRebaselineApproval(
  raw: unknown,
  workspace: string,
  pin: CryptoKey,
  now: number,
  current: RebaselineCurrentReader
) {
  const approval = await verifyRebaselineApproval(raw, workspace, pin, now);
  await requireCurrent(approval.proposal, current);
  return approval;
}

/** Coordinates one durable owner passkey approval and exact signed result retries. */
export function createRebaselineOwnerStepUp(
  store: Store,
  env: BoundaryEnv,
  passkey: Passkey,
  current: Current,
  sign: Sign,
  verifyResult: VerifyResult,
  { now = Date.now, fetchKeys = fetchAccessKeys }: Options = {}
) {
  async function authorize(raw: unknown, proof: unknown) {
    if (!enabled(env)) throw deny();
    const p = canonicalRebaselineProposal(raw, env.WORKSPACE_ID!, Math.floor(now() / 1000));
    if (p.graphId !== env.SYNC_AUTHORITY_GRAPH_ID) throw deny();
    const a = await verifyLegacyGateOwner(env, proof, { now, fetchKeys, readOnly: true });
    await requireCurrent(p, current);
    const proposalSHA256 = await rebaselineProposalSHA256(p);
    const intentDigest = await digest(
      JSON.stringify([
        'wick:rebaseline-passkey:v1',
        p.workspace,
        a.actor,
        a.email,
        a.proof.origin,
        p
      ])
    );
    return { p, a, proposalSHA256, intentDigest };
  }
  async function begin(raw: unknown, proof: unknown) {
    try {
      const { p, a, proposalSHA256, intentDigest } = await authorize(raw, proof);
      const nonce = token(),
        k = operationKey(p.operationId);
      const row: Pending = {
        proposalSHA256,
        intentDigest,
        actor: a.actor,
        jwtDigest: a.jwtDigest,
        nonce,
        expiresAt: Math.min(now() + 45000, p.expiresAt * 1000),
        phase: 'challenge'
      };
      store.atomic((tx) => {
        const old = tx.get<Pending>(k);
        if (
          old &&
          (old.proposalSHA256 !== proposalSHA256 ||
            old.phase !== 'challenge' ||
            old.expiresAt > now())
        )
          throw deny();
        tx.put(k, row);
      });
      const options = legacyClientOptions(
        await passkey.beginMapping(intentDigest, nonce, a.proof),
        a.rpId
      );
      const challengeDigest = await physicalHex(options.challenge);
      store.atomic((tx) => {
        const old = tx.get<Pending>(k);
        if (old?.nonce !== nonce || old.expiresAt <= now()) throw deny();
        tx.put(k, { ...old, challengeDigest, credentialId: options.allowCredentials[0].id });
      });
      return options;
    } catch {
      return null;
    }
  }
  async function finish(raw: unknown, proof: unknown, assertion: unknown) {
    try {
      const { p, a, proposalSHA256, intentDigest } = await authorize(raw, proof),
        k = operationKey(p.operationId);
      const converted = legacyAssertion(assertion),
        row = store.get<Pending>(k);
      if (
        !row ||
        row.phase !== 'challenge' ||
        row.expiresAt <= now() ||
        row.proposalSHA256 !== proposalSHA256 ||
        row.intentDigest !== intentDigest ||
        row.jwtDigest !== a.jwtDigest ||
        row.actor !== a.actor ||
        row.credentialId !== converted.id ||
        !row.challengeDigest ||
        !row.nonce
      )
        throw deny();
      if ((await passkey.finishMapping(intentDigest, row.nonce, a.proof, assertion)) !== true)
        throw deny();
      const checked = await authorize(raw, proof);
      if (checked.intentDigest !== intentDigest || checked.a.jwtDigest !== a.jwtDigest)
        throw deny();
      const witness = {
        proposalSHA256,
        intentDigest,
        challengeDigest: row.challengeDigest,
        nonceDigest: await physicalHex(row.nonce)
      };
      store.atomic((tx) => {
        const current = tx.get<Pending>(k);
        if (
          !current ||
          !exact(current, row) ||
          current.phase !== 'challenge' ||
          current.expiresAt <= now()
        )
          throw deny();
        tx.put(k, { ...row, phase: 'approved' });
      });
      // The result is never itself a storage grant. Still require the private
      // signer to return exactly the requested approval and witness.
      const result = await sign(p, a.proof, row.nonce, { ...witness });
      const verified = await verifyResult(result, p.workspace, Math.floor(now() / 1000));
      if (!exact(verified.proposal, p) || !exact(verified.witness, witness)) throw deny();
      await requireCurrent(p, current);
      return store.atomic((tx) => {
        const saved = tx.get<Pending>(k);
        if (
          !saved ||
          saved.phase !== 'consumed' ||
          saved.proposalSHA256 !== proposalSHA256 ||
          !exact(saved.witness, witness) ||
          saved.actor !== a.actor
        )
          throw deny();
        // Persist the verified public approval before returning it. The
        // nonce and credential ID were removed at consumption.
        tx.put(k, { ...saved, phase: 'signed', signed: verified });
        return verified;
      });
    } catch {
      return null;
    }
  }
  async function consume(
    operationId: string,
    nonce: string,
    witness: RebaselineWitness,
    jwtDigest: string
  ) {
    try {
      if (!enabled(env) || !validHashes(operationId, jwtDigest) || !isToken(nonce)) return false;
      witness = canonicalWitness(witness);
      if (witness.nonceDigest !== (await physicalHex(nonce))) return false;
      return store.atomic((tx) => {
        const k = operationKey(operationId),
          row = tx.get<Pending>(k);
        if (
          !row ||
          row.phase !== 'approved' ||
          row.expiresAt <= now() ||
          row.nonce !== nonce ||
          row.proposalSHA256 !== witness.proposalSHA256 ||
          row.intentDigest !== witness.intentDigest ||
          row.challengeDigest !== witness.challengeDigest ||
          row.jwtDigest !== jwtDigest
        )
          return false;
        const { nonce: _nonce, credentialId: _credentialId, ...retained } = row;
        tx.put(k, { ...retained, phase: 'consumed', witness });
        return true;
      });
    } catch {
      return false;
    }
  }
  // A valid owner may recover an exact retained approval without another
  // passkey or signing call; stale current evidence always denies it.
  async function status(raw: unknown, proof: unknown) {
    try {
      const { p, a, proposalSHA256 } = await authorize(raw, proof);
      const k = operationKey(p.operationId),
        row = store.get<Pending>(k);
      if (!row) return { status: 'awaiting-owner' };
      if ((row.actor !== a.actor && row.actor !== rebaselineAutoActor) || row.proposalSHA256 !== proposalSHA256)
        throw deny();
      if (row.phase === 'signed') {
        if (!row.signed || !row.witness) throw deny();
        const verified = await verifyResult(row.signed, p.workspace, Math.floor(now() / 1000));
        if (!exact(verified.proposal, p) || !exact(verified.witness, row.witness)) throw deny();
        await requireCurrent(p, current);
        if (!exact(store.get(k), row)) throw deny();
        return { status: 'signed', approval: verified };
      }
      if (row.phase === 'consumed') return { status: 'consumed-outcome-unknown' };
      if (row.phase === 'approved') return { status: 'approval-pending' };
      return { status: 'awaiting-owner' };
    } catch {
      return null;
    }
  }
  // Only the exact proof-authenticated staged source boundary may read the
  // retained signed approval without an owner JWT. Current authority evidence
  // and exact operation still required; never return a raw witness alone.
  async function readForSource(raw: unknown, workspace: string, node: string, digest: string) {
    try {
      if (!enabled(env) || workspace !== env.WORKSPACE_ID || !validHashes(digest)) return null;
      const p = canonicalRebaselineProposal(raw, workspace, Math.floor(now() / 1000));
      if (
        p.sourceNode !== node ||
        p.graphId !== env.SYNC_AUTHORITY_GRAPH_ID ||
        (await rebaselineProposalSHA256(p)) !== digest
      )
        return null;
      const k = operationKey(p.operationId),
        row = store.get<Pending>(k);
      if (
        !row ||
        row.phase !== 'signed' ||
        row.proposalSHA256 !== digest ||
        !row.signed ||
        !row.witness
      )
        return null;
      const approved = await verifyResult(row.signed, workspace, Math.floor(now() / 1000));
      if (!exact(approved.proposal, p) || !exact(approved.witness, row.witness)) return null;
      await requireCurrent(p, current);
      return exact(store.get(k), row) ? approved : null;
    } catch {
      return null;
    }
  }
  // Historical signed approval for exact already committed activation only.
  // The caller must require durable CAS/settlement, not use this as a current
  // upload grant. The old proposal cannot become active again.
  async function readRetainedForActivation(
    workspace: string,
    node: string,
    op: string,
    digest: string
  ) {
    try {
      if (!enabled(env) || workspace !== env.WORKSPACE_ID || !validHashes(op, digest)) return null;
      const row = store.get<Pending>(operationKey(op));
      if (
        !row?.signed ||
        row.phase !== 'signed' ||
        row.proposalSHA256 !== digest ||
        row.signed.proposal.sourceNode !== node ||
        row.signed.proposal.operationId !== op
      )
        return null;
      const a = await verifyResult(row.signed, workspace, row.signed.proposal.issuedAt);
      return a.proposal.sourceNode === node &&
        a.witness.proposalSHA256 === digest &&
        exact(store.get(operationKey(op)), row)
        ? a
        : null;
    } catch {
      return null;
    }
  }
  // Automatic policy: create the one-use approval row itself (actor
  // "auto-policy"), let the independent signer re-check and consume it,
  // then persist the verified approval exactly like the owner path does.
  // Returns a specific reason on every deny; never touches owner rows that
  // are still inside a live passkey ceremony.
  async function autoApprove(
    raw: unknown,
    signAuto: (p: RebaselineProposal, nonce: string, witness: RebaselineWitness) => Promise<AutoSignResult | null>
  ): Promise<{ status: 'signed'; approval: SignedRebaselineApproval } | { status: 'denied'; reason: string }> {
    const denied = (reason: string) => ({ status: 'denied' as const, reason });
    if (!rebaselineAutoApprovalEnabled(env)) return denied('auto_approval_disabled');
    if (!enabled(env)) return denied('rebaseline_approval_not_configured');
    let p: RebaselineProposal;
    try {
      p = canonicalRebaselineProposal(raw, env.WORKSPACE_ID!, Math.floor(now() / 1000));
    } catch {
      return denied('proposal_invalid_or_expired');
    }
    if (p.graphId !== env.SYNC_AUTHORITY_GRAPH_ID) return denied('graph_mismatch');
    try {
      await requireCurrent(p, current);
    } catch {
      return denied('candidate_not_current');
    }
    const proposalSHA256 = await rebaselineProposalSHA256(p),
      k = operationKey(p.operationId),
      nonce = token(),
      witness = await autoRebaselineWitness(p, nonce);
    const row: Pending = {
      proposalSHA256,
      intentDigest: witness.intentDigest,
      actor: rebaselineAutoActor,
      jwtDigest: await rebaselineAutoJwtDigest(proposalSHA256),
      nonce,
      expiresAt: Math.min(now() + 45000, p.expiresAt * 1000),
      phase: 'approved',
      challengeDigest: witness.challengeDigest
    };
    const claim = store.atomic((tx) => {
      const old = tx.get<Pending>(k);
      if (old === undefined) return null;
      if (old.phase === 'signed') return 'signed';
      if (old.proposalSHA256 !== proposalSHA256) return 'operation_proposal_conflict';
      if (old.expiresAt > now())
        return old.actor === rebaselineAutoActor ? 'auto_approval_in_progress' : 'owner_ceremony_in_progress';
      // An expired automatic claim whose signer result never came back (the
      // request was cut off after the one-use nonce was consumed) holds no
      // delivered approval: the signed result is only ever stored below.
      // Re-arm it with a fresh nonce; the signer repeats every check. An
      // owner ceremony stays fail-closed.
      if (old.phase === 'consumed' && old.actor !== rebaselineAutoActor) return 'auto_sign_outcome_unknown';
      return null;
    });
    if (claim === 'signed') {
      const a = await readForSource(p, p.workspace, p.sourceNode, proposalSHA256);
      return a ? { status: 'signed', approval: a } : denied('retained_approval_not_current');
    }
    if (claim) return denied(claim);
    store.atomic((tx) => {
      const old = tx.get<Pending>(k);
      if (old !== undefined && (old.phase !== 'approved' && old.phase !== 'challenge' &&
        !(old.phase === 'consumed' && old.actor === rebaselineAutoActor) || old.expiresAt > now()))
        throw deny();
      tx.put(k, row);
    });
    const release = () =>
      store.atomic((tx) => {
        if (exact(tx.get(k), row)) tx.remove(k);
      });
    let result: AutoSignResult | null;
    try {
      result = await signAuto(p, nonce, { ...witness });
    } catch {
      result = null;
    }
    if (!result || 'denied' in result) {
      release();
      return denied(result && 'denied' in result ? 'signer:' + result.denied : 'signer_unavailable');
    }
    try {
      const verified = await verifyResult(result.approval, p.workspace, Math.floor(now() / 1000));
      if (!exact(verified.proposal, p) || !exact(verified.witness, witness))
        return denied('signer_result_mismatch');
      await requireCurrent(p, current);
      return store.atomic((tx) => {
        const saved = tx.get<Pending>(k);
        if (
          !saved ||
          saved.phase !== 'consumed' ||
          saved.proposalSHA256 !== proposalSHA256 ||
          !exact(saved.witness, witness) ||
          saved.actor !== rebaselineAutoActor
        )
          return denied('auto_row_changed');
        tx.put(k, { ...saved, phase: 'signed', signed: verified });
        return { status: 'signed' as const, approval: verified };
      });
    } catch {
      return denied('signer_result_invalid');
    }
  }
  return { begin, finish, consume, status, readForSource, readRetainedForActivation, autoApprove };
}
