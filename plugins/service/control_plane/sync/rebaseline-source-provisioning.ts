import type { JoinRestoreIntent } from './join-r2-restore-policy.ts';
import type { JoinSourceEvidence } from './logical-policy.ts';
// Private signer for the exact already owner-approved staged source. No
// public route, new passkey, policy installation or provider write.
import type { Store } from '../worker/src/types.ts';
import { digest } from '../worker/src/auth.ts';
import { canonicalBaselineProposal } from './baseline-policy-contract.ts';
import { verifyRebaselineOwnerPackages } from './rebaseline-candidate-authority.ts';
import type { RebaselineOwnerPackages } from './rebaseline-candidate-authority.ts';
import {
  verifyCurrentRebaselineApproval,
  verifyRebaselineApproval
} from './rebaseline-approval.ts';
import type { RebaselineCurrentReader, SignedRebaselineApproval } from './rebaseline-approval.ts';
import { physicalDER, physicalLocalDomain } from './physical-owner-contract.ts';
import {
  parsePhysicalPolicy,
  physicalHex,
  physicalPolicyDomain,
  physicalSignature,
  physicalSignatureText
} from './physical-delta-policy.ts';
import { parseManifest } from './chunk-progress.ts';

type Manifest = ReturnType<typeof parseManifest>;
type Receipt = { claims: (string | number)[];
    signature: string };
type Detached = {
  proofSHA256: string;
  manifestSHA256: string;
  receiptSHA256: string;
  validatorNode: string;
  validatorProofFingerprint: string;
  validatorRecoveryFingerprint: string;
};
/** Defines only the finalized current source scope used by a new reviewed Join. */
export type ActiveRebaselineJoinScope = Pick<
  JoinRestoreIntent,
  | 'workspace'
  | 'sourceNode'
  | 'graphId'
  | 'dataset'
  | 'manifestDigest'
  | 'receiptDigest'
  | 'generation'
  | 'keyEpoch'
  | 'policyEpoch'
  | 'sourceRecoveryFingerprint'
  | 'workspaceRecoveryFingerprint'
  | 'workspaceRecoveryEnvelopeSHA256'
  | 'workspaceRecoveryKeyId'
>;
/** Exposes verified public current-source metadata without signer material. */
export type ActiveRebaselineJoinPin = {
  workspace: string;
  sourceNode: string;
  graphId: string;
  manifestDigest: string;
  receiptDigest: string;
  keyId: string;
  keyEpoch: number;
  policyEpoch: number;
  recoveryFingerprint: string;
  schemaDigest: string;
  priorSchemaDigest?: string;
  workspaceRecoveryFingerprint: string;
  workspaceRecoveryEnvelopeSHA256: string;
};
/** Derives the exact current Join scope from authority-owned source evidence. */
export function activeRebaselineJoinScope(e: JoinSourceEvidence): ActiveRebaselineJoinScope {
  return {
    workspace: e.workspace,
    sourceNode: e.sourceNode,
    graphId: e.graphId,
    dataset: e.dataset,
    manifestDigest: e.manifestDigest,
    receiptDigest: e.receiptDigest,
    generation: e.generation,
    keyEpoch: e.keyEpoch,
    policyEpoch: e.policyEpoch,
    sourceRecoveryFingerprint: e.recoveryFingerprint,
    workspaceRecoveryFingerprint: e.workspaceRecoveryFingerprint,
    workspaceRecoveryEnvelopeSHA256: e.workspaceRecoveryEnvelopeSHA256,
    workspaceRecoveryKeyId: e.workspaceRecoveryKeyId
  };
}
/** Checks new lineage identity and schema without widening the original source pin. */
export function matchesActiveRebaselineJoinPin(
  e: JoinSourceEvidence,
  pin: ActiveRebaselineJoinPin | null
) {
  return (
    !!pin &&
    pin.workspace === e.workspace &&
    pin.sourceNode === e.sourceNode &&
    pin.graphId === e.graphId &&
    pin.manifestDigest === e.manifestDigest &&
    pin.receiptDigest === e.receiptDigest &&
    pin.keyId === e.workspaceRecoveryKeyId &&
    pin.keyEpoch === e.keyEpoch &&
    pin.policyEpoch === e.policyEpoch &&
    pin.recoveryFingerprint === e.recoveryFingerprint &&
    pin.workspaceRecoveryFingerprint === e.workspaceRecoveryFingerprint &&
    pin.workspaceRecoveryEnvelopeSHA256 === e.workspaceRecoveryEnvelopeSHA256 &&
    /^[a-f0-9]{64}$/.test(pin.schemaDigest) &&
    (pin.priorSchemaDigest === undefined ||
      (/^[a-f0-9]{64}$/.test(pin.priorSchemaDigest) && pin.priorSchemaDigest !== pin.schemaDigest))
  );
}
/** Retains exact independently signed source trust and capture policy. */
export type StagedSourcePackage = { trust: string;
    policy: string;
    owner_public_der: string };
