import assert from 'node:assert/strict'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import registryWorker, { Registry, handle } from '../src/index.ts'
import { GATE_MACHINE_PREFIX } from '../src/device-proof.ts'
import { machineFetch, withMachineIngress } from '../src/machine-ingress.ts'
import { digest, encode, enrollmentInput } from '../src/auth.ts'
import { deviceProofInput } from '../src/device-proof.ts'

const machine = 'https://devices.example.test'
const owner = 'https://gate.example.test'
const nodePath = '/v1/nodes/node-a/heartbeat'
const workspace = 'test-workspace'
const defaultIP = '203.0.113.2'

function request(path, { origin = machine, method = 'POST', ip = defaultIP, body = '{}', headers = {} } = {}) {
  return new Request(origin + path, {
    method,
    headers: { 'content-type': 'application/json', ...(ip === null ? {} : { 'cf-connecting-ip': ip }), ...headers },
    body: method === 'POST' ? body : undefined,
  })
}

function fixture() {
  const rateKeys = []
  const forwarded = []
  const env = {
    GATE_MACHINE_INGRESS_ENABLED: 'true', GATE_MACHINE_ORIGIN: machine, DASHBOARD_ORIGIN: owner,
    NODE_REQUEST_AUTH: 'proof-v1', WORKSPACE_ID: workspace,
    GATE_MACHINE_RATE_LIMITER: { limit: ({ key }) => (rateKeys.push(key), { success: true }) },
    REGISTRY: {
      idFromName(id) { assert.equal(id, workspace); return 'fake-id' },
      get(id) {
        assert.equal(id, 'fake-id')
        return { fetch(req) { forwarded.push(req); return Response.json({}, { status: 201 }) } }
      },
    },
  }
  return { env, rateKeys, forwarded }
}

test('only the dedicated HTTPS machine origin and exact POST routes enter the relay', async () => {
  const { env, forwarded, rateKeys } = fixture()
  const rejected = [
    request('/v1/enroll', { method: 'GET' }),
    request('/v1/enroll', { method: 'OPTIONS' }),
    request('/v1/enroll', { origin: owner }),
    request('/v1/enroll', { origin: 'http://devices.example.test' }),
    request('/v1/enroll', { origin: 'https://alternate.example.test' }),
    ...['/v1/enroll?', '/v1/enroll?scope=test', '/v1/enroll/', '/v1/nodes/node-a/heartbeat/extra',
      '/v1/nodes', '/v1/audit', '/v1/pairings', '/v1/nodes/node-a/poll', '/v1/nodes/node-a/ack',
      '/v1/nodes/node-a/commands', '/v1/nodes/node-a/revoke', '/v1/nodes/node-a/sync-now', '/v1/key-release', '/v1/snapshot',
      GATE_MACHINE_PREFIX + '/v1/enroll'].map(path => request(path)),
  ]
  for (const req of rejected) assert.equal((await machineFetch(req, env)).status, 404, req.url)
  assert.deepEqual(rateKeys, [])
  assert.equal(forwarded.length, 0)

  const payload = '{ "version": "fixture" }'
  const req = request(nodePath, {
    ip: '2001:0DB8:0:0::1', body: payload,
    headers: { authorization: 'Bearer fixture', 'x-wick-device-proof': 'fixture', 'x-wick-sequence': '7',
      'x-wick-gate-machine-workspace': 'ignored-client-value' },
  })
  assert.equal((await machineFetch(req, env)).status, 201)
  const target = forwarded[0]
  assert.equal(target.url, machine + GATE_MACHINE_PREFIX + nodePath)
  assert.equal(target.headers.get('x-wick-gate-machine-workspace'), workspace)
  assert.equal(target.headers.get('x-wick-device-proof'), 'fixture')
  assert.equal(target.headers.get('x-wick-sequence'), '7')
  assert.equal(await target.text(), payload)
  assert.deepEqual(rateKeys, [workspace + ':heartbeat:2001:db8::1'])
})

test('activation, registry binding, client address and rate-limit configuration fail closed', async () => {
  const { env, rateKeys, forwarded } = fixture()
  assert.equal((await machineFetch(request('/v1/enroll'), { ...env, GATE_MACHINE_INGRESS_ENABLED: undefined })).status, 404)
  assert.equal((await machineFetch(request('/v1/enroll'), { ...env, GATE_MACHINE_ORIGIN: owner })).status, 404)
  assert.equal((await machineFetch(request('/v1/enroll'), { ...env, GATE_MACHINE_ORIGIN: machine + '/' })).status, 404)
  for (const overrides of [{ NODE_REQUEST_AUTH: 'legacy' }, { NODE_REQUEST_AUTH: undefined },
    { WORKSPACE_ID: 'not a scope' }, { REGISTRY: undefined }, { GATE_MACHINE_RATE_LIMITER: undefined }]) {
    assert.equal((await machineFetch(request('/v1/enroll'), { ...env, ...overrides })).status, 503)
  }
  for (const ip of [null, '', '203.0.113.256', '203.0.113.2,203.0.113.5', '2a06:98c0:3600::103']) {
    const req = request('/v1/enroll', { ip, headers: { 'x-forwarded-for': defaultIP } })
    assert.equal((await machineFetch(req, env)).status, 403)
  }
  assert.deepEqual(rateKeys, [])
  for (const limit of [() => null, () => { throw Error('fixture') }]) {
    assert.equal((await machineFetch(request('/v1/enroll'), { ...env, GATE_MACHINE_RATE_LIMITER: { limit } })).status, 503)
  }
  const rateDenied = await machineFetch(request('/v1/enroll'), {
    ...env, GATE_MACHINE_RATE_LIMITER: { limit: () => ({ success: false }) },
  })
  assert.equal(rateDenied.status, 429)
  assert.equal(rateDenied.headers.get('retry-after'), '60')
  assert.equal(rateDenied.headers.get('cache-control'), 'no-store')
  assert.equal(forwarded.length, 0)
})

test('combined entrypoint never falls back from a machine request to owner Access', async () => {
  const { env, forwarded } = fixture()
  const calls = []
  const ownerIngress = { fetch(req, _env, ctx) { calls.push([req.url, ctx]); return new Response(null, { status: 401 }) } }
  const gate = withMachineIngress(ownerIngress)
  const ctx = {}
  assert.equal((await gate.fetch(request('/v1/nodes', { origin: owner, method: 'GET' }), env, ctx)).status, 401)
  assert.equal((await gate.fetch(request('/v1/pairings'), env, ctx)).status, 404)
  assert.equal((await gate.fetch(request('/v1/enroll'), { ...env, GATE_MACHINE_INGRESS_ENABLED: 'false' }, ctx)).status, 404)
  assert.equal((await gate.fetch(request('/v1/nodes', { origin: 'https://preview.example.test' }), env, ctx)).status, 404)
  assert.deepEqual(calls, [[owner + '/v1/nodes', ctx]])
  assert.equal(forwarded.length, 0)
  assert.equal((await registryWorker.fetch(request(GATE_MACHINE_PREFIX + '/v1/enroll'), env)).status, 404)
})

function realRegistry(ctxEnv) {
  const db = new DatabaseSync(':memory:')
  const sql = {
    exec(query, ...params) {
      const stmt = db.prepare(query)
      if (stmt.columns().length) return { toArray: () => stmt.all(...params) }
      stmt.run(...params)
      return { toArray: () => [] }
    },
  }
  const storage = {
    sql,
    transactionSync(fn) {
      db.exec('BEGIN IMMEDIATE')
      try { const out = fn(); db.exec('COMMIT'); return out }
      catch (err) { db.exec('ROLLBACK'); throw err }
    },
  }
  return { db, registry: new Registry({ storage }, ctxEnv) }
}

