import {validatorModeMatches} from "./rebaseline-same-node.ts";
// Private staged-only validation grant registry. Uses the existing Security
// Store, signer, enrolled proof-v1 identity and chunk authority. No fetch
// handler, generic storage grants, live DB access, or new Worker/DO.
import type { Store } from '../worker/src/types.ts';
import { parseRecoveryPublic } from '../worker/src/database-join.ts';
import { parseManifest } from './chunk-progress.ts';
import {
  parseEnvelopeScope,
  validEnvelopeBytes,
  KEY_ENVELOPE_LIMIT,
  KEY_ENVELOPE_MIN,
  WORKSPACE_RECOVERY_RECIPIENT
} from './key-envelope-registry.ts';
import type { EnvelopeScope } from './key-envelope-registry.ts';
import { canonicalRebaselineProposal, rebaselineProposalSHA256 } from './rebaseline-approval.ts';
import type { SignedRebaselineApproval } from './rebaseline-approval.ts';
import { physicalHex } from './physical-delta-policy.ts';
import {
  rebaselineValidationAudience,
  rebaselineValidationPermitSHA256,
  rebaselineDetachedValidationSHA256,
  verifyRebaselineValidatorKey,
  verifyRebaselineValidationPermit,
  verifyRebaselineDetachedReport,
  verifyDetachedValidation
} from './rebaseline-validation.ts';
import type {
  RebaselineValidatorIdentity,
  RebaselineValidationBody,
  SignedRebaselineValidationPermit,
  SignedRebaselineDetachedValidation
} from './rebaseline-validation.ts';

import type { SignedRebaselineActivation } from './rebaseline-activation.ts';

const hash = /^[a-f0-9]{64}$/u,
  id = /^[A-Za-z0-9_-]{1,64}$/u,
  chunkBytes = 1024 * 1024,
  prefix = 'rebaseline:validation:grant:';
const equal = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
// Every denial names a fixed code; the Gate passes "rebaseline_denied:<code>"
// through in the 403 body and logs it, so the node can report why.
const deny = (code = 'validation_denied') => Error('rebaseline_denied:signer_' + code);
const record = (v: unknown) => !!v && typeof v === 'object' && !Array.isArray(v);
const hex = (v: unknown) => typeof v === 'string' && hash.test(v);
/** Exact staged immutable manifest and receipt plus scoped recovery envelope metadata. */
export type StagedRebaselineEvidence = {
  manifest: ReturnType<typeof parseManifest>;
  receipt: { claims: (string | number)[];
      signature: string };
  manifestSHA256: string;
  receiptSHA256: string;
  workspaceScope: EnvelopeScope;
};
/** Bounded exact staged chunk authorization for private storage, not a generic read grant. */
export type StagedValidationAccess = {
  approval: SignedRebaselineApproval;
  permit: SignedRebaselineValidationPermit;
};
/** Combines independently enrolled validator identity and verified recovery public bundle. */
export type ValidationIdentity = RebaselineValidatorIdentity & { recoveryPublic: string };
/** Existing private proof, staged storage and independent signer capabilities. */
export type ValidationAuthorityDeps = {
  store: Store;
  workspace: string;
  graphId: string;
  now?: () => number;
  verifyCurrentApproval: (raw: unknown) => Promise<SignedRebaselineApproval>;
  readStagedEvidence: (approval: SignedRebaselineApproval) => Promise<StagedRebaselineEvidence>;
  stagedValidationFence: (
    approval: SignedRebaselineApproval,
    manifestSHA256: string,
    receiptSHA256: string
  ) => Promise<boolean>;
  readStagedChunk: (
    access: StagedValidationAccess,
    index: number,
    chunkSHA256: string
  ) => Promise<Uint8Array>;
  // Optional batch read: one staged fence for a contiguous range of chunks.
  // Without it, the bulk path falls back to readStagedChunk per index.
  readStagedChunks?: (
    access: StagedValidationAccess,
    start: number,
    chunkSHA256s: string[]
  ) => Promise<Uint8Array[]>;
  identity: (workspace: string, node: string) => Promise<ValidationIdentity | null>;
  live: (workspace: string, node: string) => Promise<boolean>;
  authenticate: (
    workspace: string,
    actor: string,
    intent: string,
    credential: unknown
  ) => Promise<boolean>;
  // Trusted RKMS private operation; it independently resolves exact staged
  // custody and validator public key. It returns only recipient ciphertext.
  rewrapStagedWorkspace: (
    approval: SignedRebaselineApproval,
    evidence: StagedRebaselineEvidence
  ) => Promise<Uint8Array>;
  permitPin: CryptoKey;
  retainedActivation?: (
    approval: SignedRebaselineApproval
  ) => Promise<SignedRebaselineActivation | null>;
  // Separate private Join signer must verify preparedGrant readback itself.
  signPermit: (
    body: RebaselineValidationBody,
    approval: SignedRebaselineApproval,
    evidence: StagedRebaselineEvidence
  ) => Promise<SignedRebaselineValidationPermit>;
};
type Grant = {
  approval: SignedRebaselineApproval;
  evidence: StagedRebaselineEvidence;
  recipientPublic: string;
  body: RebaselineValidationBody;
  envelope: string;
  length: number;
  permit?: SignedRebaselineValidationPermit;
  result?: SignedRebaselineDetachedValidation;
  assignmentAcknowledged?: true;
};
type Operation = 'poll' | 'read_manifest' | 'read_envelope' | 'read_chunk' | 'report' | 'open_bulk';
type Intent = {
  action: `rebaseline_validation_${Operation}`;
  workspace: string;
  actor_node: string;
  operationId: string;
  permitSHA256?: string;
  manifestSHA256?: string;
  receiptSHA256?: string;
  validatorNode: string;
  envelopeSHA256?: string;
  index?: number;
  chunkSHA256?: string;
  reportSHA256?: string;
};
const rowKey = (workspace: string, operationId: string) =>
  prefix + JSON.stringify([workspace, operationId]);
