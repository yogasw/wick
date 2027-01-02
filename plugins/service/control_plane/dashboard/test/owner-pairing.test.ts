import assert from 'node:assert/strict';
import { test } from 'node:test';
import { createOwnerPairing } from '../src/owner-client.ts';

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
  const {createOwnerInvitation} = await import('../src/owner-client.ts');
  const setup = {deviceOrigin:'https://devices.example.test',workspaceId:'exact-Workspace'};
  const expiresAt = now()+300_000;
  const pack = (workspace) => 'wickpair1.' + Buffer.from(JSON.stringify({origin:setup.deviceOrigin,workspace,ticket,expiresAt})).toString('base64url');
  const request = async (path, init) => {
    assert.equal(path, '/v1/pairings');
    assert.deepEqual(JSON.parse(init.body), {label:'Laptop A',mode:'invite'});
    return Response.json({pairingToken:pack(setup.workspaceId),expiresAt,pairingId:'pair-id',serverTime:now()}, {status:201});
  };
  assert.deepEqual(await createOwnerInvitation({label:'Laptop A',setup}, {request,now}), {ticket:pack(setup.workspaceId),expiresAt,pairingId:'pair-id',serverTime:now()});
  await assert.rejects(createOwnerInvitation({label:'Laptop A',setup}, {now,request:async()=>Response.json({pairingToken:pack('wrong'),expiresAt,pairingId:'pair-id',serverTime:now()},{status:201})}), {code:'invalid_response'});
});

test('pairing status is matched by invitation id and verified heartbeat, not a label', async () => {
  const {readOwnerPairingStatus} = await import('../src/owner-client.ts');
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

test('fresh Join and existing Merge both require a live eligible source and never fall back', async () => {
  const {pairingIntent}=await import('../src/owner-view.ts');
  const source={id:'source-kilo',revokedAt:null,lastSeen:now()};
  const infra={logicalJoinToken:true};
  assert.deepEqual(pairingIntent('merge','source-kilo',infra,[source]),{available:false,usesSource:false,sourceNode:null,reason:'merge_deferred'});
  for(const mode of ['join']){
    assert.deepEqual(pairingIntent(mode,'source-kilo',infra,[source]),{available:true,usesSource:true,sourceNode:'source-kilo'});
    assert.deepEqual(pairingIntent(mode,'source-kilo',null,[source]),{available:false,usesSource:true,sourceNode:null});
    assert.equal(pairingIntent(mode,'',infra,[source]).available,false);
    assert.equal(pairingIntent(mode,'wrong',infra,[source]).available,false);
    assert.equal(pairingIntent(mode,'source-kilo',infra,[{...source,revokedAt:now()}]).available,false);
    assert.equal(pairingIntent(mode,'source-kilo',infra,[{...source,lastSeen:null}]).available,false);
  }
  assert.deepEqual(pairingIntent('new','source-kilo',infra,[source]),{available:true,usesSource:false,sourceNode:null});
  assert.equal(pairingIntent('unknown','source-kilo',infra,[source]).available,false);
});

test('logical join uses one exact source-bound wickpair2 invitation',async()=>{
  const {createOwnerInvitation}=await import('../src/owner-client.ts');
  const setup={deviceOrigin:'https://devices.example.test',workspaceId:'exact-workspace'},sourceNode='source-kilo',expiresAt=now()+300_000;
  const pins={joinPublicDER:'a',ownerPublicDER:'b',receiptPublicDER:'c',remotePublicDER:'d'};
  const decision={workspace:setup.workspaceId,sourceNode,strategy:'logical-merge',dataset:'all',expiresAt};
  const token=(source)=>'wickpair2.'+Buffer.from(JSON.stringify({origin:setup.deviceOrigin,workspace:setup.workspaceId,ticket,expiresAt,join:{decision:{...decision,sourceNode:source},pins}})).toString('base64url');
  const request=async(path,init)=>{assert.equal(path,'/v1/pairings');assert.deepEqual(JSON.parse(init.body),{label:'Fresh Wick',mode:'invite',database:'join',sourceNode,dataset:'all',strategy:'logical-merge'});return Response.json({pairingToken:token(sourceNode),expiresAt,pairingId:'pair-id',serverTime:now()},{status:201})};
  assert.deepEqual(await createOwnerInvitation({label:'Fresh Wick',setup,sourceNode},{request,now}),{ticket:token(sourceNode),expiresAt,pairingId:'pair-id',serverTime:now()});
  await assert.rejects(createOwnerInvitation({label:'Fresh Wick',setup,sourceNode},{now,request:async()=>Response.json({pairingToken:token('wrong-source'),expiresAt,pairingId:'pair-id',serverTime:now()},{status:201})}),{code:'invalid_response'});
});

test('source-bound invitations distinguish stale Access from private authority refusal',async()=>{
 const {createOwnerInvitation}=await import('../src/owner-client.ts');
 const setup={deviceOrigin:'https://devices.example.test',workspaceId:'exact-workspace'};
 const data={label:'Fresh Wick',setup,sourceNode:'source-kilo'};
 for(const [status,error] of [[409,'owner_reauth_required'],[409,'database_join_unavailable'],[503,'database_join_unavailable'],[503,'registry_unavailable']]){
  await assert.rejects(createOwnerInvitation(data,{now,request:async()=>Response.json({error},{status})}),{code:error==='registry_unavailable'?'unavailable':error});
 }
});

test('Join invitation validates server time and exact passkey expiry independent of browser wall clock',async()=>{
 const {createOwnerInvitation}=await import('../src/owner-client.ts');
 const setup={deviceOrigin:'https://devices.example.test',workspaceId:'exact-workspace'},sourceNode='source-kilo';
 const pins={joinPublicDER:'a',ownerPublicDER:'b',receiptPublicDER:'c',remotePublicDER:'d'};
 for(const off of [-3_600_000,3_600_000]){
  const serverTime=Date.now()+off,expiresAt=serverTime+200000;
  const decision={workspace:setup.workspaceId,sourceNode,strategy:'logical-merge',dataset:'all',expiresAt};
  const pairingToken='wickpair2.'+Buffer.from(JSON.stringify({origin:setup.deviceOrigin,workspace:setup.workspaceId,ticket,expiresAt,join:{decision,pins}})).toString('base64url');
  const args={label:'Fresh Wick',setup,sourceNode,passkey:{expiresAt}};
  const data={pairingToken,expiresAt,pairingId:'pair-id',serverTime};
  assert.equal((await createOwnerInvitation(args,{request:async()=>Response.json(data,{status:201})})).serverTime,serverTime);
  await assert.rejects(createOwnerInvitation(args,{request:async()=>Response.json({...data,serverTime:expiresAt},{status:201})}),{code:'invalid_response'});
  await assert.rejects(createOwnerInvitation({...args,passkey:{expiresAt:expiresAt-1}},{request:async()=>Response.json(data,{status:201})}),{code:'invalid_response'});
 }
});