test('the same real registry accepts enrollment and signed heartbeat and rejects missing proof and replay', async t => {
  const { env, rateKeys } = fixture()
  const { db, registry } = realRegistry(env)
  t.after(() => db.close())
  env.REGISTRY.get = () => registry

  const keys = await crypto.subtle.generateKey({ name:'ECDSA', namedCurve:'P-256' }, true, ['sign','verify'])
  const publicKey = await crypto.subtle.exportKey('jwk', keys.publicKey)
  const fingerprint = await digest(JSON.stringify({ crv:'P-256', kty:'EC', x:publicKey.x, y:publicKey.y }))
  async function sign(input) {
    return encode(new Uint8Array(await crypto.subtle.sign({ name:'ECDSA', hash:'SHA-256' }, keys.privateKey, input)))
  }
  const pairing = await handle(request('/v1/pairings', {
    origin: owner, headers: { origin: owner }, body: JSON.stringify({ label:'Fixture device', fingerprint }),
  }), env, registry.store, { owner: async () => 'fixture-owner' })
  assert.equal(pairing.status, 201)
  const { ticket } = await pairing.json()
  const platform = 'linux'
  const proof = await sign(enrollmentInput(workspace, ticket, fingerprint, platform))
  const enrollment = { ticket, platform, fingerprint, publicKey, proof }
  const enrolled = await machineFetch(request('/v1/enroll', { body: JSON.stringify(enrollment) }), env)
  assert.equal(enrolled.status, 201, await enrolled.clone().text())
  assert.equal((await machineFetch(request('/v1/enroll', { body: JSON.stringify(enrollment) }), env)).status, 401)
  const { token, node } = await enrolled.json()
  const path = '/v1/nodes/' + node.id + '/heartbeat'
  const body = '{ "version": "synthetic" }'
  const headers = { authorization:'Bearer ' + token, 'x-wick-sequence':'1' }
  assert.equal((await machineFetch(request(path, { body, headers }), env)).status, 401)
  headers['x-wick-device-proof'] = await sign(await deviceProofInput(workspace,node.id,'POST',path,'1',
    await digest(token),new TextEncoder().encode(body)))
  const heartbeat = () => machineFetch(request(path, { body, headers }), env)
  assert.equal((await heartbeat()).status, 200)
  assert.equal((await heartbeat()).status, 409)
  assert.equal(registry.store.get('node:' + node.id).version, 'synthetic')
  assert.deepEqual(new Set(rateKeys), new Set([workspace + ':enroll:' + defaultIP, workspace + ':heartbeat:' + defaultIP]))

  for (const changed of [{ NODE_REQUEST_AUTH:'legacy' }, { GATE_MACHINE_INGRESS_ENABLED:'false' },
    { WORKSPACE_ID:'other-workspace' }]) {
    const target = realRegistry({ ...env, ...changed })
    t.after(() => target.db.close())
    env.REGISTRY.get = () => target.registry
    assert.equal((await heartbeat()).status, 503)
  }
})

test('owner delta requests are opt-in, exact, proof-bound, idempotent and consumed by the same node', async t => {
  const { env } = fixture()
  const { db, registry } = realRegistry(env)
  t.after(() => db.close())
  env.REGISTRY.get = () => registry
  const ownerRequest = (path, {
    actor = 'fixture-owner', origin = owner, method = 'POST', payload = {}, overrides = {}, now = Date.now, wake,
  } = {}) => handle(request(path, {
    origin: owner, method, body: JSON.stringify(payload), headers: { origin },
  }), { ...env, ...overrides }, registry.store, { owner: async () => actor, now, wake })

  async function pair(label) {
    const keys = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify'])
    const publicKey = await crypto.subtle.exportKey('jwk', keys.publicKey)
    const fingerprint = await digest(JSON.stringify({crv:'P-256', kty:'EC', x:publicKey.x, y:publicKey.y}))
    const sign = async (input) => encode(new Uint8Array(await crypto.subtle.sign({
      name:'ECDSA', hash:'SHA-256',
    }, keys.privateKey, input)))
    const pairing = await ownerRequest('/v1/pairings', { payload: { label, fingerprint } })
    assert.equal(pairing.status, 201)
    const { ticket } = await pairing.json()
    const platform = 'linux'
    const proof = await sign(enrollmentInput(workspace, ticket, fingerprint, platform))
    const enrollment = await machineFetch(request('/v1/enroll', {
      body: JSON.stringify({ ticket, platform, fingerprint, publicKey, proof }),
    }), env)
    assert.equal(enrollment.status, 201)
    const { node, token } = await enrollment.json()
    const nodeHash = await digest(token)
    const path = '/v1/nodes/' + node.id + '/heartbeat'
    let sequence = 0
    const heartbeat = async (payload = {}, direct = false) => {
      const body = JSON.stringify({ version: 'fixture', ...payload })
      const headers = { authorization: 'Bearer ' + token, 'x-wick-sequence': String(++sequence) }
      headers['x-wick-device-proof'] = await sign(await deviceProofInput(workspace, node.id, 'POST', path,
        String(sequence), nodeHash, new TextEncoder().encode(body)))
      const beat = request(path, {body, headers})
      return direct ? registry.fetch(beat) : machineFetch(beat, env)
    }
    return { id: node.id, heartbeat }
  }

  const a = await pair('A')
  const b = await pair('B')
  const route = '/v1/nodes/' + a.id + '/sync-now'
  const listing = async () => (await ownerRequest('/v1/nodes', {method:'GET'})).json()

  // Explicitly switched off: refused, and the owner sees why.
  env.GATE_DELTA_SYNC_REQUESTS = 'false'
  assert.equal((await a.heartbeat({ deltaSyncReady: true })).status, 200)
  assert.equal((await ownerRequest(route)).status, 503)
  assert.equal((await listing()).nodes.find(({id}) => id === a.id).syncNow.status, 'unavailable')
  assert.equal((await listing()).infrastructure.syncReadyDevices,0)
  env.GATE_DELTA_SYNC_REQUESTS = 'yes'
  assert.equal((await ownerRequest(route)).status, 503)

  // Default (unset) is on once the machine ingress is configured.
  delete env.GATE_DELTA_SYNC_REQUESTS
  assert.equal((await listing()).nodes.find(({id}) => id === a.id).syncNow.status, 'not_ready')
  assert.equal((await ownerRequest(route)).status, 409)
  assert.equal((await a.heartbeat({ deltaSyncReady: true }, true)).status, 400)
  assert.equal((await ownerRequest(route)).status, 409)
  assert.equal((await a.heartbeat({ deltaSyncReady: true })).status, 200)
  assert.equal((await b.heartbeat({ deltaSyncReady: true })).status, 200)
  assert.equal((await listing()).nodes.find(({id}) => id === a.id).syncNow.status, 'ready')
  assert.equal((await listing()).infrastructure.syncReadyDevices,2)
  const expiredOverview=await (await ownerRequest('/v1/nodes',{method:'GET',now:()=>Date.now()+121000})).json()
  assert.equal(expiredOverview.infrastructure.syncReadyDevices,0)
  assert.equal((await ownerRequest(route, {actor:null})).status, 401)
  assert.equal((await ownerRequest(route, {origin:'https://wrong.example.test'})).status, 403)
  assert.equal((await ownerRequest(route, {overrides:{DASHBOARD_MODE:'readonly'}})).status, 403)
  assert.equal((await ownerRequest(route, {payload:{mode:'full'}})).status, 400)
  assert.equal((await ownerRequest(route + '?mode=full')).status, 400)
  assert.equal((await ownerRequest(route, {now:() => Date.now() + 121_000})).status, 409)

  // Advisory alarm scheduling may yield, but must not extend the two-minute
  // signed readiness window or enqueue an owner job after it expires.
  let observed=Date.now()
  const delayed=await ownerRequest(route,{now:()=>observed,overrides:{GATE_DEVICE_WAKE_ENABLED:'true'},
    wake:{prepare:async()=>{observed+=121_000},send:async()=>{assert.fail('stale readiness woke a device')}}})
  assert.equal(delayed.status,409)
  assert.equal(registry.store.get('sync-now:'+a.id),undefined)
  assert.equal(registry.store.get('wake-revision:'+a.id),undefined)
  const first = await ownerRequest(route)
  assert.equal(first.status, 202)
  const { syncRequest } = await first.json()
  assert.deepEqual(Object.keys(syncRequest), ['id', 'kind', 'expiresAt'])
  assert.equal(syncRequest.kind, 'delta')
  const duplicate = await ownerRequest(route)
  assert.equal(duplicate.status, 200)
  assert.deepEqual((await duplicate.json()).syncRequest, syncRequest)
  assert.equal((await listing()).nodes.find(({id}) => id === a.id).syncNow.status, 'pending')

  const outOfScope = await b.heartbeat({deltaSyncReady:true, syncReceipt:{id: syncRequest.id,result:'published'}})
  assert.deepEqual((await outOfScope.json()).syncReceiptStatus, 'expired')
  const notReady = await a.heartbeat({deltaSyncReady:false})
  assert.equal((await listing()).infrastructure.syncReadyDevices,1)
  assert.equal((await notReady.json()).syncRequest, undefined)
  assert.equal((await ownerRequest(route)).status, 409)
  const runtime = {nativeRuntime:{physicalDelta:'cycle-verified',r2Restore:'off',logicalSync:'off'}}
  const firstWake = await (await a.heartbeat(runtime)).json()
  assert.deepEqual(firstWake.syncWake,syncRequest)
  assert.equal(firstWake.syncRequest,undefined)
  assert.equal(registry.store.get('sync-now:'+a.id).deliveredAt,null)
  assert.equal((await listing()).infrastructure.syncReadyDevices,1)
  assert.equal((await (await b.heartbeat(runtime)).json()).syncWake,undefined)
  assert.deepEqual((await (await a.heartbeat(runtime)).json()).syncWake,syncRequest)
  const storedJob=registry.store.get('sync-now:'+a.id)
  registry.store.put('sync-now:'+a.id,{...storedJob,expiresAt:Date.now()-1})
  assert.equal((await (await a.heartbeat(runtime)).json()).syncWake,undefined)
  registry.store.put('sync-now:'+a.id,storedJob)
  for (let i = 0; i < 2; i++) {
    const delivery = await a.heartbeat({deltaSyncReady:true})
    assert.deepEqual((await delivery.json()).syncRequest, syncRequest)
  }
  assert.equal((await a.heartbeat({deltaSyncReady:true, syncReceipt:{id:syncRequest.id,result:'queued'}})).status, 400)
  for (let i = 0; i < 2; i++) {
    const receipt = await a.heartbeat({deltaSyncReady:true, syncReceipt:{id:syncRequest.id,result:'published'}})
    const content = await receipt.json()
    assert.equal(content.syncReceiptStatus, 'recorded')
    assert.equal(content.syncRequest, undefined)
  }
  assert.equal((await a.heartbeat({deltaSyncReady:true, syncReceipt:{id:syncRequest.id,result:'failed'}})).status, 409)
  assert.equal((await listing()).nodes.find(({id}) => id === a.id).syncNow.status, 'published')
  assert.equal((await ownerRequest(route)).status, 429)
  const history = await ownerRequest('/v1/audit', {method:'GET'})
  assert.deepEqual((await history.json()).events.filter(x => x.operation.startsWith('sync.')).map(x => x.operation),
    ['sync.published', 'sync.requested'])
  // A revoked proof cannot recover a retained pending wake.
  registry.store.put('sync-now:'+a.id,{...storedJob,result:null,expiresAt:Date.now()+300_000})
  const aNode=registry.store.get('node:'+a.id)
  registry.store.put('node:'+a.id,{...aNode,revokedAt:Date.now()})
  assert.equal((await a.heartbeat(runtime)).status,401)
})

