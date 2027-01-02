import assert from 'node:assert/strict';
import { test } from 'node:test';
import { loadOwnerAudit, loadOwnerOverview, requestOwnerDeltaSync } from '../src/owner-client.ts';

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

test('revoke sends one exact same-origin POST and checks response identity and status', async () => {
  const { revokeOwnerNode } = await import('../src/owner-client.ts');
  let posted = 0;
  const revoked = await revokeOwnerNode(node.id, {
    request: async (path, init) => {
      posted++;
      assert.equal(path, '/v1/nodes/node-1/revoke');
      assert.equal(init.method, 'POST');
      assert.equal(init.mode, 'same-origin');
      assert.equal(init.credentials, 'same-origin');
      assert.equal(init.redirect, 'manual');
      assert.equal(init.body, '{}');
      assert.equal(init.headers['Content-Type'], 'application/json');
      assert.equal(init.headers.Origin, undefined);
      assert.equal(init.headers.Authorization, undefined);
      return Response.json({ node: { ...node, revokedAt: node.createdAt + 1 } });
    },
  });
  assert.equal(posted, 1);
  assert.equal(revoked.id, node.id);
  await assert.rejects(revokeOwnerNode('../bad', { request: async () => {
    assert.fail('no request should be sent for an invalid node ID');
  } }), { code: 'invalid_node' });
  for (const mismatched of [node, { ...node, id: 'other-node', revokedAt: node.createdAt + 1 }]) {
    await assert.rejects(revokeOwnerNode(node.id, {
      request: async () => Response.json({ node: mismatched }),
    }), { code: 'invalid_response' });
  }
});

test('pending fences and exact readback never imply complete revocation', async () => {
  const { revokeOwnerNode, readOwnerRevocation } = await import('../src/owner-client.ts');
  const archived = {...node,revokedAt:node.createdAt + 1};
  const partial = {node:archived,propagation:'pending',pending:['snapshot','kms','join','logical']};
  const pending = await revokeOwnerNode(node.id,{request:async()=>Response.json(partial,{status:503})});
  assert.equal(pending.propagation,'pending');
  assert.deepEqual(pending.pending,['snapshot','kms','join','logical']);
  const status = await readOwnerRevocation(node.id,{request:async(path,init)=>{
    assert.equal(path,'/v1/nodes/node-1/revocation');
    assert.equal(init.method,'GET');
    return Response.json({node:archived,propagation:'complete',pending:[]});
  }});
  assert.equal(status.propagation,'complete');
  await assert.rejects(revokeOwnerNode(node.id,{request:async()=>Response.json(
    {node:archived,propagation:'complete',pending:[]},{status:503})}),{code:'unavailable'});
});

test('reads the Worker mode and refuses unknown values', async () => {
  const run = (overview) => loadOwnerOverview({ request: async (path) =>
    path === '/v1/nodes' ? Response.json(overview) : Response.json({ events: [] }) });
  assert.equal((await run({ nodes: [] })).mode, 'manage');
  assert.equal((await run({ nodes: [], mode: 'readonly' })).mode, 'readonly');
  await assert.rejects(run({ nodes: [], mode: 'admin' }), { code: 'invalid_response' });
});

test('Sync now sends one fixed delta-only request and validates acknowledgement', async () => {
  const job = {id:'job-1',kind:'delta',expiresAt:node.createdAt+1000};
  let calls = 0;
  const result = await requestOwnerDeltaSync(node.id, { request: async (path, init) => {
    calls++;
    assert.equal(path,'/v1/nodes/node-1/sync-now');
    assert.equal(init.mode,'same-origin');
    assert.equal(init.credentials,'same-origin');
    assert.equal(init.method,'POST');
    assert.equal(init.body,'{}');
    return Response.json({syncRequest:job}, {status:202});
  } });
  assert.deepEqual(result,job);
  assert.equal(calls,1);
  await assert.rejects(requestOwnerDeltaSync('../bad', {request:assert.fail}), {code:'invalid_node'});
  await assert.rejects(requestOwnerDeltaSync(node.id, {
    request:async () => Response.json({syncRequest:{...job,kind:'full'}}),
  }), {code:'invalid_response'});
});

