import assert from 'node:assert/strict';
import { test } from 'node:test';
import { verifyOwner } from '../../worker/src/auth.ts';
import { handle } from '../../worker/src/index.ts';
import { loadOwnerOverview, readOwnerRevocation, revokeOwnerNode } from '../src/owner-client.ts';

test('dashboard uses the Worker handler with signed owner claims and same-origin mutations only', async () => {
  const env = {
    WORKSPACE_ID: 'fixture',
    DASHBOARD_ORIGIN: 'https://owner.example.test',
    ACCESS_TEAM_URL: 'https://fixture.cloudflareaccess.com',
    ACCESS_OWNER_SUB: 'fixture-owner',
    ACCESS_AUDIENCE: 'fixture-audience',
    KMS_REVOKER: { async apply() { return { error: 'unavailable' }; } },
  };
  const now = 1_760_000_000_000;
  const keys = await crypto.subtle.generateKey(
    { name: 'RSASSA-PKCS1-v1_5', modulusLength: 2048, publicExponent: new Uint8Array([1, 0, 1]), hash: 'SHA-256' },
    true, ['sign', 'verify'],
  );
  const jwk = await crypto.subtle.exportKey('jwk', keys.publicKey);
  const kid = 'fixture-signing';
  const base64 = (value) => Buffer.from(JSON.stringify(value)).toString('base64url');
  async function issue(changes = {}) {
    const input = base64({ alg: 'RS256', kid }) + '.' + base64({
      iss: env.ACCESS_TEAM_URL, sub: env.ACCESS_OWNER_SUB, aud: [env.ACCESS_AUDIENCE],
      email: 'owner@example.test', type: 'app', exp: now / 1000 + 120, ...changes,
    });
    const signature = await crypto.subtle.sign('RSASSA-PKCS1-v1_5', keys.privateKey, Buffer.from(input));
    return input + '.' + Buffer.from(signature).toString('base64url');
  }

  const rows = new Map([
    ['node:fixture', {
      id: 'fixture', label: 'Test Registry', platform: 'linux', fingerprint: 'a'.repeat(43),
      createdAt: now, lastSeen: null, revokedAt: null, version: null, sequence: 1, tokenHash: 'private-fixture',
    }],
    ['event:fixture', { operation: 'node.enrolled', target: 'fixture', reference: null, at: now }],
    ['command:fixture:queued', { id: 'queued' }],
  ]);
  const store = {
    list(prefix) { return Array.from(rows).filter(([key]) => key.startsWith(prefix)); },
    atomic(work) { return work(this); },
    get(key) { return rows.get(key); },
    put(key, value) { rows.set(key, value); },
    remove(key) { rows.delete(key); },
  };
  const viaIngress = (token, origin = env.DASHBOARD_ORIGIN) => (path, init) => {
    const headers = new Headers(init.headers);
    if (token) headers.set('CF-Access-Jwt-Assertion', token);
    // The browser adds Origin on same-origin POST; this harness simulates it.
    if (init.method === 'POST') headers.set('Origin', origin);
    return handle(new Request('https://owner.example.test' + path, { ...init, headers }), env, store, {
      owner: (request, configuration) => verifyOwner(request, configuration, {
        fetchKeys: async () => [{ ...jwk, kid }], now: () => now,
      }),
    });
  };

  const good = await issue();
  const result = await loadOwnerOverview({ request: viaIngress(good) });
  assert.equal(result.nodes[0].label, 'Test Registry');
  assert.equal(Object.hasOwn(result.nodes[0], 'tokenHash'), false);
  assert.equal(result.events[0].operation, 'node.enrolled');

  const tampered = good.split('.');
  tampered[1] = base64({ sub: env.ACCESS_OWNER_SUB });
  for (const invalid of [
    undefined, tampered.join('.'),
    await issue({ sub: 'another-human' }),
    await issue({ aud: ['another-app'] }),
    await issue({ exp: now / 1000 - 1 }),
  ]) {
    await assert.rejects(loadOwnerOverview({ request: viaIngress(invalid) }), { code: 'access_required' });
  }
  for (const request of [viaIngress(undefined), viaIngress(good, 'https://wrong.example.test')]) {
    await assert.rejects(revokeOwnerNode('fixture', { request }), { code: 'access_required' });
  }
  assert.equal(rows.get('node:fixture').revokedAt, null);
  assert.ok(rows.has('command:fixture:queued'));

  const updated = await revokeOwnerNode('fixture', { request: viaIngress(good) });
  assert.ok(Number.isSafeInteger(updated.revokedAt));
  assert.equal(rows.has('node:fixture'), false);
  assert.equal(rows.get('revoked-node:fixture').tokenHash, null);
  assert.equal(rows.has('command:fixture:queued'), false);
  const refreshed = await loadOwnerOverview({ request: viaIngress(good) });
  assert.equal(refreshed.nodes.length, 0);
  const revoked = await readOwnerRevocation('fixture', {request: viaIngress(good)});
  assert.equal(revoked.revokedAt, updated.revokedAt);
  assert.equal(revoked.propagation, 'pending');
  assert.deepEqual(revoked.pending, ['kms']);
  assert.equal(refreshed.pendingRevocations, 1);
  assert.equal(refreshed.pendingRevocationDetails.length, 1);
  assert.equal(refreshed.pendingRevocationDetails[0].node, 'fixture');
  assert.deepEqual(refreshed.pendingRevocationDetails[0].targets, ['kms']);
  assert.deepEqual(refreshed.pendingRevocationDetails[0].lastErrors, [{ target: 'kms', code: 'kms_unavailable' }]);
  await assert.rejects(readOwnerRevocation('fixture', {request: viaIngress(undefined)}), {code: 'access_required'});
  assert.ok(refreshed.events.some((event) => event.operation === 'node.revoked'));
});