test("KMS unlock machine route is exact default-off and owner origin denied; response contains only encrypted scope",async()=>{
 const {env}=fixture(),calls=[];
 const scoped={...env,GATE_KMS_CORE_RELEASE_ENABLED:"true",ENROLLED_SYNC_CHUNK_IDENTITY:"true",KMS_NODE_APPROVAL:{
  requestRoutine(i,c){calls.push([i,c]);return {result:{id:"fixture",status:"pending",expiresAt:Date.now()+1000,signer:{raw:"not forwarded"}}}},
  releaseRoutine(i,c,p,s){calls.push([i,c,p,s]);return {result:{status:"released",id:i.id,scope:i.scope,keyId:i.keyId,keyEpoch:i.keyEpoch,ciphertext:"A".repeat(1600),receiptSignature:"B".repeat(86),expiresAt:Date.now()+1000,extra:"not forwarded"}}}
 }};
 const req=(action,over={})=>new Request(machine+"/v1/kms-unlock/"+action,{method:"POST",headers:{"cf-connecting-ip":defaultIP,"Wick-KMS-Intent":encode(new TextEncoder().encode(JSON.stringify({workspace,actor_node:"node-a",action:action==="request"?"request_routine_unlock":"consume_routine_unlock",id:"fixture",scope:"core",keyId:"a".repeat(64),keyEpoch:1}))),"Wick-KMS-Credential":encode(new TextEncoder().encode(JSON.stringify({nodeId:"node-a"}))),...(action==="release"?{"Wick-KMS-Session-Public":"A".repeat(1622),"Wick-KMS-Session-Signature":"B".repeat(86)}:{}),...over}});
 assert.equal((await machineFetch(req("request"),env)).status,404);
 assert.equal((await machineFetch(req("request"),{...scoped,ENROLLED_SYNC_CHUNK_IDENTITY:"false"})).status,503);
 assert.equal((await machineFetch(req("request",{origin:owner}),scoped)).status,403);
 const gate=withMachineIngress({fetch:()=>new Response("owner", {status:200})});
 assert.equal((await gate.fetch(new Request(owner+"/v1/kms-unlock/request",{method:"POST"}),scoped,{})).status,404);
 assert.equal(calls.length,0);
 const r=await machineFetch(req("request"),scoped);assert.equal(r.status,200);const v=await r.json();assert.deepEqual(Object.keys(v),["id","status","expiresAt"]);
 const released=await machineFetch(req("release"),scoped);assert.equal(released.status,200);const b=await released.json();assert.ok(b.ciphertext);assert.ok(b.receiptSignature);assert.equal(Object.hasOwn(b,"extra"),false);assert.equal(calls.length,2);
});

