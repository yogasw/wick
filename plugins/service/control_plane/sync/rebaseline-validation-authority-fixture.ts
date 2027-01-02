// Entire fixture uses generated synthetic keys/ciphertext and test store.
// The Workerd smoke injects the actual scoped RKMS rewrap implementation;
// Node tests exercise identical grant/receipt/proof state machine.
import { XWing } from '@hpke/hybridkem-x-wing';
import { CipherSuite, HkdfSha256, Aes256Gcm } from '@hpke/core';
import { digest, encode } from '../worker/src/auth.ts';
import type { Store } from '../worker/src/types.ts';
import { physicalHex, physicalSignatureText } from './physical-delta-policy.ts';
import {
  rebaselineAudience,
  rebaselineDomain,
  rebaselineProposalSHA256,
  verifyRebaselineApproval
} from './rebaseline-approval.ts';
import { createKeyEnvelopeRegistry } from './key-envelope-registry.ts';
import type { EnvelopeScope } from './key-envelope-registry.ts';
import { STREAM_FORMAT } from './stream-multipart.ts';
import { createRebaselineValidationAuthority } from './rebaseline-validation-authority.ts';
import type { StagedRebaselineEvidence } from './rebaseline-validation-authority.ts';
import {
  signRebaselineValidationPermit,
  rebaselineValidationPermitSHA256,
  rebaselineDetachedDomain,
  rebaselineDetachedAudience,
  rebaselineDetachedValidationSHA256
} from './rebaseline-validation.ts';
import type {
  SignedRebaselineValidationPermit,
  RebaselineDetachedBody
} from './rebaseline-validation.ts';
import {
  signRebaselineActivation,
  verifyRebaselineActivation,
  rebaselineActivationAudience
} from './rebaseline-activation.ts';
import type {
  SignedRebaselineActivation,
  RebaselineActivationBody
} from './rebaseline-activation.ts';
import type { rewrapStagedWorkspaceForValidator } from '../kms/workspace-recovery-rewrap.ts';
const eq = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
const ok = (v: unknown, m: string) => {
  if (v !== true) throw Error(m);
};
const denied = async (fn: () => Promise<unknown>) => {
  let failed = false;
  try {
    await fn();
  } catch {
    failed = true;
  }
  ok(failed, 'expected denial');
};
const deniedWith = async (fn: () => Promise<unknown>, code: string) => {
  let message = '';
  try {
    await fn();
  } catch (e) {
    message = e instanceof Error ? e.message : String(e);
  }
  ok(message === 'rebaseline_denied:signer_' + code, `expected ${code}, got ${message || 'success'}`);
};
const H = (c: string) => c.repeat(64),
  opaque = () => crypto.getRandomValues(new Uint8Array(1300));
const enc = new TextEncoder(),
  domain = 'wick/control-plane/chunk-keyset-wrap/v1\0';
const info = (s: EnvelopeScope) =>
  enc.encode(
    domain +
      'recipient\0' +
      JSON.stringify([
        domain,
        s.workspace,
        s.dataset,
        s.sender,
        s.receiver,
        s.keyId,
        s.keyEpoch,
        s.recoveryFingerprint
      ])
  );
const kem = new XWing(),
  suite = new CipherSuite({ kem, kdf: new HkdfSha256(), aead: new Aes256Gcm() });
function varint(n: number) {
  const a: number[] = [];
  do {
    a.push(n >= 128 ? (n & 127) | 128 : n);
    n >>>= 7;
  } while (n);
  return a;
}
async function seal(scope: EnvelopeScope, pub: Uint8Array, plain: Uint8Array) {
  const key = await kem.deserializePublicKey(pub),
    sealed = await suite.seal({ recipientPublicKey: key, info: info(scope) }, plain);
  const payload = new Uint8Array(sealed.enc.byteLength + sealed.ct.byteLength);
  payload.set(new Uint8Array(sealed.enc));
  payload.set(new Uint8Array(sealed.ct), sealed.enc.byteLength);
  const header = [0x12, ...varint(payload.length)],
    out = new Uint8Array(header.length + payload.length);
  out.set(header);
  out.set(payload, header.length);
  return out;
}
async function open(scope: EnvelopeScope, wire: Uint8Array, key: CryptoKey) {
  let n = 0,
    shift = 0,
    offset = 1,
    b: number;
  do {
    b = wire[offset++];
    n |= (b & 127) << shift;
    shift += 7;
  } while (b & 128);
  ok(wire[0] === 0x12 && offset + n === wire.length, 'fixture malformed Tink framing');
  const payload = wire.slice(offset);
  return new Uint8Array(
    await suite.open(
      { recipientKey: key, info: info(scope), enc: payload.slice(0, kem.encSize) },
      payload.slice(kem.encSize)
    )
  );
}
const sign = async (key: CryptoKey, domain: string, body: unknown) =>
  physicalSignatureText(
    new Uint8Array(
      await crypto.subtle.sign(
        { name: 'ECDSA', hash: 'SHA-256' },
        key,
        enc.encode(domain + JSON.stringify(body))
      )
    )
  );