test('only recognized server-reported readiness becomes a Sync now capability', async () => {
  const run = (raw) => loadOwnerOverview({ request: async (path) =>
    path === '/v1/nodes' ? Response.json({nodes:[raw]}) : Response.json({events:[
      {operation:'sync.published',target:node.id,reference:'job-1',at:node.createdAt},
    ]}) });
  assert.deepEqual((await run({...node,syncNow:{status:'pending'}})).nodes[0].syncNow, {status:'pending'});
  assert.equal((await run({...node,syncNow:{status:'full'}})).nodes[0].syncNow,undefined);
  assert.equal((await run({...node,syncNow:{status:'ready'},revokedAt:node.createdAt})).nodes[0].syncNow,undefined);
});

test('Sync now refusals keep their meaning', async () => {
  const { requestOwnerDeltaSync } = await import('../src/owner-client.ts');
  const send = (response) => requestOwnerDeltaSync('node-1', { request: async () => response });
  await assert.rejects(send(Response.json({ error: 'delta_sync_not_ready' }, { status: 409 })), { code: 'conflict' });
  await assert.rejects(send(Response.json({ error: 'delta_sync_cooldown' }, { status: 429 })), { code: 'registry_limit' });
  await assert.rejects(send(Response.json({ error: 'node_unavailable' }, { status: 404 })), { code: 'node_unavailable' });
});

test('every Sync now status from the Worker is kept, unknown ones are dropped', async () => {
  const node = { id: 'n-1', label: 'N', platform: 'linux', fingerprint: 'a'.repeat(43),
    createdAt: 1_760_000_000_000, lastSeen: null, revokedAt: null, version: null };
  for (const status of ['unavailable', 'not_ready', 'ready', 'pending', 'published', 'up_to_date', 'failed']) {
    const data = await loadOwnerOverview({ request: async (path) => path === '/v1/nodes'
      ? Response.json({ nodes: [{ ...node, syncNow: { status } }] }) : Response.json({ events: [] }) });
    assert.deepEqual(data.nodes[0].syncNow, { status });
  }
  const odd = await loadOwnerOverview({ request: async (path) => path === '/v1/nodes'
    ? Response.json({ nodes: [{ ...node, syncNow: { status: 'full' } }] }) : Response.json({ events: [] }) });
  assert.equal(odd.nodes[0].syncNow, undefined);
});

test('pairing details come from the authenticated Worker, not a display name or guessed origin', async () => {
 const run = (pairingSetup) => loadOwnerOverview({request: async path => path==='/v1/nodes'
   ? Response.json({nodes:[],pairingSetup}) : Response.json({events:[]})});
 const valid={deviceOrigin:'https://devices.example.test',workspaceId:'Exact-Workspace_ID'};
 assert.deepEqual((await run(valid)).pairingSetup,valid);
 for (const bad of [null, {deviceOrigin:'http://devices.example.test',workspaceId:'test'},
   {deviceOrigin:'https://devices.example.test/path',workspaceId:'test'},
   {deviceOrigin:'https://devices.example.test',workspaceId:'display name'},
   {...valid,token:'never-display'}]) assert.equal((await run(bad)).pairingSetup,undefined);
});