test("KMS registration stages exact opaque ciphertext only on the enabled device route",async()=>{
 const {env}=fixture(),calls=[];
 const proposal={workspace,node:"node-a",recipient:"a".repeat(64),keyId:"b".repeat(64),keyEpoch:1,expectedGeneration:0,bundles:{core:"c".repeat(64)}};
 const intent={action:"stage_kms_registration",workspace,actor_node:"node-a",proposal};
 const body=JSON.stringify({core:"A".repeat(1600)});
 const scoped={...env,GATE_KMS_REGISTRATION_ENABLED:"true",ENROLLED_SYNC_CHUNK_IDENTITY:"true",KMS_NODE_APPROVAL:{
  stageRegistration(i,c,b){calls.push([i,c,b]);return {result:{proposal,expiresAt:Date.now()+1000,ciphertext:"never returned"}}},
 }};
 const req=(over={},route="/v1/kms-unlock/register")=>new Request(machine+route,{method:"POST",body,headers:{
  "cf-connecting-ip":defaultIP,"content-type":"application/json","content-length":String(body.length),
  "Wick-KMS-Intent":encode(new TextEncoder().encode(JSON.stringify(intent))),
  "Wick-KMS-Credential":encode(new TextEncoder().encode(JSON.stringify({nodeId:"node-a"}))),...over,
 }});
 assert.equal((await machineFetch(req(),env)).status,404);
 assert.equal((await machineFetch(req(),{...scoped,ENROLLED_SYNC_CHUNK_IDENTITY:"false"})).status,503);
 assert.equal((await machineFetch(req({origin:owner}),scoped)).status,403);
 assert.equal((await machineFetch(req({"content-length":"9999"}),scoped)).status,403);
 assert.equal(calls.length,0);
 const res=await machineFetch(req(),scoped);assert.equal(res.status,200);
 const result=await res.json();assert.deepEqual(result.proposal,proposal);
 assert.equal(Object.hasOwn(result,"ciphertext"),false);
 assert.deepEqual(calls[0][2],{core:"A".repeat(1600)});
});

test('physical setup machine ingress serializes exact Go canonical response bytes',async()=>{
  const {env,forwarded}=fixture();
  const proposalSHA256='a'.repeat(64),actor_node='node-a';
  const credential={nodeId:actor_node,token:'fixture',sequence:1,proof:'A'.repeat(86)};
  const provisioning='fixture<>&\u2028\u2029';
  let readResult:any={proposalSHA256,workspace,actor_node,provisioning};
  let proposeResult:any={proposalSHA256,status:'approved'};
  // Deliberately return provider properties in a different order.
  let calls=0;
  const configured={...env,ENROLLED_SYNC_CHUNK_IDENTITY:'true',GATE_OWNER_POLICY_STEPUP_ENABLED:'true',
    GATE_PHYSICAL_DELTA_OWNER_ENABLED:'true',BASELINE_POLICY_DELIVERY:{
      async read(intent,cred){
        calls++;assert.deepEqual(intent,{action:'read_physical_setup',workspace,actor_node,proposalSHA256});
        assert.deepEqual(cred,credential);return readResult;
      },
      async proposePhysical(intent,cred,proposal){
        calls++;assert.deepEqual(intent,{action:'propose_physical_setup',workspace,actor_node,proposalSHA256});
        assert.deepEqual(cred,credential);assert.deepEqual(proposal,{fixture:true});return proposeResult;
      },
    }};
  const req=(action:string,origin=machine)=>request('/v1/backup-setup/read',{origin,
    body:action==='read_physical_setup'?'':'{"fixture":true}',headers:{
      'content-length':action==='read_physical_setup'?'0':String(Buffer.byteLength('{"fixture":true}')),
      'Wick-Chunk-Intent':encode(new TextEncoder().encode(JSON.stringify({action,workspace,actor_node,proposalSHA256}))),
      'Wick-Chunk-Credential':encode(new TextEncoder().encode(JSON.stringify(credential))),
    }});
  const read=await machineFetch(req('read_physical_setup'),configured);
  assert.equal(read.status,200);
  assert.equal(read.headers.get('content-type'),'application/json');
  assert.equal(read.headers.get('cache-control'),'no-store');
  assert.equal(await read.text(),`{"workspace":"${workspace}","actor_node":"${actor_node}","proposalSHA256":"${proposalSHA256}","provisioning":"fixture\\u003c\\u003e\\u0026\\u2028\\u2029"}`);
  const proposed=await machineFetch(req('propose_physical_setup'),configured);
  assert.equal(proposed.status,200);
  assert.equal(proposed.headers.get('content-type'),'application/json');
  assert.equal(proposed.headers.get('cache-control'),'no-store');
  assert.equal(await proposed.text(),`{"status":"approved","proposalSHA256":"${proposalSHA256}"}`);
  for(const invalid of [
    {...readResult,extra:'private-provider-field'},
    {...readResult,actor_node:'other'},
    {...readResult,workspace:'other'},
    {...readResult,proposalSHA256:'b'.repeat(64)},
  ]){
    readResult=invalid;
    assert.equal((await machineFetch(req('read_physical_setup'),configured)).status,403);
  }
  for(const invalid of [
    {proposalSHA256,status:'approved',extra:'private-provider-field'},
    {proposalSHA256,status:['approved']},
    {proposalSHA256:'b'.repeat(64),status:'approved'},
  ]){
    proposeResult=invalid;
    assert.equal((await machineFetch(req('propose_physical_setup'),configured)).status,403);
  }
  assert.equal(calls,9);
  assert.equal(forwarded.length,0);
});

test("fixed rebaseline source routes are machine-only, default off and bounded to exact proof/response",async()=>{
 const {env,rateKeys}=fixture(),op="a".repeat(64),hash="b".repeat(64);
 let calls=0,result:any={proposalSHA256:hash,status:"awaiting-owner"};
 const scoped={...env,ENROLLED_SYNC_CHUNK_IDENTITY:"true",GATE_OWNER_POLICY_STEPUP_ENABLED:"true",
     GATE_REBASELINE_OWNER_SETUP_ENABLED:"true",REBASELINE_SOURCE_NODE_ID:"node-a",BASELINE_POLICY_DELIVERY:{
       rebaselineSource(i,c,b){calls++;
         assert.equal(JSON.parse(i).actor_node,JSON.parse(c).nodeId);
         assert.ok(b instanceof Uint8Array||b===undefined);
         return JSON.stringify(result);
         }}};
 function req(operation:string,intent:any,body?:string,over={}){
  const cred={nodeId:intent.actor_node,token:"A".repeat(43),sequence:1,proof:"B".repeat(86)};
  return request("/v1/device/rebaseline-source/"+operation,{body,headers:{"Wick-Chunk-Intent":
        Buffer.from(JSON.stringify(intent)).toString("base64url"),"Wick-Chunk-Credential":
        Buffer.from(JSON.stringify(cred)).toString("base64url"),...(body===undefined?{"content-length":"0"}:{
          "content-length":String(Buffer.byteLength(body))})},...over});
 }
 const propose={action:"propose_rebaseline_candidate",workspace,actor_node:"node-a",candidateSHA256:hash};
 const setup={action:"read_rebaseline_setup",workspace,actor_node:"node-a",operationId:op,proposalSHA256:hash};
 assert.equal((await machineFetch(req("propose",propose,"{}"),env)).status,404);
   assert.equal(calls,0);
 assert.equal((await machineFetch(req("propose",propose,"{}"),{...scoped,GATE_REBASELINE_OWNER_SETUP_ENABLED:
     "false"})).status,404);
   assert.equal(calls,0);
 assert.equal((await machineFetch(req("propose",{...propose,actor_node:"validator"},"{}"),scoped)).status,403);
   assert.equal(calls,0);
 assert.equal((await machineFetch(req("setup",setup,"unexpected"),scoped)).status,403);
   assert.equal(calls,0);
 assert.equal((await machineFetch(req("propose",propose,"{}"),{...scoped,GATE_MACHINE_RATE_LIMITER:{limit:()=>({
         success:false})}})).status,429);
   assert.equal(calls,0);
 const valid=await machineFetch(req("propose",propose,"{}"),scoped);
   assert.equal(valid.status,200);
   assert.deepEqual(await valid.json(),result);
   assert.equal(calls,1);
 const ack={action:"read_rebaseline_candidate_ack",workspace,actor_node:"node-a",operationId:op,preparationSHA256:hash,priorPhysicalProvisionSHA256:hash,candidateSHA256:hash};
 result={status:"recorded-current",proposalSHA256:hash};
 assert.equal((await machineFetch(req("ack",ack,""),env)).status,404);
 const ackResponse=await machineFetch(req("ack",ack,""),scoped);assert.equal(ackResponse.status,200);assert.deepEqual(await ackResponse.json(),result);
 result={status:"recorded-expired",proposalSHA256:hash};assert.equal((await machineFetch(req("ack",ack,""),scoped)).status,200);
 result={status:"not-recorded"};assert.equal((await machineFetch(req("ack",ack,""),scoped)).status,200);
 for(const invalid of [{...result,proposalSHA256:hash},{status:"recorded-current"},{status:"approved",proposalSHA256:hash},{status:"recorded-expired",proposalSHA256:hash,raw:"secret"}]){result=invalid;assert.equal((await machineFetch(req("ack",ack,""),scoped)).status,403)}
 const beforeAck=calls;
 for(const invalid of [{...ack,actor_node:"validator"},{...ack,candidateSHA256:"bad"},{...ack,extra:true},Object.fromEntries(Object.entries(ack).reverse())])assert.equal((await machineFetch(req("ack",invalid,""),scoped)).status,403);
 assert.equal((await machineFetch(req("ack",ack,"{}"),scoped)).status,403);assert.equal(calls,beforeAck);
 const recover={action:"recover_expired_rebaseline_preparation",workspace,actor_node:"node-a",
   operationId:op,preparationSHA256:hash,priorPhysicalProvisionSHA256:hash,expiresAt:1};
 result={status:"expired-unsigned-abandoned",operationId:op,preparationSHA256:hash};
 assert.equal((await machineFetch(req("recover_expired",recover,"{}"),env)).status,404);
 assert.equal((await machineFetch(req("recover_expired",recover,"{}"),scoped)).status,200);
 result={status:"retained",operationId:op,preparationSHA256:hash};
 assert.equal((await machineFetch(req("recover_expired",recover,"{}"),scoped)).status,403);
 result={...result,proposalSHA256:hash};
 assert.equal((await machineFetch(req("recover_expired",recover,"{}"),scoped)).status,200);
 result={...result,preparationSHA256:"c".repeat(64)};
 assert.equal((await machineFetch(req("recover_expired",recover,"{}"),scoped)).status,403);
 result={...result,preparationSHA256:hash,secret:"no"};
 assert.equal((await machineFetch(req("recover_expired",recover,"{}"),scoped)).status,403);
 result={approval:{secret:"unexpected"},package:{trust:"t",policy:"p",owner_public_der:"d"}};
 assert.equal((await machineFetch(req("setup",setup,""),scoped)).status,403);
 const wrapper=withMachineIngress({fetch:()=>{throw Error("must not route owner");
       }});
 assert.equal((await wrapper.fetch(req("setup",setup,"",{origin:owner}),scoped as any,{} as any)).status,404);
 assert.ok(rateKeys.length>0);
});

