import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { writeWorkerModules } from '../../tools/worker-module.ts'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { once } from 'node:events'
import { digest, encode, bytes, enrollmentInput, signingInput } from '../src/auth.ts'

import { deviceProofInput, GATE_MACHINE_PREFIX } from '../src/device-proof.ts'
import {openFixtureSocket} from './wake-socket-fixture.ts'

import { managementBindings, frontBindings, writeFixture,
  frontRoute, exerciseFanout } from './revoke-fanout-fixture.ts'

const fanout = process.argv.includes('--revoke-fanout')
const wakeGo=process.argv.includes('--wake-go')
const wake = wakeGo||process.argv.includes('--wake')
const slowMapping = process.argv.includes('--slow-mapping-status')
const slowOwner = slowMapping || process.argv.includes('--slow-owner-status')
const enc = new TextEncoder()
const proofRequired = process.env.WORKERD_TEST_DEVICE_PROOF !== '0'
const authPair = await crypto.subtle.generateKey({
  name:'RSASSA-PKCS1-v1_5', modulusLength:2048,publicExponent:Uint8Array.from([1,0,1]),hash:'SHA-256'
},true,['sign','verify'])
const authJWK={...await crypto.subtle.exportKey('jwk',authPair.publicKey),kid:'workerd-test'}
const ec={name:'ECDSA',namedCurve:'P-256'}
const commander=await crypto.subtle.generateKey(ec,true,['sign','verify'])
const device=await crypto.subtle.generateKey(ec,true,['sign','verify'])
const pub=await crypto.subtle.exportKey('jwk',device.publicKey)
const fingerprint=await digest(JSON.stringify({crv:'P-256',kty:'EC',x:pub.x,y:pub.y}))
const issuer='https://fixture.cloudflareaccess.com', origin='https://example.test', machineOrigin='https://device.example.test'
const claims={iss:issuer,sub:'fixture-owner',aud:['test-aud'],type:'app',
  email:'fixture@example.test',exp:Math.floor(Date.now()/1000)+300}