const deny = () => Error('rebaseline_source_provisioning_denied');
const enc = new TextEncoder(),
  hash = /^[0-9a-f]{64}$/u;
const eq = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
const parent = (p: string) => p.slice(0, p.lastIndexOf('/'));
const name = (p: string) => p.slice(p.lastIndexOf('/') + 1);
const base64 = (b: Uint8Array) => btoa(String.fromCharCode(...b));
function derPart(b: Uint8Array) {
  let i = 0;
  while (i < b.length - 1 && b[i] === 0) i++;
  const m = b.subarray(i);
  return [2, m.length + (m[0] & 128 ? 1 : 0), ...(m[0] & 128 ? [0] : []), ...m];
}
async function signDER(key: CryptoKey, domain: string, body: unknown) {
  const raw = new Uint8Array(
    await crypto.subtle.sign(
      { name: 'ECDSA', hash: 'SHA-256' },
      key,
      enc.encode(domain + JSON.stringify(body))
    )
  );
  if (raw.length !== 64) throw deny();
  const r = derPart(raw.subarray(0, 32)),
    s = derPart(raw.subarray(32));
  return base64(Uint8Array.from([0x30, r.length + s.length, ...r, ...s]));
}
type OwnerEvidence = Awaited<ReturnType<typeof verifyRebaselineOwnerPackages>>;
type ProvisionDeps = {
  store: Store;
  workspace: string;
  graphId: string;
  ownerPublicJWK: string;
  ownerFingerprint: string;
  sourcePin: string;
  ownerPin: CryptoKey;
  receiptPin: CryptoKey;
  current: RebaselineCurrentReader;
  ownerPackages: (workspace: string, node: string) => Promise<RebaselineOwnerPackages | null>;
  // Independently held private authorities: only an exact durable stage and
  // immutable owner-bound custody record can authorize a new signature.
  staged: (approval: SignedRebaselineApproval) => Promise<boolean>;
  detached: (
    approval: SignedRebaselineApproval,
    manifestSHA256: string,
    receiptSHA256: string
  ) => Promise<Detached | null>;
  custody: (approval: SignedRebaselineApproval, pkg: StagedSourcePackage) => Promise<boolean>;
  now?: () => number;
};
function derive(approval: SignedRebaselineApproval, old: OwnerEvidence) {
  const p = approval.proposal,
    t = p.target,
    oldPolicy = old.policy,
    oldCapture = oldPolicy.capture;
  const operation = 'rebaseline-' + p.operationId;
  // Never choose new roots from a request. Each private output lives in a
  // deterministic operation subdirectory of the already pinned parent.
  const folder = (path: string) => parent(path) + '/' + operation;
  const spool = folder(oldCapture.SpoolPath) + '/' + name(oldCapture.SpoolPath);
  const restore = oldPolicy.restore_cipher_dir
    ? oldPolicy.restore_cipher_dir + '/' + operation
    : '';
  const recovery = oldPolicy.recovery_target
    ? folder(oldPolicy.recovery_target) + '/' + name(oldPolicy.recovery_target)
    : '';
  const trust = { ...old.trust, issued_at: p.issuedAt, expires_at: p.expiresAt };
  const policy = {
    ...oldPolicy,
    revision: 'rb-' + p.operationId,
    issued_at: p.issuedAt,
    expires_at: p.expiresAt,
    capture: {
      ...oldCapture,
      SpoolPath: spool,
      Scope: { ...oldCapture.Scope, SnapshotID: t.snapshotId, KeyID: t.keyId },
      Generation: 1,
      KeyEpoch: t.keyEpoch,
      PolicyEpoch: t.policyEpoch,
      ExpectedSchema: p.schemaSHA256,
      MaxPlainBytes: t.maxPlainBytes,
      SpoolQuotaBytes: t.maxSpoolQuotaBytes,
      ScratchQuotaBytes: t.maxScratchQuotaBytes
    },
    wrapped_key_ref: t.keyId,
    restore_cipher_dir: restore,
    recovery_target: recovery,
    remote_policy_epoch: t.policyEpoch,
    envelope_sha256: t.envelopeSHA256
  };
  if (
    parent(oldCapture.SpoolPath) === '' ||
    parent(old.journalDir) === '' ||
    (oldPolicy.recovery_target && parent(oldPolicy.recovery_target) === '') ||
    !oldPolicy.allow_backup ||
    !hash.test(oldPolicy.capture.ExpectedSchema) ||
    oldPolicy.recovery_fingerprint !== t.sourceRecoveryFingerprint ||
    t.maxPlainBytes !== oldCapture.MaxPlainBytes ||
    t.maxSpoolQuotaBytes !== oldCapture.SpoolQuotaBytes ||
    t.maxScratchQuotaBytes !== oldCapture.ScratchQuotaBytes ||
    t.maxChangedBytes !== old.maxChangedBytes ||
    t.maxCipherBytes !== old.maxCipherBytes ||
    t.requestIntervalMillis !== old.requestIntervalMillis
  )
    throw deny();
  const canonical = canonicalBaselineProposal({ trust, policy }, p.workspace, p.issuedAt);
  return {
    canonical,
    journalDir: parent(old.journalDir) + '/' + operation + '/physical-chain',
    physicalExpiresAt: old.remote.expiresAt
  };
}
// Historical signed source package identity for an already finalized CAS.
// It does not authorize a stage, grant or receipt renewal. The caller must
// independently verify durable activation and current new source evidence.
export async function verifyFinalizedRebaselineSourcePackage(
  a: SignedRebaselineApproval,
  pkg: StagedSourcePackage,
  saved: RebaselineOwnerPackages,
  d: Pick<
    ProvisionDeps,
    'workspace' | 'graphId' | 'ownerPublicJWK' | 'ownerFingerprint' | 'sourcePin' | 'ownerPin'
  >
) {
  const approval = await verifyRebaselineApproval(a, d.workspace, d.ownerPin, a.proposal.issuedAt),
    p = approval.proposal;
  if (!eq(a, approval) || p.graphId !== d.graphId) throw deny();
  const old = await verifyRebaselineOwnerPackages(saved, d, p.sourceNode, p.issuedAt);
  if (
    old.baselinePolicySHA256 !== p.prior.baselinePolicySHA256 ||
    old.physicalPolicySHA256 !== p.prior.physicalPolicySHA256 ||
    old.sourcePinSHA256 !== p.sourcePinSHA256 ||
    !eq(old.remote.chain, p.prior.physicalChain) ||
    old.remote.baselineManifestSHA256 !== p.prior.baselineManifestSHA256
  )
    throw deny();
  const { canonical } = derive(approval, old),
    t = JSON.parse(pkg.trust),
    b = JSON.parse(pkg.policy),
    der = await crypto.subtle.exportKey('spki', d.ownerPin);
  if (
    !(der instanceof ArrayBuffer) ||
    pkg.owner_public_der !== base64(new Uint8Array(der)) ||
    JSON.stringify(t) !== pkg.trust ||
    JSON.stringify(b) !== pkg.policy ||
    Object.keys(t).length !== 2 ||
    Object.keys(b).length !== 2 ||
    !eq(t.trust, canonical.trust) ||
    !eq(b.policy, canonical.policy)
  )
    throw deny();
  const verify = (domain: string, body: unknown, sig: unknown) =>
    crypto.subtle.verify(
      { name: 'ECDSA', hash: 'SHA-256' },
      d.ownerPin,
      physicalDER(sig),
      enc.encode(domain + JSON.stringify(body))
    );
  if (
    !(await verify('wick/control-plane/baseline-trust/v1\0', t.trust, t.signature)) ||
    !(await verify('wick/control-plane-local-baseline-policy/v1\0', b.policy, b.signature))
  )
    throw deny();
  return { ...canonical, priorSchemaDigest: old.policy.capture.ExpectedSchema };
}
/** Composes reserved one-use signer operations for the new source and physical policy. */
export function createRebaselineSourceProvisioning(d: ProvisionDeps) {
  const now = () => Math.floor((d.now ?? Date.now)() / 1000);
  type Saved<T> = { input: string;
      phase: 'signing' | 'signed';
      result?: T };
  async function fingerprint(k: CryptoKey) {
    const { crv, kty, x, y } = (await crypto.subtle.exportKey('jwk', k)) as JsonWebKey;
    if (crv !== 'P-256' || kty !== 'EC' || !x || !y || k.type !== 'public') throw deny();
    return digest(JSON.stringify({ crv, kty, x, y }));
  }
  function reserve<T>(name: string, input: string): Saved<T> | null {
    return d.store.atomic((tx) => {
      const old = tx.get<Saved<T>>(name);
      if (old) {
        if (old.input !== input || old.phase !== 'signed' || old.result === undefined) throw deny();
        return old;
      }
      tx.put(name, { input, phase: 'signing' } satisfies Saved<T>);
      return null;
    });
  }
  function retain<T>(name: string, input: string, result: T) {
    d.store.atomic((tx) => {
      const row = tx.get<Saved<T>>(name);
      if (!row || row.input !== input || row.phase !== 'signing') throw deny();
      tx.put(name, { input, phase: 'signed', result } satisfies Saved<T>);
    });
  }
  async function evidence(raw: unknown) {
    const a = await verifyCurrentRebaselineApproval(raw, d.workspace, d.ownerPin, now(), d.current),
      p = a.proposal;
    if (
      p.graphId !== d.graphId ||
      (await fingerprint(d.ownerPin)) !== d.ownerFingerprint ||
      (await d.staged(a)) !== true
    )
      throw deny();
    const owner = await d.ownerPackages(p.workspace, p.sourceNode);
    if (!owner) throw deny();
    const old = await verifyRebaselineOwnerPackages(owner, d, p.sourceNode, now());
    if (
      old.baselinePolicySHA256 !== p.prior.baselinePolicySHA256 ||
      old.physicalPolicySHA256 !== p.prior.physicalPolicySHA256 ||
      old.sourcePinSHA256 !== p.sourcePinSHA256 ||
      (await fingerprint(d.receiptPin)) !== old.trust.receipt_fingerprint ||
      old.trust.receipt_fingerprint === d.ownerFingerprint ||
      !eq(old.remote.chain, p.prior.physicalChain) ||
      old.remote.baselineManifestSHA256 !== p.prior.baselineManifestSHA256 ||
      old.remote.baselineKeyId !== p.prior.baselineKeyId ||
      old.remote.baselineKeyEpoch !== p.prior.baselineKeyEpoch ||
      old.remote.baselinePolicyEpoch !== p.prior.baselinePolicyEpoch
    )
      throw deny();
    return { a, ...derive(a, old) };
  }
  async function ownerDER() {
    const der = await crypto.subtle.exportKey('spki', d.ownerPin);
    if (!(der instanceof ArrayBuffer)) throw deny();
    return base64(new Uint8Array(der));
  }
  async function expectedPin(key: CryptoKey) {
    if (
      key.type !== 'private' ||
      key.algorithm.name !== 'ECDSA' ||
      (key.algorithm as { namedCurve?: string }).namedCurve !== 'P-256'
    )
      throw deny();
    // A mismatched private signer cannot produce a verifiable package, even
    // with an exact approval. Verify each result before returning it.
  }
  async function verifyDER(domain: string, body: unknown, signature: unknown) {
    return crypto.subtle.verify(
      { name: 'ECDSA', hash: 'SHA-256' },
      d.ownerPin,
      physicalDER(signature),
      enc.encode(domain + JSON.stringify(body))
    );
  }
  async function verifyPackage(pkg: StagedSourcePackage, e: Awaited<ReturnType<typeof evidence>>) {
    const t = JSON.parse(pkg.trust),
      p = JSON.parse(pkg.policy);
    if (
      JSON.stringify(t) !== pkg.trust ||
      JSON.stringify(p) !== pkg.policy ||
      Object.keys(t).length !== 2 ||
      Object.keys(p).length !== 2 ||
      pkg.owner_public_der !== (await ownerDER()) ||
      !eq(t.trust, e.canonical.trust) ||
      !eq(p.policy, e.canonical.policy) ||
      !(await verifyDER('wick/control-plane/baseline-trust/v1\0', t.trust, t.signature)) ||
      !(await verifyDER('wick/control-plane-local-baseline-policy/v1\0', p.policy, p.signature))
    )
      throw deny();
  }
  async function signSource(raw: unknown, key: CryptoKey): Promise<StagedSourcePackage> {
    const e = await evidence(raw);
    await expectedPin(key);
    const name = 'rebaseline:source-signature:' + e.a.proposal.operationId,
      input = await physicalHex(JSON.stringify(e));
    const saved = reserve<StagedSourcePackage>(name, input);
    if (saved) {
      await verifyPackage(saved.result!, e);
      if (!eq(await evidence(raw), e)) throw deny();
      return saved.result!;
    }
    const { trust, policy } = e.canonical;
    const result = {
      trust: JSON.stringify({
        trust,
        signature: await signDER(key, 'wick/control-plane/baseline-trust/v1\0', trust)
      }),
      policy: JSON.stringify({
        policy,
        signature: await signDER(key, 'wick/control-plane-local-baseline-policy/v1\0', policy)
      }),
      owner_public_der: await ownerDER()
    };
    await verifyPackage(result, e);
    if (!eq(await evidence(raw), e)) throw deny();
    retain(name, input, result);
    return result;
  }
  async function verifySource(raw: unknown, pkg: StagedSourcePackage) {
    const e = await evidence(raw);
    await verifyPackage(pkg, e);
    if (!eq(await evidence(raw), e)) throw deny();
    return e.canonical;
  }
  async function physical(
    raw: unknown,
    pkg: StagedSourcePackage,
    manifest: Manifest,
    receipt: Receipt,
    detached: Detached
  ) {
    const e = await evidence(raw),
      p = e.a.proposal,
      t = p.target;
    await verifyPackage(pkg, e);
    // Must independently establish protected custody and exact detached
    // receipt. Caller-supplied metadata alone is never sufficient.
    if ((await d.custody(e.a, pkg)) !== true) throw deny();
    const m = parseManifest(JSON.stringify(manifest)),
      manifestSHA256 = await physicalHex(JSON.stringify(m)),
      receiptSHA256 = await physicalHex(JSON.stringify(receipt));
    const issued = receipt?.claims?.[14],
      expires = receipt?.claims?.[15];
    const claims = [
      'wick-chunk-receipt-v1',
      manifestSHA256,
      p.workspace,
      p.dataset,
      p.sender,
      p.receiver,
      t.snapshotId,
      t.keyId,
      t.keyEpoch,
      1,
      0,
      m.plainBytes,
      m.cipherBytes,
      m.cipherSHA256,
      issued,
      expires
    ];
    if (
      m.workspace !== p.workspace ||
      m.sender !== p.sender ||
      m.receiver !== p.receiver ||
      m.dataset !== p.dataset ||
      m.snapshotId !== t.snapshotId ||
      m.keyId !== t.keyId ||
      m.keyEpoch !== t.keyEpoch ||
      m.generation !== 1 ||
      m.graphId !== p.graphId ||
      m.policyEpoch !== t.policyEpoch ||
      m.plainBytes > t.maxPlainBytes ||
      manifestSHA256 === p.prior.baselineManifestSHA256 ||
      !eq(receipt.claims, claims) ||
      !Number.isSafeInteger(issued) ||
      !Number.isSafeInteger(expires) ||
      Number(issued) < p.issuedAt ||
      Number(issued) > now() ||
      Number(expires) <= Number(issued) ||
      Number(expires) - Number(issued) > 900 ||
      !(await crypto.subtle.verify(
        { name: 'ECDSA', hash: 'SHA-256' },
        d.receiptPin,
        physicalDER(receipt.signature),
        enc.encode('wick/snapshot-chunk-receipt/v1\0' + JSON.stringify(receipt.claims))
      ))
    )
      throw deny();
    const expected = await d.detached(e.a, manifestSHA256, receiptSHA256);
    if (
      !expected ||
      !eq(expected, detached) ||
      !hash.test(detached.proofSHA256) ||
      detached.manifestSHA256 !== manifestSHA256 ||
      detached.receiptSHA256 !== receiptSHA256 ||
      detached.validatorNode !== p.validator.nodeId ||
      detached.validatorProofFingerprint !== p.validator.proofFingerprint ||
      detached.validatorRecoveryFingerprint !== p.validator.recoveryFingerprint
    )
      throw deny();
    const remote = parsePhysicalPolicy({
      chain: {
        workspace: p.workspace,
        sender: p.sourceNode,
        receiver: p.sourceNode,
        dataset: 'sqlite-db',
        keyId: t.deltaKeyId,
        keyEpoch: t.deltaKeyEpoch,
        graphId: p.graphId,
        rootReceiptSHA256: receiptSHA256,
        policyEpoch: t.policyEpoch
      },
      baselineManifestSHA256: manifestSHA256,
      baselineKeyId: t.keyId,
      baselineKeyEpoch: t.keyEpoch,
      baselinePolicyEpoch: t.policyEpoch,
      recoveryFingerprint: t.sourceRecoveryFingerprint,
      baselineEnvelopeSHA256: t.envelopeSHA256,
      deltaEnvelopeSHA256: t.deltaEnvelopeSHA256,
      maxCipherBytes: t.maxCipherBytes,
      issuedAt: p.issuedAt,
      expiresAt: e.physicalExpiresAt
    });
    if (remote.expiresAt <= now()) throw deny();
    return { e, remote };
  }
  function local(p: Awaited<ReturnType<typeof physical>>, signature: string) {
    const t = p.e.a.proposal.target;
    return {
      format: 'wick-control-plane-physical-provisioning-v1',
      remote: p.remote,
      remote_signature: signature,
      source: p.e.canonical.policy,
      receipt_public_path: p.e.canonical.trust.receipt_public_path,
      local_wrapped_sha256: t.deltaLocalWrappedSHA256,
      journal_dir: p.e.journalDir,
      max_changed_bytes: t.maxChangedBytes,
      request_interval_millis: t.requestIntervalMillis
    };
  }
  async function verifyProvision(
    raw: unknown,
    pkg: StagedSourcePackage,
    manifest: Manifest,
    receipt: Receipt,
    detached: Detached,
    provisioning: string
  ) {
    const p = await physical(raw, pkg, manifest, receipt, detached),
      b = JSON.parse(provisioning);
    const expected = local(p, b.policy?.remote_signature);
    if (
      JSON.stringify(b) !== provisioning ||
      Object.keys(b).length !== 3 ||
      b.owner_public_der !== (await ownerDER()) ||
      !eq(b.policy, expected) ||
      !(await verifyDER(physicalLocalDomain, expected, b.signature)) ||
      !(await crypto.subtle.verify(
        { name: 'ECDSA', hash: 'SHA-256' },
        d.ownerPin,
        physicalSignature(expected.remote_signature),
        enc.encode(physicalPolicyDomain + JSON.stringify(p.remote))
      )) ||
      !eq(await physical(raw, pkg, manifest, receipt, detached), p)
    )
      throw deny();
    return {
      localProvisionSHA256: await physicalHex(provisioning),
      policy: p.remote,
      signature: expected.remote_signature,
      maxChangedBytes: expected.max_changed_bytes,
      requestIntervalMillis: expected.request_interval_millis
    };
  }
  async function signProvision(
    raw: unknown,
    pkg: StagedSourcePackage,
    manifest: Manifest,
    receipt: Receipt,
    detached: Detached,
    key: CryptoKey
  ) {
    const p = await physical(raw, pkg, manifest, receipt, detached);
    await expectedPin(key);
    const name = 'rebaseline:physical-signature:' + p.e.a.proposal.operationId,
      input = await physicalHex(JSON.stringify({ p, pkg, manifest, receipt, detached }));
    const saved = reserve<string>(name, input);
    if (saved) {
      await verifyProvision(raw, pkg, manifest, receipt, detached, saved.result!);
      return saved.result!;
    }
    const remoteSignature = physicalSignatureText(
      new Uint8Array(
        await crypto.subtle.sign(
          { name: 'ECDSA', hash: 'SHA-256' },
          key,
          enc.encode(physicalPolicyDomain + JSON.stringify(p.remote))
        )
      )
    );
    const body = local(p, remoteSignature);
    const result = JSON.stringify({
      owner_public_der: await ownerDER(),
      policy: body,
      signature: await signDER(key, physicalLocalDomain, body)
    });
    await verifyProvision(raw, pkg, manifest, receipt, detached, result);
    retain(name, input, result);
    return result;
  }
  return { signSource, verifySource, signProvision, verifyProvision };
}