test('Home infrastructure uses allowlisted topology, not unrelated account inventory',async()=>{
  const setup={deviceOrigin:'https://device.example.test',workspaceId:'actual-workspace'};
  const infrastructure={workerName:'real-gate',dashboardOrigin:'https://gate.example.test',deviceOrigin:setup.deviceOrigin,workspaceId:setup.workspaceId,registry:'responding',commandSigner:false,kmsRevoker:true,snapshotRevoker:false,syncRequests:false};
  const load=(meta)=>loadOwnerOverview({request:async path=>path==='/v1/nodes'?Response.json({nodes:[],pairingSetup:setup,infrastructure:meta}):Response.json({events:[]})});
  assert.deepEqual((await load(infrastructure)).infrastructure,infrastructure);
  const verified={...infrastructure,authorityIntegration:'verified',syncReadyDevices:0};
  assert.deepEqual((await load(verified)).infrastructure,verified);
  assert.equal((await load({...verified,authorityIntegration:'fixture'})).infrastructure,undefined);
  assert.equal((await load({...verified,syncReadyDevices:1})).infrastructure,undefined);
  assert.equal((await load({...verified,graphId:'private'})).infrastructure,undefined);
  assert.equal((await load({...infrastructure,extraSecret:'not allowed'})).infrastructure,undefined);
  assert.equal((await load({...infrastructure,deviceOrigin:'https://wrong.example.test'})).infrastructure,undefined);
  assert.equal((await load({...infrastructure,workerName:'<script>bad</script>'})).infrastructure,undefined);
});

test('R2 status client reads only verified aggregate usage and rejects extra data', async () => {
  const {readOwnerStorageStatus}=await import('../src/owner-client.ts');
  const fixture={status:'configured',bucketName:'fixture-bucket',bytes:1024,objects:2,complete:false,checkedAt:Date.now()};
  const read=(data)=>readOwnerStorageStatus({request:async(path,init)=>{
    assert.equal(path,'/v1/storage/status');assert.equal(init.method,'GET');
    return Response.json(data);
  }});
  assert.deepEqual(await read(fixture),fixture);
  assert.deepEqual(await read({status:'unconfigured'}),{status:'unconfigured'});
  assert.deepEqual(await read({status:'unavailable'}),{status:'unavailable'});
  await assert.rejects(read({...fixture,objectNames:['private']}),{code:'invalid_response'});
  await assert.rejects(read({...fixture,bytes:-1}),{code:'invalid_response'});
  const temporary={...fixture,bucketName:'fixture-temporary'};
  assert.deepEqual(await read({...fixture,temporary}),{...fixture,temporary});
  assert.deepEqual(await read({status:'unavailable',temporary}),{status:'unavailable',temporary});
  await assert.rejects(read({...fixture,temporary:fixture}),{code:'invalid_response'});
  await assert.rejects(read({...fixture,temporary:{...temporary,objectNames:['secret']}}),{code:'invalid_response'});
});


test('device cards only accept typed backup recovery fingerprints and epoch for an approved restore',async()=>{
 const recoveryIdentity={sourceRecoveryFingerprint:'a'.repeat(64),recipientRecoveryFingerprint:'b'.repeat(64),keyEpoch:2};
 const base={peerId:'peer',role:'recipient',state:'awaiting-artifact',sourceTrustExpiresAt:null,resumeAvailable:false,match:'not-verified',r2Restore:'envelope-ready'};
 const load=async(join)=>loadOwnerOverview({request:async(path)=>path==='/v1/nodes'?Response.json({nodes:[{...node,logicalJoins:[join]}]}):Response.json({events:[]})});
 const valid=await load({...base,recoveryIdentity:{...recoveryIdentity,recoveryPublic:'DO_NOT_FORWARD'}});
 assert.deepEqual(valid.nodes[0].logicalJoins[0].recoveryIdentity,recoveryIdentity);
 assert.equal(JSON.stringify(valid).includes('DO_NOT_FORWARD'),false);
 for(const join of [{...base,r2Restore:'not-started',recoveryIdentity},{...base,recoveryIdentity:{...recoveryIdentity,keyEpoch:0}},{...base,recoveryIdentity:{...recoveryIdentity,keyEpoch:2**32}},{...base,recoveryIdentity:{...recoveryIdentity,sourceRecoveryFingerprint:'<script>'}}]){
  assert.equal((await load(join)).nodes[0].logicalJoins[0].recoveryIdentity,undefined);
 }
});