function der(raw: Uint8Array) {
  const integer = (v: Uint8Array) => {
    let i = 0;
    while (i < v.length - 1 && v[i] === 0) i++;
    const bytes = Array.from(v.slice(i));
    if (bytes[0] & 128) bytes.unshift(0);
    return [2, bytes.length, ...bytes];
  };
  const r = integer(raw.slice(0, 32)),
    s = integer(raw.slice(32));
  return btoa(String.fromCharCode(48, r.length + s.length, ...r, ...s));
}
export async function runRebaselineValidationAuthorityFixture(
  store: Store,
  rewrap?: typeof rewrapStagedWorkspaceForValidator
) {
  const sec = 1700000000,
    workspace = 'fixture',
    sourceNode = 'source',
    validatorNode = 'validator',
    graphId = H('c'),
    operationId = H('e'),
    dataset = 'all',
    localPin = H('b');
  const [owner, signer, validatorProof, sourceProof, receiptSigner] = await Promise.all(
    [0, 1, 2, 3, 4].map(() =>
      crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify'])
    )
  );
  const proofJWK = await crypto.subtle.exportKey('jwk', validatorProof.publicKey),
    proofFingerprint = await digest(
      JSON.stringify({ crv: proofJWK.crv, kty: proofJWK.kty, x: proofJWK.x, y: proofJWK.y })
    );
  const seed = crypto.getRandomValues(new Uint8Array(32)),
    custodian = await kem.generateKeyPairDerand(seed),
    recipient = await kem.generateKeyPairDerand(crypto.getRandomValues(new Uint8Array(32)));
  const publicPin = new Uint8Array(await kem.serializePublicKey(custodian.publicKey)),
    recipientPublic = new Uint8Array(await kem.serializePublicKey(recipient.publicKey));
  const rkms = await physicalHex(publicPin),
    recipientFP = await physicalHex(recipientPublic),
    plain = crypto.getRandomValues(new Uint8Array(96));
  const [oldLocalBytes, oldCustodyBytes, oldDeltaBytes, localBytes, deltaBytes] = Array.from(
    { length: 5 },
    opaque
  );
  const old = {
    purpose: 'snapshot' as const,
    workspace,
    dataset,
    sender: sourceNode,
    receiver: sourceNode,
    keyId: 'old',
    keyEpoch: 1,
    recoveryFingerprint: localPin,
    envelopeSHA256: await physicalHex(oldLocalBytes)
  };
  const oldCustody = {
    ...old,
    purpose: 'workspace-recovery' as const,
    receiver: 'workspace-recovery',
    recoveryFingerprint: rkms,
    envelopeSHA256: await physicalHex(oldCustodyBytes)
  };
  const oldDelta = {
    ...old,
    purpose: 'delta' as const,
    dataset: 'sqlite-db',
    keyId: 'old-delta',
    keyEpoch: 2,
    envelopeSHA256: await physicalHex(oldDeltaBytes)
  };
  const local = {
    ...old,
    keyId: 'rb-data-' + operationId,
    keyEpoch: 3,
    envelopeSHA256: await physicalHex(localBytes)
  };
  const custodyBase = { ...oldCustody, keyId: local.keyId, keyEpoch: 3, envelopeSHA256: H('0') };
  const custodyBytes = await seal(custodyBase, publicPin, plain),
    custody = { ...custodyBase, envelopeSHA256: await physicalHex(custodyBytes) };
  const delta = {
    ...oldDelta,
    keyId: 'rb-delta-' + operationId,
    keyEpoch: 3,
    envelopeSHA256: await physicalHex(deltaBytes)
  };
  const priorRoot = H('d'),
    proposal = {
      version: 1,
      signerAudience: rebaselineAudience,
      operationId,
      workspace,
      sourceNode,
      dataset,
      sender: sourceNode,
      receiver: sourceNode,
      graphId,
      prior: {
        baselineManifestSHA256: H('1'),
        baselineRootReceiptSHA256: priorRoot,
        baselineCurrentReceiptSHA256: H('2'),
        baselinePolicySHA256: H('3'),
        baselineKeyId: old.keyId,
        baselineKeyEpoch: old.keyEpoch,
        baselinePolicyEpoch: 1,
        physicalPolicySHA256: H('4'),
        physicalChain: {
          workspace,
          sender: sourceNode,
          receiver: sourceNode,
          dataset: oldDelta.dataset,
          keyId: oldDelta.keyId,
          keyEpoch: oldDelta.keyEpoch,
          graphId,
          rootReceiptSHA256: priorRoot,
          policyEpoch: 2
        },
        headGeneration: 2,
        headReceiptSHA256: H('5')
      },
      target: {
        snapshotId: 'rb-' + operationId,
        keyId: local.keyId,
        keyEpoch: 3,
        policyEpoch: 3,
        generation: 1,
        envelopeSHA256: local.envelopeSHA256,
        sourceRecoveryFingerprint: localPin,
        workspaceEnvelopeSHA256: custody.envelopeSHA256,
        deltaKeyId: delta.keyId,
        deltaKeyEpoch: delta.keyEpoch,
        deltaEnvelopeSHA256: delta.envelopeSHA256,
        deltaLocalWrappedSHA256: H('6'),
        maxChangedBytes: 4096,
        maxCipherBytes: 8192,
        requestIntervalMillis: 60000,
        maxPlainBytes: 8192,
        maxSpoolQuotaBytes: 16384,
        maxScratchQuotaBytes: 16384
      },
      validator: {
        nodeId: validatorNode,
        proofFingerprint,
        recoveryFingerprint: recipientFP,
        mode: 'detached-r2-restore-v1'
      },
      workspaceRecoveryFingerprint: rkms,
      sourcePinSHA256: H('7'),
      schemaSHA256: H('8'),
      issuedAt: sec,
      expiresAt: sec + 1800
    } as const;
  const witness = {
    proposalSHA256: await rebaselineProposalSHA256(proposal),
    intentDigest: encode(new Uint8Array(32).fill(3)),
    challengeDigest: H('9'),
    nonceDigest: H('a')
  };
  const approval = {
    proposal,
    witness,
    signature: await sign(owner.privateKey, rebaselineDomain, { proposal, witness })
  };
  let current = true,
    staged = false,
    sourceLive = true,
    validatorLive = true,
    clock = sec,
    stageReads = 0,
    rewrapCalls = 0,
    providerReads = 0,
    revokeDuringRead = false,
    failSigner = false,
    changeIdentityDuringRead = false,
    identityChanged = false,
    stageDigestChanged = false;
  const verifyCurrent = async (raw: unknown) => {
    const a = await verifyRebaselineApproval(raw, workspace, owner.publicKey, clock);
    if (!current || !eq(a, approval)) throw Error('fixture candidate changed');
    return a;
  };
  const live = async (w: string, n: string) =>
    w === workspace && (n === sourceNode ? sourceLive : n === validatorNode && validatorLive);
  const registry = createKeyEnvelopeRegistry({
    store,
    workspaceRecoveryFingerprint: rkms,
    now: () => clock * 1000,
    verifyCurrentRebaselineApproval: verifyCurrent,
    live,
    authenticate: async (w, n, proof, credential) =>
      w === workspace && n === sourceNode && proof === credential
  });
  const envelopeIntent = (s: EnvelopeScope, stage = false) =>
    JSON.stringify({
      action: stage ? 'store_rebaseline_key_envelope' : 'store_key_envelope',
      workspace: s.workspace,
      actor_node: sourceNode,
      ...(stage ? { operationId, proposalSHA256: witness.proposalSHA256 } : {}),
      purpose: s.purpose,
      dataset: s.dataset,
      sender: s.sender,
      receiver: s.receiver,
      keyId: s.keyId,
      keyEpoch: s.keyEpoch,
      recoveryFingerprint: s.recoveryFingerprint,
      envelopeSHA256: s.envelopeSHA256
    });
  for (const [s, b] of [
    [old, oldLocalBytes],
    [oldCustody, oldCustodyBytes],
    [oldDelta, oldDeltaBytes]
  ] as const) {
    registry.setPolicy(s, true, 0);
    await registry.publish(s, b, envelopeIntent(s));
  }
  await registry.stageRebaseline(approval);
  await denied(() => registry.readRebaselineWorkspaceCustody(approval, custody));
  for (const [s, b] of [
    [local, localBytes],
    [custody, custodyBytes],
    [delta, deltaBytes]
  ] as const)
    await registry.publishRebaseline(approval, s, b, envelopeIntent(s, true));
  await denied(() => registry.readRebaselineWorkspaceCustody(approval, local));
  await denied(() => registry.readWorkspaceCustody(custody));
  const ciphertext = crypto.getRandomValues(new Uint8Array(4096)),
    chunkDigest = await physicalHex(ciphertext);
  const manifest = {
    format: STREAM_FORMAT,
    workspace,
    sender: sourceNode,
    receiver: sourceNode,
    dataset,
    snapshotId: proposal.target.snapshotId,
    keyId: local.keyId,
    keyEpoch: 3,
    generation: 1,
    plainBytes: 4095,
    cipherBytes: ciphertext.length,
    cipherSHA256: chunkDigest,
    chunkSHA256s: [chunkDigest],
    graphId,
    policyEpoch: 3
  };
  const manifestSHA256 = await physicalHex(JSON.stringify(manifest)),
    claims = [
      'wick-chunk-receipt-v1',
      manifestSHA256,
      workspace,
      dataset,
      sourceNode,
      sourceNode,
      manifest.snapshotId,
      manifest.keyId,
      manifest.keyEpoch,
      1,
      0,
      manifest.plainBytes,
      manifest.cipherBytes,
      manifest.cipherSHA256,
      sec,
      sec + 900
    ];
  const receiptSig = new Uint8Array(
    await crypto.subtle.sign(
      { name: 'ECDSA', hash: 'SHA-256' },
      receiptSigner.privateKey,
      enc.encode('wick/snapshot-chunk-receipt/v1\0' + JSON.stringify(claims))
    )
  );
  const receipt = { claims, signature: der(receiptSig) },
    evidence: StagedRebaselineEvidence = {
      manifest,
      receipt,
      manifestSHA256,
      receiptSHA256: await physicalHex(JSON.stringify(receipt)),
      workspaceScope: custody
    };
  const stageEvidence = async (a: typeof approval) => {
    stageReads++;
    if (
      !staged ||
      !eq(await verifyCurrent(a), approval) ||
      !registry.rebaselineStageFence(a) ||
      !(await crypto.subtle.verify(
        { name: 'ECDSA', hash: 'SHA-256' },
        receiptSigner.publicKey,
        receiptSig,
        enc.encode('wick/snapshot-chunk-receipt/v1\0' + JSON.stringify(claims))
      ))
    )
      throw Error('fixture staged receipt unavailable');
    return stageDigestChanged ? { ...evidence, receiptSHA256: H('a') } : evidence;
  };
  const identity = async (w: string, n: string) =>
    w === workspace && n === validatorNode && validatorLive
      ? {
          nodeId: n,
          recoveryFingerprint: recipientFP,
          proofPublicJWK: identityChanged ? { ...proofJWK, x: 'invalid' } : proofJWK,
          recoveryPublic: encode(recipientPublic),
          live: true as const
        }
      : null;
  const sequences: Record<string, number> = { [sourceNode]: 0, [validatorNode]: 0 };
  const authenticate = async (w: string, n: string, intent: string, credential: unknown) => {
    const c = credential as { sequence: number;
        signature: string };
    if (
      w !== workspace ||
      !c ||
      c.sequence !== (sequences[n] ?? 0) + 1 ||
      typeof c.signature !== 'string'
    )
      return false;
    const sig = Uint8Array.from(
      atob(c.signature.replace(/-/g, '+').replace(/_/g, '/') + '=='),
      (x) => x.charCodeAt(0)
    );
    const key =
      n === validatorNode
        ? validatorProof.publicKey
        : n === sourceNode
          ? sourceProof.publicKey
          : null;
    if (
      !key ||
      !(await crypto.subtle.verify(
        { name: 'ECDSA', hash: 'SHA-256' },
        key,
        sig,
        enc.encode(JSON.stringify([n, c.sequence, intent]))
      ))
    )
      return false;
    sequences[n] = c.sequence;
    return true;
  };
  const credential = async (i: { actor_node: string }) => {
    const n = i.actor_node,
      sequence = (sequences[n] ?? 0) + 1,
      signature = await sign(
        n === validatorNode ? validatorProof.privateKey : sourceProof.privateKey,
        '',
        [n, sequence, JSON.stringify(i)]
      );
    return { sequence, signature };
  };
  let retained: SignedRebaselineActivation | null = null;
  const authority: ReturnType<typeof createRebaselineValidationAuthority> =
    createRebaselineValidationAuthority({
      store,
      workspace,
      graphId,
      now: () => clock,
      verifyCurrentApproval: verifyCurrent,
      readStagedEvidence: stageEvidence,
      stagedValidationFence: async (a, m, r) =>
        staged &&
        !stageDigestChanged &&
        eq(a, approval) &&
        m === evidence.manifestSHA256 &&
        r === evidence.receiptSHA256 &&
        registry.rebaselineStageFence(a),
      readStagedChunk: async (access, index, d) => {
        if (!(await authority.revalidate(access)) || index !== 0 || d !== chunkDigest)
          throw Error('invalid stage lease');
        providerReads++;
        if (revokeDuringRead) validatorLive = false;
        if (changeIdentityDuringRead) identityChanged = true;
        return Uint8Array.from(ciphertext);
      },
      identity,
      live,
      authenticate,
      permitPin: signer.publicKey,
      retainedActivation: async (a) =>
        retained
          ? verifyRebaselineActivation(retained, a, receiptSigner.publicKey, clock, async (r) =>
              eq(r, retained)
            )
          : null,
      rewrapStagedWorkspace: async (a, e) => {
        rewrapCalls++;
        if (rewrap)
          return rewrap(a, e, {
            seed,
            publicPin,
            identity,
            live,
            verifyCurrentApproval: verifyCurrent,
            readStagedEvidence: stageEvidence,
            readStagedCustody: (a, s) => registry.readRebaselineWorkspaceCustody(a, s)
          });
        // Node path synthetic recipient ciphertext, not a claim of KMS execution.
        return seal(
          {
            ...custody,
            purpose: 'snapshot',
            receiver: validatorNode,
            recoveryFingerprint: recipientFP
          },
          recipientPublic,
          plain
        );
      },
      signPermit: async (body, a, e) => {
        const signed = await signRebaselineValidationPermit(
          body,
          a,
          e,
          signer.privateKey,
          clock,
          (b) => authority.preparedGrant(b, a)
        );
        if (failSigner) throw Error('fixture lost signer response');
        return signed;
      }
    });
  const pollIntent = (actor = validatorNode) => ({
    action: 'rebaseline_validation_poll',
    workspace,
    actor_node: actor,
    operationId,
    validatorNode: actor
  });
  await denied(() => authority.prepare(approval));
  ok(rewrapCalls === 0, 'uncommitted stage rewrapped');
  staged = true;
  clock = sec + 901;
  current = false;
  await denied(() => authority.prepare(approval));
  current = true;
  const poll0 = pollIntent();
  ok((await authority.poll(poll0, await credential(poll0))) === null, 'unissued grant polled');
  failSigner = true;
  await denied(() => authority.prepare(approval));
  ok(rewrapCalls === 1, 'prepare rewrap count');
  await denied(async () => authority.poll(poll0, await credential(poll0)));
  failSigner = false;
  const prepared = await authority.prepare(approval);
  ok(
    eq(prepared, { status: 'issued', operationId, proposalSHA256: witness.proposalSHA256 }),
    'source received more than status'
  );
  await authority.prepare(approval);
  ok(rewrapCalls === 1, 'exact retry regenerated recipient envelope');
  const ref = {
    operationId,
    proposalSHA256: witness.proposalSHA256,
    expiresAt: proposal.expiresAt
  };
  ok(
    eq(await authority.assignment(workspace, validatorNode), ref) &&
      (await authority.assignment(workspace, sourceNode)) === null,
    'assignment escaped exact validator'
  );
  const beforeRetries = stageReads;
  for (let i = 0;
    i < 3;
    i++) {
    ok(eq(await authority.prepare(approval), prepared), 'active source retry changed grant');
    ok(
      eq(await authority.assignment(workspace, validatorNode), ref),
      'unacknowledged assignment not retryable'
    );
  }
  ok(await authority.acknowledgeAssignment(approval, ref), 'exact hint ack denied');
  for (let i = 0;
    i < 3;
    i++) {
    ok(
      eq(await authority.prepare(approval), prepared) &&
        (await authority.assignment(workspace, validatorNode)) === null,
      'acknowledged hint pushed twice'
    );
  }
  ok(
    stageReads === beforeRetries && rewrapCalls === 1,
    'active retries replayed owner/provider evidence'
  );
  validatorLive = false;
  await denied(() => authority.prepare(approval));
  validatorLive = true;
  ok(stageReads === beforeRetries, 'revoked retry entered full provider path');
  ok((await authority.activationCandidate(approval)) === null, 'result not yet committed');
  const permit = await authority.poll(poll0, await credential(poll0));
  if (!permit) throw Error('validator permit missing');
  const permitDigest = await rebaselineValidationPermitSHA256(permit);
  const make = (op: string, extra = {}, actor = validatorNode) => ({
    action: 'rebaseline_validation_' + op,
    workspace,
    actor_node: actor,
    operationId,
    permitSHA256: permitDigest,
    manifestSHA256: evidence.manifestSHA256,
    receiptSHA256: evidence.receiptSHA256,
    validatorNode: actor,
    ...extra
  });
  const manifestIntent = make('read_manifest');
  stageDigestChanged = true;
  await denied(async () =>
    authority.readManifest(manifestIntent, await credential(manifestIntent))
  );
  stageDigestChanged = false;
  const reply = await authority.readManifest(manifestIntent, await credential(manifestIntent));
  ok(
    eq(reply, { manifest, receipt, envelopeDigest: permit.body.recipientEnvelopeSHA256 }),
    'wrong staged manifest'
  );
  const sourceRead = make('read_manifest', {}, sourceNode);
  await denied(async () => authority.readManifest(sourceRead, await credential(sourceRead)));
  const envIntent = make('read_envelope', { envelopeSHA256: permit.body.recipientEnvelopeSHA256 });
  const encrypted = await authority.readEnvelope(envIntent, await credential(envIntent));
  const decrypted = await open(
    { ...custody, purpose: 'snapshot', receiver: validatorNode, recoveryFingerprint: recipientFP },
    encrypted,
    recipient.privateKey
  );
  ok(eq(Array.from(decrypted), Array.from(plain)), 'recipient decrypt failed');
  decrypted.fill(0);
  await denied(() =>
    open(
      {
        ...custody,
        purpose: 'snapshot',
        receiver: validatorNode,
        recoveryFingerprint: recipientFP
      },
      encrypted,
      custodian.privateKey
    )
  );
  const chunkIntent = make('read_chunk', { index: 0, chunkSHA256: chunkDigest });
  ok(
    (await physicalHex(await authority.readChunk(chunkIntent, await credential(chunkIntent)))) ===
      chunkDigest,
    'exact staged chunk failed'
  );
  const badChunk = make('read_chunk', { index: 0, chunkSHA256: H('f') });
  await denied(async () => authority.readChunk(badChunk, await credential(badChunk)));
  ok(providerReads === 1, 'foreign chunk entered provider');
  revokeDuringRead = true;
  await denied(async () => authority.readChunk(chunkIntent, await credential(chunkIntent)));
  validatorLive = true;
  revokeDuringRead = false;
  changeIdentityDuringRead = true;
  await denied(async () => authority.readChunk(chunkIntent, await credential(chunkIntent)));
  identityChanged = false;
  changeIdentityDuringRead = false;
  // Bulk: one proof-bound open, then token-keyed range reads scoped to this
  // permit's staged chunks only.
  const sourceBulk = make('open_bulk', {}, sourceNode);
  await denied(async () => authority.openBulk(sourceBulk, await credential(sourceBulk)));
  const openIntent = make('open_bulk');
  const bulk = await authority.openBulk(openIntent, await credential(openIntent));
  ok(/^[A-Za-z0-9_-]{43}$/u.test(bulk.token) && bulk.maxChunks === 8, 'bulk token shape');
  ok(bulk.expiresAt > clock && bulk.expiresAt <= permit.body.expiresAt, 'bulk token outlives permit');
  const range = (o: Record<string, unknown> = {}) =>
    JSON.stringify({ operationId, token: bulk.token, start: 0, count: 1, ...o });
  ok(
    (await physicalHex(await authority.readChunksBulk(range()))) === chunkDigest,
    'bulk range read failed'
  );
  await deniedWith(() => authority.readChunksBulk(range({ token: 'A'.repeat(43) })), 'bulk_token_mismatch');
  await deniedWith(() => authority.readChunksBulk(range({ operationId: H('9') })), 'bulk_no_token');
  await deniedWith(() => authority.readChunksBulk(range({ count: 2 })), 'bulk_range');
  await deniedWith(() => authority.readChunksBulk(range({ start: 1 })), 'bulk_range');
  await deniedWith(() => authority.readChunksBulk(range({ count: 9 })), 'bulk_request_shape');
  await deniedWith(
    () => authority.readChunksBulk(JSON.stringify({ token: bulk.token, operationId, start: 0, count: 1 })),
    'bulk_request_shape'
  );
  await deniedWith(() => authority.readChunksBulk(range({ extra: 1 })), 'bulk_request_shape');
  stageDigestChanged = true;
  await deniedWith(() => authority.readChunksBulk(range()), 'chunk_fence');
  stageDigestChanged = false;
  validatorLive = false;
  await deniedWith(() => authority.readChunksBulk(range()), 'validator_not_live');
  validatorLive = true;
  const bulkClock = clock;
  clock = bulk.expiresAt;
  await deniedWith(() => authority.readChunksBulk(range()), 'bulk_token_expired');
  await deniedWith(() => authority.readChunksBulk(range()), 'bulk_no_token');
  clock = bulkClock;
  const reopened = await authority.openBulk(openIntent, await credential(openIntent));
  ok(reopened.token !== bulk.token, 'bulk token reused');
  await deniedWith(() => authority.readChunksBulk(range()), 'bulk_token_mismatch');
  const reopenedRange = JSON.stringify({ operationId, token: reopened.token, start: 0, count: 1 });
  ok(
    (await physicalHex(await authority.readChunksBulk(reopenedRange))) === chunkDigest,
    'reopened bulk read failed'
  );
  ok(
    (await authority.readDetached(approval, evidence.manifestSHA256, evidence.receiptSHA256)) ===
      null,
    'unsigned validator report activated'
  );
  const verifiedAt = clock;
  const resultBody: RebaselineDetachedBody = {
    version: 1,
    audience: rebaselineDetachedAudience,
    operationId,
    proposalSHA256: witness.proposalSHA256,
    permitSHA256: permitDigest,
    workspace,
    sourceNode,
    validatorNode,
    validatorProofFingerprint: proofFingerprint,
    graphId,
    manifestSHA256: evidence.manifestSHA256,
    receiptSHA256: evidence.receiptSHA256,
    schemaSHA256: proposal.schemaSHA256,
    integrity: 'ok',
    foreignKeys: 'ok',
    scratchCleaned: true,
    liveInstall: false,
    verifiedAt
  };
  const result = {
      body: resultBody,
      signature: await sign(validatorProof.privateKey, rebaselineDetachedDomain, resultBody)
    },
    raw = JSON.stringify(result),
    reportSHA256 = await physicalHex(raw),
    report = make('report', { reportSHA256 });
  const sourceReport = make('report', { reportSHA256 }, sourceNode);
  await denied(async () => authority.report(sourceReport, raw, await credential(sourceReport)));
  const sourceSigned = {
      body: resultBody,
      signature: await sign(sourceProof.privateKey, rebaselineDetachedDomain, resultBody)
    },
    sourceRaw = JSON.stringify(sourceSigned),
    badReport = make('report', { reportSHA256: await physicalHex(sourceRaw) });
  await denied(async () => authority.report(badReport, sourceRaw, await credential(badReport)));
  const first = await authority.report(report, raw, await credential(report)),
    retry = await authority.report(report, raw, await credential(report));
  await deniedWith(() => authority.readChunksBulk(reopenedRange), 'bulk_no_token');
  await deniedWith(
    async () => authority.openBulk(openIntent, await credential(openIntent)),
    'bulk_already_reported'
  );
  ok(
    eq(await authority.completedAssignment(report, first), {
      operationId,
      proposalSHA256: witness.proposalSHA256,
      expiresAt: proposal.expiresAt
    }),
    'completion assignment mismatch'
  );
  ok(
    eq(first, retry) && eq(first, { status: 'accepted', reportSHA256 }),
    'exact report retry changed durable result'
  );
  ok(
    eq(await authority.activationCandidate(approval), {
      manifestSHA256: evidence.manifestSHA256,
      receiptSHA256: evidence.receiptSHA256,
      validatedAt: verifiedAt
    }) && (await authority.assignment(workspace, validatorNode)) === null,
    'durable completion metadata mismatch'
  );
  const evidenceOut = await authority.readDetached(
    approval,
    evidence.manifestSHA256,
    evidence.receiptSHA256
  );
  ok(
    evidenceOut?.proofSHA256 === (await rebaselineDetachedValidationSHA256(result)),
    'exact durable detached result missing'
  );
  const activationBody: RebaselineActivationBody = {
    version: 1,
    audience: rebaselineActivationAudience,
    operationId,
    proposalSHA256: witness.proposalSHA256,
    workspace,
    sourceNode,
    graphId,
    decision: 'commit',
    freezeSHA256: H('7'),
    prior: proposal.prior,
    target: {
      baselineManifestSHA256: evidence.manifestSHA256,
      baselineReceiptSHA256: evidence.receiptSHA256,
      physicalPolicySHA256: H('9'),
      physicalChain: {
        ...proposal.prior.physicalChain,
        keyId: delta.keyId,
        keyEpoch: delta.keyEpoch,
        rootReceiptSHA256: evidence.receiptSHA256,
        policyEpoch: proposal.target.policyEpoch
      },
      detachedProofSHA256: reportSHA256
    },
    decidedAt: verifiedAt
  };
  const activation = await signRebaselineActivation(
    activationBody,
    approval,
    receiptSigner.privateKey,
    clock,
    async (b) => eq(b, activationBody)
  );
  ok(
    (await authority.validationStatus(approval, activation)) === null,
    'signed orphan exposed historical status'
  );
  retained = activation;
  clock = proposal.expiresAt + 1;
  current = false;
  ok(
    eq(await authority.validationStatus(approval, activation), {
      manifestSHA256: evidence.manifestSHA256,
      receiptSHA256: evidence.receiptSHA256,
      validatedAt: verifiedAt
    }),
    'exact historical verified timestamp unavailable'
  );
  ok((await authority.activationCandidate(approval)) === null, 'expired active candidate returned');
  await denied(async () => authority.poll(poll0, await credential(poll0)));
  clock = verifiedAt;
  current = true;
  validatorLive = false;
  ok(
    (await authority.validationStatus(approval, activation)) === null,
    'revoked historical recipient exposed status'
  );
  validatorLive = false;
  ok(
    (await authority.readDetached(approval, evidence.manifestSHA256, evidence.receiptSHA256)) ===
      null,
    'revoked validator evidence accepted'
  );
  await denied(async () => authority.poll(poll0, await credential(poll0)));
  ok(
    (await registry.committed(old)) &&
      (await registry.committed(oldCustody)) &&
      (await registry.committed(oldDelta)),
    'old active lineage overwritten'
  );
  ok(
    !JSON.stringify(store.list('rebaseline:validation:grant:', 32)).includes(encode(plain)),
    'raw synthetic key plaintext persisted'
  );
  seed.fill(0);
  plain.fill(0);
  encrypted.fill(0);
  return { passed: true, actualRewrap: !!rewrap, providerReads };
}
