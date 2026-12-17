import assert from 'node:assert/strict';
import { test } from 'node:test';
import { loadOwnerOverview } from '../src/owner-client.js';

const node = {
  id: 'node-1', label: 'Fixture Node', platform: 'android',
  fingerprint: 'a'.repeat(43), createdAt: 1_760_000_000_000, lastSeen: null, revokedAt: null, version: null,
};

test('uses fixed same-origin GETs and does not expose unexpected fields', async () => {
  const paths = [];
  const data = await loadOwnerOverview({ request: async (path, init) => {
    paths.push(path);
    assert.equal(init.method, 'GET');
    assert.equal(init.mode, 'same-origin');
    assert.equal(init.credentials, 'same-origin');
    assert.equal(init.redirect, 'manual');
    assert.equal(init.cache, 'no-store');
    assert.deepEqual(init.headers, { Accept: 'application/json' });
    assert.equal(init.body, undefined);
    return path === '/v1/nodes'
      ? Response.json({ nodes: [{ ...node, token: 'unused', tokenHash: 'ignored' }] })
      : Response.json({ events: [{ operation: 'node.enrolled', target: 'node-1', reference: null, at: node.createdAt, payload: 'ignored' }] });
  } });
  assert.deepEqual(paths, ['/v1/nodes', '/v1/audit']);
  assert.deepEqual(data.nodes, [node]);
  assert.deepEqual(Object.keys(data.events[0]), ['operation', 'target', 'reference', 'at']);
});

test('fails closed on denied owner or authentication redirects', async () => {
  for (const blocked of [
    new Response(null, { status: 401 }), new Response(null, { status: 403 }),
    { type: 'opaqueredirect' }, Response.redirect('https://access.example.com/login'),
  ]) {
    await assert.rejects(loadOwnerOverview({
      request: async (path) => path === '/v1/audit' ? blocked : Response.json({ nodes: [node] }),
    }), { code: 'access_required' });
  }
});

test('rejects unavailable, invalid, duplicate and login page responses', async () => {
  for (const [response, code] of [
    [new Response(null, { status: 503 }), 'unavailable'],
    [new Response('<html>Login</html>', { headers: { 'Content-Type': 'text/html' } }), 'invalid_response'],
    [Response.json({ nodes: [{ ...node, createdAt: 8_640_000_000_000_001 }] }), 'invalid_response'],
    [Response.json({ nodes: [{ ...node, id: false }] }), 'invalid_response'],
    [Response.json({ nodes: [node, node] }), 'invalid_response'],
  ]) {
    await assert.rejects(loadOwnerOverview({
      request: async (path) => path === '/v1/nodes' ? response : Response.json({ events: [] }),
    }), { code });
  }
});

test('rejects oversized chunked or declared payloads without reading the rest', async () => {
  const headers = { 'content-type': 'application/json' };
  let cancelled = false;
  const largeStream = new ReadableStream({
    start(controller) { controller.enqueue(new Uint8Array(512 * 1024 + 1)); },
    cancel() { cancelled = true; },
  });
  for (const response of [
    new Response(largeStream, { headers }),
    new Response('{}', { headers: { ...headers, 'content-length': '99999999' } }),
  ]) {
    await assert.rejects(loadOwnerOverview({
      request: async (path) => path === '/v1/nodes' ? response : Response.json({ events: [] }),
    }), { code: 'invalid_response' });
  }
  assert.equal(cancelled, true);
});

test('cancels a stalled response body when the caller aborts', async () => {
  const controller = new AbortController();
  const stalled = new ReadableStream({});
  const pending = loadOwnerOverview({
    signal: controller.signal,
    request: async (path) => path === '/v1/nodes'
      ? new Response(stalled, { headers: { 'content-type': 'application/json' } })
      : Response.json({ events: [] }),
  });
  setTimeout(() => controller.abort(), 10);
  await assert.rejects(pending, { code: 'unavailable' });
});