test("validator ingress accepts only exact staged operation and digest, never source or owner origin",async()=>{
 const {env}=fixture(),operationId="a".repeat(64),digest64="b".repeat(64);
 const resultBytes=new Uint8Array(1024).fill(2),chunkSHA256=Buffer.from(await crypto.subtle.digest("SHA-256",resultBytes)).toString("hex");
 let calls=0,result:any={permit:null};
 const scoped={...env,ENROLLED_SYNC_CHUNK_IDENTITY:"true",GATE_OWNER_POLICY_STEPUP_ENABLED:"true",
     GATE_REBASELINE_OWNER_SETUP_ENABLED:"true",REBASELINE_SOURCE_NODE_ID:"source",REBASELINE_VALIDATOR_NODE_ID:
     "validator",JOIN_R2_ENVELOPE:{rebaselineValidation(op,i,c){calls++;
         assert.equal(JSON.parse(i).actor_node,JSON.parse(c).nodeId);
         return result instanceof Uint8Array?result:JSON.stringify(result);
         }}};
 const call=(op:string,i:Record<string,unknown>,over={})=>request("/v1/device/rebaseline-validation/"+op,{body:"",
     headers:{"content-length":"0","Wick-Rebaseline-Validation-Intent":
       Buffer.from(JSON.stringify(i)).toString("base64url"),"Wick-Rebaseline-Validation-Credential":
       Buffer.from(JSON.stringify({nodeId:i.actor_node,token:"A".repeat(43),sequence:1,proof:"B".repeat(86)})).toString("base64url")},...over});
 const poll={action:"rebaseline_validation_poll",workspace,actor_node:"validator",operationId,validatorNode:"validator"};
 assert.equal((await machineFetch(call("poll",poll),env)).status,404);
 assert.equal((await machineFetch(call("poll",{...poll,actor_node:"source",validatorNode:"source"}),scoped)).status,403);
 assert.equal((await machineFetch(call("poll",{...poll,arbitrary:"storage-path"}),scoped)).status,403);
   assert.equal(calls,0);
 assert.deepEqual(await (await machineFetch(call("poll",poll),scoped)).json(),{permit:null});
 const chunk={action:"rebaseline_validation_read_chunk",workspace,actor_node:"validator",operationId,permitSHA256:
     digest64,manifestSHA256:digest64,receiptSHA256:digest64,validatorNode:"validator",index:0,chunkSHA256};
 result=resultBytes;
 const good=await machineFetch(call("read_chunk",chunk),scoped);
   assert.equal(good.status,200);
   assert.deepEqual(new Uint8Array(await good.arrayBuffer()),resultBytes);
 result=new Uint8Array(1024);
   assert.equal((await machineFetch(call("read_chunk",chunk),scoped)).status,403);
 const wrapper=withMachineIngress({fetch:()=>{throw Error("must not hit owner");
       }});
   assert.equal((await wrapper.fetch(call("poll",poll,{origin:owner}),scoped as any,{} as any)).status,404);
});
test("same-node validator reaches poll/read/report only with both opt-ins; every denial names its code",async()=>{
 const {env}=fixture(),operationId="a".repeat(64),digest64="b".repeat(64);
 let result:any={permit:null},signerError="";
 const base={...env,ENROLLED_SYNC_CHUNK_IDENTITY:"true",GATE_OWNER_POLICY_STEPUP_ENABLED:"true",
     GATE_REBASELINE_OWNER_SETUP_ENABLED:"true",REBASELINE_SOURCE_NODE_ID:"node-a",REBASELINE_VALIDATOR_NODE_ID:"node-a",
     JOIN_R2_ENVELOPE:{rebaselineValidation(){if(signerError)throw Error(signerError);return JSON.stringify(result);}}};
 const same={...base,REBASELINE_AUTO_APPROVE:"true",REBASELINE_SAME_NODE_VALIDATION:"true"};
 const call=(op:string,i:Record<string,unknown>,body="")=>request("/v1/device/rebaseline-validation/"+op,{body,
     headers:{"content-length":String(body.length),...(body?{"content-type":"application/json"}:{}),
       "Wick-Rebaseline-Validation-Intent":Buffer.from(JSON.stringify(i)).toString("base64url"),
       "Wick-Rebaseline-Validation-Credential":Buffer.from(JSON.stringify({nodeId:i.actor_node,token:"A".repeat(43),
         sequence:1,proof:"B".repeat(86)})).toString("base64url")}});
 const poll={action:"rebaseline_validation_poll",workspace,actor_node:"node-a",operationId,validatorNode:"node-a"};
 const code=async(r:Response)=>{assert.equal(r.status,403);return (await r.json() as any).error;};
 // Detached default: the source can never poll as its own validator.
 assert.equal(await code(await machineFetch(call("poll",poll),base)),"rebaseline_denied:gate_validation_validator_is_source");
 assert.equal(await code(await machineFetch(call("poll",poll),{...same,REBASELINE_SAME_NODE_VALIDATION:"false"})),
     "rebaseline_denied:gate_validation_validator_is_source");
 assert.deepEqual(await (await machineFetch(call("poll",poll),same)).json(),{permit:null});
 const manifest={...poll,action:"rebaseline_validation_read_manifest",permitSHA256:digest64,manifestSHA256:digest64,
     receiptSHA256:digest64,validatorNode:"node-a"};
 delete (manifest as any).validatorNode;(manifest as any).validatorNode="node-a";
 signerError="rebaseline_denied:signer_no_permit";
 assert.equal(await code(await machineFetch(call("read_manifest",manifest),same)),"rebaseline_denied:signer_no_permit");
 const report="{}",reportSHA256=Buffer.from(await crypto.subtle.digest("SHA-256",new TextEncoder().encode(report))).toString("hex");
 const rep={...manifest,action:"rebaseline_validation_report",reportSHA256};
 delete (rep as any).validatorNode;(rep as any).validatorNode="node-a";delete (rep as any).reportSHA256;(rep as any).reportSHA256=reportSHA256;
 signerError="";result={status:"accepted",reportSHA256};
 assert.deepEqual(await (await machineFetch(call("report",rep,report),same)).json(),{status:"accepted",reportSHA256});
 // Gate-side failures are named too; unnamed signer errors stay opaque.
 assert.equal(await code(await machineFetch(call("poll",{...poll,actor_node:"node-b",validatorNode:"node-b"}),same)),
     "rebaseline_denied:gate_validation_not_configured_validator");
 assert.equal(await code(await machineFetch(call("poll",{...poll,arbitrary:"x"}),same)),"rebaseline_denied:gate_validation_intent_shape");
 signerError="storage exploded at /secret/path";
 assert.equal(await code(await machineFetch(call("poll",poll),same)),"rebaseline_unavailable");
 // Separate validator nodes keep every check with the same-node flags on.
 const detached={...same,REBASELINE_VALIDATOR_NODE_ID:"node-v"};
 signerError="";result={permit:null};
 assert.equal(await code(await machineFetch(call("poll",poll),detached)),"rebaseline_denied:gate_validation_not_configured_validator");
 assert.deepEqual(await (await machineFetch(call("poll",{...poll,actor_node:"node-v",validatorNode:"node-v"}),detached)).json(),{permit:null});
});

