import assert from 'node:assert/strict';
import { test } from 'node:test';
import { createOwnerPairing } from '../src/owner-client.js';

const fp = 'f'.repeat(43);
const ticket = 't'.repeat(43);
const now = () => 1_760_000_000_000;

test('pairing sends one same-origin POST with only label and fingerprint', async () => {
  const calls = [];
  const result = await createOwnerPairing({ label: 'Laptop A', fingerprint: fp }, {
    now,
    request: async (path, init) => {
      calls.push(path);
      assert.equal(init.method, 'POST');
      assert.equal(init.mode, 'same-origin');
      assert.equal(init.credentials, 'same-origin');
      assert.equal(init.redirect, 'manual');
      assert.equal(init.headers.Authorization, undefined);
      assert.deepEqual(JSON.parse(init.body), { label: 'Laptop A', fingerprint: fp });
      return Response.json({ ticket, expiresAt: now() + 300_000, extra: 'ignored' }, { status: 201 });
    },
  });
  assert.deepEqual(calls, ['/v1/pairings']);
  assert.deepEqual(result, { ticket, expiresAt: now() + 300_000 });
});

test('pairing input is checked before any request', async () => {
  let called = false;
  const request = async () => { called = true; return Response.json({}); };
  for (const input of [
    { label: '', fingerprint: fp }, { label: ' ', fingerprint: fp }, { label: 'x'.repeat(81), fingerprint: fp },
    { label: 'ok\nbad', fingerprint: fp }, { label: 'ok', fingerprint: 'short' }, { label: 'ok', fingerprint: fp + '=' },
  ]) {
    await assert.rejects(createOwnerPairing(input, { request, now }), { code: 'invalid_pairing' });
  }
  assert.equal(called, false);
});

test('pairing maps denials and limits and rejects odd tickets', async () => {
  const cases = [
    [new Response(null, { status: 401 }), 'access_required'],
    [new Response(null, { status: 403 }), 'access_required'],
    [Response.json({ error: 'registry_limit' }, { status: 429 }), 'registry_limit'],
    [Response.json({ error: 'invalid_label' }, { status: 400 }), 'invalid_request'],
    [Response.json({ error: 'registry_unavailable' }, { status: 500 }), 'unavailable'],
    [Response.json({ ticket: 'short', expiresAt: now() + 300_000 }, { status: 201 }), 'invalid_response'],
    [Response.json({ ticket, expiresAt: now() + 3_600_000 }, { status: 201 }), 'invalid_response'],
    [Response.json({ ticket, expiresAt: 'soon' }, { status: 201 }), 'invalid_response'],
  ];
  for (const [response, code] of cases) {
    await assert.rejects(createOwnerPairing({ label: 'Laptop A', fingerprint: fp }, {
      now, request: async () => response,
    }), { code });
  }
});

test('a readonly Worker refusal is reported as read_only, other 403s as access_required', async () => {
  const pair = (response) => createOwnerPairing({ label: 'Laptop A', fingerprint: fp }, { now, request: async () => response });
  await assert.rejects(pair(Response.json({ error: 'read_only' }, { status: 403 })), { code: 'read_only' });
  await assert.rejects(pair(Response.json({ error: 'origin_required' }, { status: 403 })), { code: 'access_required' });
});

test('Gate-first invitation sends label only and validates the actual token scope', async () => {
  const {createOwnerInvitation} = await import('../src/owner-client.js');
  const setup = {deviceOrigin:'https://devices.example.test',workspaceId:'exact-Workspace'};
  const expiresAt = now()+300_000;
  const pack = (workspace) => 'wickpair1.' + Buffer.from(JSON.stringify({origin:setup.deviceOrigin,workspace,ticket,expiresAt})).toString('base64url');
  const request = async (path, init) => {
    assert.equal(path, '/v1/pairings');
    assert.deepEqual(JSON.parse(init.body), {label:'Laptop A',mode:'invite'});
    return Response.json({pairingToken:pack(setup.workspaceId),expiresAt,pairingId:'pair-id'}, {status:201});
  };
  assert.deepEqual(await createOwnerInvitation({label:'Laptop A',setup}, {request,now}), {ticket:pack(setup.workspaceId),expiresAt,pairingId:'pair-id'});
  await assert.rejects(createOwnerInvitation({label:'Laptop A',setup}, {now,request:async()=>Response.json({pairingToken:pack('wrong'),expiresAt,pairingId:'pair-id'},{status:201})}), {code:'invalid_response'});
});

test('pairing status is matched by invitation id and verified heartbeat, not a label', async () => {
  const {readOwnerPairingStatus} = await import('../src/owner-client.js');
  const node={id:'new-node',label:'Same label',platform:'linux',fingerprint:fp,createdAt:now(),lastSeen:null,revokedAt:null,version:null};
  const expiresAt=now()+300_000;
  const read = (data)=>readOwnerPairingStatus('pair-id',{request:async(path,init)=>{
    assert.equal(path,'/v1/pairings/pair-id'); assert.equal(init.method,'GET');
    return Response.json({pairingId:'pair-id',expiresAt,...data});
  }});
  assert.equal((await read({status:'waiting'})).status,'waiting');
  assert.equal((await read({status:'paired',node})).node.id,'new-node');
  await assert.rejects(read({status:'connected',node}),{code:'invalid_response'});
  assert.equal((await read({status:'connected',node:{...node,lastSeen:now(),version:'actual-build'}})).status,'connected');
  await assert.rejects(read({status:'waiting',pairingId:'other'}),{code:'invalid_response'});
});
