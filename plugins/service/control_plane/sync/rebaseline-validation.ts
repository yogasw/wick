// Detached-only validator permit/result contract. No live DB import, public
// route, arbitrary signature or general-purpose storage authorization.
import { digest } from '../worker/src/auth.ts';
import { physicalHex, physicalSignature, physicalSignatureText } from './physical-delta-policy.ts';
import { canonicalRebaselineProposal, rebaselineProposalSHA256 } from './rebaseline-approval.ts';
import type { RebaselineProposal, SignedRebaselineApproval } from './rebaseline-approval.ts';
/** Limits validator permits to this staged-only operation audience. */
export const rebaselineValidationAudience = 'wick-control-plane-rebaseline-validation-v1';
/** Separates validator permit signatures from ordinary Join permits. */
export const rebaselineValidationDomain = 'wick/control-plane-rebaseline-validation/v1\0';
/** Limits detached reports to the independent validation audience. */
export const rebaselineDetachedAudience = 'wick-control-plane-rebaseline-detached-v1';
/** Separates validator result signatures from source and owner signatures. */
export const rebaselineDetachedDomain = 'wick/control-plane-rebaseline-detached/v1\0';
const equal = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
const deny = () => Error('rebaseline_validation_denied');
const hex = (v: unknown) => typeof v === 'string' && /^[a-f0-9]{64}$/u.test(v);
const record = (v: unknown) => !!v && typeof v === 'object' && !Array.isArray(v);
const enc = new TextEncoder();
type Expected = { manifestSHA256: string;
    receiptSHA256: string };
/** Pins the separately enrolled validator and exact committed staged snapshot. */
export type RebaselineValidationBody = {
  version: 1;
  audience: typeof rebaselineValidationAudience;
  operationId: string;
  proposalSHA256: string;
  workspace: string;
  sourceNode: string;
  validator: RebaselineProposal['validator'];
  graphId: string;
  manifestSHA256: string;
  receiptSHA256: string;
  snapshotId: string;
  keyId: string;
  keyEpoch: number;
  policyEpoch: number;
  generation: 1;
  schemaSHA256: string;
  recipientEnvelopeSHA256: string;
  expiresAt: number;
};
/** Carries a bounded staged-read permit, not permission to import into the live DB. */
export type SignedRebaselineValidationPermit = {
  body: RebaselineValidationBody;
  signature: string;
};
/** Binds the result to the permit, exact receipt and independent validator. */
export type RebaselineDetachedBody = {
  version: 1;
  audience: typeof rebaselineDetachedAudience;
  operationId: string;
  proposalSHA256: string;
  permitSHA256: string;
  workspace: string;
  sourceNode: string;
  validatorNode: string;
  validatorProofFingerprint: string;
  graphId: string;
  manifestSHA256: string;
  receiptSHA256: string;
  schemaSHA256: string;
  integrity: 'ok';
  foreignKeys: 'ok';
  scratchCleaned: true;
  liveInstall: false;
  verifiedAt: number;
};
/** Retains the independently signed detached SQLite validation result. */
export type SignedRebaselineDetachedValidation = {
  body: RebaselineDetachedBody;
  signature: string;
};
// Actual private provider resolves live already-enrolled identity, not public
// material supplied by the source, validator report, or signed permit body.
export type RebaselineValidatorIdentity = {
  nodeId: string;
  recoveryFingerprint: string;
  proofPublicJWK: JsonWebKey;
  live: true;
};
/** Loads independent live enrolled identity, never caller-selected proof keys. */
export type ReadRebaselineValidatorIdentity = (
  workspace: string,
  node: string
) => Promise<RebaselineValidatorIdentity | null>;
type VerifyPermitMembership = (permit: SignedRebaselineValidationPermit) => Promise<boolean>;
type VerifyResultMembership = (
  permit: SignedRebaselineValidationPermit,
  result: SignedRebaselineDetachedValidation
) => Promise<boolean>;
const validKey = (key: CryptoKey, type: 'private' | 'public') =>
  key.type === type &&
  key.algorithm.name === 'ECDSA' &&
  (key.algorithm as { namedCurve?: string }).namedCurve === 'P-256';
/** Hashes the canonical signed permit for exact proof binding. */
export const rebaselineValidationPermitSHA256 = (permit: SignedRebaselineValidationPermit) =>
  physicalHex(JSON.stringify(permit));
/** Hashes the canonical signed detached result for durable CAS evidence. */
export const rebaselineDetachedValidationSHA256 = (result: SignedRebaselineDetachedValidation) =>
  physicalHex(JSON.stringify(result));