test('KMS candidate exposes only a bound public proposal',async()=>{
 const {readOwnerKMSRegistration}=await import('../src/owner-client.ts');
 const proposal={workspace:'lab',node:'node-1',recipient:'a'.repeat(64),keyId:'b'.repeat(64),keyEpoch:1,expectedGeneration:0,bundles:{core:'c'.repeat(64)}};
 const candidate={proposal,expiresAt:Date.now()+60000};
 const request=async(path,init)=>{
  assert.equal(path,'/v1/owner/policy/kms-registration?node=node-1');
  assert.equal(init.method,'GET');
  return Response.json({candidate,registration:null});
 };
 assert.deepEqual(await readOwnerKMSRegistration('node-1','lab',{request}),{candidate,registration:null});
 for(const rejected of [{...candidate,proposal:{...proposal,node:'other'}},{...candidate,ciphertext:'not allowed'},{...candidate,proposal:{...proposal,bundles:{unknown:'c'.repeat(64)}}}]){
  await assert.rejects(readOwnerKMSRegistration('node-1','lab',{request:async()=>Response.json({candidate:rejected,registration:null})}));
 }
 assert.deepEqual(await readOwnerKMSRegistration('node-1','lab',{request:async()=>Response.json({candidate:null,registration:null})}),{candidate:null,registration:null});
});

test('workspace recovery readback is exact and never accepts foreign device or extra metadata', async () => {
  const {readOwnerWorkspaceRecoveryDeposit}=await import('../src/owner-client.ts');
  const workspace='lab';
  const proposal={scope:{workspace,purpose:'workspace-recovery',dataset:'db',sender:node.id,receiver:'workspace-recovery',keyId:'key',keyEpoch:1,recoveryFingerprint:'a'.repeat(64),envelopeSHA256:'b'.repeat(64)},enabled:true,expectedRevision:0};
  const read=(body:unknown)=>readOwnerWorkspaceRecoveryDeposit(node.id,workspace,{request:async(path,init)=>{
    assert.equal(path,'/v1/owner/policy/workspace-recovery?node='+node.id);
    assert.equal(init.method,'GET');assert.equal(init.mode,'same-origin');
    return Response.json(body);
  }});
  for(const status of ['ready','approved','awaiting-replica','verified','blocked','original-not-mirrored']){
    assert.deepEqual(await read({proposal,status}),{proposal,status});
  }
  assert.deepEqual(await read({proposal:null,status:'not-configured'}),{proposal:null,status:'not-configured'});
  for(const bad of [
    {proposal,status:'unknown'},{proposal:null,status:'verified'},
    {proposal:{...proposal,scope:{...proposal.scope,sender:'other'}},status:'ready'},
    {proposal:{...proposal,scope:{...proposal.scope,workspace:'other'}},status:'ready'},
    {proposal:{...proposal,scope:{...proposal.scope,envelopeSHA256:'invalid'}},status:'ready'},
    {proposal,status:'ready',plaintext:'not allowed'}
  ])await assert.rejects(read(bad),{code:'invalid_response'});
});


test('runtime observation is only retained for an exact bounded schema and active node',async()=>{
  const raw={physicalDelta:'off',r2Restore:'waiting-scratch',logicalSync:'waiting-restore',observedAt:node.createdAt};
  const read=async n=>(await loadOwnerOverview({request:async path=>path==='/v1/nodes'?Response.json({nodes:[n]}):Response.json({events:[]})})).nodes[0];
  assert.deepEqual((await read({...node,nativeRuntime:raw})).nativeRuntime,raw);
  assert.equal((await read({...node,nativeRuntime:{...raw,extra:'ignored?'}})).nativeRuntime,undefined);
  assert.equal((await read({...node,nativeRuntime:{...raw,r2Restore:'arbitrary error text'}})).nativeRuntime,undefined);
  assert.equal((await read({...node,nativeRuntime:{...raw,observedAt:-1}})).nativeRuntime,undefined);
  assert.equal((await read({...node,nativeRuntime:raw,revokedAt:node.createdAt})).nativeRuntime,undefined);
});