const signed=[{alg:'RS256',kid:authJWK.kid},claims].map(v=>encode(enc.encode(JSON.stringify(v)))).join('.')
const jwt=signed+'.'+encode(new Uint8Array(await crypto.subtle.sign('RSASSA-PKCS1-v1_5',authPair.privateKey,enc.encode(signed))))
const bind={
  ...(proofRequired ? { NODE_REQUEST_AUTH: 'proof-v1', GATE_MACHINE_INGRESS_ENABLED: 'true', GATE_MACHINE_ORIGIN: machineOrigin }
    : { NODE_REQUEST_AUTH: 'legacy', ENROLLED_SYNC_DEVICE_PROOF: 'legacy' }),
  ENROLLED_SYNC_STAGING:"true",
  ...(wake?{GATE_DEVICE_WAKE_ENABLED:'true',GATE_DELTA_SYNC_REQUESTS:'true'}:{}),
  ...(slowMapping?{GATE_JOIN_R2_RESTORE_ENABLED:'true',GATE_JOIN_PASSKEY_REQUIRED:'true',GATE_WORKSPACE_RECOVERY_RELEASE_ENABLED:'true'}:{}),
  ...(slowOwner?{GATE_DATABASE_JOIN_ENABLED:'true',GATE_JOIN_CHALLENGE_INGRESS_ENABLED:'true',
    ENROLLED_SYNC_CHUNK_IDENTITY:'true',SYNC_AUTHORITY_GRAPH_ID:'a'.repeat(64),
    SYNC_AUTHORITY_STATUS_MODE:'production',GATE_CHUNK_INGRESS_ENABLED:'true',
    GATE_KEY_ENVELOPE_INGRESS_ENABLED:'true'}:{}),
  ...(fanout ? {REVOCATION_FANOUT_ENABLED:"true"} : {}),
  WORKSPACE_ID:'workerd-flow',ACCESS_TEAM_URL:issuer,ACCESS_AUDIENCE:'test-aud',
  ACCESS_OWNER_SUB:claims.sub,DASHBOARD_ORIGIN:origin,
  COMMAND_SIGNING_MODE:'legacy',
  COMMAND_SIGNING_JWK:JSON.stringify(await crypto.subtle.exportKey('jwk',commander.privateKey)),
}
const port = Number(process.env.WORKERD_TEST_PORT ?? '18758')
if (!Number.isInteger(port) || port < 1024 || port > 65535) throw new Error('invalid WORKERD_TEST_PORT')
const bindings=Object.entries(bind).map(([name,value])=>'(name='+JSON.stringify(name)+',text='+JSON.stringify(value)+')')
bindings.push('(name="REGISTRY",durableObjectNamespace=(className="Registry"))')
if (fanout) bindings.push(...managementBindings)
if(slowMapping)for(const name of ['JOIN_INVITATION_APPROVAL','JOIN_R2_RESTORE_OWNER','JOIN_R2_SOURCE_EVIDENCE','JOIN_R2_ENVELOPE','JOIN_R2_CHUNK_READER','LOGICAL_MAPPING_CANDIDATES']){
  bindings.push('(name='+JSON.stringify(name)+',service=(name="slow",entrypoint="Slow"))');
}
if (slowOwner) for(const name of ['DATABASE_JOIN_AUTHORITY','JOIN_REVOKER','DATABASE_JOIN_CHALLENGE','CHUNK_COORDINATOR','CHUNK_RECIPIENT_COORDINATOR','KEY_ENVELOPE_PUBLISHER','KEY_ENVELOPE_RECIPIENT']){
  bindings.push('(name='+JSON.stringify(name)+',service=(name="slow",entrypoint="Slow"))')
}
const cwd = await mkdtemp(join(tmpdir(), 'wick-worker-smoke-'))
await mkdir(join(cwd, 'flow-state'))
await writeFile(join(cwd,'management.mjs'),`
export { default } from './worker/src/index.mjs';
import { Registry as RealRegistry } from './worker/src/index.mjs';
export class Registry extends RealRegistry {
  constructor(ctx,env){
    super(ctx,env);
    if(${wake})this.store.put('fixture:wake-constructors',(this.store.get('fixture:wake-constructors')??0)+1);
  }
  fetch(request){
    if(${wake}&&new URL(request.url).pathname==='/fixture-owner-wake'){
      return super.fetch(new Request('https://registry.invalid/__wick-private/wake/owner-approved',request));
    }
    if(${wake}&&new URL(request.url).pathname==='/fixture-wake-state'){
      return request.json().then(({node})=>{
        const pending=this.store.get('wake-pending:'+node),job=this.store.get('sync-now:'+node);
        return Response.json({constructors:this.store.get('fixture:wake-constructors'),
          revision:this.store.get('wake-revision:'+node)??0,pendingRevision:pending?.revision??null,
          jobPending:job?.result===null,delivered:job?.deliveredAt!=null});
      });
    }
    if(${slowOwner}&&new URL(request.url).pathname==='/fixture-seed-join'){
      return request.json().then(p=>{
        this.store.put('database-join:'+p.recipient,{enrolledNodeId:p.recipient,
          decision:{workspace:'workerd-flow',sourceNode:p.source,ticketHash:'T'.repeat(43),graphId:'a'.repeat(64),dataset:'all',manifestDigest:'d'.repeat(64),receiptDigest:'e'.repeat(64),generation:1,keyEpoch:1},
          recipient:{nodeId:p.recipient,fingerprint:'F'.repeat(43),recoveryFingerprint:'c'.repeat(64)},state:'awaiting-artifact'});
        return Response.json({ok:true});
      });
    }
    return super.fetch(request);
  }
}
export { RegistrySyncIdentity } from './worker/src/sync-identity.mjs';
`)
const managementModules = ['management', ...await writeWorkerModules(cwd, ['worker/src/index', 'worker/src/sync-identity'])]
const revokeServices = fanout ? await writeFixture(cwd) : [];
const config=[
  'using Workerd=import "/workerd/workerd.capnp";',
  'const config :Workerd.Config=(',
  'services=[',
  '(name="management",worker=(compatibilityDate="2026-12-17",globalOutbound="fixture",',
  'modules=[' + managementModules.map((m) =>
    '(name="' + m + '.mjs",esModule=embed "' + m + '.mjs")').join(',') +
    '],bindings=['+bindings.join(',')+'],',
  'durableObjectNamespaces=[(className="Registry",uniqueKey="ephemeral-fixture",enableSql=true)],',
  'durableObjectStorage=(localDisk="state"))),',
  '(name="fixture",worker=(compatibilityDate="2026-12-17",modules=[(name="jwks.js",esModule=embed "jwks.js")])),',
  ...(slowOwner?['(name="slow",worker=(compatibilityDate="2026-12-17",modules=[(name="slow.mjs",esModule=embed "slow.mjs")])),']:[]),
  ...revokeServices.map((service) => service + ','),
  '(name="state",disk=(path="flow-state",writable=true)),',
  '(name="front",worker=(compatibilityDate="2026-12-17",modules=[(name="front.mjs",esModule=embed "front.mjs")],bindings=[(name="MGMT",service=(name="management")),(name="REGISTRY",durableObjectNamespace=(serviceName="management",className="Registry")),(name="IDENTITY",service=(name="management",entrypoint="RegistrySyncIdentity"))' + (fanout ? ','+frontBindings.join(',') : '') + ']))],',
  'sockets=[(name="http",address="127.0.0.1:'+port+'",http=(),service="front")]);',
].join('\n')
await writeFile(join(cwd, "front.mjs"), `
export default {async fetch(request,env) {
  ${fanout ? frontRoute : ''}
  const path = new URL(request.url).pathname;
  if (path.startsWith('/fixture-machine/')) {
    const target = new Request(${JSON.stringify(machineOrigin + GATE_MACHINE_PREFIX)} + path.slice('/fixture-machine'.length), request);
    target.headers.set('x-wick-gate-machine-workspace', ${JSON.stringify(bind.WORKSPACE_ID)});
    return env.REGISTRY.get(env.REGISTRY.idFromName(${JSON.stringify(bind.WORKSPACE_ID)})).fetch(target);
  }
  if (${wake}&&(path==='/fixture-wake-state'||path==='/fixture-owner-wake'))return env.REGISTRY.get(env.REGISTRY.idFromName(${JSON.stringify(bind.WORKSPACE_ID)})).fetch(request);
  if (${slowOwner}&&path==='/fixture-seed-join')return env.REGISTRY.get(env.REGISTRY.idFromName(${JSON.stringify(bind.WORKSPACE_ID)})).fetch(request);
  if (path !== "/fixture-identity") return env.MGMT.fetch(request);
  const {workspace,nodeId,token,sequence} = await request.json();
  return Response.json(await env.IDENTITY.authenticate(workspace,nodeId,token,sequence));
}};
`)
if(slowOwner)await writeFile(join(cwd,'slow.mjs'),`
import {WorkerEntrypoint} from 'cloudflare:workers';
export class Slow extends WorkerEntrypoint{
  readiness(){} issue(){} queueJoin(){} revokeNode(){}
  challengeSource(){} challengeRecipient(){} offerChallenge(){} answerChallenge(){}
  async resumeStatus(){if(!${slowMapping})await new Promise(r=>setTimeout(r,11000));return {state:'awaiting-artifact',resumeAvailable:false,sourceTrustExpiresAt:null}}
  async status(){return {state:'not-started'}}
  async evidence(workspace,sourceNode,dataset,graphId){return {workspace,sourceNode,dataset,graphId,manifestDigest:'d'.repeat(64),receiptDigest:'e'.repeat(64),generation:1,keyEpoch:1,policyEpoch:1,recoveryFingerprint:'b'.repeat(64),workspaceRecoveryFingerprint:'f'.repeat(64),workspaceRecoveryEnvelopeSHA256:'1'.repeat(64),workspaceRecoveryKeyId:'fixture-key'}}
  async summary(){await new Promise(r=>setTimeout(r,11000));return null}
}
`);
await writeFile(join(cwd, 'flow.capnp'), config)
await writeFile(join(cwd, 'jwks.js'), 'export default {fetch(){return Response.json('+JSON.stringify({keys:[authJWK]})+')}}')
const runtime = spawn(process.env.WORKERD_BIN ?? 'workerd', ['serve','flow.capnp','config'], { cwd })
const exit = once(runtime, 'close')
let output = ''
const ready = new Promise((resolve) => {
  const onData = (chunk) => {
    output += chunk.toString()
    if (output.includes('Listening on')) resolve()
  }
  runtime.stdout.on('data', onData)
  runtime.stderr.on('data', onData)
})
const url = 'http://127.0.0.1:' + port
async function call(path,body,headers={}) {
  const res=await fetch(url+path,{method:body===null?'GET':'POST',
    headers:{'content-type':'application/json',...headers},
    body:body===null?null:JSON.stringify(body),signal:AbortSignal.timeout(5000)})
  return {status:res.status, body:await res.json()}
}
const owner=(path,body)=>call(path,body,{'cf-access-jwt-assertion':jwt,origin})
try {
  let timer
  try {
    await Promise.race([ready, exit.then(([code]) => { throw new Error('workerd exited: ' + code + ' ' + output) }),
      new Promise((_, reject) => { timer = setTimeout(() => reject(new Error('workerd startup timed out: ' + output)), 5000) })])
  } finally {
    clearTimeout(timer)
  }
  assert.equal((await call('/v1/nodes', null)).status, 401)
  const pair=await owner('/v1/pairings',{label:'workerd fixture',fingerprint})
  assert.equal(pair.status,201)
  const ticket=pair.body.ticket, platform='linux'
  const proof=encode(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},device.privateKey,
    enrollmentInput(bind.WORKSPACE_ID,ticket,fingerprint,platform))))
  const enrollment={platform,fingerprint,ticket,proof,publicKey:pub}
  const generated = await Promise.all([call('/v1/enroll',enrollment),call('/v1/enroll',enrollment)])
  assert.deepEqual(generated.map(r=>r.status).sort(),[201,401])
  const {node,token}=generated.find(r=>r.status===201).body
  const path='/v1/nodes/'+node.id
  async function authFor(deviceKey, bearer, nodeId, target, body, seq, override = {}) {
    const sequence = String(seq)
    const headers = { authorization: 'Bearer '+bearer, 'x-wick-sequence': sequence }
    if (proofRequired && !override.noProof) {
      const input = await deviceProofInput(bind.WORKSPACE_ID, nodeId, 'POST',
        override.signedPath ?? target, sequence, await digest(bearer),
        enc.encode(JSON.stringify(override.signedBody ?? body)))
      headers['x-wick-device-proof'] = encode(new Uint8Array(await crypto.subtle.sign(
        {name:'ECDSA',hash:'SHA-256'}, override.signer ?? deviceKey, input)))
    }
    return call(target, body, headers)
  }
  const auth=(op,body,seq,override)=>authFor(device.privateKey,token,node.id,path+'/'+op,body,seq,override)
  if (proofRequired) {
    assert.equal((await auth('heartbeat',{version:'synthetic'},99,{noProof:true})).status,401)
    assert.equal((await auth('heartbeat',{version:'synthetic'},99,{signedBody:{version:'other'}})).status,401)
    assert.equal((await auth('heartbeat',{version:'synthetic'},99,{signedPath:path+'/poll'})).status,401)
  }
  const nativeRuntime={physicalDelta:'cycle-verified',r2Restore:'waiting-scratch',logicalSync:'waiting-restore'}
  const heartbeat=proofRequired?{version:'synthetic',nativeRuntime}:{version:'synthetic'}
  const checkHeartbeat=()=>proofRequired
    ? authFor(device.privateKey,token,node.id,'/fixture-machine'+path+'/heartbeat',heartbeat,1,{signedPath:path+'/heartbeat'})
    : auth('heartbeat',heartbeat,1)
  const heartbeats=await Promise.all([checkHeartbeat(),checkHeartbeat()])
  assert.deepEqual(heartbeats.map(r=>r.status).sort(),[200,409],JSON.stringify(heartbeats))
  if (proofRequired) {
    const registry=await owner('/v1/nodes',null)
    assert.equal(registry.status,200)
    const observation=registry.body.nodes.find(n=>n.id===node.id)?.nativeRuntime
    assert.deepEqual(observation,{...nativeRuntime,observedAt:observation?.observedAt})
    assert.ok(Number.isSafeInteger(observation.observedAt))
  }
  const keyB = await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify'])
  const pubB = await crypto.subtle.exportKey('jwk',keyB.publicKey)
  const fingerprintB = await digest(JSON.stringify({crv:'P-256',kty:'EC',x:pubB.x,y:pubB.y}))
  const pairB = await owner('/v1/pairings',{label:'receiver fixture',fingerprint:fingerprintB})
  assert.equal(pairB.status,201)
  const proofB=encode(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},keyB.privateKey,
    enrollmentInput(bind.WORKSPACE_ID,pairB.body.ticket,fingerprintB,platform))))
  const enrolledB = await call('/v1/enroll',{platform,fingerprint:fingerprintB,ticket:pairB.body.ticket,proof:proofB,publicKey:pubB})
  assert.equal(enrolledB.status,201)
  assert.notEqual(enrolledB.body.node.id,node.id)
  const pathB='/v1/nodes/'+enrolledB.body.node.id
  const authB=(path,op,body,seq)=>authFor(keyB.privateKey,enrolledB.body.token,enrolledB.body.node.id,path+'/'+op,body,seq)
  assert.equal((await authB(pathB,'heartbeat',{version:'synthetic-b'},1)).status,200)
  if (proofRequired) assert.equal((await auth('poll',{},99,{signer:keyB.privateKey})).status,401)
  assert.equal((await authB(path,'poll',{},2)).status,401)
  if(wakeGo){
    assert.equal(proofRequired,true)
    const runner=process.env.WORKERD_WAKE_GO_TEST
    assert.ok(runner,'WORKERD_WAKE_GO_TEST must point to a prebuilt isolated Go test')
    const fixture=join(cwd,'wake-go-fixture.json')
    await writeFile(fixture,JSON.stringify({url,workspace:bind.WORKSPACE_ID,nodeId:node.id,token,
      privateJWK:await crypto.subtle.exportKey('jwk',device.privateKey),sequence:1,ownerJWT:jwt,ownerOrigin:origin}),
      {mode:0o600})
    const child=spawn(runner,['-test.run','^TestWakeWorkerdBridge$','-test.v'],
      {env:{...process.env,WICK_WAKE_WORKERD_FIXTURE:fixture},stdio:'inherit'})
    const [code]=await once(child,'exit')
    assert.equal(code,0)
    const end=Date.now()+3000
    let status
    do{status=(await call('/fixture-wake-state',{node:node.id})).body;if(status.pendingRevision!==null)await new Promise(r=>setTimeout(r,50))}while(status.pendingRevision!==null&&Date.now()<end)
    assert.equal(status.pendingRevision,null)
    assert.equal(status.jobPending,true)
    assert.equal(status.delivered,false)
    console.log('PASS actual Go native wake client against real Workerd Registry')
  } else if(wake){
    assert.equal(proofRequired,true)
    const a=(op,body,seq,override={})=>authFor(device.privateKey,token,node.id,
      '/fixture-machine'+path+'/'+op,body,seq,{signedPath:path+'/'+op,...override})
    assert.equal((await a('wake-ticket',{},2,{noProof:true})).status,401)
    assert.equal((await a('wake-ticket',{bad:true},2)).status,400)
    const t=await a('wake-ticket',{},2)
    assert.equal(t.status,200)
    assert.ok(/^[A-Za-z0-9_-]{43}$/.test(t.body.ticket))
    assert.ok(t.body.expiresAt>Date.now()&&t.body.expiresAt<=Date.now()+30_000)
    assert.equal((await a('wake-ticket',{},2)).status,409)
    const route=url+'/fixture-machine'+path+'/wake'
    const denied=await openFixtureSocket(url+'/fixture-machine'+pathB+'/wake',t.body.ticket)
    assert.equal(denied.status,401)
    const connection=await openFixtureSocket(route,t.body.ticket)
    assert.equal(connection.status,101)
    const socket=connection.socket!
    try{
      assert.equal(await socket.receive(),0)
      socket.ack(0)
      const replay=await openFixtureSocket(route,t.body.ticket)
      assert.equal(replay.status,401)
      const state=await a('heartbeat',{version:'synthetic',deltaSyncReady:true},3)
      assert.equal(state.status,200)
      const queued=await owner(path+'/sync-now',{})
      assert.equal(queued.status,202,JSON.stringify(queued))
      assert.ok(queued.body.syncRequest.expiresAt>Date.now()&&queued.body.syncRequest.expiresAt-Date.now()<=600_000)
      const revision=await socket.receive()
      assert.equal(revision,1)
      const before=(await call('/fixture-wake-state',{node:node.id})).body
      assert.equal(before.pendingRevision,revision)
      // Intentionally lose the first ACK; real DO alarm resends the durable
      // revision while the same hibernatable connection remains open.
      assert.equal(await socket.receive(45_000),revision)
      socket.ack(revision)
      const deadlineAck=Date.now()+3000
      let after
      do{after=(await call('/fixture-wake-state',{node:node.id})).body;if(after.pendingRevision!==null)await new Promise(r=>setTimeout(r,50))}while(after.pendingRevision!==null&&Date.now()<deadlineAck)
      assert.equal(after.pendingRevision,null)
      assert.equal(after.jobPending,true)
      assert.equal(after.delivered,false)
      assert.ok(after.constructors>before.constructors,'same socket retained after Registry hibernation/re-instantiation')
      console.log('Fixture Registry constructor count before/after idle retry:',before.constructors,after.constructors)
      const duplicate=await owner(path+'/sync-now',{})
      assert.equal(duplicate.status,200)
      const ownerEvent={workspace:bind.WORKSPACE_ID,node:node.id,kind:'physical',reference:'a'.repeat(64)}
      assert.equal((await call('/__wick-private/wake/owner-approved',ownerEvent)).status,404)
      assert.equal((await call('/fixture-owner-wake',ownerEvent)).status,200)
      const approvedRevision=await socket.receive()
      assert.equal(approvedRevision,revision+1)
      socket.ack(approvedRevision)
      assert.equal((await call('/fixture-owner-wake',ownerEvent)).status,200)
      assert.equal((await call('/fixture-wake-state',{node:node.id})).body.revision,approvedRevision)
      const next=await a('wake-ticket',{},4)
      assert.equal(next.status,200)
      const connected=await openFixtureSocket(route,next.body.ticket)
      assert.equal(connected.status,101)
      const replacement=connected.socket!
      try{
        assert.equal(await replacement.receive(),approvedRevision)
        replacement.ack(approvedRevision)
        assert.equal((await owner(path+'/revoke',{})).status,503)
        const deadline=Date.now()+5000
        while(!replacement.closed&&Date.now()<deadline)await new Promise(r=>setTimeout(r,50))
        assert.equal(replacement.closed,true)
        assert.equal((await a('wake-ticket',{},5)).status,401)
      }finally{replacement.destroy()}
    }finally{socket.destroy()}
    console.log('PASS real Workerd SQLite Registry hibernating socket, exact signed ticket, replay/other-node denial, lost ACK alarm retry, reconnect, revocation')
  } else if(slowOwner){
    const seeded=await call('/fixture-seed-join',{source:node.id,recipient:enrolledB.body.node.id})
    assert.equal(seeded.status,200);
    const before=performance.now();
    const actual=await owner('/v1/nodes',null);
    assert.equal(actual.status,200);
    assert.equal(actual.body.nodes.length,2);
    for(const n of actual.body.nodes){
      assert.equal(n.logicalJoins[0].state,slowMapping?'awaiting-artifact':'status-unavailable');
      if(slowMapping)assert.equal(n.logicalJoins[0].r2Restore,'not-started');
      assert.equal(n.logicalJoins[0].match,'not-verified');
      assert.equal(n.logicalJoins[0].resumeAvailable,false);
    }
    assert.ok(performance.now()-before<5000);
    assert.equal((await owner('/v1/audit',null)).status,200);
    assert.equal((await call('/v1/nodes',null)).status,401);
    console.log('PASS real Workerd populated owner inventory with stalled private RPC; '+(slowMapping?'verified R2 action preserved':'unknown status fail-closed'),Math.round(performance.now()-before),'ms');
  } else if (fanout) {
    await exerciseFanout(call,owner,bind.WORKSPACE_ID,node.id)
    console.log("PASS: Workerd local registry, actual snapshot and KMS revocation, partial/retry and prior rights denial")
  } else {
  const queued=await owner(path+'/commands',{kind:'connector.pause',connectorId:'obsidian'})
  assert.equal(queued.status,201,JSON.stringify(queued))
  const command=queued.body.command
  assert.ok(await crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},commander.publicKey,bytes(command.signature),
    signingInput(command)))
  assert.deepEqual((await auth('poll',{},2)).body.commands,[command])
  assert.equal((await auth('ack',{commandId:command.id,result:'applied'},3)).status,200)
  assert.equal((await auth('ack',{commandId:command.id,result:'applied'},4)).status,200)
  assert.equal((await owner(path+'/revoke',{})).status,503)
  assert.equal((await auth('poll',{},5)).status,401)
  assert.equal((await call('/__wick-private/enrolled-sync',{})).status,404)
  const identity = {workspace:bind.WORKSPACE_ID,nodeId:enrolledB.body.node.id,token:enrolledB.body.token,sequence:3}
  assert.deepEqual((await call('/fixture-identity',identity)).body,
    proofRequired ? null : {workspace:identity.workspace,nodeId:identity.nodeId})
  assert.equal((await call('/fixture-identity',identity)).body,null)
  assert.equal((await call('/fixture-identity',{...identity,sequence:4,nodeId:node.id})).body,null)
  assert.equal((await owner(pathB+'/revoke',{})).status,503)
  assert.equal((await call('/fixture-identity',{...identity,sequence:4})).body,null)

  console.log('PASS: Worker HTTP + real Workerd SQLite DO + synthetic Access JWT/JWKS + one-time enrollment + replay gate + scoped signature + idempotent ack + revoke + ' +
    (proofRequired ? 'enrolled device proof + legacy private identity denied' : 'private enrolled identity RPC'))
  }
} finally {
  runtime.kill()
  await exit.catch(() => {})
  await rm(cwd, { recursive: true, force: true })
}
