// Synthetic fixture shared by Node and local Workerd; no deployed entrypoint,
// keys or provider credentials. The bucket implements conditional writes and
// exact stream readback, including injected provider races/corruption.
import type { Store } from '../worker/src/types.ts';
import { createKeyEnvelopeRegistry, envelopeReplicaRef } from './key-envelope-registry.ts';
import type { EnvelopeScope } from './key-envelope-registry.ts';
import {
  createPrivateEnvelopeReplica,
  createRebaselineEnvelopeReplica
} from './key-envelope-storage.ts';
import {
  rebaselineAudience,
  rebaselineDomain,
  rebaselineProposalSHA256,
  verifyRebaselineApproval
} from './rebaseline-approval.ts';
import { physicalSignatureText } from './physical-delta-policy.ts';
import {
  rebaselineActivationAudience,
  signRebaselineActivation,
  verifyRebaselineActivation
} from './rebaseline-activation.ts';
import type { SignedRebaselineActivation } from './rebaseline-activation.ts';
import type { JoinRestoreIntent } from './join-restore-intent.ts';

const sha = async (b: Uint8Array) =>
  Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256', b)), (x) =>
    x.toString(16).padStart(2, '0')
  ).join('');
const expect = (v: unknown, message: string) => {
  if (v !== true) throw Error(message);
};
const reject = async (fn: () => Promise<unknown>) => {
  let denied = false;
  try {
    await fn();
  } catch {
    denied = true;
  }
  expect(denied, 'expected denial');
};
const eq = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
type ObjectRow = { bytes: Uint8Array;
    size: number;
    customMetadata: Record<string, string> };
function syntheticBucket() {
  const objects = new Map<string, ObjectRow>();
  let reads = 0,
    writes = 0,
    afterPut: (() => void) | undefined,
    afterGet: (() => void) | undefined;
  const bucket = {
    async put(key: string, bytes: Uint8Array, options: R2PutOptions) {
      writes++;
      const conditional = options.onlyIf as Headers;
      expect(
        conditional instanceof Headers && conditional.get('If-None-Match') === '*',
        'no immutable condition'
      );
      const digest = await sha(bytes);
      expect(
        options.sha256 === digest &&
          options.customMetadata?.digest === digest &&
          options.customMetadata.format === 'wick-key-envelope-v1' &&
          (options.httpMetadata as R2HTTPMetadata).contentType === 'application/octet-stream',
        'invalid exact write metadata'
      );
      if (objects.has(key)) {
        afterPut?.();
        return null;
      }
      objects.set(key, {
        bytes: Uint8Array.from(bytes),
        size: bytes.length,
        customMetadata: { ...options.customMetadata }
      });
      afterPut?.();
      return { key };
    },
    async get(key: string) {
      reads++;
      const row = objects.get(key);
      afterGet?.();
      if (!row) return null;
      return {
        key,
        size: row.size,
        customMetadata: { ...row.customMetadata },
        body: new ReadableStream({
          start(c) {
            c.enqueue(Uint8Array.from(row.bytes));
            c.close();
          }
        })
      };
    }
  } as unknown as Pick<R2Bucket, 'get' | 'put'>;
  return {
    bucket,
    objects,
    calls: () => reads + writes,
    writes: () => writes,
    afterPut: (hook: (() => void) | undefined) => {
      afterPut = hook;
    },
    afterGet: (hook: (() => void) | undefined) => {
      afterGet = hook;
    }
  };
}

