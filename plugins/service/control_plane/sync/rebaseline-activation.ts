// Shared private activation/abort receipt contract. Independent P-256 receipt
// signer and exact same-authority durable membership are both required. A
// signed body alone does not advance any root or release an envelope freeze.
import { canonicalPhysicalChain } from './physical-delta-authority.ts';
import type { PhysicalChain } from './physical-delta-authority.ts';
import { physicalSignature, physicalSignatureText, physicalHex } from './physical-delta-policy.ts';
import { canonicalRebaselineProposal, rebaselineProposalSHA256 } from './rebaseline-approval.ts';
import type { RebaselineProposal, SignedRebaselineApproval } from './rebaseline-approval.ts';
/** Separates durable lineage decisions from baseline and physical-delta receipts. */
export const rebaselineActivationAudience = 'wick-control-plane-rebaseline-activation-v1';
/** Domain separates signed activation or authoritative abort decisions. */
export const rebaselineActivationDomain = 'wick/control-plane-rebaseline-activation/v1\0';
const enc = new TextEncoder(),
  deny = () => Error('rebaseline_activation_denied'),
  hash = /^[a-f0-9]{64}$/u;
const eq = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
const positive = (v: unknown) => Number.isSafeInteger(v) && Number(v) > 0;
const digest = (v: unknown) => typeof v === 'string' && hash.test(v);
const record = (v: unknown) => v !== null && typeof v === 'object' && !Array.isArray(v);
type ActivationTarget = {
  baselineManifestSHA256: string;
  baselineReceiptSHA256: string;
  physicalPolicySHA256: string;
  physicalChain: PhysicalChain;
  detachedProofSHA256: string;
};
/** Pins the full exact staged transition and old/new authority evidence. */
export type RebaselineActivationBody = {
  version: 1;
  audience: typeof rebaselineActivationAudience;
  operationId: string;
  proposalSHA256: string;
  workspace: string;
  sourceNode: string;
  graphId: string;
  decision: 'commit' | 'abort';
  freezeSHA256: string;
  prior: RebaselineProposal['prior'];
  target: ActivationTarget | null;
  decidedAt: number;
};
/** Carries the independent signer decision; signature alone is not durable CAS membership. */
export type SignedRebaselineActivation = { body: RebaselineActivationBody;
    signature: string };
/** Checks the authoritative retained decision rather than trusting a supplied signed orphan. */
export type VerifyDurableRebaselineActivation = (
  receipt: SignedRebaselineActivation
) => Promise<boolean>;
/** Rejects any decision that diverges from the exact approved lineage. */
export function canonicalRebaselineActivationBody(
  raw: unknown,
  approval: SignedRebaselineApproval,
  now: number
): RebaselineActivationBody {
  if (!record(raw) || !approval?.proposal || !approval.witness) throw deny();
  const b = raw as RebaselineActivationBody;
  if (!positive(b.decidedAt) || b.decidedAt > now || !['commit', 'abort'].includes(b.decision))
    throw deny();
  // An independently recorded abort may release a frozen stage after expiry;
  // a commit must have been decided within the one approved window. Receipt
  // verification after expiry never extends or renews that owner permission.
  const p = approval.proposal;
  if (b.decidedAt < p.issuedAt || (b.decision === 'commit' && b.decidedAt >= p.expiresAt))
    throw deny();
  const canonical = canonicalRebaselineProposal(
    p,
    p.workspace,
    Math.min(b.decidedAt, p.expiresAt - 1)
  );
  const t = b.target;
  let target: ActivationTarget | null = null;
  if (b.decision === 'commit') {
    if (!record(t) || !t) throw deny();
    target = {
      baselineManifestSHA256: t.baselineManifestSHA256,
      baselineReceiptSHA256: t.baselineReceiptSHA256,
      physicalPolicySHA256: t.physicalPolicySHA256,
      physicalChain: canonicalPhysicalChain(t.physicalChain),
      detachedProofSHA256: t.detachedProofSHA256
    };
    const c = target.physicalChain,
      prior = canonical.prior;
    if (
      ![
        target.baselineManifestSHA256,
        target.baselineReceiptSHA256,
        target.physicalPolicySHA256,
        target.detachedProofSHA256
      ].every(digest) ||
      !eq(t, target) ||
      new Set([
        target.baselineManifestSHA256,
        target.baselineReceiptSHA256,
        target.physicalPolicySHA256,
        target.detachedProofSHA256
      ]).size !== 4 ||
      target.baselineManifestSHA256 === prior.baselineManifestSHA256 ||
      [
        prior.baselineRootReceiptSHA256,
        prior.baselineCurrentReceiptSHA256,
        prior.headReceiptSHA256
      ].includes(target.baselineReceiptSHA256) ||
      target.physicalPolicySHA256 === prior.physicalPolicySHA256 ||
      c.workspace !== p.workspace ||
      c.sender !== p.sourceNode ||
      c.receiver !== p.sourceNode ||
      c.graphId !== p.graphId ||
      c.dataset !== 'sqlite-db' ||
      c.keyId !== p.target.deltaKeyId ||
      c.keyEpoch !== p.target.deltaKeyEpoch ||
      c.policyEpoch !== p.target.policyEpoch ||
      c.rootReceiptSHA256 !== target.baselineReceiptSHA256
    )
      throw deny();
  } else if (t !== null) throw deny();
  const body: RebaselineActivationBody = {
    version: 1,
    audience: rebaselineActivationAudience,
    operationId: p.operationId,
    proposalSHA256: approval.witness.proposalSHA256,
    workspace: p.workspace,
    sourceNode: p.sourceNode,
    graphId: p.graphId,
    decision: b.decision,
    freezeSHA256: b.freezeSHA256,
    prior: canonical.prior,
    target,
    decidedAt: b.decidedAt
  };
  if (!eq(raw, body) || !digest(body.freezeSHA256) || !digest(body.proposalSHA256)) throw deny();
  return body;
}
async function exactBody(raw: unknown, approval: SignedRebaselineApproval, now: number) {
  const body = canonicalRebaselineActivationBody(raw, approval, now);
  if ((await rebaselineProposalSHA256(approval.proposal)) !== body.proposalSHA256) throw deny();
  return body;
}
/** Identifies an exact signed authoritative decision for idempotent settlement. */
export const rebaselineActivationSHA256 = (receipt: SignedRebaselineActivation) =>
  physicalHex(JSON.stringify(receipt));