test("validator bulk: open_bulk returns a checked token; read_chunks is token-keyed, bounded and names every denial",async()=>{
 const {env}=fixture(),operationId="a".repeat(64),digest64="b".repeat(64),token="T".repeat(43);
 let bulkCalls:string[]=[],bulkResult:any=new Uint8Array(2048).fill(7),openResult:any={token,expiresAt:Math.floor(Date.now()/1000)+600,maxChunks:8};
 const scoped={...env,ENROLLED_SYNC_CHUNK_IDENTITY:"true",GATE_OWNER_POLICY_STEPUP_ENABLED:"true",
     GATE_REBASELINE_OWNER_SETUP_ENABLED:"true",REBASELINE_SOURCE_NODE_ID:"source",REBASELINE_VALIDATOR_NODE_ID:"validator",
     JOIN_R2_ENVELOPE:{rebaselineValidation(op:string){assert.equal(op,"open_bulk");return JSON.stringify(openResult);},
       rebaselineValidationBulk(raw:string){bulkCalls.push(raw);if(bulkResult instanceof Error)throw bulkResult;return bulkResult;}}};
 const open={action:"rebaseline_validation_open_bulk",workspace,actor_node:"validator",operationId,permitSHA256:digest64,
     manifestSHA256:digest64,receiptSHA256:digest64,validatorNode:"validator"};
 const openCall=(i:Record<string,unknown>)=>request("/v1/device/rebaseline-validation/open_bulk",{body:"",
     headers:{"content-length":"0","Wick-Rebaseline-Validation-Intent":Buffer.from(JSON.stringify(i)).toString("base64url"),
       "Wick-Rebaseline-Validation-Credential":Buffer.from(JSON.stringify({nodeId:i.actor_node,token:"A".repeat(43),
         sequence:1,proof:"B".repeat(86)})).toString("base64url")}});
 const code=async(r:Response)=>{assert.equal(r.status,403);return (await r.json() as any).error;};
 assert.deepEqual(await (await machineFetch(openCall(open),scoped)).json(),openResult);
 openResult={...openResult,maxChunks:64};
 assert.equal(await code(await machineFetch(openCall(open),scoped)),"rebaseline_denied:gate_validation_response_shape_open_bulk");
 const bulkCall=(h:unknown,body="")=>request("/v1/device/rebaseline-validation/read_chunks",{body,
     headers:{"content-length":String(body.length),"Wick-Rebaseline-Validation-Bulk":Buffer.from(typeof h==="string"?h:JSON.stringify(h)).toString("base64url")}});
 const range={operationId,token,start:0,count:2};
 // Route is off unless the validator flags and the signer bulk RPC exist.
 assert.equal((await machineFetch(bulkCall(range),env)).status,404);
 const good=await machineFetch(bulkCall(range),scoped);
   assert.equal(good.status,200);
   assert.equal(good.headers.get("content-type"),"application/octet-stream");
   assert.deepEqual(new Uint8Array(await good.arrayBuffer()),bulkResult);
   assert.deepEqual(bulkCalls,[JSON.stringify(range)]);
 assert.equal(await code(await machineFetch(bulkCall({...range,count:9}),scoped)),"rebaseline_denied:gate_bulk_header_shape");
 assert.equal(await code(await machineFetch(bulkCall({token,operationId,start:0,count:2}),scoped)),"rebaseline_denied:gate_bulk_header_shape");
 assert.equal(await code(await machineFetch(bulkCall({...range,path:"x"}),scoped)),"rebaseline_denied:gate_bulk_header_shape");
 assert.equal(await code(await machineFetch(bulkCall({...range,token:"short"}),scoped)),"rebaseline_denied:gate_bulk_header_shape");
 assert.equal(await code(await machineFetch(bulkCall("not json"),scoped)),"rebaseline_denied:gate_bulk_header_shape");
   assert.equal(bulkCalls.length,1);
 bulkResult=new Uint8Array(3*1048576);
 assert.equal(await code(await machineFetch(bulkCall(range),scoped)),"rebaseline_denied:gate_bulk_bytes_mismatch");
 bulkResult=Error("rebaseline_denied:signer_bulk_token_expired");
 assert.equal(await code(await machineFetch(bulkCall(range),scoped)),"rebaseline_denied:signer_bulk_token_expired");
 bulkResult=Error("provider detail /secret");
 assert.equal(await code(await machineFetch(bulkCall(range),scoped)),"rebaseline_unavailable");
});

