import test from 'node:test';
import assert from 'node:assert/strict';
import { DatabaseSync } from 'node:sqlite';
import { KeyObject, sign } from 'node:crypto';
import { digest } from '../worker/src/auth.ts';
import {
  physicalHex,
  physicalSignatureText,
  physicalPolicyDomain
} from './physical-delta-policy.ts';
import {
  canonicalPhysicalOwnerProposal,
  physicalLocalDomain,
  physicalProposalDigest
} from './physical-owner-contract.ts';
import {
  canonicalRebaselineProposal,
  rebaselineAudience,
  rebaselineDomain,
  rebaselineProposalSHA256,
  rebaselineSourcePinSHA256
} from './rebaseline-approval.ts';
import { createRebaselineSourceProvisioning, verifyFinalizedRebaselineSourcePackage } from './rebaseline-source-provisioning.ts';
import { signChunkClaims } from './chunk-receipt-signer.ts';
import { STREAM_FORMAT } from './stream-multipart.ts';
const h = (x: string) => x.repeat(64),
  workspace = 'lab',
  node = 'kilo',
  graph = h('a'),
  op = h('b'),
  sourceFP = h('c'),
  wsFP = h('d');
const enc = new TextEncoder();
for(const transition of [false,true])
test('exact staged source and physical provision retain old pins and exact target schema; transition='+transition, async () => {
  const db = new DatabaseSync(':memory:');
  db.exec('CREATE TABLE state(k TEXT PRIMARY KEY,v TEXT)');
  const store: any = {
    atomic(fn: any) {
      db.exec('BEGIN IMMEDIATE');
      try {
        const v = fn(store);
        db.exec('COMMIT');
        return v;
      } catch (e) {
        db.exec('ROLLBACK');
        throw e;
      }
    },
    get(k: string) {
      const r = db.prepare('SELECT v FROM state WHERE k=?').get(k) as any;
      return r ? JSON.parse(r.v) : undefined;
    },
    put(k: string, v: any) {
      db.prepare('INSERT OR REPLACE INTO state VALUES(?,?)').run(k, JSON.stringify(v));
    }
  };
  try {
    const owner = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, [
      'sign',
      'verify'
    ]);
    const receiptKey = await crypto.subtle.generateKey(
      { name: 'ECDSA', namedCurve: 'P-256' },
      true,
      ['sign', 'verify']
    );
    const jwk = async (k: CryptoKey) => {
      const { crv, kty, x, y } = await crypto.subtle.exportKey('jwk', k);
      return JSON.stringify({ crv, kty, x, y });
    };
    const ownerPublicJWK = await jwk(owner.publicKey),
      ownerFingerprint = await digest(ownerPublicJWK),
      receiptFP = await digest(await jwk(receiptKey.publicKey));
    const ownerDER = Buffer.from(
      (await crypto.subtle.exportKey('spki', owner.publicKey)) as ArrayBuffer
    ).toString('base64');
    const signDER = (domain: string, v: unknown) =>
      sign(
        'sha256',
        Buffer.from(domain + JSON.stringify(v)),
        KeyObject.from(owner.privateKey)
      ).toString('base64');
    const rawSign = async (domain: string, v: unknown) =>
      physicalSignatureText(
        new Uint8Array(
          await crypto.subtle.sign(
            { name: 'ECDSA', hash: 'SHA-256' },
            owner.privateKey,
            enc.encode(domain + JSON.stringify(v))
          )
        )
      );
    const sec = Math.floor(Date.now() / 1000) - 5;
    const trust = {
      format: 'wick-control-plane-baseline-trust-v1',
      workspace,
      node_id: node,
      owner_fingerprint: ownerFingerprint,
      graph_id: graph,
      receipt_fingerprint: receiptFP,
      receipt_public_path: '/protected/receipt.der',
      recovery_fingerprint: sourceFP,
      recovery_private_path: '/custody/recovery.key',
      issued_at: sec,
      expires_at: sec + 1500,
      request_interval_millis: 4000,
      custody_mode: 'same-node-local',
      local_loss_accepted: true
    };
    const source = {
      format: 'wick-control-plane-local-baseline-policy-v1',
      workspace,
      node_id: node,
      revision: 'first',
      issued_at: sec,
      expires_at: sec + 900,
      allow_backup: true,
      allow_restore: true,
      capture: {
        Source: '/source/wick.sqlite',
        Scratch: '/scratch/backup',
        SpoolPath: '/spool/backup.bin',
        Scope: {
          Workspace: workspace,
          Sender: node,
          Receiver: node,
          SnapshotID: 'base',
          Dataset: 'all',
          KeyID: 'snapshot',
          PlainBytes: 0
        },
        Generation: 1,
        KeyEpoch: 1,
        GraphID: graph,
        PolicyEpoch: 1,
        ExpectedSchema: h('3'),
        MaxPlainBytes: 192 << 20,
        SpoolQuotaBytes: 200 << 20,
        ScratchQuotaBytes: 210 << 20
      },
      wrapped_key_ref: 'key-ref',
      recovery_fingerprint: sourceFP,
      receipt_fingerprint: receiptFP,
      transport_endpoint: 'https://device.example.test/v1/chunks',
      restore_cipher_dir: '/restore/bytes',
      recovery_target: '/recovery/target',
      graph_id: graph,
      remote_policy_epoch: 1,
      envelope_sha256: h('4'),
      source_device: 1,
      source_inode: 2,
      custody_mode: 'same-node-local',
      local_loss_accepted: true
    };
    const chain = {
      workspace,
      sender: node,
      receiver: node,
      dataset: 'sqlite-db',
      keyId: 'delta',
      keyEpoch: 1,
      graphId: graph,
      rootReceiptSHA256: h('5'),
      policyEpoch: 1
    };
    const remote = {
      chain,
      baselineManifestSHA256: h('6'),
      baselineKeyId: 'snapshot',
      baselineKeyEpoch: 1,
      baselinePolicyEpoch: 1,
      recoveryFingerprint: sourceFP,
      baselineEnvelopeSHA256: h('4'),
      deltaEnvelopeSHA256: h('7'),
      maxCipherBytes: 1024,
      issuedAt: sec,
      expiresAt: sec + 1800
    };
    const trustSig = signDER('wick/control-plane/baseline-trust/v1\0', trust),
      sourceSig = signDER('wick/control-plane-local-baseline-policy/v1\0', source);
    const oldLocal = canonicalPhysicalOwnerProposal(
      {
        trust,
        trust_signature: trustSig,
        source_signature: sourceSig,
        policy: {
          format: 'wick-control-plane-physical-provisioning-v1',
          remote,
          source,
          receipt_public_path: trust.receipt_public_path,
          local_wrapped_sha256: h('8'),
          journal_dir: '/state/physical-chain',
          max_changed_bytes: 512,
          request_interval_millis: 4000
        }
      },
      workspace,
      sec + 5
    );
    const local = {
      format: oldLocal.policy.format,
      remote,
      remote_signature: await rawSign(physicalPolicyDomain, remote),
      source,
      receipt_public_path: trust.receipt_public_path,
      local_wrapped_sha256: h('8'),
      journal_dir: '/state/physical-chain',
      max_changed_bytes: 512,
      request_interval_millis: 4000
    };
    const provisioning = JSON.stringify({
      owner_public_der: ownerDER,
      policy: local,
      signature: signDER(physicalLocalDomain, local)
    });
    const packages = {
      baseline: {
        trust: JSON.stringify({ trust, signature: trustSig }),
        policy: JSON.stringify({ policy: source, signature: sourceSig }),
        owner_public_der: ownerDER
      },
      physical: {
        proposalSHA256: await physicalProposalDigest(oldLocal),
        workspace,
        actor_node: node,
        provisioning
      }
    };
    const pin = {
      node_id: node,
      graph_id: graph,
      receipt_fingerprint: receiptFP,
      recovery_fingerprint: sourceFP,
      receipt_public_path: trust.receipt_public_path,
      recovery_private_path: trust.recovery_private_path,
      transport_endpoint: source.transport_endpoint,
      source_device: 1,
      source_inode: 2,
      source_uid: 0,
      source: source.capture.Source,
      scratch: source.capture.Scratch,
      spool_path: source.capture.SpoolPath,
      expected_schema: source.capture.ExpectedSchema,
      key_id: 'snapshot',
      wrapped_key_ref: 'key-ref',
      restore_cipher_dir: source.restore_cipher_dir,
      recovery_target: source.recovery_target,
      custody_mode: 'same-node-local',
      local_loss_accepted: true,
      max_plain_bytes: 192 << 20,
      max_spool_quota_bytes: 200 << 20,
      max_scratch_quota_bytes: 210 << 20
    };
    const prior = {
      baselineManifestSHA256: remote.baselineManifestSHA256,
      baselineRootReceiptSHA256: chain.rootReceiptSHA256,
      baselineCurrentReceiptSHA256: h('9'),
      baselinePolicySHA256: await physicalHex(packages.baseline.policy),
      baselineKeyId: 'snapshot',
      baselineKeyEpoch: 1,
      baselinePolicyEpoch: 1,
      physicalPolicySHA256: await physicalHex(provisioning),
      physicalChain: chain,
      headGeneration: 1,
      headReceiptSHA256: chain.rootReceiptSHA256
    };
    const target = {
      snapshotId: 'rb-' + op,
      keyId: 'rb-data-' + op,
      keyEpoch: 2,
      policyEpoch: 2,
      generation: 1,
      envelopeSHA256: h('1'),
      sourceRecoveryFingerprint: sourceFP,
      workspaceEnvelopeSHA256: h('2'),
      deltaKeyId: 'rb-delta-' + op,
      deltaKeyEpoch: 2,
      deltaEnvelopeSHA256: h('e'),
      deltaLocalWrappedSHA256: h('f'),
      maxChangedBytes: 512,
      maxCipherBytes: 1024,
      requestIntervalMillis: 4000,
      maxPlainBytes: 192 << 20,
      maxSpoolQuotaBytes: 200 << 20,
      maxScratchQuotaBytes: 210 << 20
    };
    const proposal = canonicalRebaselineProposal(
      {
        version: 1,
        signerAudience: rebaselineAudience,
        operationId: op,
        workspace,
        sourceNode: node,
        dataset: 'all',
        sender: node,
        receiver: node,
        graphId: graph,
        prior,
        target,
        validator: {
          nodeId: 'light-node',
          proofFingerprint: Buffer.alloc(32, 1).toString('base64url'),
          recoveryFingerprint: h('0'),
          mode: 'detached-r2-restore-v1'
        },
        workspaceRecoveryFingerprint: wsFP,
        sourcePinSHA256: await rebaselineSourcePinSHA256(pin),
        schemaSHA256: transition ? h("f") : source.capture.ExpectedSchema,
        issuedAt: sec,
        expiresAt: sec + 600
      },
      workspace,
      sec + 5
    );
    const witness = {
      proposalSHA256: await rebaselineProposalSHA256(proposal),
      intentDigest: Buffer.alloc(32, 2).toString('base64url'),
      challengeDigest: h('a'),
      nonceDigest: h('b')
    };
    const approval = {
      proposal,
      witness,
      signature: await rawSign(rebaselineDomain, { proposal, witness })
    };
    let live = true,
      staged = true,
      custody = true,
      proof = true;
    const manifest = {
      format: STREAM_FORMAT,
      workspace,
      sender: node,
      receiver: node,
      dataset: 'all',
      snapshotId: target.snapshotId,
      keyId: target.keyId,
      keyEpoch: 2,
      generation: 1,
      plainBytes: 1024,
      cipherBytes: 1025,
      cipherSHA256: h('c'),
      chunkSHA256s: [h('c')],
      graphId: graph,
      policyEpoch: 2
    };
    const md = await physicalHex(JSON.stringify(manifest)),
      claims = [
        'wick-chunk-receipt-v1',
        md,
        workspace,
        'all',
        node,
        node,
        target.snapshotId,
        target.keyId,
        2,
        1,
        0,
        1024,
        1025,
        h('c'),
        sec + 5,
        sec + 605
      ];
    const receipt = {
      claims,
      signature: await signChunkClaims(claims, receiptKey.privateKey, sec + 5)
    };
    const detached = {
      proofSHA256: h('1'),
      manifestSHA256: md,
      receiptSHA256: await physicalHex(JSON.stringify(receipt)),
      validatorNode: proposal.validator.nodeId,
      validatorProofFingerprint: proposal.validator.proofFingerprint,
      validatorRecoveryFingerprint: proposal.validator.recoveryFingerprint
    };
    const signer = createRebaselineSourceProvisioning({
      store,
      workspace,
      graphId: graph,
      ownerPublicJWK,
      ownerFingerprint,
      sourcePin: JSON.stringify(pin),
      ownerPin: owner.publicKey,
      receiptPin: receiptKey.publicKey,
      current: async () =>
        live
          ? {
              active: true,
              prior,
              candidateProposalSHA256: witness.proposalSHA256,
              validator: proposal.validator,
              workspaceRecoveryFingerprint: wsFP,
              sourcePinSHA256: proposal.sourcePinSHA256,
              schemaSHA256: proposal.schemaSHA256,
              ...target
            }
          : null,
      ownerPackages: async () => packages,
      staged: async () => staged,
      custody: async () => custody,
      detached: async () => (proof ? detached : null),
      now: () => 1000 * (sec + 5)
    });
    staged = false;
    await assert.rejects(signer.signSource(approval, owner.privateKey));
    staged = true;
    const pkg = await signer.signSource(approval, owner.privateKey),
      decoded = await signer.verifySource(approval, pkg);
    assert.equal(decoded.policy.capture.Source, source.capture.Source);
    assert.equal(decoded.policy.capture.ExpectedSchema,proposal.schemaSHA256);
    assert.equal(pin.expected_schema,source.capture.ExpectedSchema);
    assert.equal(decoded.policy.capture.Scratch, source.capture.Scratch);
    assert.equal(decoded.policy.capture.SpoolPath, '/spool/rebaseline-' + op + '/backup.bin');
    assert.equal(decoded.policy.capture.Scope.KeyID, target.keyId);
    assert.equal(decoded.policy.wrapped_key_ref, target.keyId);
    assert.deepEqual(await signer.signSource(approval, owner.privateKey), pkg);
    await assert.rejects(
      signer.verifySource(approval, { ...pkg, policy: packages.baseline.policy })
    );
    live = false;
    await assert.rejects(signer.signSource(approval, owner.privateKey));
    const finalized=await verifyFinalizedRebaselineSourcePackage(approval,pkg,packages,{
      workspace,graphId:graph,ownerPublicJWK,ownerFingerprint,sourcePin:JSON.stringify(pin),
      ownerPin:owner.publicKey
    });
    assert.equal(finalized.priorSchemaDigest,source.capture.ExpectedSchema);
    assert.equal(finalized.policy.capture.ExpectedSchema,proposal.schemaSHA256);
    live = true;
    custody = false;
    await assert.rejects(
      signer.signProvision(approval, pkg, manifest, receipt, detached, owner.privateKey)
    );
    custody = true;
    proof = false;
    await assert.rejects(
      signer.signProvision(approval, pkg, manifest, receipt, detached, owner.privateKey)
    );
    proof = true;
    await assert.rejects(
      signer.signProvision(
        approval,
        pkg,
        manifest,
        { ...receipt, claims: [...claims.slice(0, 6), 'wrong', ...claims.slice(7)] },
        detached,
        owner.privateKey
      )
    );
    const physical = await signer.signProvision(
      approval,
      pkg,
      manifest,
      receipt,
      detached,
      owner.privateKey
    );
    const verified = await signer.verifyProvision(
      approval,
      pkg,
      manifest,
      receipt,
      detached,
      physical
    );
    assert.equal(verified.policy.chain.rootReceiptSHA256, detached.receiptSHA256);
    assert.equal(verified.policy.chain.keyId, target.deltaKeyId);
    assert.equal(
      JSON.parse(physical).policy.journal_dir,
      '/state/rebaseline-' + op + '/physical-chain'
    );
    assert.equal(
      await signer.signProvision(approval, pkg, manifest, receipt, detached, owner.privateKey),
      physical
    );
    await assert.rejects(
      signer.verifyProvision(approval, pkg, manifest, receipt, detached, provisioning)
    );
    const signingKey = 'rebaseline:source-signature:' + op;
    const retained = store.get(signingKey);
    store.put(signingKey, { input: retained.input, phase: 'signing' });
    await assert.rejects(
      signer.signSource(approval, owner.privateKey),
      'ambiguous orphan may never sign again'
    );
  } finally {
    db.close();
  }
});
