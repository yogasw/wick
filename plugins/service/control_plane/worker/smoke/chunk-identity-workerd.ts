// Local-only, actual Workerd named RPC + enrolled proof and durable Registry.
// No provider, public route or production key is involved.
import assert from 'node:assert/strict'
import {spawn} from 'node:child_process'
import {once} from 'node:events'
import {mkdir,mkdtemp,rm,writeFile} from 'node:fs/promises'
import {tmpdir} from 'node:os'
import {join} from 'node:path'
import {writeModule} from '../../tools/worker-module.ts'
import {digest,encode,enrollmentInput} from '../src/auth.ts'
import {deviceProofInput,SYNC_PROOF_PATH} from '../src/device-proof.ts'

const mode=process.argv.includes('--disabled')?'disabled':process.argv.includes('--staging-conflict')?'staging-conflict':'enabled'
const port=Number(process.env.WORKERD_TEST_PORT??'18776')
assert.ok(Number.isInteger(port)&&port>1023&&port<=65535)
const root=await mkdtemp(join(tmpdir(),'wick-chunk-identity-'))
const workspace='chunk-fixture',dashboard='https://dashboard.example.test',issuer='https://fixture.cloudflareaccess.com'
const enc=new TextEncoder(),q=JSON.stringify
const owner=await crypto.subtle.generateKey({name:'RSASSA-PKCS1-v1_5',modulusLength:2048,publicExponent:Uint8Array.of(1,0,1),hash:'SHA-256'},true,['sign','verify'])
const jwk={...await crypto.subtle.exportKey('jwk',owner.publicKey),kid:'fixture'}
const claims={iss:issuer,sub:'owner-fixture',type:'app',email:'fixture@example.test',aud:[workspace],exp:Math.floor(Date.now()/1000)+300}
const tokenClaim=[{alg:'RS256',kid:jwk.kid},claims].map(v=>encode(enc.encode(q(v)))).join('.')
const jwt=tokenClaim+'.'+encode(new Uint8Array(await crypto.subtle.sign('RSASSA-PKCS1-v1_5',owner.privateKey,enc.encode(tokenClaim))))
const files=['sync-identity','index','auth','store','device-proof','revocation','command-signer'].map(x=>'worker/src/'+x)
files.push('sync/storage-metadata')
const binding=(name,value)=>'(name='+q(name)+',text='+q(value)+')'
const vars=Object.entries({WORKSPACE_ID:workspace,DASHBOARD_ORIGIN:dashboard,ACCESS_TEAM_URL:issuer,ACCESS_AUDIENCE:workspace,ACCESS_OWNER_SUB:claims.sub,NODE_REQUEST_AUTH:'proof-v1',ENROLLED_SYNC_DEVICE_PROOF:'proof-v1',...(mode==='disabled'?{}:{ENROLLED_SYNC_CHUNK_IDENTITY:'true'}),...(mode==='staging-conflict'?{ENROLLED_SYNC_STAGING:'true'}:{})}).map(([k,v])=>binding(k,v))
const modules=files.map(f=>'(name='+q(f+'.mjs')+',esModule=embed '+q(f+'.mjs')+')')
let runtime,exited
try{
  await mkdir(join(root,'worker/src'),{recursive:true});await mkdir(join(root,'sync'));await mkdir(join(root,'state'))
  for(const f of files)await writeModule(new URL('../../'+f+'.ts',import.meta.url),join(root,f+'.mjs'))
  await writeFile(join(root,'jwks.mjs'),'export default {fetch(){return Response.json('+q({keys:[jwk]})+')}}')
  await writeFile(join(root,'front.mjs'),`
export default {async fetch(req,env){
 const p=new URL(req.url).pathname;
 if(p==='/fixture-proof'){const x=await req.json();return Response.json(await env.CHUNK.authenticateIntent(x.workspace,x.nodeId,x.token,x.sequence,x.proof,x.intent))}
 if(p==='/fixture-live'){const x=await req.json();return Response.json(await env.CHUNK.isProofRegisteredAndNotRevoked(x.workspace,x.nodeId))}
 if(p==='/fixture-legacy'){const x=await req.json();return Response.json(await env.STAGING.authenticate(x.workspace,x.nodeId,x.token,x.sequence))}
 return env.MGMT.fetch(req)
}}`)
  await writeFile(join(root,'config.capnp'),[
    'using W=import "/workerd/workerd.capnp";',
    'const config :W.Config=(services=[',
    '(name="management",worker=(compatibilityDate="2026-12-17",globalOutbound="jwks",modules=['+modules.join(',')+'],bindings=['+vars.join(',')+', (name="REGISTRY",durableObjectNamespace=(className="Registry"))],durableObjectNamespaces=[(className="Registry",uniqueKey="chunk-identity",enableSql=true)],durableObjectStorage=(localDisk="disk"))),',
    '(name="jwks",worker=(compatibilityDate="2026-12-17",modules=[(name="jwks.mjs",esModule=embed "jwks.mjs")])),',
    '(name="front",worker=(compatibilityDate="2026-12-17",modules=[(name="front.mjs",esModule=embed "front.mjs")],bindings=[(name="MGMT",service=(name="management")),(name="CHUNK",service=(name="management",entrypoint="RegistryChunkIdentity")),(name="STAGING",service=(name="management",entrypoint="RegistrySyncIdentity"))])),',
    '(name="disk",disk=(path="state",writable=true))],sockets=[(name="local",address="127.0.0.1:'+port+'",http=(),service="front")]);',
  ].join('\n'))
  runtime=spawn(process.env.WORKERD_BIN??'workerd',['serve','config.capnp','config'],{cwd:root});exited=once(runtime,'close')
  let output='',timer
  const ready=new Promise<void>(resolve=>{const read=(chunk:Buffer)=>{output+=chunk.toString();if(output.includes('Listening on'))resolve()};runtime!.stdout.on('data',read);runtime!.stderr.on('data',read)})
  try{await Promise.race([ready,exited.then(()=>{throw Error(output)}),new Promise((_,reject)=>{timer=setTimeout(()=>reject(Error(output)),5000)})])}finally{clearTimeout(timer)}
  const post=async(path,body,headers={})=>fetch('http://127.0.0.1:'+port+path,{method:'POST',headers:{'content-type':'application/json',...headers},body:q(body),signal:AbortSignal.timeout(8000)})
  const ownerPost=(path,body)=>post(path,body,{origin:dashboard,'cf-access-jwt-assertion':jwt})
  const ec={name:'ECDSA',namedCurve:'P-256'}
  const device=await crypto.subtle.generateKey(ec,true,['sign','verify']),publicKey=await crypto.subtle.exportKey('jwk',device.publicKey)
  const fingerprint=await digest(q({crv:'P-256',kty:'EC',x:publicKey.x,y:publicKey.y}))
  const pair=await ownerPost('/v1/pairings',{label:'synthetic',fingerprint});assert.equal(pair.status,201)
  const {ticket}=await pair.json(),platform='linux'
  const proof=encode(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},device.privateKey,enrollmentInput(workspace,ticket,fingerprint,platform))))
  const enroll=await post('/v1/enroll',{ticket,platform,fingerprint,publicKey,proof});assert.equal(enroll.status,201)
  const {node,token}=await enroll.json()
  const intent=q({action:'begin',workspace,actor_node:node.id,manifestSHA256:'a'.repeat(64)})
  const signature=async(seq,body=intent)=>encode(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},device.privateKey,await deviceProofInput(workspace,node.id,'POST',SYNC_PROOF_PATH,String(seq),await digest(token),enc.encode(body)))))
  const credential={workspace,nodeId:node.id,token,sequence:1,proof:await signature(1),intent}
  assert.equal((await post(SYNC_PROOF_PATH,{})).status,404)
  assert.equal(await (await post('/fixture-legacy',credential)).json(),null)
  assert.equal(await (await post('/fixture-proof',{...credential,workspace:'wrong'})).json(),null)
  assert.equal(await (await post('/fixture-proof',{...credential,intent:intent.replace('begin','commit')})).json(),null)
  assert.deepEqual(await (await post('/fixture-proof',credential)).json(),mode==='enabled'?{workspace,nodeId:node.id}:null)
  assert.equal(await (await post('/fixture-proof',credential)).json(),null)
  assert.equal(await (await post('/fixture-live',{workspace,nodeId:node.id})).json(),mode==='enabled')
  await ownerPost('/v1/nodes/'+node.id+'/revoke',{})
  assert.equal(await (await post('/fixture-live',{workspace,nodeId:node.id})).json(),false)
  assert.equal(await (await post('/fixture-proof',{...credential,sequence:2,proof:await signature(2)})).json(),null)
  console.log('PASS: production chunk proof-only private Registry identity ('+mode+'), staging/legacy and public path denied; replay and revoke denied')
}finally{runtime?.kill();await exited?.catch(()=>{});await rm(root,{recursive:true,force:true})}