test("approved validator assignment uses same registry heartbeat, no extra idle remote request or revoked hint",async t=>{
 const {env,rateKeys}=fixture(),g="a".repeat(64),source="source",validator="validator";
 Object.assign(env,{ENROLLED_SYNC_CHUNK_IDENTITY:"true",GATE_REBASELINE_OWNER_SETUP_ENABLED:"true",
     REBASELINE_SOURCE_NODE_ID:source,REBASELINE_VALIDATOR_NODE_ID:validator,SYNC_AUTHORITY_GRAPH_ID:g});
 const {db,registry}=realRegistry(env);
   t.after(()=>db.close());
   env.REGISTRY.get=()=>registry;
 const keys=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},true,["sign","verify"]),j=
   await crypto.subtle.exportKey("jwk",keys.publicKey),deviceKey={kty:"EC",crv:"P-256",x:j.x,y:j.y};
 const fingerprint=await digest(JSON.stringify({crv:"P-256",kty:"EC",x:j.x,y:j.y})),token="A".repeat(43),tokenHash=
   await digest(token),now=Date.now(),pub=Buffer.alloc(1216,3).toString("base64url"),recoveryFingerprint=
   Buffer.from(await crypto.subtle.digest("SHA-256",Buffer.alloc(1216,3))).toString("hex");
 const row={label:"fixture",platform:"linux",fingerprint,deviceKey,tokenHash,sequence:0,createdAt:now,
     requiresDeviceProof:true,lastSeen:now,revokedAt:null,version:null};
 const sourceKey=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},true,["sign","verify"]),sj=
   await crypto.subtle.exportKey("jwk",sourceKey.publicKey),sourceFingerprint=await digest(JSON.stringify({crv:
     "P-256",kty:"EC",x:sj.x,y:sj.y})),sourceRow={...row,id:source,fingerprint:sourceFingerprint,deviceKey:{crv:"P-256",kty:"EC",x:sj.x,y:sj.y}};
 registry.store.put("node:"+source,sourceRow);
   registry.store.put("node:"+validator,{...row,id:validator});
 registry.store.put("database-join:"+validator,{decision:{workspace,sourceNode:source,graphId:g},enrolledNodeId:
     validator,enrolledFingerprint:fingerprint,recipient:{nodeId:validator,fingerprint,recoveryPublic:pub,
       recoveryFingerprint},state:"verified"});
 const assignment={operationId:"c".repeat(64),proposalSHA256:"d".repeat(64),expiresAt:Math.floor(now/1000)+600};
 const privateReq=(op:string,a=assignment)=>new Request("https://internal.invalid/__wick-private/rebaseline/"+op,{
     method:"POST",headers:{"content-type":"application/json"},body:JSON.stringify({workspace,sourceNode:source,
       validatorNode:validator,graphId:g,assignment:a})});
 assert.equal((await registryWorker.fetch(privateReq("record-assignment"),env)).status,404);
 assert.equal((await registry.fetch(privateReq("record-assignment"))).status,200);
 assert.equal((await registry.fetch(privateReq("record-assignment",{...assignment,operationId:"f".repeat(64)}))).status,403);
 let seq=0;
 async function beat(node:string){
  const path="/v1/nodes/"+node+"/heartbeat",body=JSON.stringify({version:"fixture"}),s=String(++seq),proof=
    encode(new Uint8Array(await crypto.subtle.sign({name:"ECDSA",hash:"SHA-256"},(node===source?sourceKey:
    keys).privateKey,await deviceProofInput(workspace,node,"POST",path,s,tokenHash,new TextEncoder().encode(body)))));
  const res=await machineFetch(request(path,{body,headers:{authorization:"Bearer "+token,"x-wick-sequence":s,
        "x-wick-device-proof":proof}}),env);
    assert.equal(res.status,200);
    return res.json();
 }
 assert.deepEqual((await beat(validator)).rebaselineValidation,{operationId:assignment.operationId,proposalSHA256:
     assignment.proposalSHA256});
 assert.equal((await beat(source)).rebaselineValidation,undefined);
 assert.equal((await registry.fetch(privateReq("clear-assignment",{...assignment,operationId:"f".repeat(64)}))).status,403);
 assert.equal((await registry.fetch(privateReq("clear-assignment"))).status,200);
 assert.equal((await beat(validator)).rebaselineValidation,undefined);
 assert.equal((await registry.fetch(privateReq("record-assignment"))).status,200);
 registry.store.put("node:"+source,{...sourceRow,revokedAt:Date.now()});
 assert.equal((await beat(validator)).rebaselineValidation,undefined);
 assert.equal(rateKeys.length,4,"only actual existing heartbeats use limiter; no extra polling");
});

test("rebaseline approval staging states are named retryable 503s; other failures stay opaque 403",async()=>{
 const {env}=fixture(),op="a".repeat(64),hash="b".repeat(64);
 let thrown="rebaseline_staging_pending",calls=0;
 const scoped={...env,ENROLLED_SYNC_CHUNK_IDENTITY:"true",GATE_OWNER_POLICY_STEPUP_ENABLED:"true",
     GATE_REBASELINE_OWNER_SETUP_ENABLED:"true",REBASELINE_SOURCE_NODE_ID:"node-a",BASELINE_POLICY_DELIVERY:{
       rebaselineSource(){calls++;throw Error(thrown);}}};
 const req=(operation:string,action:string)=>{
  const intent={action,workspace,actor_node:"node-a",operationId:op,proposalSHA256:hash},
    cred={nodeId:"node-a",token:"A".repeat(43),sequence:1,proof:"B".repeat(86)};
  return request("/v1/device/rebaseline-source/"+operation,{body:"",headers:{"Wick-Chunk-Intent":
        Buffer.from(JSON.stringify(intent)).toString("base64url"),"Wick-Chunk-Credential":
        Buffer.from(JSON.stringify(cred)).toString("base64url"),"content-length":"0"}});
 };
 for(const name of ["rebaseline_staging_pending","rebaseline_staging_failed","rebaseline_staging_pending:chunk:chunk_denied:stage_slot_held",
   "rebaseline_staging_failed:envelope:key_envelope_not_authorized:stage_prior_policy"]){
  thrown=name;
  const r=await machineFetch(req("approval","read_rebaseline_approval"),scoped);
  assert.equal(r.status,503);
  assert.deepEqual(await r.json(),{error:name});
  assert.ok(Number(r.headers.get("retry-after"))>0);
  // The same name from any other operation is not passed through.
  assert.equal((await machineFetch(req("setup","read_rebaseline_setup"),scoped)).status,403);
 }
 thrown="rebaseline_approval_refused:auto_auto_sign_outcome_unknown";
 const refused=await machineFetch(req("approval","read_rebaseline_approval"),scoped);
 assert.equal(refused.status,409);
 assert.deepEqual(await refused.json(),{error:thrown});
 assert.equal((await machineFetch(req("setup","read_rebaseline_setup"),scoped)).status,403);
 for(const name of ["rebaseline_unavailable","rebaseline_staging_pending:Bad Text","rebaseline_staging_failed:","rebaseline_staging_failedx","boom","rebaseline_approval_refused:Bad Text","rebaseline_approval_refused:"]){
  thrown=name;
  const r=await machineFetch(req("approval","read_rebaseline_approval"),scoped);
  assert.equal(r.status,403);
  assert.deepEqual(await r.json(),{error:"rebaseline_unavailable"});
 }
 thrown="rebaseline_denied:not_ready_readiness-owner";
 const denied=await machineFetch(req("approval","read_rebaseline_approval"),scoped);
 assert.equal(denied.status,403);
 assert.deepEqual(await denied.json(),{error:thrown});
 assert.equal(calls,18);
});

