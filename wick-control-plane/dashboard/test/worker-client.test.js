import assert from 'node:assert/strict';
import { test } from 'node:test';
import { verifyOwner } from '../../worker/src/auth.mjs';
import { handle } from '../../worker/src/index.mjs';
import { loadOwnerOverview } from '../src/owner-client.js';

test('dashboard reads the real management handler only with valid owner Access claims', async () => {
  const env = {
    WORKSPACE_ID: 'fixture',
    ACCESS_TEAM_URL: 'https://fixture.cloudflareaccess.com',
    ACCESS_OWNER_SUB: 'fixture-owner',
    ACCESS_AUDIENCE: 'fixture-audience',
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

  const store = {
    list(prefix) {
      return prefix === 'node:'
        ? [['node:fixture', {
          id: 'fixture', label: 'Test Registry', platform: 'linux', fingerprint: 'a'.repeat(43),
          createdAt: now, lastSeen: null, revokedAt: null, version: null, sequence: 1, tokenHash: 'private-fixture',
        }]]
        : [['event:fixture', { operation: 'node.enrolled', target: 'fixture', reference: null, at: now }]];
    },
  };
  const viaIngress = (token) => (path, init) => {
    const headers = new Headers(init.headers);
    if (token) headers.set('CF-Access-Jwt-Assertion', token);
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
});