export async function runRebaselineEnvelopeReplicaFixture(
  store: Store,
  settle?: 'commit' | 'abort' | 'revoke'
) {
  const H = (n: string) => n.repeat(64),
    opaque = () => crypto.getRandomValues(new Uint8Array(1300));
  const [oldLocalBytes, oldCustodyBytes, oldDeltaBytes, localBytes, custodyBytes, deltaBytes] =
    Array.from({ length: 6 }, opaque);
  const workspace = 'fixture',
    node = 'source',
    dataset = 'all',
    rkms = H('a'),
    localPin = H('b'),
    graphId = H('c'),
    root = H('d'),
    operationId = H('e'),
    sec = 1700000000;
  const old = {
    purpose: 'snapshot' as const,
    workspace,
    dataset,
    sender: node,
    receiver: node,
    keyId: 'old',
    keyEpoch: 1,
    recoveryFingerprint: localPin,
    envelopeSHA256: await sha(oldLocalBytes)
  };
  const oldCustody = {
    ...old,
    purpose: 'workspace-recovery' as const,
    receiver: 'workspace-recovery',
    recoveryFingerprint: rkms,
    envelopeSHA256: await sha(oldCustodyBytes)
  };
  const oldDelta = {
    ...old,
    purpose: 'delta' as const,
    dataset: 'sqlite-db',
    keyId: 'old-delta',
    keyEpoch: 2,
    envelopeSHA256: await sha(oldDeltaBytes)
  };
  const local = {
    ...old,
    keyId: 'rb-data-' + operationId,
    keyEpoch: 3,
    envelopeSHA256: await sha(localBytes)
  };
  const custody = {
    ...oldCustody,
    keyId: local.keyId,
    keyEpoch: 3,
    envelopeSHA256: await sha(custodyBytes)
  };
  const delta = {
    ...oldDelta,
    keyId: 'rb-delta-' + operationId,
    keyEpoch: 3,
    envelopeSHA256: await sha(deltaBytes)
  };
  const proposal = {
    version: 1,
    signerAudience: rebaselineAudience,
    operationId,
    workspace,
    sourceNode: node,
    dataset,
    sender: node,
    receiver: node,
    graphId,
    prior: {
      baselineManifestSHA256: H('1'),
      baselineRootReceiptSHA256: root,
      baselineCurrentReceiptSHA256: H('2'),
      baselinePolicySHA256: H('3'),
      baselineKeyId: old.keyId,
      baselineKeyEpoch: old.keyEpoch,
      baselinePolicyEpoch: 1,
      physicalPolicySHA256: H('4'),
      physicalChain: {
        workspace,
        sender: node,
        receiver: node,
        dataset: oldDelta.dataset,
        keyId: oldDelta.keyId,
        keyEpoch: oldDelta.keyEpoch,
        graphId,
        rootReceiptSHA256: root,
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
      deltaLocalWrappedSHA256: H('a'),
      maxChangedBytes: 1024,
      maxCipherBytes: 2048,
      requestIntervalMillis: 60000,
      maxPlainBytes: 1024,
      maxSpoolQuotaBytes: 2048,
      maxScratchQuotaBytes: 2048
    },
    validator: {
      nodeId: 'recipient',
      proofFingerprint: 'A'.repeat(43),
      recoveryFingerprint: H('f'),
      mode: 'detached-r2-restore-v1'
    },
    workspaceRecoveryFingerprint: rkms,
    sourcePinSHA256: H('6'),
    schemaSHA256: H('7'),
    issuedAt: sec,
    expiresAt: sec + 600
  } as const;
  const witness = {
    proposalSHA256: await rebaselineProposalSHA256(proposal),
    intentDigest: btoa(String.fromCharCode(...new Uint8Array(32).fill(4)))
      .replace(/\+/g, '-')
      .replace(/\//g, '_')
      .replace(/=+$/u, ''),
    challengeDigest: H('8'),
    nonceDigest: H('9')
  };
  const signer = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, false, [
    'sign',
    'verify'
  ]);
  const signature = physicalSignatureText(
    new Uint8Array(
      await crypto.subtle.sign(
        { name: 'ECDSA', hash: 'SHA-256' },
        signer.privateKey,
        new TextEncoder().encode(rebaselineDomain + JSON.stringify({ proposal, witness }))
      )
    )
  );
  const approval = { proposal, witness, signature };
  let current = true,
    live = true,
    recipientLive = true,
    clock = sec,
    durable: SignedRebaselineActivation | undefined;
  const receiptSigner = await crypto.subtle.generateKey(
    { name: 'ECDSA', namedCurve: 'P-256' },
    false,
    ['sign', 'verify']
  );
  const reg: ReturnType<typeof createKeyEnvelopeRegistry> = createKeyEnvelopeRegistry({
    store,
    verifyRebaselineReplica: (a, s): Promise<boolean> => staged.verify(a, s),
    verifyRebaselineActivation: (r, a) =>
      verifyRebaselineActivation(r, a, receiptSigner.publicKey, clock, async (r) => eq(durable, r)),
    workspaceRecoveryFingerprint: rkms,
    now: () => clock * 1000,
    live: async (w, n) =>
      w === workspace && (n === node ? live : n === 'recipient' && recipientLive),
    authenticate: async (w, n, intent, cred) => w === workspace && n === node && intent === cred,
    verifyCurrentRebaselineApproval: async (raw) => {
      const a = await verifyRebaselineApproval(raw, workspace, signer.publicKey, clock);
      if (!current || a.witness.proposalSHA256 !== witness.proposalSHA256)
        throw Error('fixture candidate changed');
      return a;
    }
  });
  const proof = (action: string, s: EnvelopeScope) =>
    JSON.stringify({
      action,
      workspace: s.workspace,
      actor_node: s.sender,
      purpose: s.purpose,
      dataset: s.dataset,
      sender: s.sender,
      receiver: s.receiver,
      keyId: s.keyId,
      keyEpoch: s.keyEpoch,
      recoveryFingerprint: s.recoveryFingerprint,
      envelopeSHA256: s.envelopeSHA256
    });
  const stageProof = (s: EnvelopeScope) =>
    JSON.stringify({
      action: 'store_rebaseline_key_envelope',
      workspace: s.workspace,
      actor_node: s.sender,
      operationId,
      proposalSHA256: witness.proposalSHA256,
      purpose: s.purpose,
      dataset: s.dataset,
      sender: s.sender,
      receiver: s.receiver,
      keyId: s.keyId,
      keyEpoch: s.keyEpoch,
      recoveryFingerprint: s.recoveryFingerprint,
      envelopeSHA256: s.envelopeSHA256
    });
  const provider = syntheticBucket(),
    legacy = createPrivateEnvelopeReplica(
      provider.bucket,
      (s) => reg.committed(s),
      (s) => reg.mirrorWritable(s)
    ),
    staged = createRebaselineEnvelopeReplica(provider.bucket, (a, s) =>
      reg.rebaselineCommitted(a, s)
    );
  for (const [scope, bytes] of [
    [old, oldLocalBytes],
    [oldCustody, oldCustodyBytes],
    [oldDelta, oldDeltaBytes]
  ] as const) {
    reg.setPolicy(scope, true, 0);
    await reg.publish(scope, bytes, proof('store_key_envelope', scope));
    expect((await legacy.mirror(scope, bytes)).verified, 'legacy mirror failed');
  }
  await reg.stageRebaseline(approval);
  await reject(() => reg.freezeRebaseline(approval));
  let before = provider.calls();
  await reject(() => staged.mirror(approval, local, localBytes));
  expect(provider.calls() === before, 'uncommitted stage touched provider');
  await reg.publishRebaseline(approval, local, localBytes, stageProof(local));
  await reject(() =>
    staged.mirror({ ...approval, signature: signature.slice(1) }, local, localBytes)
  );
  await reject(() => legacy.mirror(local, localBytes));
  await reject(() => staged.mirror(approval, { ...local, keyId: 'foreign' }, localBytes));
  await reject(() => staged.mirror(approval, local, new Uint8Array(localBytes.length)));
  expect(provider.calls() === before, 'wrong scope/digest/approval touched provider');
  expect((await staged.mirror(approval, local, localBytes)).verified, 'staged local mirror failed');
  expect(await staged.verify(approval, local), 'staged local verify failed');
  expect(
    (await staged.mirror(approval, local, localBytes)).verified,
    'staged idempotent retry failed'
  );
  const localRef = await envelopeReplicaRef(local),
    oldRef = await envelopeReplicaRef(old);
  expect(localRef !== oldRef && provider.objects.size === 4, 'lineage collision');
  const stagedRow = provider.objects.get(localRef)!;
  const original = Uint8Array.from(stagedRow.bytes);
  stagedRow.bytes[0] ^= 1;
  await reject(() => staged.verify(approval, local));
  stagedRow.bytes = original;
  stagedRow.customMetadata.digest = H('f');
  await reject(() => staged.verify(approval, local));
  stagedRow.customMetadata.digest = local.envelopeSHA256;
  stagedRow.size++;
  await reject(() => staged.verify(approval, local));
  stagedRow.size--;
  await reg.publishRebaseline(approval, custody, custodyBytes, stageProof(custody));
  expect(!reg.rebaselineStageFence(approval), 'missing staged delta passed fence');
  await reg.publishRebaseline(approval, delta, deltaBytes, stageProof(delta));
  expect((await staged.mirror(approval, delta, deltaBytes)).verified, 'staged delta mirror failed');
  expect(reg.rebaselineStageFence(approval), 'local committed fence missing');
  const custodyRef = await envelopeReplicaRef(custody);
  // A provider write can succeed while current authority is lost. It must
  // not report verified, overwrite anything, or turn that orphan into approval.
  provider.afterPut(() => {
    current = false;
  });
  await reject(() => staged.mirror(approval, custody, custodyBytes));
  provider.afterPut(undefined);
  expect(provider.objects.has(custodyRef), 'fixture did not leave harmless ciphertext');
  await reject(() => staged.verify(approval, custody));
  current = true;
  expect(await staged.verify(approval, custody), 'exact readback after current evidence failed');
  const freeze = await reg.freezeRebaseline(approval);
  expect(
    freeze.created && reg.rebaselineActivationFence(approval, freeze.freezeSHA256),
    'exact frozen fence missing'
  );
  expect(!reg.rebaselineActivationFence(approval, H('f')), 'forged freeze digest passed');
  expect(
    eq({ ...(await reg.freezeRebaseline(approval)), created: true }, freeze),
    'freeze retry changed digest'
  );
  await reject(() => reg.publish(old, oldLocalBytes, proof('store_key_envelope', old)));
  await reject(async () => reg.setPolicy({ ...old, keyEpoch: 8, envelopeSHA256: H('f') }, true, 1));
  expect(
    eq(await reg.read(old, proof('read_key_envelope', old)), oldLocalBytes),
    'freeze interrupted old read'
  );
  expect(await legacy.verify(oldCustody), 'freeze interrupted old custody verification');
  const writesBeforeFrozen = provider.writes();
  expect((await legacy.mirror(old, oldLocalBytes)).verified, 'frozen exact old readback failed');
  expect(provider.writes() === writesBeforeFrozen, 'frozen retry attempted old PUT');
  const oldObject = provider.objects.get(oldRef)!;
  provider.objects.delete(oldRef); // synthetic external missing object
  await reject(() => legacy.mirror(old, oldLocalBytes));
  expect(provider.writes() === writesBeforeFrozen, 'missing frozen old scope recreated');
  provider.objects.set(oldRef, oldObject);
  if (settle) {
    const body = {
      version: 1,
      audience: rebaselineActivationAudience,
      operationId,
      proposalSHA256: witness.proposalSHA256,
      workspace,
      sourceNode: node,
      graphId,
      decision: settle === 'abort' ? 'abort' : 'commit',
      freezeSHA256: freeze.freezeSHA256,
      prior: proposal.prior,
      target:
        settle !== 'abort'
          ? {
              baselineManifestSHA256: H('a'),
              baselineReceiptSHA256: H('b'),
              physicalPolicySHA256: H('c'),
              physicalChain: {
                workspace,
                sender: node,
                receiver: node,
                dataset: 'sqlite-db',
                keyId: delta.keyId,
                keyEpoch: delta.keyEpoch,
                graphId,
                rootReceiptSHA256: H('b'),
                policyEpoch: proposal.target.policyEpoch
              },
              detachedProofSHA256: H('e')
            }
          : null,
      decidedAt: settle !== 'abort' ? sec : sec + 601
    } as const;
    clock = body.decidedAt;
    const receipt = await signRebaselineActivation(
      body,
      approval,
      receiptSigner.privateKey,
      clock,
      async () => true
    );
    await reject(() => reg.settleRebaseline(approval, receipt)); // signed orphan, no durable membership
    durable = receipt;
    current = false;
    clock = sec + 602; // both exact abort and previously committed CAS are retryable after the owner window
    await reject(() =>
      reg.settleRebaseline(approval, { ...receipt, body: { ...body, freezeSHA256: H('f') } })
    );
    if (settle === 'abort') {
      reg.setPolicy(oldDelta, false, 1);
      expect(
        !reg.rebaselineActivationFence(approval, freeze.freezeSHA256) &&
          reg.rebaselineFreezeRecorded(approval, freeze.freezeSHA256),
        'expired revoked freeze not available for exact abort'
      );
      expect(!reg.rebaselineFreezeRecorded(approval, H('f')), 'incorrect abort freeze admitted');
      expect(
        eq(await reg.settleRebaseline(approval, receipt), { decision: 'abort', created: true }),
        'verified abort failed'
      );
      expect(
        eq(await reg.settleRebaseline(approval, receipt), { decision: 'abort', created: false }),
        'exact abort retry failed'
      );
      expect(
        !reg.rebaselineFreezeRecorded(approval, freeze.freezeSHA256),
        'settled abort still frozen'
      );
      expect(
        (await reg.publish(old, oldLocalBytes, proof('store_key_envelope', old))).stored,
        'abort did not release prior exact freeze'
      );
      await reject(() =>
        reg.publish(oldDelta, oldDeltaBytes, proof('store_key_envelope', oldDelta))
      );
      await reject(() => reg.committed(local));
      await reject(() => reg.stageRebaseline(approval));
      return { passed: true, objects: provider.objects.size };
    }
    live = false;
    await reject(() => reg.settleRebaseline(approval, receipt));
    live = true;
    recipientLive = false;
    await reject(() => reg.settleRebaseline(approval, receipt));
    recipientLive = true;
    const i: JoinRestoreIntent = {
      kind: 'r2-existing-baseline',
      workspace,
      graphId,
      ticketHash: 'a'.repeat(43),
      sourceNode: node,
      recipientNode: 'recipient',
      sourceRecoveryFingerprint: localPin,
      recipientFingerprint: 'b'.repeat(43),
      recipientRecoveryFingerprint: H('f'),
      dataset,
      manifestDigest: proposal.prior.baselineManifestSHA256,
      receiptDigest: proposal.prior.baselineCurrentReceiptSHA256,
      generation: 1,
      keyEpoch: old.keyEpoch,
      policyEpoch: proposal.prior.baselinePolicyEpoch,
      expiresAt: clock * 1000 + 60000,
      workspaceRecoveryFingerprint: rkms,
      workspaceRecoveryEnvelopeSHA256: oldCustody.envelopeSHA256,
      workspaceRecoveryKeyId: oldCustody.keyId
    };
    expect(
      !(await reg.archivedEnvelopeEvidence(i, old)),
      'unsettled old evidence admitted without commit receipt'
    );
    durable = undefined;
    expect(
      !(await reg.archivedEnvelopeEvidence(i, old, receipt)),
      'signed orphan receipt admitted pending old evidence'
    );
    durable = receipt;
    expect(
      await reg.archivedEnvelopeEvidence(i, old, receipt),
      'exact committed pending-envelope old permit unavailable'
    );
    expect(
      !(await reg.rebaselineSettlementVerified(approval, receipt)),
      'pending envelope settlement falsely verified'
    );
    expect(
      !(await reg.archivedEnvelopeEvidence({ ...i, receiptDigest: H('f') }, old, receipt)),
      'foreign pending old permit admitted'
    );
    expect(
      !(await reg.archivedEnvelopeEvidence(i, old, {
        ...receipt,
        signature: receipt.signature.slice(1)
      })),
      'tampered pending commit receipt admitted'
    );
    expect(
      eq(await reg.readWorkspaceCustodyForRestore(oldCustody, i), oldCustodyBytes),
      'old custody read blocked during pending settle'
    );
    await reject(() => reg.publish(old, oldLocalBytes, proof('store_key_envelope', old)));
    if (settle === 'revoke') {
      reg.setPolicy(oldDelta, false, 1);
      expect(
        !(await reg.archivedEnvelopeEvidence(i, old, receipt)),
        'revoked pending old evidence remained readable'
      );
      await reject(() => reg.settleRebaseline(approval, receipt));
      await reject(() => reg.committed(local));
      await reject(() => reg.publish(old, oldLocalBytes, proof('store_key_envelope', old)));
      return { passed: true, objects: provider.objects.size };
    }
    const concurrent = await Promise.all([
      reg.settleRebaseline(approval, receipt),
      reg.settleRebaseline(approval, receipt)
    ]);
    expect(
      concurrent.every((r) => r.decision === 'commit') &&
        concurrent.filter((r) => r.created).length === 1,
      'verified exact CAS retry did not finalize once'
    );
    expect(
      eq(await reg.settleRebaseline(approval, receipt), { decision: 'commit', created: false }),
      'exact finalized retry failed'
    );
    expect(
      await reg.rebaselineSettlementVerified(approval, receipt),
      'exact finalized settlement missing readback'
    );
    expect(
      !(await reg.rebaselineSettlementVerified(approval, { ...receipt, signature: 'tampered' })),
      'altered settlement receipt accepted'
    );
    for (const scope of [local, custody, delta])
      expect(await reg.committed(scope), 'new active scope missing');
    expect(
      (await legacy.verify(local)) &&
        (await legacy.verify(custody)) &&
        (await legacy.verify(delta)),
      'new active R2 replicas missing'
    );
    for (const scope of [old, oldCustody, oldDelta]) await reject(() => reg.committed(scope));
    await reject(() => reg.read(old, proof('read_key_envelope', old)));
    await reject(() => reg.readWorkspaceCustody(oldCustody));
    await reject(() => reg.publish(old, oldLocalBytes, proof('store_key_envelope', old)));
    expect(
      eq(await reg.readWorkspaceCustodyForRestore(oldCustody, i), oldCustodyBytes),
      'exact approved historical custody lost'
    );
    expect(await reg.archivedEnvelopeEvidence(i, old), 'exact old metadata evidence missing');
    expect(
      await reg.archivedEnvelopeEvidence(i, old, receipt),
      'exact settled old metadata receipt mismatch'
    );
    expect(
      !(await reg.archivedEnvelopeEvidence(i, old, { ...receipt, signature: 'tampered' })),
      'wrong settled receipt accepted'
    );
    expect(
      !(await reg.archivedEnvelopeEvidence({ ...i, manifestDigest: H('f') }, old)),
      'foreign old manifest evidence'
    );
    expect(
      !(await reg.archivedEnvelopeEvidence(i, local)),
      'active target mistaken for old archive evidence'
    );
    const {
      workspaceRecoveryKeyId,
      workspaceRecoveryFingerprint,
      workspaceRecoveryEnvelopeSHA256,
      ...sourceOnly
    } = i;
    expect(
      await reg.archivedEnvelopeEvidence(sourceOnly, old),
      'independently approved source-only old metadata lost'
    );
    await reject(() =>
      reg.readWorkspaceCustodyForRestore(oldCustody, { ...i, manifestDigest: H('f') })
    );
    await reject(() =>
      reg.readWorkspaceCustodyForRestore(oldCustody, { ...i, receiptDigest: H('f') })
    );
    await reject(() => reg.readWorkspaceCustodyForRestore(oldCustody, { ...i, generation: 2 }));
    await reject(() =>
      reg.readWorkspaceCustodyForRestore(oldCustody, { ...i, expiresAt: clock * 1000 })
    );
    recipientLive = false;
    await reject(() => reg.readWorkspaceCustodyForRestore(oldCustody, i));
    recipientLive = true;
    // New data-key-only disable does not revoke independently approved old custody.
    reg.setPolicy(delta, false, 2);
    expect(
      !(await reg.rebaselineSettlementVerified(approval, receipt)),
      'revoked active envelope falsely verified'
    );
    expect(
      eq(await reg.readWorkspaceCustodyForRestore(oldCustody, i), oldCustodyBytes),
      'unrelated data-key revocation erased historical approval'
    );
    await reject(() => reg.settleRebaseline(approval, receipt));
    reg.setPolicy(oldCustody, false, 1);
    expect(
      !(await reg.archivedEnvelopeEvidence(i, old)),
      'revoked archive metadata remained available'
    );
    await reject(() => reg.readWorkspaceCustodyForRestore(oldCustody, i));
    await reject(async () => reg.setPolicy(oldCustody, true, 2));
    return { passed: true, objects: provider.objects.size };
  }
  // Policy revocation while a provider read is in flight invalidates postcheck.
  provider.afterGet(() => reg.setPolicy(oldDelta, false, 1));
  await reject(() => staged.verify(approval, custody));
  provider.afterGet(undefined);
  expect(!reg.rebaselineStageFence(approval), 'revoked delta passed local fence');
  expect(
    !reg.rebaselineActivationFence(approval, freeze.freezeSHA256),
    'revoked delta passed frozen fence'
  );
  before = provider.calls();
  await reject(() => staged.mirror(approval, custody, custodyBytes));
  expect(provider.calls() === before, 'revoked stage touched provider');
  expect(
    (await legacy.verify(old)) && (await legacy.verify(oldCustody)),
    'historical Join mirror lost'
  );
  expect(
    eq(await reg.read(old, proof('read_key_envelope', old)), oldLocalBytes),
    'historical Join read changed'
  );
  live = false;
  await reject(() => staged.verify(approval, local));
  return { passed: true, objects: provider.objects.size };
}
