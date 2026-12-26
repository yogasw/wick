import test from 'node:test';
import assert from 'node:assert/strict';
import { KeyObject, sign } from 'node:crypto';
import { digest } from '../worker/src/auth.ts';
import { physicalHex } from './physical-delta-policy.ts';
import { verifyRebaselineSourceCustody } from './rebaseline-source-custody.ts';
test('staged custody signature only from exact independent existing native root pin', async () => {
  const key = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, [
      'sign',
      'verify'
    ]),
    owner = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, [
      'sign',
      'verify'
    ]);
  const sec = Math.floor(Date.now() / 1000);
  const { crv, kty, x, y } = await crypto.subtle.exportKey('jwk', key.publicKey),
    publicJWK = JSON.stringify({ crv, kty, x, y });
  const ownerPub = await crypto.subtle.exportKey('jwk', owner.publicKey),
    ownerFP = await digest(
      JSON.stringify({ crv: ownerPub.crv, kty: ownerPub.kty, x: ownerPub.x, y: ownerPub.y })
    );
  const pin = {
    publicJWK,
    custodySignerFingerprint: await digest(publicJWK),
    localCustodyRef: 'a'.repeat(64),
    corePQPublicFingerprint: 'b'.repeat(64),
    corePQBundleSHA256: 'c'.repeat(64)
  };
  const ownerDER = Buffer.from(
      (await crypto.subtle.exportKey('spki', owner.publicKey)) as ArrayBuffer
    ).toString('base64'),
    custodyDER = Buffer.from(
      (await crypto.subtle.exportKey('spki', key.publicKey)) as ArrayBuffer
    ).toString('base64');
  const t = {
    owner_fingerprint: ownerFP,
    receipt_fingerprint: 'D'.repeat(43),
    recovery_private_path: '/custody/recovery-private.bin',
    custody_mode: 'same-node-local',
    local_loss_accepted: true
  };
  const p = {
    workspace: 'w',
    node_id: 'n',
    graph_id: 'd'.repeat(64),
    recovery_fingerprint: 'e'.repeat(64),
    issued_at: sec - 1,
    expires_at: sec + 180,
    custody_mode: 'same-node-local',
    local_loss_accepted: true
  };
  const sig = (k: CryptoKey, d: string, v: unknown) =>
    sign('sha256', Buffer.from(d + JSON.stringify(v)), KeyObject.from(k)).toString('base64');
  const trust = {
      trust: t,
      signature: sig(owner.privateKey, 'wick/control-plane/baseline-trust/v1\0', t)
    },
    policy = {
      policy: p,
      signature: sig(owner.privateKey, 'wick/control-plane-local-baseline-policy/v1\0', p)
    },
    pkg = {
      trust: JSON.stringify(trust),
      policy: JSON.stringify(policy),
      owner_public_der: ownerDER
    };
  const c = {
    format: 'wick-control-plane-baseline-recovery-custody-v1',
    workspace: p.workspace,
    node_id: p.node_id,
    graph_id: p.graph_id,
    recovery_fingerprint: p.recovery_fingerprint,
    recovery_private_path: t.recovery_private_path,
    mode: 'same-node-local',
    offline_custody_ref: '',
    synthetic_recovery_proof_sha256: '1'.repeat(64),
    core_custody_ref: 'same-node-local-core',
    core_recovery_proof_sha256: '2'.repeat(64),
    trust_sha256: await physicalHex(JSON.stringify(t)),
    policy_sha256: await physicalHex(JSON.stringify(p)),
    issued_at: sec,
    expires_at: p.expires_at,
    local_loss_accepted: true,
    local_custody_ref: pin.localCustodyRef,
    core_pq_public_fingerprint: pin.corePQPublicFingerprint,
    core_pq_bundle_sha256: pin.corePQBundleSHA256
  };
  const b = {
    format: 'wick-control-plane-baseline-provisioning-v1',
    owner_public_der: ownerDER,
    custody_public_der: custodyDER,
    trust,
    policy,
    custody: {
      custody: c,
      signature: sig(key.privateKey, 'wick/control-plane/baseline-recovery-custody/v1\0', c)
    }
  };
  assert.equal(await verifyRebaselineSourceCustody(JSON.stringify(b), pkg, pin, sec), true);
  assert.equal(
    await verifyRebaselineSourceCustody(
      JSON.stringify({
        ...b,
        custody: {
          ...b.custody,
          signature: sig(owner.privateKey, 'wick/control-plane/baseline-recovery-custody/v1\0', c)
        }
      }),
      pkg,
      pin,
      sec
    ),
    false
  );
  assert.equal(
    await verifyRebaselineSourceCustody(
      JSON.stringify(b),
      {
        ...pkg,
        policy: JSON.stringify({ ...policy, policy: { ...p, expires_at: p.expires_at + 1 } })
      },
      pin,
      sec
    ),
    false
  );
  assert.equal(
    await verifyRebaselineSourceCustody(
      JSON.stringify(b),
      pkg,
      { ...pin, corePQBundleSHA256: 'a'.repeat(64) },
      sec
    ),
    false
  );
  assert.equal(
    await verifyRebaselineSourceCustody(JSON.stringify(b), pkg, pin, p.expires_at),
    false
  );
});