// One bulk download token per operation. Only its SHA-256 is stored; the
// token is returned once, over the device-proof authenticated open_bulk call.
const bulkKey = (workspace: string, operationId: string) =>
  'rebaseline-validation-bulk:' + JSON.stringify([workspace, operationId]);
/** Bulk token lifetime (capped by the permit expiry) and range size. */
export const BULK_TOKEN_SECONDS = 20 * 60,
  BULK_MAX_CHUNKS = 8;
type BulkGrant = {
  tokenSHA256: string;
  permitSHA256: string;
  manifestSHA256: string;
  receiptSHA256: string;
  validatorNode: string;
  expiresAt: number;
};
const bulkToken = /^[A-Za-z0-9_-]{43}$/u;
function parseBulkRequest(raw: unknown) {
  if (typeof raw !== 'string' || raw.length > 512) throw deny('bulk_request_shape');
  let v: unknown;
  try {
    v = JSON.parse(raw);
  } catch {
    throw deny('bulk_request_shape');
  }
  const r = v as { operationId: string; token: string; start: number; count: number };
  if (
    !record(v) ||
    JSON.stringify(v) !==
      JSON.stringify({ operationId: r.operationId, token: r.token, start: r.start, count: r.count }) ||
    !hex(r.operationId) ||
    typeof r.token !== 'string' ||
    !bulkToken.test(r.token) ||
    !Number.isSafeInteger(r.start) ||
    r.start < 0 ||
    r.start >= 512 ||
    !Number.isSafeInteger(r.count) ||
    r.count < 1 ||
    r.count > BULK_MAX_CHUNKS
  )
    throw deny('bulk_request_shape');
  return r;
}
function parseIntent(raw: unknown, workspace: string): { intent: Intent; op: Operation } {
  if (!record(raw)) throw deny('intent_shape');
  const i = raw as Intent;
  const op =
    typeof i.action === 'string'
      ? (i.action.slice('rebaseline_validation_'.length) as Operation)
      : ('' as Operation);
  if (
    !['poll', 'read_manifest', 'read_envelope', 'read_chunk', 'report', 'open_bulk'].includes(op) ||
    i.action !== 'rebaseline_validation_' + op ||
    i.workspace !== workspace ||
    typeof i.actor_node !== 'string' ||
    !id.test(i.actor_node) ||
    i.validatorNode !== i.actor_node ||
    !hex(i.operationId)
  )
    throw deny('intent_shape');
  const base = {
    action: i.action,
    workspace: i.workspace,
    actor_node: i.actor_node,
    operationId: i.operationId
  };
  const intent: Intent =
    op === 'poll'
      ? { ...base, validatorNode: i.validatorNode }
      : {
          ...base,
          permitSHA256: i.permitSHA256,
          manifestSHA256: i.manifestSHA256,
          receiptSHA256: i.receiptSHA256,
          validatorNode: i.validatorNode,
          ...(op === 'read_envelope'
            ? { envelopeSHA256: i.envelopeSHA256 }
            : op === 'read_chunk'
              ? { index: i.index, chunkSHA256: i.chunkSHA256 }
              : op === 'report'
                ? { reportSHA256: i.reportSHA256 }
                : {})
        };
  if (
    !equal(raw, intent) ||
    (op !== 'poll' && ![i.permitSHA256, i.manifestSHA256, i.receiptSHA256].every(hex)) ||
    (op === 'read_envelope' && !hex(i.envelopeSHA256)) ||
    (op === 'read_chunk' &&
      (!Number.isSafeInteger(i.index) || i.index! < 0 || i.index! >= 512 || !hex(i.chunkSHA256))) ||
    (op === 'report' && !hex(i.reportSHA256))
  )
    throw deny();
  return { intent, op };
}
function encodeOpaque(bytes: Uint8Array) {
  return btoa(String.fromCharCode(...bytes));
}
async function decodeOpaque(row: Grant) {
  if (
    typeof row.envelope !== 'string' ||
    row.envelope.length > Math.ceil(KEY_ENVELOPE_LIMIT / 3) * 4 ||
    !Number.isSafeInteger(row.length) ||
    row.length < KEY_ENVELOPE_MIN ||
    row.length > KEY_ENVELOPE_LIMIT
  )
    throw deny();
  const b = Uint8Array.from(atob(row.envelope), (c) => c.charCodeAt(0));
  if (
    b.length !== row.length ||
    encodeOpaque(b) !== row.envelope ||
    (await physicalHex(b)) !== row.body.recipientEnvelopeSHA256
  )
    throw deny();
  return b;
}
// Canonical staged manifest and receipt independently match exact signed
// target. The chunk authority must already have verified durable receipt
// provenance, immutable chunks, and exact workspace envelope replica.
export async function canonicalStagedValidationEvidence(
  raw: unknown,
  approval: SignedRebaselineApproval
): Promise<StagedRebaselineEvidence> {
  if (!record(raw)) throw deny();
  const v = raw as StagedRebaselineEvidence,
    p = approval.proposal;
  const manifest = parseManifest(JSON.stringify(v.manifest)),
    scope = parseEnvelopeScope(v.workspaceScope),
    r = v.receipt;
  if (
    manifest.workspace !== p.workspace ||
    manifest.sender !== p.sourceNode ||
    manifest.receiver !== p.sourceNode ||
    manifest.dataset !== p.dataset ||
    manifest.graphId !== p.graphId ||
    manifest.snapshotId !== p.target.snapshotId ||
    manifest.keyId !== p.target.keyId ||
    manifest.keyEpoch !== p.target.keyEpoch ||
    manifest.policyEpoch !== p.target.policyEpoch ||
    manifest.generation !== 1 ||
    manifest.plainBytes > p.target.maxPlainBytes ||
    scope.purpose !== 'workspace-recovery' ||
    scope.workspace !== p.workspace ||
    scope.dataset !== p.dataset ||
    scope.sender !== p.sourceNode ||
    scope.receiver !== WORKSPACE_RECOVERY_RECIPIENT ||
    scope.keyId !== p.target.keyId ||
    scope.keyEpoch !== p.target.keyEpoch ||
    scope.recoveryFingerprint !== p.workspaceRecoveryFingerprint ||
    scope.envelopeSHA256 !== p.target.workspaceEnvelopeSHA256 ||
    (await physicalHex(JSON.stringify(manifest))) !== v.manifestSHA256 ||
    !record(r) ||
    !Array.isArray(r.claims) ||
    r.claims.length !== 16 ||
    typeof r.signature !== 'string' ||
    !/^[A-Za-z0-9+/]{80,112}={0,2}$/u.test(r.signature)
  )
    throw deny();
  const issued = r.claims[14],
    expires = r.claims[15],
    claims = [
      'wick-chunk-receipt-v1',
      v.manifestSHA256,
      manifest.workspace,
      manifest.dataset,
      manifest.sender,
      manifest.receiver,
      manifest.snapshotId,
      manifest.keyId,
      manifest.keyEpoch,
      1,
      0,
      manifest.plainBytes,
      manifest.cipherBytes,
      manifest.cipherSHA256,
      issued,
      expires
    ];
  if (
    !Number.isSafeInteger(issued) ||
    Number(issued) < p.issuedAt ||
    Number(issued) >= p.expiresAt ||
    !Number.isSafeInteger(expires) ||
    Number(expires) <= Number(issued) ||
    Number(expires) - Number(issued) > 900 ||
    !equal(r, { claims, signature: r.signature }) ||
    (await physicalHex(JSON.stringify(r))) !== v.receiptSHA256 ||
    v.manifestSHA256 === p.prior.baselineManifestSHA256 ||
    [
      p.prior.baselineCurrentReceiptSHA256,
      p.prior.baselineRootReceiptSHA256,
      p.prior.headReceiptSHA256
    ].includes(v.receiptSHA256)
  )
    throw deny();
  const canonical = {
    manifest,
    receipt: r,
    manifestSHA256: v.manifestSHA256,
    receiptSHA256: v.receiptSHA256,
    workspaceScope: scope
  };
  if (!equal(raw, canonical)) throw deny();
  return structuredClone(canonical);
}
// Resolve the independently enrolled PQ public key and RFC7638 proof key;
// no caller-provided recipient public key, or source self-validation.
export async function currentValidationIdentity(
  d: Pick<ValidationAuthorityDeps, 'identity' | 'live'>,
  a: SignedRebaselineApproval
) {
  const p = a.proposal;
  if ((await d.live(p.workspace, p.sourceNode)) !== true) throw deny('source_not_live');
  const current = await d.identity(p.workspace, p.validator.nodeId),
    pub = current && (await parseRecoveryPublic(current.recoveryPublic));
  if (
    !current ||
    !pub ||
    current.nodeId !== p.validator.nodeId ||
    current.recoveryFingerprint !== p.validator.recoveryFingerprint ||
    pub.recoveryFingerprint !== p.validator.recoveryFingerprint
  )
    throw deny('validator_identity_mismatch');
  await verifyRebaselineValidatorKey(
    { workspace: p.workspace, validator: p.validator },
    async () => current
  );
  if ((await d.live(p.workspace, p.validator.nodeId)) !== true) throw deny('validator_not_live');
  return { current, recipientPublic: pub.recoveryPublic };
}