test("a signed approval with the canonical base64url intent digest passes the Gate; each mismatch names itself",async()=>{
 const {canonicalRebaselineProposal,rebaselineAudience,rebaselineProposalSHA256}=await import("../../sync/rebaseline-approval.ts");
 const {env}=fixture(),H=(v:string)=>v.repeat(64),graphId=H("a"),operationId=H("b"),now=Math.floor(Date.now()/1000);
 const proposal=canonicalRebaselineProposal({version:1,signerAudience:rebaselineAudience,operationId,workspace,sourceNode:"node-a",
   dataset:"all",sender:"node-a",receiver:"node-a",graphId,prior:{baselineManifestSHA256:H("c"),baselineRootReceiptSHA256:H("d"),
   baselineCurrentReceiptSHA256:H("e"),baselinePolicySHA256:H("f"),baselineKeyId:"old-snapshot",baselineKeyEpoch:1,baselinePolicyEpoch:1,
   physicalPolicySHA256:H("0"),physicalChain:{workspace,sender:"node-a",receiver:"node-a",dataset:"sqlite-db",keyId:"old-delta",keyEpoch:2,
   graphId,rootReceiptSHA256:H("d"),policyEpoch:2},headGeneration:2,headReceiptSHA256:H("1")},target:{snapshotId:"rb-"+operationId,
   keyId:"rb-data-"+operationId,keyEpoch:3,policyEpoch:3,generation:1,envelopeSHA256:H("2"),sourceRecoveryFingerprint:H("3"),
   workspaceEnvelopeSHA256:H("4"),deltaKeyId:"rb-delta-"+operationId,deltaKeyEpoch:3,deltaEnvelopeSHA256:H("5"),deltaLocalWrappedSHA256:H("6"),
   maxChangedBytes:4<<20,maxCipherBytes:8<<20,requestIntervalMillis:4000,maxPlainBytes:256<<20,maxSpoolQuotaBytes:288<<20,
   maxScratchQuotaBytes:320<<20},validator:{nodeId:"light-node",proofFingerprint:Buffer.alloc(32,2).toString("base64url"),
   recoveryFingerprint:H("7"),mode:"detached-r2-restore-v1"},workspaceRecoveryFingerprint:H("8"),sourcePinSHA256:H("9"),
   schemaSHA256:H("a"),issuedAt:now-10,expiresAt:now+3600},workspace,now);
 const proposalSHA256=await rebaselineProposalSHA256(proposal);
 const good={proposal,witness:{proposalSHA256,intentDigest:Buffer.alloc(32,5).toString("base64url"),challengeDigest:H("c"),
   nonceDigest:H("d")},signature:"S".repeat(86)};
 let approval:any=good;
 const scoped={...env,SYNC_AUTHORITY_GRAPH_ID:graphId,ENROLLED_SYNC_CHUNK_IDENTITY:"true",GATE_OWNER_POLICY_STEPUP_ENABLED:"true",
     GATE_REBASELINE_OWNER_SETUP_ENABLED:"true",REBASELINE_SOURCE_NODE_ID:"node-a",BASELINE_POLICY_DELIVERY:{
       rebaselineSource(){return JSON.stringify({approval});}}};
 const req=(ref=proposalSHA256)=>{
  const intent={action:"read_rebaseline_approval",workspace,actor_node:"node-a",operationId,proposalSHA256:ref},
    cred={nodeId:"node-a",token:"A".repeat(43),sequence:1,proof:"B".repeat(86)};
  return request("/v1/device/rebaseline-source/approval",{body:"",headers:{"Wick-Chunk-Intent":
        Buffer.from(JSON.stringify(intent)).toString("base64url"),"Wick-Chunk-Credential":
        Buffer.from(JSON.stringify(cred)).toString("base64url"),"content-length":"0"}});
 };
 const ok=await machineFetch(req(),scoped);
 assert.equal(ok.status,200);
 assert.deepEqual((await ok.json() as any).approval.witness,good.witness);
 const expect=async(code:string,r:Request,over?:any)=>{const res=await machineFetch(r,over??scoped);
   assert.equal(res.status,403);assert.deepEqual(await res.json(),{error:"rebaseline_denied:"+code});};
 await expect("gate_approval_reference_mismatch",req(H("e")));
 await expect("gate_approval_graph_mismatch",req(),{...scoped,SYNC_AUTHORITY_GRAPH_ID:H("f")});
 approval={...good,witness:{...good.witness,intentDigest:H("e")}};
 await expect("gate_approval_witness_format",req());
 approval={...good,witness:{...good.witness,proposalSHA256:H("e")}};
 await expect("gate_approval_digest_mismatch",req(H("e")));
});

test("same-node validator assignment is recorded for the live source itself and reaches its heartbeat; off without the flag",async t=>{
 const {env}=fixture(),g="a".repeat(64),node="node-s";
 Object.assign(env,{ENROLLED_SYNC_CHUNK_IDENTITY:"true",GATE_REBASELINE_OWNER_SETUP_ENABLED:"true",
     REBASELINE_SOURCE_NODE_ID:node,REBASELINE_VALIDATOR_NODE_ID:node,SYNC_AUTHORITY_GRAPH_ID:g,
     REBASELINE_AUTO_APPROVE:"true",REBASELINE_SAME_NODE_VALIDATION:"true"});
 const {db,registry}=realRegistry(env);
   t.after(()=>db.close());
   env.REGISTRY.get=()=>registry;
 const keys=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},true,["sign","verify"]),j=
   await crypto.subtle.exportKey("jwk",keys.publicKey),deviceKey={kty:"EC",crv:"P-256",x:j.x,y:j.y};
 const fingerprint=await digest(JSON.stringify({crv:"P-256",kty:"EC",x:j.x,y:j.y})),token="A".repeat(43),tokenHash=
   await digest(token),now=Date.now();
 const row={id:node,label:"fixture",platform:"linux",fingerprint,deviceKey,tokenHash,sequence:0,createdAt:now,
     requiresDeviceProof:true,lastSeen:now,revokedAt:null,version:null};
 registry.store.put("node:"+node,row);
 const assignment={operationId:"c".repeat(64),proposalSHA256:"d".repeat(64),expiresAt:Math.floor(now/1000)+600};
 const privateReq=(op:string,a:any=assignment)=>new Request("https://internal.invalid/__wick-private/rebaseline/"+op,{
     method:"POST",headers:{"content-type":"application/json"},body:JSON.stringify({workspace,sourceNode:node,
       validatorNode:node,graphId:g,assignment:a})});
 // Without the same-node flag the pair itself is refused.
 env.REBASELINE_SAME_NODE_VALIDATION="false";
 assert.equal((await registry.fetch(privateReq("record-assignment"))).status,403);
 env.REBASELINE_SAME_NODE_VALIDATION="true";
 // Expiry outside the bounded window names itself.
 const late=await registry.fetch(privateReq("record-assignment",{...assignment,expiresAt:Math.floor(now/1000)+10*86400}));
 assert.equal(late.status,403);
 assert.deepEqual(await late.json(),{error:"rebaseline_assignment_expiry_invalid"});
 assert.equal((await registry.fetch(privateReq("record-assignment"))).status,200);
 const conflict=await registry.fetch(privateReq("record-assignment",{...assignment,operationId:"f".repeat(64)}));
 assert.equal(conflict.status,403);
 assert.deepEqual(await conflict.json(),{error:"rebaseline_assignment_conflict"});
 const path="/v1/nodes/"+node+"/heartbeat",body=JSON.stringify({version:"fixture"}),proof=
   encode(new Uint8Array(await crypto.subtle.sign({name:"ECDSA",hash:"SHA-256"},keys.privateKey,
     await deviceProofInput(workspace,node,"POST",path,"1",tokenHash,new TextEncoder().encode(body)))));
 const res=await machineFetch(request(path,{body,headers:{authorization:"Bearer "+token,"x-wick-sequence":"1",
       "x-wick-device-proof":proof}}),env);
 assert.equal(res.status,200);
 assert.deepEqual((await res.json() as any).rebaselineValidation,{operationId:assignment.operationId,proposalSHA256:assignment.proposalSHA256});
 // A revoked source is never assigned.
 assert.equal((await registry.fetch(privateReq("clear-assignment"))).status,200);
 registry.store.put("node:"+node,{...row,revokedAt:Date.now()});
 const revoked=await registry.fetch(privateReq("record-assignment"));
 assert.equal(revoked.status,403);
 assert.deepEqual(await revoked.json(),{error:"rebaseline_same_node_source_not_live"});
});
