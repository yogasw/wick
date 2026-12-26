import test from 'node:test';
import assert from 'node:assert/strict';
import {
  canonicalRebaselineProposal,
  rebaselineAudience,
  rebaselineDomain,
  rebaselineProposalSHA256
} from './rebaseline-approval.ts';
import type { SignedRebaselineApproval } from './rebaseline-approval.ts';
import { physicalSignatureText } from './physical-delta-policy.ts';
import {
  rebaselineActivationAudience,
  signRebaselineActivation,
  verifyRebaselineActivation
} from './rebaseline-activation.ts';
import type {
  RebaselineActivationBody,
  SignedRebaselineActivation
} from './rebaseline-activation.ts';
const H = (v: string) => v.repeat(64),
  sec = 1700000000,
  workspace = 'lab',
  sourceNode = 'kilo',
  graphId = H('a'),
  operationId = H('b'),
  enc = new TextEncoder();
async function fixture() {
  const owner = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, [
      'sign',
      'verify'
    ]),
    receiptKey = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, [
      'sign',
      'verify'
    ]);
  const proposal = canonicalRebaselineProposal(
    {
      version: 1,
      signerAudience: rebaselineAudience,
      operationId,
      workspace,
      sourceNode,
      dataset: 'all',
      sender: sourceNode,
      receiver: sourceNode,
      graphId,
      prior: {
        baselineManifestSHA256: H('c'),
        baselineRootReceiptSHA256: H('d'),
        baselineCurrentReceiptSHA256: H('e'),
        baselinePolicySHA256: H('f'),
        baselineKeyId: 'old-snapshot',
        baselineKeyEpoch: 1,
        baselinePolicyEpoch: 1,
        physicalPolicySHA256: H('0'),
        physicalChain: {
          workspace,
          sender: sourceNode,
          receiver: sourceNode,
          dataset: 'sqlite-db',
          keyId: 'old-delta',
          keyEpoch: 2,
          graphId,
          rootReceiptSHA256: H('d'),
          policyEpoch: 2
        },
        headGeneration: 2,
        headReceiptSHA256: H('1')
      },
      target: {
        snapshotId: 'rb-' + operationId,
        keyId: 'rb-data-' + operationId,
        keyEpoch: 3,
        policyEpoch: 3,
        generation: 1,
        envelopeSHA256: H('2'),
        sourceRecoveryFingerprint: H('3'),
        workspaceEnvelopeSHA256: H('4'),
        deltaKeyId: 'rb-delta-' + operationId,
        deltaKeyEpoch: 3,
        deltaEnvelopeSHA256: H('5'),
        deltaLocalWrappedSHA256: H('6'),
        maxChangedBytes: 4 << 20,
        maxCipherBytes: 8 << 20,
        requestIntervalMillis: 4000,
        maxPlainBytes: 256 << 20,
        maxSpoolQuotaBytes: 288 << 20,
        maxScratchQuotaBytes: 320 << 20
      },
      validator: {
        nodeId: 'light-node',
        proofFingerprint: Buffer.alloc(32, 2).toString('base64url'),
        recoveryFingerprint: H('7'),
        mode: 'detached-r2-restore-v1'
      },
      workspaceRecoveryFingerprint: H('8'),
      sourcePinSHA256: H('9'),
      schemaSHA256: H('a'),
      issuedAt: sec,
      expiresAt: sec + 3600
    },
    workspace,
    sec
  );
  const witness = {
    proposalSHA256: await rebaselineProposalSHA256(proposal),
    intentDigest: Buffer.alloc(32, 3).toString('base64url'),
    challengeDigest: H('b'),
    nonceDigest: H('c')
  };
  const approval: SignedRebaselineApproval = {
    proposal,
    witness,
    signature: physicalSignatureText(
      new Uint8Array(
        await crypto.subtle.sign(
          { name: 'ECDSA', hash: 'SHA-256' },
          owner.privateKey,
          enc.encode(rebaselineDomain + JSON.stringify({ proposal, witness }))
        )
      )
    )
  };
  const body: RebaselineActivationBody = {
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
      baselineManifestSHA256: H('8'),
      baselineReceiptSHA256: H('9'),
      physicalPolicySHA256: H('a'),
      physicalChain: {
        workspace,
        sender: sourceNode,
        receiver: sourceNode,
        dataset: 'sqlite-db',
        keyId: proposal.target.deltaKeyId,
        keyEpoch: 3,
        graphId,
        rootReceiptSHA256: H('9'),
        policyEpoch: 3
      },
      detachedProofSHA256: H('b')
    },
    decidedAt: sec + 10
  };
  return { approval, owner, receiptKey, body };
}
test('activation receipt requires independent signature and exact durable CAS membership; expiry does not authorize a new commit',
  async () => {
  const f = await fixture();
  let durable: SignedRebaselineActivation | null = null;
  const prepared = async (b: RebaselineActivationBody) =>
      JSON.stringify(b) === JSON.stringify(f.body),
    exists = async (r: SignedRebaselineActivation) => JSON.stringify(r) === JSON.stringify(durable);
  const signed = await signRebaselineActivation(
    f.body,
    f.approval,
    f.receiptKey.privateKey,
    sec + 10,
    prepared
  );
  await assert.rejects(
    verifyRebaselineActivation(signed, f.approval, f.receiptKey.publicKey, sec + 10, exists),
    'uncommitted signed orphan must not activate'
  );
  durable = signed;
  assert.deepEqual(
    await verifyRebaselineActivation(
      signed,
      f.approval,
      f.receiptKey.publicKey,
      sec + 4000,
      exists
    ),
    signed
  );
  await assert.rejects(
    verifyRebaselineActivation(signed, f.approval, f.owner.publicKey, sec + 4000, exists)
  );
  await assert.rejects(
    verifyRebaselineActivation(
      { ...signed, body: { ...signed.body, freezeSHA256: H('f') } },
      f.approval,
      f.receiptKey.publicKey,
      sec + 4000,
      exists
    )
  );
  await assert.rejects(
    signRebaselineActivation(
      { ...f.body, decidedAt: sec + 3600 },
      f.approval,
      f.receiptKey.privateKey,
      sec + 3600,
      async () => true
    )
  );
  await assert.rejects(
    signRebaselineActivation(
      {
        ...f.body,
        target: {
          ...f.body.target,
          physicalChain: { ...f.body.target!.physicalChain, keyId: 'old-delta' }
        }
      },
      f.approval,
      f.receiptKey.privateKey,
      sec + 10,
      async () => true
    )
  );
  await assert.rejects(
    signRebaselineActivation(
      {
        ...f.body,
        target: {
          ...f.body.target,
          baselineManifestSHA256: f.approval.proposal.prior.baselineManifestSHA256
        }
      },
      f.approval,
      f.receiptKey.privateKey,
      sec + 10,
      async () => true
    )
  );
});
test('abort can release only a separately recorded exact no-CAS decision, including after owner expiry', async () => {
  const f = await fixture(),
    body: RebaselineActivationBody = {
      ...f.body,
      decision: 'abort',
      target: null,
      decidedAt: sec + 4000
    };
  let prepared = true,
    settled = false;
  const signed = await signRebaselineActivation(
    body,
    f.approval,
    f.receiptKey.privateKey,
    sec + 4000,
    async () => prepared
  );
  await assert.rejects(
    verifyRebaselineActivation(
      signed,
      f.approval,
      f.receiptKey.publicKey,
      sec + 4000,
      async () => settled
    )
  );
  settled = true;
  assert.deepEqual(
    await verifyRebaselineActivation(
      signed,
      f.approval,
      f.receiptKey.publicKey,
      sec + 4001,
      async () => settled
    ),
    signed
  );
  prepared = false;
  await assert.rejects(
    signRebaselineActivation(
      body,
      f.approval,
      f.receiptKey.privateKey,
      sec + 4000,
      async () => prepared
    )
  );
  await assert.rejects(
    signRebaselineActivation(
      { ...body, target: f.body.target },
      f.approval,
      f.receiptKey.privateKey,
      sec + 4000,
      async () => true
    )
  );
});