test('owner-configured Wick origin accepts only a canonical public HTTPS origin', async () => {
  const load=async (wickAdminOrigin:unknown,revokedAt:number|null=null)=>loadOwnerOverview({
    request:async path=>Response.json(path==='/v1/nodes'?{nodes:[{...node,wickAdminOrigin,revokedAt}]}:{events:[]}),
  });
  assert.equal((await load('https://wick.example.test')).nodes[0].wickAdminOrigin,'https://wick.example.test');
  for(const origin of ['javascript:alert(1)','http://example.com','https://x.example.com/path','https://x.example.com/','https://x.example.com?x=1','https://x.example.com#x','https://user@x.example.com','https://x.example.com:443','https://x.example.com:8443','https://127.0.0.1','https://x.local','https://x.internal','https://x.localhost','https://EXAMPLE.com','https://example.com\n',null]){
    assert.equal((await load(origin)).nodes[0].wickAdminOrigin,undefined);
  }
  assert.equal((await load('https://wick.example.test',node.createdAt)).nodes[0].wickAdminOrigin,undefined);
});

test('ordinary inventory avoids audit read and reports rate limiting explicitly', async () => {
  const paths:string[]=[];
  const result=await loadOwnerOverview({includeAudit:false,request:async path=>{
    paths.push(String(path));return Response.json({nodes:[node]});
  }});
  assert.deepEqual(paths,['/v1/nodes']);
  assert.deepEqual(result.events,[]);
  await assert.rejects(loadOwnerOverview({includeAudit:false,request:async()=>new Response(null,{status:429})}),{code:'rate_limited'});
});

test('restore diagnostic reasons are allowlisted and only included on unavailable evidence', async()=>{
 const join={peerId:'peer',role:'recipient',state:'awaiting-artifact',sourceTrustExpiresAt:null,resumeAvailable:false,match:'not-verified',r2Restore:'restore-evidence-unavailable'};
 const load=async(j)=>loadOwnerOverview({request:async(path)=>path==='/v1/nodes'?Response.json({nodes:[{...node,logicalJoins:[j]}]}):Response.json({events:[]})});
 assert.equal((await load({...join,r2RestoreReason:'source-evidence-timeout'})).nodes[0].logicalJoins[0].r2RestoreReason,'source-evidence-timeout');
 assert.equal((await load({...join,r2RestoreReason:'PRIVATE_PROVIDER_ERROR'})).nodes[0].logicalJoins[0].r2RestoreReason,undefined);
 assert.equal((await load({...join,r2Restore:'not-started',r2RestoreReason:'source-evidence-timeout'})).nodes[0].logicalJoins[0].r2RestoreReason,undefined);
 assert.equal((await load({...join,r2RestoreReason:'restore-status-timeout',r2RestoreRowObservation:'recorded-expired'})).nodes[0].logicalJoins[0].r2RestoreRowObservation,'recorded-expired');
 assert.equal((await load({...join,r2RestoreRowObservation:'PRIVATE_PROVIDER_ERROR'})).nodes[0].logicalJoins[0].r2RestoreRowObservation,undefined);
 assert.equal((await load({...join,r2Restore:'resume-required',r2RestoreRowObservation:'recorded-expired'})).nodes[0].logicalJoins[0].r2RestoreRowObservation,undefined);
});

test('audit log accepts backup request events and unknown future kinds, still rejects malformed rows', async () => {
  const at = 1_760_000_000_000;
  const events = [
    { operation: 'backup_v2.run_requested', target: 'node-1', reference: '0b6c1d2e-3f40-4a5b-8c7d-9e0f1a2b3c4d', at },
    { operation: 'backup_v2.status_requested', target: 'node-1', reference: 'r-2', at },
    { operation: 'node.revocation_complete', target: 'node-1', reference: null, at },
    { operation: 'changes.committed', target: 'node-2', reference: null, at },
  ];
  const read = await loadOwnerAudit({ request: async () => Response.json({ events }) });
  assert.deepEqual(read.map(e => e.operation), events.map(e => e.operation));
  for (const operation of ['', 'Backup Now', 'a.b.c', 'x'.repeat(40) + '.y', 7]) {
    await assert.rejects(loadOwnerAudit({ request: async () => Response.json({ events: [{ ...events[0], operation }] }) }), (e: any) => (e.code ?? e.message) === 'invalid_response');
  }
});