/** Issues scoped staged-only validator permits and retains exact durable reports. */
export function createRebaselineValidationAuthority(d: ValidationAuthorityDeps) {
  const now = d.now ?? (() => Math.floor(Date.now() / 1000));
  const read = (op: string) => d.store.get<Grant>(rowKey(d.workspace, op));
  async function approved(raw: unknown) {
    const a = await d.verifyCurrentApproval(raw);
    if (!a || !equal(a, raw)) throw deny('approval_not_current');
    const p = canonicalRebaselineProposal(a.proposal, d.workspace, now());
    if (p.graphId !== d.graphId || a.witness.proposalSHA256 !== (await rebaselineProposalSHA256(p)))
      throw deny('approval_proposal_mismatch');
    return structuredClone(a);
  }
  async function stage(a: SignedRebaselineApproval) {
    return canonicalStagedValidationEvidence(await d.readStagedEvidence(a), a);
  }
  function key(a: SignedRebaselineApproval) {
    return rowKey(a.proposal.workspace, a.proposal.operationId);
  }
  async function exactCurrent(row: Grant) {
    const a = await approved(row.approval),
      e = await stage(a),
      identity = await currentValidationIdentity(d, a);
    if (
      !equal(row.evidence, e) ||
      identity.recipientPublic !== row.recipientPublic ||
      row.body.expiresAt <= now()
    )
      throw deny('grant_not_current');
    return identity;
  }
  const unchanged = (row: Grant) =>
    d.store.atomic((tx) => equal(tx.get<Grant>(key(row.approval)), row));
  async function durablePermit(row: Grant, permit: SignedRebaselineValidationPermit) {
    if (
      !row.permit ||
      !equal(row.permit, permit) ||
      row.body.expiresAt <= now() ||
      !equal(row.body, permit.body)
    )
      return false;
    const identity = await currentValidationIdentity(d, row.approval);
    return identity.recipientPublic === row.recipientPublic && unchanged(row);
  }
  async function preparedGrant(body: RebaselineValidationBody, approval: SignedRebaselineApproval) {
    try {
      const row = read(approval.proposal.operationId);
      if (!row || row.permit || !equal(row.approval, approval) || !equal(row.body, body))
        return false;
      await exactCurrent(row);
      const bytes = await decodeOpaque(row);
      bytes.fill(0);
      return unchanged(row);
    } catch {
      return false;
    }
  }
  async function retainedGrant(rawApproval: unknown) {
    try {
      const a = rawApproval as SignedRebaselineApproval,
        row = read(a.proposal.operationId);
      if (
        !row?.permit ||
        !equal(row.approval, a) ||
        row.body.expiresAt <= now() ||
        (await d.stagedValidationFence(
          row.approval,
          row.body.manifestSHA256,
          row.body.receiptSHA256
        )) !== true ||
        !(await durablePermit(row, row.permit))
      )
        return null;
      return row;
    } catch {
      return null;
    }
  }
  async function prepare(rawApproval: unknown) {
    // A committed signed grant is immutable. Active source status retries only
    // recheck the lightweight old/staged local fence and enrolled live identity.
    // They must not replay full owner/provider checks or issue a fresh signature.
    const previous = read((rawApproval as SignedRebaselineApproval)?.proposal?.operationId ?? '');
    if (previous?.permit) {
      const retained = await retainedGrant(rawApproval);
      if (!retained) throw deny();
      return {
        status: 'issued' as const,
        operationId: retained.body.operationId,
        proposalSHA256: retained.body.proposalSHA256
      };
    }
    const a = await approved(rawApproval),
      p = a.proposal,
      e = await stage(a),
      identity = await currentValidationIdentity(d, a),
      k = key(a);
    let row = d.store.get<Grant>(k);
    if (!row) {
      const ciphertext = await d.rewrapStagedWorkspace(a, e);
      if (
        !(ciphertext instanceof Uint8Array) ||
        ciphertext.byteLength < KEY_ENVELOPE_MIN ||
        ciphertext.byteLength > KEY_ENVELOPE_LIMIT
      )
        throw deny();
      const bytes = Uint8Array.from(ciphertext);
      try {
        const recipientEnvelopeSHA256 = await physicalHex(bytes);
        if (
          [
            p.target.envelopeSHA256,
            p.target.workspaceEnvelopeSHA256,
            p.target.deltaEnvelopeSHA256,
            p.target.deltaLocalWrappedSHA256
          ].includes(recipientEnvelopeSHA256)
        )
          throw deny();
        const body: RebaselineValidationBody = {
          version: 1,
          audience: rebaselineValidationAudience,
          operationId: p.operationId,
          proposalSHA256: a.witness.proposalSHA256,
          workspace: p.workspace,
          sourceNode: p.sourceNode,
          validator: p.validator,
          graphId: p.graphId,
          manifestSHA256: e.manifestSHA256,
          receiptSHA256: e.receiptSHA256,
          snapshotId: p.target.snapshotId,
          keyId: p.target.keyId,
          keyEpoch: p.target.keyEpoch,
          policyEpoch: p.target.policyEpoch,
          generation: 1,
          schemaSHA256: p.schemaSHA256,
          recipientEnvelopeSHA256,
          expiresAt: p.expiresAt
        };
        const candidate = {
          approval: a,
          evidence: e,
          recipientPublic: identity.recipientPublic,
          body,
          envelope: encodeOpaque(bytes),
          length: bytes.length
        } satisfies Grant;
        await exactCurrent(candidate);
        row = d.store.atomic((tx) => {
          const prior = tx.get<Grant>(k);
          if (prior) return prior;
          if (tx.list(prefix, 33).length >= 32) throw deny();
          tx.put(k, candidate);
          return candidate;
        });
      } finally {
        bytes.fill(0);
      }
    }
    if (
      !equal(row.approval, a) ||
      !equal(row.evidence, e) ||
      row.recipientPublic !== identity.recipientPublic
    )
      throw deny();
    await exactCurrent(row);
    if (row.permit) {
      if (!(await durablePermit(row, row.permit))) throw deny();
    } else {
      const prepared = row;
      const permit = await d.signPermit(prepared.body, a, e);
      // Signed orphan not usable before atomic committed membership. Verify
      // exact returned signature against the prepared row and existing pin.
      const verified = await verifyRebaselineValidationPermit(
        permit,
        a,
        e,
        d.permitPin,
        now(),
        d.identity,
        async (candidate) =>
          equal(candidate.body, prepared.body) && (await preparedGrant(prepared.body, a))
      );
      await exactCurrent(prepared);
      row = d.store.atomic((tx) => {
        const current = tx.get<Grant>(k);
        if (!current) throw deny();
        if (current.permit) {
          if (!equal({ ...current, permit: undefined }, prepared)) throw deny();
          return current;
        }
        if (!equal(current, prepared)) throw deny();
        const committed = { ...current, permit: verified };
        tx.put(k, committed);
        return committed;
      });
    }
    // No permit or recipient ciphertext returned to the source.
    return {
      status: 'issued' as const,
      operationId: p.operationId,
      proposalSHA256: a.witness.proposalSHA256
    };
  }
  async function proof(raw: unknown, credential: unknown, expected: Operation) {
    const { intent, op } = parseIntent(raw, d.workspace);
    if (op !== expected) throw deny('intent_operation');
    if (
      (await d.authenticate(
        intent.workspace,
        intent.actor_node,
        JSON.stringify(intent),
        credential
      )) !== true
    )
      throw deny('device_proof');
    if ((await d.live(intent.workspace, intent.actor_node)) !== true) throw deny('validator_not_live');
    return intent;
  }
  async function grantFor(i: Intent, full = true) {
    const row = read(i.operationId);
    if (!row?.permit) throw deny('no_permit');
    if (i.actor_node !== row.body.validator.nodeId) throw deny('validator_mismatch');
    if (!validatorModeMatches(row.body.validator.mode, row.body.sourceNode, i.actor_node))
      throw deny('validator_mode');
    if (row.body.expiresAt <= now()) throw deny('permit_expired');
    if (
      i.action !== 'rebaseline_validation_poll' &&
      (i.permitSHA256 !== (await rebaselineValidationPermitSHA256(row.permit)) ||
        i.manifestSHA256 !== row.body.manifestSHA256 ||
        i.receiptSHA256 !== row.body.receiptSHA256)
    )
      throw deny('permit_reference_mismatch');
    if (full) await exactCurrent(row);
    if (!(await durablePermit(row, row.permit))) throw deny('permit_not_durable');
    return row as Grant & { permit: SignedRebaselineValidationPermit };
  }
  async function poll(raw: unknown, credential: unknown) {
    const i = await proof(raw, credential, 'poll'),
      row = read(i.operationId);
    if (!row) return null; // authenticated operation selector, no generic list
    return (await grantFor(i)).permit;
  }
  async function readManifest(raw: unknown, credential: unknown) {
    const i = await proof(raw, credential, 'read_manifest'),
      row = await grantFor(i);
    return {
      manifest: row.evidence.manifest,
      receipt: row.evidence.receipt,
      envelopeDigest: row.body.recipientEnvelopeSHA256
    };
  }
  async function readEnvelope(raw: unknown, credential: unknown) {
    const i = await proof(raw, credential, 'read_envelope'),
      row = await grantFor(i);
    if (i.envelopeSHA256 !== row.body.recipientEnvelopeSHA256) throw deny('envelope_mismatch');
    const bytes = await decodeOpaque(row);
    if (!(await durablePermit(row, row.permit))) {
      bytes.fill(0);
      throw deny('permit_not_durable');
    }
    return bytes;
  }
  // Same-DO chunk read lease verifier uses this exact durable grant/current
  // identity fence, not expensive full owner/package/provider fanout per chunk.
  async function revalidate(access: StagedValidationAccess): Promise<boolean> {
    try {
      if (!access?.approval || !access.permit) return false;
      const row = read(access.approval.proposal.operationId);
      return (
        !!row?.permit &&
        equal(row.approval, access.approval) &&
        (await durablePermit(row, access.permit))
      );
    } catch {
      return false;
    }
  }
  async function readChunk(raw: unknown, credential: unknown) {
    const i = await proof(raw, credential, 'read_chunk'),
      row = await grantFor(i, false),
      index = i.index!,
      digest = i.chunkSHA256!;
    const m = row.evidence.manifest;
    if (
      index >= m.chunkSHA256s.length ||
      m.chunkSHA256s[index] !== digest ||
      (await d.stagedValidationFence(
        row.approval,
        row.body.manifestSHA256,
        row.body.receiptSHA256
      )) !== true
    )
      throw deny('chunk_fence');
    const access = { approval: row.approval, permit: row.permit };
    const bytes = await d.readStagedChunk(access, index, digest);
    if (
      !(bytes instanceof Uint8Array) ||
      bytes.byteLength !== Math.min(chunkBytes, m.cipherBytes - index * chunkBytes) ||
      (await physicalHex(bytes)) !== digest ||
      !(await revalidate(access))
    )
      throw deny('chunk_bytes');
    return bytes;
  }
  // One device proof and one full grant proof pass, then a short-lived token
  // bound to this exact permit/manifest/receipt and validator. Reopening
  // replaces the previous token; report and expiry end it.
  async function openBulk(raw: unknown, credential: unknown) {
    const i = await proof(raw, credential, 'open_bulk'),
      row = await grantFor(i);
    if (row.result) throw deny('bulk_already_reported');
    if (
      (await d.stagedValidationFence(
        row.approval,
        row.body.manifestSHA256,
        row.body.receiptSHA256
      )) !== true
    )
      throw deny('chunk_fence');
    const bytes = crypto.getRandomValues(new Uint8Array(32)),
      token = encodeOpaque(bytes).replaceAll('+', '-').replaceAll('/', '_').replace(/=+$/u, '');
    bytes.fill(0);
    const expiresAt = Math.min(now() + BULK_TOKEN_SECONDS, row.body.expiresAt);
    const grant: BulkGrant = {
      tokenSHA256: await physicalHex(token),
      permitSHA256: i.permitSHA256!,
      manifestSHA256: row.body.manifestSHA256,
      receiptSHA256: row.body.receiptSHA256,
      validatorNode: i.actor_node,
      expiresAt
    };
    d.store.atomic((tx) => {
      if (!equal(tx.get<Grant>(rowKey(d.workspace, i.operationId)), row)) throw deny('bulk_grant_changed');
      tx.put(bulkKey(d.workspace, i.operationId), grant);
    });
    return { token, expiresAt, maxChunks: BULK_MAX_CHUNKS };
  }
  // Token-keyed contiguous range read. No device proof or sequence per
  // request: the token alone names one operation's staged chunks, and every
  // request still rechecks the durable permit row and the staged fence.
  async function readChunksBulk(raw: unknown) {
    const r = parseBulkRequest(raw),
      k = bulkKey(d.workspace, r.operationId),
      grant = d.store.get<BulkGrant>(k);
    if (!grant) throw deny('bulk_no_token');
    if ((await physicalHex(r.token)) !== grant.tokenSHA256) throw deny('bulk_token_mismatch');
    if (grant.expiresAt <= now()) {
      d.store.remove(k);
      throw deny('bulk_token_expired');
    }
    const row = read(r.operationId);
    if (!row?.permit) throw deny('no_permit');
    if (row.result) throw deny('bulk_already_reported');
    if (
      row.body.expiresAt <= now() ||
      row.body.validator.nodeId !== grant.validatorNode ||
      !validatorModeMatches(row.body.validator.mode, row.body.sourceNode, grant.validatorNode)
    )
      throw deny('permit_expired');
    if (
      (await rebaselineValidationPermitSHA256(row.permit)) !== grant.permitSHA256 ||
      row.body.manifestSHA256 !== grant.manifestSHA256 ||
      row.body.receiptSHA256 !== grant.receiptSHA256
    )
      throw deny('bulk_permit_changed');
    if ((await d.live(d.workspace, grant.validatorNode)) !== true) throw deny('validator_not_live');
    const m = row.evidence.manifest;
    if (r.start + r.count > m.chunkSHA256s.length) throw deny('bulk_range');
    if (
      (await d.stagedValidationFence(
        row.approval,
        row.body.manifestSHA256,
        row.body.receiptSHA256
      )) !== true
    )
      throw deny('chunk_fence');
    const access = { approval: row.approval, permit: row.permit },
      digests = m.chunkSHA256s.slice(r.start, r.start + r.count);
    const parts = d.readStagedChunks
      ? await d.readStagedChunks(access, r.start, digests)
      : await Promise.all(digests.map((h, j) => d.readStagedChunk(access, r.start + j, h)));
    if (!Array.isArray(parts) || parts.length !== digests.length) throw deny('chunk_bytes');
    let total = 0;
    for (let j = 0; j < parts.length; j++) {
      const index = r.start + j,
        bytes = parts[j];
      if (
        !(bytes instanceof Uint8Array) ||
        bytes.byteLength !== Math.min(chunkBytes, m.cipherBytes - index * chunkBytes) ||
        (await physicalHex(bytes)) !== digests[j]
      )
        throw deny('chunk_bytes');
      total += bytes.byteLength;
    }
    if (!(await revalidate(access))) throw deny('permit_not_durable');
    const out = new Uint8Array(total);
    let at = 0;
    for (const p of parts) {
      out.set(p, at);
      at += p.byteLength;
    }
    return out;
  }
  async function report(raw: unknown, rawResult: string, credential: unknown) {
    const i = await proof(raw, credential, 'report'),
      row = await grantFor(i);
    if (
      typeof rawResult !== 'string' ||
      rawResult.length > 4096 ||
      (await physicalHex(rawResult)) !== i.reportSHA256
    )
      throw deny('report_digest');
    const parsed = JSON.parse(rawResult);
    if (JSON.stringify(parsed) !== rawResult) throw deny('report_not_canonical');
    const result = await verifyRebaselineDetachedReport(
      parsed,
      row.permit,
      row.approval,
      row.evidence,
      d.permitPin,
      now(),
      d.identity,
      (p) => durablePermit(row, p)
    );
    await exactCurrent(row);
    return d.store.atomic((tx) => {
      const current = tx.get<Grant>(key(row.approval));
      if (!current) throw deny('report_grant_missing');
      if (current.result) {
        if (
          !equal(current.result, result) ||
          !equal({ ...current, result: undefined }, { ...row, result: undefined })
        )
          throw deny('report_conflict');
      } else {
        if (!equal(current, row)) throw deny('report_conflict');
        tx.put(key(row.approval), { ...current, result });
      }
      tx.remove(bulkKey(d.workspace, row.body.operationId));
      return { status: 'accepted' as const, reportSHA256: i.reportSHA256! };
    });
  }
  async function readDetached(rawApproval: unknown, manifestSHA256: string, receiptSHA256: string) {
    try {
      const a = await approved(rawApproval),
        row = read(a.proposal.operationId);
      if (
        !row?.permit ||
        !row.result ||
        !equal(row.approval, a) ||
        row.evidence.manifestSHA256 !== manifestSHA256 ||
        row.evidence.receiptSHA256 !== receiptSHA256
      )
        return null;
      await exactCurrent(row);
      const result = await verifyDetachedValidation(
        row.result,
        row.permit,
        a,
        row.evidence,
        d.permitPin,
        now(),
        d.identity,
        (p) => durablePermit(row, p),
        async (p, r) => equal(row.permit, p) && equal(row.result, r) && unchanged(row)
      );
      const proofSHA256 = await rebaselineDetachedValidationSHA256(result);
      if (!(await durablePermit(row, row.permit))) return null;
      return {
        proofSHA256,
        manifestSHA256,
        receiptSHA256,
        validatorNode: a.proposal.validator.nodeId,
        validatorProofFingerprint: a.proposal.validator.proofFingerprint,
        validatorRecoveryFingerprint: a.proposal.validator.recoveryFingerprint
      };
    } catch {
      return null;
    }
  }
  // Private scheduler metadata only. The report is recorded only after exact
  // signature, staged receipt, live identity and durable permit verification.
  // Actual activation independently invokes readDetached and the current fence.
  async function activationCandidate(rawApproval: unknown) {
    try {
      const row = await retainedGrant(rawApproval);
      if (!row?.result) return null;
      return {
        manifestSHA256: row.body.manifestSHA256,
        receiptSHA256: row.body.receiptSHA256,
        validatedAt: row.result.body.verifiedAt
      };
    } catch {
      return null;
    }
  }
  // Only the authenticated existing heartbeat boundary may consume this
  // singular current assignment. No generic grant list or raw permit/evidence.
  async function assignment(workspace: string, node: string) {
    if (workspace !== d.workspace || !id.test(node)) return null;
    const rows = d.store
      .list<Grant>(prefix, 33)
      .map(([, value]) => value)
      .filter(
        (r) =>
          r?.permit &&
          !r.result &&
          !r.assignmentAcknowledged &&
          r.body?.validator.nodeId === node &&
          r.body.expiresAt > now()
      );
    if (rows.length !== 1) return null;
    const row = rows[0];
    try {
      if (
        !(await durablePermit(row, row.permit!)) ||
        !(await d.stagedValidationFence(
          row.approval,
          row.body.manifestSHA256,
          row.body.receiptSHA256
        ))
      )
        return null;
      return {
        operationId: row.body.operationId,
        proposalSHA256: row.body.proposalSHA256,
        expiresAt: row.body.expiresAt
      };
    } catch {
      return null;
    }
  }
  // Private only: record acknowledgement of the exact already-authorized
  // heartbeat hint. Lost ACK leaves the ref retryable, not a new grant.
  async function acknowledgeAssignment(
    rawApproval: unknown,
    ref: { operationId: string;
        proposalSHA256: string;
        expiresAt: number }
  ) {
    try {
      const row = await retainedGrant(rawApproval);
      if (
        !row ||
        !equal(ref, {
          operationId: row.body.operationId,
          proposalSHA256: row.body.proposalSHA256,
          expiresAt: row.body.expiresAt
        })
      )
        return false;
      return d.store.atomic((tx) => {
        const current = tx.get<Grant>(key(row.approval));
        if (!equal(current, row)) return false;
        if (!current?.result && !current?.assignmentAcknowledged)
          tx.put(key(row.approval), { ...row, assignmentAcknowledged: true });
        return true;
      });
    } catch {
      return false;
    }
  }
  async function completedAssignment(
    raw: unknown,
    accepted: { status: string; reportSHA256: string }
  ) {
    try {
      const { intent: i, op } = parseIntent(raw, d.workspace),
        row = read(i.operationId);
      if (
        op !== 'report' ||
        accepted.status !== 'accepted' ||
        !row?.permit ||
        !row.result ||
        i.actor_node !== row.body.validator.nodeId ||
        i.reportSHA256 !== accepted.reportSHA256 ||
        (await rebaselineDetachedValidationSHA256(row.result)) !== i.reportSHA256 ||
        !(await durablePermit(row, row.permit))
      )
        return null;
      return {
        operationId: row.body.operationId,
        proposalSHA256: row.body.proposalSHA256,
        expiresAt: row.body.expiresAt
      };
    } catch {
      return null;
    }
  }
  // Historical owner read-only timestamp after authoritative same-DO activation.
  // Exact signed CAS membership (not an active permit) is the only old-head
  // bypass. No key/ciphertext, read grant or native operation may use it.
  async function validationStatus(
    a: SignedRebaselineApproval,
    activation: SignedRebaselineActivation
  ) {
    try {
      const row = read(a.proposal.operationId);
      if (!row?.permit || !row.result || !equal(row.approval, a) || !d.retainedActivation)
        return null;
      const established = await d.retainedActivation(a),
        target = established?.body.target;
      if (
        !equal(established, activation) ||
        established?.body.decision !== 'commit' ||
        !target ||
        target.baselineManifestSHA256 !== row.body.manifestSHA256 ||
        target.baselineReceiptSHA256 !== row.body.receiptSHA256 ||
        target.detachedProofSHA256 !== (await rebaselineDetachedValidationSHA256(row.result))
      )
        return null;
      const current = await currentValidationIdentity(d, a);
      if (current.recipientPublic !== row.recipientPublic || !unchanged(row)) return null;
      const at = row.result.body.verifiedAt;
      await verifyDetachedValidation(
        row.result,
        row.permit,
        a,
        row.evidence,
        d.permitPin,
        at,
        d.identity,
        async (p) => equal(row.permit, p) && unchanged(row),
        async (p, r) => equal(row.permit, p) && equal(row.result, r) && unchanged(row)
      );
      if (!equal(await d.retainedActivation(a), established) || !unchanged(row)) return null;
      return {
        manifestSHA256: row.body.manifestSHA256,
        receiptSHA256: row.body.receiptSHA256,
        validatedAt: at
      };
    } catch {
      return null;
    }
  }
  return {
    prepare,
    preparedGrant,
    poll,
    readManifest,
    readEnvelope,
    readChunk,
    openBulk,
    readChunksBulk,
    report,
    revalidate,
    readDetached,
    activationCandidate,
    assignment,
    acknowledgeAssignment,
    completedAssignment,
    validationStatus
  };
}
