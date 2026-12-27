import test from 'node:test';
import assert from 'node:assert/strict';
import { digest } from '../worker/src/auth.ts';
import { physicalSignatureText } from './physical-delta-policy.ts';
import { rebaselineAudience, rebaselineProposalSHA256 } from './rebaseline-approval.ts';
import {
  rebaselineValidationAudience,
  rebaselineDetachedAudience,
  rebaselineDetachedDomain,
  signRebaselineValidationPermit,
  verifyRebaselineValidationPermit,
  rebaselineValidationPermitSHA256,
  verifyRebaselineDetachedReport,
  verifyDetachedValidation
} from './rebaseline-validation.ts';
import type {
  SignedRebaselineValidationPermit,
  RebaselineDetachedBody
} from './rebaseline-validation.ts';
test('detached validator grants require distinct enrolled identity, independent signature and durable staged membership', async () => {
  const [permitSigner, validator, source] = await Promise.all(
    [0, 1, 2].map(() =>
      crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify'])
    )
  );
  const pub = await crypto.subtle.exportKey('jwk', validator.publicKey),
    proofFingerprint = await digest(
      JSON.stringify({ crv: pub.crv, kty: pub.kty, x: pub.x, y: pub.y })
    );
  const H = (n: string) => n.repeat(64),
    now = 1700000000,
    workspace = 'lab',
    sourceNode = 'source',
    graphId = H('c'),
    operationId = H('e'),
    root = H('d');
  const proposal = {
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
      baselineManifestSHA256: H('1'),
      baselineRootReceiptSHA256: root,
      baselineCurrentReceiptSHA256: H('2'),
      baselinePolicySHA256: H('3'),
      baselineKeyId: 'old',
      baselineKeyEpoch: 1,
      baselinePolicyEpoch: 1,
      physicalPolicySHA256: H('4'),
      physicalChain: {
        workspace,
        sender: sourceNode,
        receiver: sourceNode,
        dataset: 'sqlite-db',
        keyId: 'old-delta',
        keyEpoch: 2,
        graphId,
        rootReceiptSHA256: root,
        policyEpoch: 2
      },
      headGeneration: 2,
      headReceiptSHA256: H('5')
    },
    target: {
      snapshotId: 'rb-' + operationId,
      keyId: 'rb-data-' + operationId,
      keyEpoch: 3,
      policyEpoch: 3,
      generation: 1,
      envelopeSHA256: H('6'),
      sourceRecoveryFingerprint: H('b'),
      workspaceEnvelopeSHA256: H('7'),
      deltaKeyId: 'rb-delta-' + operationId,
      deltaKeyEpoch: 3,
      deltaEnvelopeSHA256: H('8'),
      deltaLocalWrappedSHA256: H('9'),
      maxChangedBytes: 1024,
      maxCipherBytes: 2048,
      requestIntervalMillis: 60000,
      maxPlainBytes: 1024,
      maxSpoolQuotaBytes: 2048,
      maxScratchQuotaBytes: 2048
    },
    validator: {
      nodeId: 'validator',
      proofFingerprint,
      recoveryFingerprint: H('f'),
      mode: 'detached-r2-restore-v1'
    },
    workspaceRecoveryFingerprint: H('a'),
    sourcePinSHA256: H('6'),
    schemaSHA256: H('7'),
    issuedAt: now,
    expiresAt: now + 600
  } as const;
  const approval = {
    proposal,
    witness: {
      proposalSHA256: await rebaselineProposalSHA256(proposal),
      intentDigest: 'A'.repeat(43),
      challengeDigest: H('8'),
      nonceDigest: H('9')
    },
    signature: 'fixture-independent-approval'
  };
  const expected = { manifestSHA256: H('a'), receiptSHA256: H('b') };
  const body = {
    version: 1,
    audience: rebaselineValidationAudience,
    operationId,
    proposalSHA256: approval.witness.proposalSHA256,
    workspace,
    sourceNode,
    validator: proposal.validator,
    graphId,
    ...expected,
    snapshotId: proposal.target.snapshotId,
    keyId: proposal.target.keyId,
    keyEpoch: 3,
    policyEpoch: 3,
    generation: 1,
    schemaSHA256: proposal.schemaSHA256,
    recipientEnvelopeSHA256: H('c'),
    expiresAt: now + 500
  } as const;
  let prepared = true,
    live = true,
    key = pub,
    durable: SignedRebaselineValidationPermit | undefined,
    committed = false,
    onDurable: (() => void) | undefined;
  const identity = async (w: string, n: string) =>
    w === workspace && n === 'validator'
      ? {
          nodeId: n,
          live: true as const,
          recoveryFingerprint: proposal.validator.recoveryFingerprint,
          proofPublicJWK: key,
          ...(!live ? { nodeId: 'revoked' } : {})
        }
      : null;
  const member = async (p: SignedRebaselineValidationPermit) =>
    JSON.stringify(p) === JSON.stringify(durable);
  await assert.rejects(
    signRebaselineValidationPermit(
      body,
      approval,
      expected,
      source.publicKey,
      now,
      async () => true
    )
  );
  await assert.rejects(
    signRebaselineValidationPermit(
      { ...body, expiresAt: now + 601 },
      approval,
      expected,
      permitSigner.privateKey,
      now,
      async () => true
    )
  );
  await assert.rejects(
    signRebaselineValidationPermit(
      { ...body, recipientEnvelopeSHA256: proposal.target.workspaceEnvelopeSHA256 },
      approval,
      expected,
      permitSigner.privateKey,
      now,
      async () => true
    )
  );
  prepared = false;
  await assert.rejects(
    signRebaselineValidationPermit(
      body,
      approval,
      expected,
      permitSigner.privateKey,
      now,
      async () => prepared
    )
  );
  prepared = true;
  const permit = await signRebaselineValidationPermit(
    body,
    approval,
    expected,
    permitSigner.privateKey,
    now,
    async () => prepared
  );
  await assert.rejects(
    verifyRebaselineValidationPermit(
      permit,
      approval,
      expected,
      permitSigner.publicKey,
      now,
      identity,
      member
    )
  );
  durable = permit;
  assert.deepEqual(
    await verifyRebaselineValidationPermit(
      permit,
      approval,
      expected,
      permitSigner.publicKey,
      now,
      identity,
      member
    ),
    permit
  );
  const resultBody: RebaselineDetachedBody = {
    version: 1,
    audience: rebaselineDetachedAudience,
    operationId,
    proposalSHA256: approval.witness.proposalSHA256,
    permitSHA256: await rebaselineValidationPermitSHA256(permit),
    workspace,
    sourceNode,
    validatorNode: proposal.validator.nodeId,
    validatorProofFingerprint: proofFingerprint,
    graphId,
    ...expected,
    schemaSHA256: proposal.schemaSHA256,
    integrity: 'ok',
    foreignKeys: 'ok',
    scratchCleaned: true,
    liveInstall: false,
    verifiedAt: now + 2
  };
  const sign = async (b: unknown, k: CryptoKey = validator.privateKey) => ({
    body: b,
    signature: physicalSignatureText(
      new Uint8Array(
        await crypto.subtle.sign(
          { name: 'ECDSA', hash: 'SHA-256' },
          k,
          new TextEncoder().encode(rebaselineDetachedDomain + JSON.stringify(b))
        )
      )
    )
  });
  const result = await sign(resultBody);
  const resultMember = async () => {
    onDurable?.();
    return committed;
  };
  await assert.rejects(
    verifyDetachedValidation(
      result,
      permit,
      approval,
      expected,
      permitSigner.publicKey,
      now + 2,
      identity,
      member,
      resultMember
    )
  );
  assert.deepEqual(
    await verifyRebaselineDetachedReport(
      result,
      permit,
      approval,
      expected,
      permitSigner.publicKey,
      now + 2,
      identity,
      member
    ),
    result
  );
  committed = true;
  assert.deepEqual(
    await verifyDetachedValidation(
      result,
      permit,
      approval,
      expected,
      permitSigner.publicKey,
      now + 2,
      identity,
      member,
      resultMember
    ),
    result
  );
  for (const bad of [
    await sign(resultBody, source.privateKey),
    await sign({ ...resultBody, scratchCleaned: false }),
    await sign({ ...resultBody, liveInstall: true }),
    await sign({ ...resultBody, foreignKeys: 'failed' }),
    await sign({ ...resultBody, schemaSHA256: H('f') }),
    await sign({ ...resultBody, receiptSHA256: H('f') }),
    await sign({ ...resultBody, permitSHA256: H('f') })
  ])
    await assert.rejects(
      verifyDetachedValidation(
        bad,
        permit,
        approval,
        expected,
        permitSigner.publicKey,
        now + 2,
        identity,
        member,
        resultMember
      )
    );
  await assert.rejects(
    verifyDetachedValidation(
      result,
      permit,
      approval,
      expected,
      permitSigner.publicKey,
      body.expiresAt,
      identity,
      member,
      resultMember
    )
  );
  key = await crypto.subtle.exportKey('jwk', source.publicKey);
  await assert.rejects(
    verifyDetachedValidation(
      result,
      permit,
      approval,
      expected,
      permitSigner.publicKey,
      now + 2,
      identity,
      member,
      resultMember
    )
  );
  key = pub;
  onDurable = () => {
    live = false;
  };
  await assert.rejects(
    verifyDetachedValidation(
      result,
      permit,
      approval,
      expected,
      permitSigner.publicKey,
      now + 2,
      identity,
      member,
      resultMember
    )
  );
});