// Private signer gets only a reserved exact same-authority operation, never
// a caller-authorized body. The reservation is not the commit; an accidental
// signed orphan is unusable because verify requires durable receipt membership.
export async function signRebaselineActivation(
  raw: unknown,
  approval: SignedRebaselineApproval,
  privateKey: CryptoKey,
  now: number,
  prepared: (body: RebaselineActivationBody) => Promise<boolean>
): Promise<SignedRebaselineActivation> {
  const body = await exactBody(raw, approval, now);
  if (
    privateKey.type !== 'private' ||
    privateKey.algorithm.name !== 'ECDSA' ||
    (privateKey.algorithm as { namedCurve?: string }).namedCurve !== 'P-256' ||
    (await prepared(body)) !== true
  )
    throw deny();
  const signature = physicalSignatureText(
    new Uint8Array(
      await crypto.subtle.sign(
        { name: 'ECDSA', hash: 'SHA-256' },
        privateKey,
        enc.encode(rebaselineActivationDomain + JSON.stringify(body))
      )
    )
  );
  if ((await prepared(body)) !== true) throw deny();
  return { body, signature };
}
async function verifiedSignature(
  raw: unknown,
  approval: SignedRebaselineApproval,
  receiptPin: CryptoKey,
  now: number
) {
  if (!record(raw)) throw deny();
  const r = raw as SignedRebaselineActivation,
    body = await exactBody(r.body, approval, now),
    receipt = { body, signature: r.signature };
  if (
    !eq(raw, receipt) ||
    receiptPin.type !== 'public' ||
    receiptPin.algorithm.name !== 'ECDSA' ||
    (receiptPin.algorithm as { namedCurve?: string }).namedCurve !== 'P-256' ||
    !(await crypto.subtle.verify(
      { name: 'ECDSA', hash: 'SHA-256' },
      receiptPin,
      physicalSignature(receipt.signature),
      enc.encode(rebaselineActivationDomain + JSON.stringify(body))
    ))
  )
    throw deny();
  return receipt;
}
// Only the same authority preparing its final CAS may use this function;
// never pass this reserved (not committed) verifier to an envelope settler.
export async function verifyReservedRebaselineActivation(
  raw: unknown,
  approval: SignedRebaselineApproval,
  receiptPin: CryptoKey,
  now: number,
  prepared: (body: RebaselineActivationBody) => Promise<boolean>
) {
  const receipt = await verifiedSignature(raw, approval, receiptPin, now);
  if ((await prepared(receipt.body)) !== true) throw deny();
  return receipt;
}
/** Requires both a valid signature and durable authoritative decision membership. */
export async function verifyRebaselineActivation(
  raw: unknown,
  approval: SignedRebaselineApproval,
  receiptPin: CryptoKey,
  now: number,
  durable: VerifyDurableRebaselineActivation
): Promise<SignedRebaselineActivation> {
  const receipt = await verifiedSignature(raw, approval, receiptPin, now);
  if ((await durable(receipt)) !== true) throw deny();
  return receipt;
}