function canonicalPermit(
  raw: unknown,
  approval: SignedRebaselineApproval,
  expected: Expected,
  now: number
): RebaselineValidationBody {
  if (!record(raw) || !Number.isSafeInteger(now)) throw deny();
  const p = canonicalRebaselineProposal(approval.proposal, approval.proposal.workspace, now),
    v = raw as RebaselineValidationBody;
  const t = p.target;
  const body: RebaselineValidationBody = {
    version: 1,
    audience: rebaselineValidationAudience,
    operationId: p.operationId,
    proposalSHA256: approval.witness.proposalSHA256,
    workspace: p.workspace,
    sourceNode: p.sourceNode,
    validator: p.validator,
    graphId: p.graphId,
    manifestSHA256: expected.manifestSHA256,
    receiptSHA256: expected.receiptSHA256,
    snapshotId: t.snapshotId,
    keyId: t.keyId,
    keyEpoch: t.keyEpoch,
    policyEpoch: t.policyEpoch,
    generation: 1,
    schemaSHA256: p.schemaSHA256,
    recipientEnvelopeSHA256: v.recipientEnvelopeSHA256,
    expiresAt: v.expiresAt
  };
  if (
    !equal(raw, body) ||
    ![
      body.proposalSHA256,
      body.manifestSHA256,
      body.receiptSHA256,
      body.recipientEnvelopeSHA256
    ].every(hex) ||
    body.manifestSHA256 === p.prior.baselineManifestSHA256 ||
    [
      p.prior.baselineRootReceiptSHA256,
      p.prior.baselineCurrentReceiptSHA256,
      p.prior.headReceiptSHA256
    ].includes(body.receiptSHA256) ||
    [
      t.envelopeSHA256,
      t.workspaceEnvelopeSHA256,
      t.deltaEnvelopeSHA256,
      t.deltaLocalWrappedSHA256
    ].includes(body.recipientEnvelopeSHA256) ||
    !Number.isSafeInteger(body.expiresAt) ||
    body.expiresAt <= now ||
    body.expiresAt > p.expiresAt
  )
    throw deny();
  return body;
}
async function checkedPermit(
  raw: unknown,
  approval: SignedRebaselineApproval,
  expected: Expected,
  now: number
) {
  const body = canonicalPermit(raw, approval, expected, now);
  if ((await rebaselineProposalSHA256(approval.proposal)) !== body.proposalSHA256) throw deny();
  return body;
}
/** Verifies the enrolled validator proof key against its independently pinned fingerprint. */
export async function verifyRebaselineValidatorKey(
  p: Pick<RebaselineValidationBody, 'workspace' | 'validator'>,
  identity: ReadRebaselineValidatorIdentity
) {
  const current = await identity(p.workspace, p.validator.nodeId);
  if (
    !current ||
    current.live !== true ||
    current.nodeId !== p.validator.nodeId ||
    current.recoveryFingerprint !== p.validator.recoveryFingerprint
  )
    throw deny();
  const j = current.proofPublicJWK;
  if (
    !j ||
    j.kty !== 'EC' ||
    j.crv !== 'P-256' ||
    j.d !== undefined ||
    typeof j.x !== 'string' ||
    typeof j.y !== 'string' ||
    !/^[A-Za-z0-9_-]{43}$/u.test(j.x) ||
    !/^[A-Za-z0-9_-]{43}$/u.test(j.y)
  )
    throw deny();
  const jwk = { crv: j.crv, kty: j.kty, x: j.x, y: j.y };
  if ((await digest(JSON.stringify(jwk))) !== p.validator.proofFingerprint) throw deny();
  return crypto.subtle.importKey('jwk', jwk, { name: 'ECDSA', namedCurve: 'P-256' }, false, [
    'verify'
  ]);
}
// Private signer receives only a prepared exact grant with committed encrypted
// recipient envelope; prepared is independently checked before/after signing.
// A signed orphan cannot be used until durable membership is committed.
export async function signRebaselineValidationPermit(
  raw: unknown,
  approval: SignedRebaselineApproval,
  expected: Expected,
  key: CryptoKey,
  now: number,
  prepared: (body: RebaselineValidationBody) => Promise<boolean>
): Promise<SignedRebaselineValidationPermit> {
  const body = await checkedPermit(raw, approval, expected, now);
  if (!validKey(key, 'private') || (await prepared(body)) !== true) throw deny();
  const signature = physicalSignatureText(
    new Uint8Array(
      await crypto.subtle.sign(
        { name: 'ECDSA', hash: 'SHA-256' },
        key,
        enc.encode(rebaselineValidationDomain + JSON.stringify(body))
      )
    )
  );
  if ((await prepared(body)) !== true) throw deny();
  return { body, signature };
}
/** Checks the exact signed permit, prior approval and current enrolled validator scope. */
export async function verifyRebaselineValidationPermit(
  raw: unknown,
  approval: SignedRebaselineApproval,
  expected: Expected,
  pin: CryptoKey,
  now: number,
  identity: ReadRebaselineValidatorIdentity,
  durable: VerifyPermitMembership
): Promise<SignedRebaselineValidationPermit> {
  if (!record(raw)) throw deny();
  const r = raw as SignedRebaselineValidationPermit,
    body = await checkedPermit(r.body, approval, expected, now),
    permit = { body, signature: r.signature };
  if (
    !equal(raw, permit) ||
    !validKey(pin, 'public') ||
    !(await crypto.subtle.verify(
      { name: 'ECDSA', hash: 'SHA-256' },
      pin,
      physicalSignature(r.signature),
      enc.encode(rebaselineValidationDomain + JSON.stringify(body))
    ))
  )
    throw deny();
  await verifyRebaselineValidatorKey(body, identity);
  if ((await durable(permit)) !== true) throw deny();
  await verifyRebaselineValidatorKey(body, identity);
  return permit;
}
async function detachedBody(
  raw: unknown,
  permit: SignedRebaselineValidationPermit,
  approval: SignedRebaselineApproval,
  now: number
): Promise<RebaselineDetachedBody> {
  if (!record(raw)) throw deny();
  const p = permit.body,
    v = raw as RebaselineDetachedBody;
  const body: RebaselineDetachedBody = {
    version: 1,
    audience: rebaselineDetachedAudience,
    operationId: p.operationId,
    proposalSHA256: p.proposalSHA256,
    permitSHA256: await rebaselineValidationPermitSHA256(permit),
    workspace: p.workspace,
    sourceNode: p.sourceNode,
    validatorNode: p.validator.nodeId,
    validatorProofFingerprint: p.validator.proofFingerprint,
    graphId: p.graphId,
    manifestSHA256: p.manifestSHA256,
    receiptSHA256: p.receiptSHA256,
    schemaSHA256: p.schemaSHA256,
    integrity: 'ok',
    foreignKeys: 'ok',
    scratchCleaned: true,
    liveInstall: false,
    verifiedAt: v.verifiedAt
  };
  if (
    !equal(raw, body) ||
    !Number.isSafeInteger(body.verifiedAt) ||
    body.verifiedAt < approval.proposal.issuedAt ||
    body.verifiedAt >= p.expiresAt ||
    body.verifiedAt > now
  )
    throw deny();
  return body;
}
// Report ingestion must first consume an exact proof-v1 machine request on
// the separately enrolled validator. This verifies the detached signature
// independently; never treats caller-provided success booleans as evidence.
export async function verifyRebaselineDetachedReport(
  raw: unknown,
  rawPermit: unknown,
  approval: SignedRebaselineApproval,
  expected: Expected,
  pin: CryptoKey,
  now: number,
  identity: ReadRebaselineValidatorIdentity,
  durablePermit: VerifyPermitMembership
): Promise<SignedRebaselineDetachedValidation> {
  const permit = await verifyRebaselineValidationPermit(
    rawPermit,
    approval,
    expected,
    pin,
    now,
    identity,
    durablePermit
  );
  if (!record(raw)) throw deny();
  const r = raw as SignedRebaselineDetachedValidation,
    body = await detachedBody(r.body, permit, approval, now),
    result = { body, signature: r.signature };
  if (
    !equal(raw, result) ||
    !(await crypto.subtle.verify(
      { name: 'ECDSA', hash: 'SHA-256' },
      await verifyRebaselineValidatorKey(permit.body, identity),
      physicalSignature(r.signature),
      enc.encode(rebaselineDetachedDomain + JSON.stringify(body))
    ))
  )
    throw deny();
  if ((await durablePermit(permit)) !== true) throw deny();
  await verifyRebaselineValidatorKey(permit.body, identity);
  return result;
}
// Activation uses a committed exact report, not a successful signature by
// itself. Durable membership includes the exact staging grant and envelope
// reference plus the proof-v1 authenticated report committed by authority.
export async function verifyDetachedValidation(
  rawResult: unknown,
  rawPermit: unknown,
  approval: SignedRebaselineApproval,
  expected: Expected,
  pin: CryptoKey,
  now: number,
  identity: ReadRebaselineValidatorIdentity,
  durablePermit: VerifyPermitMembership,
  durableResult: VerifyResultMembership
): Promise<SignedRebaselineDetachedValidation> {
  const result = await verifyRebaselineDetachedReport(
    rawResult,
    rawPermit,
    approval,
    expected,
    pin,
    now,
    identity,
    durablePermit
  );
  const permit = rawPermit as SignedRebaselineValidationPermit;
  if ((await durableResult(permit, result)) !== true || (await durablePermit(permit)) !== true)
    throw deny();
  await verifyRebaselineValidatorKey(permit.body, identity);
  return result;
}
