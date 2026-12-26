// Synthetic provider-backed test: the same three Worker compositions with
// actual Workerd SQLite/R2, no real credentials, keys, routes, or buckets.
import assert from 'node:assert/strict';
import {build} from 'esbuild';
import {Miniflare} from 'miniflare';
import {createHash} from 'node:crypto';
import {STREAM_FORMAT} from '../../sync/stream-multipart.ts';
import {physicalPolicyDomain,physicalSignatureText} from '../../sync/physical-delta-policy.ts';
const sha=(b:string|Uint8Array)=>createHash('sha256').update(b).digest('hex');
const graph='a'.repeat(64),workspace='lab',node='kilo',recovery='b'.repeat(64);
const snapBytes=new Uint8Array(1300).fill(1),deltaEnvelope=new Uint8Array(1300).fill(2),baseBytes=new Uint8Array(1025).fill(3);
const baseGrant={workspace,sender:node,receiver:node,dataset:'all',keyId:'snapshot',keyEpoch:1};
const deltaGrant={workspace,sender:node,receiver:node,dataset:'sqlite-db',keyId:'delta',keyEpoch:1};
const original={purpose:'snapshot',...baseGrant,recoveryFingerprint:recovery,envelopeSHA256:sha(snapBytes)};
const delta={purpose:'delta',...deltaGrant,recoveryFingerprint:recovery,envelopeSHA256:sha(deltaEnvelope)};
const manifest={format:STREAM_FORMAT,workspace,sender:node,receiver:node,dataset:'all',snapshotId:'snap',keyId:'snapshot',keyEpoch:1,generation:1,plainBytes:1024,cipherBytes:baseBytes.length,cipherSHA256:sha(baseBytes),chunkSHA256s:[sha(baseBytes)],graphId:graph,policyEpoch:1};
const baseRaw=JSON.stringify(manifest),baseDigest=sha(baseRaw);
const signer=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);
const jwk=JSON.stringify(await crypto.subtle.exportKey('jwk',signer.privateKey));
const owner=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);
const {kty,crv,x,y}=await crypto.subtle.exportKey('jwk',owner.publicKey),pin=JSON.stringify({kty,crv,x,y});
const bundle=async(path:string)=>(await build({entryPoints:[path],bundle:true,platform:'browser',external:['cloudflare:workers','node:crypto','crypto'],format:'esm',write:false})).outputFiles[0].text;
const security=await bundle('../../sync/three-worker-security-entrypoint.ts'),storage=await bundle('../../sync/compact-storage-entrypoint.ts');
const front=(await build({stdin:{contents:`
import {privatePhysicalDeltaHTTP} from "../../sync/physical-delta-http.ts";
export default {async fetch(req,env){
 const path=new URL(req.url).pathname;
 if(path.startsWith("/v1/physical-delta/"))return privatePhysicalDeltaHTTP("https://synthetic.local/v1/physical-delta",env.PHYSICAL,"lab")(req);
 const p=await req.json(),decode=s=>Uint8Array.from(atob(s),c=>c.charCodeAt(0));
 const proof={nodeId:"kilo",token:"fixture",sequence:1,proof:"A".repeat(86)};
 if(path==="/fixture-setup"){
   await env.ENVELOPE_POLICY.setPolicy(p.original,true,0);
   await env.ENVELOPE_POLICY.setPolicy(p.delta,true,0);
   await env.ENVELOPE_PUBLISH.publish(p.original,decode(p.snap),proof);
   await env.ENVELOPE_PUBLISH.publish(p.delta,decode(p.deltaBytes),proof);
   await env.CHUNK_POLICY.setRule(p.baseGrant,true,0);
   await env.CHUNK.begin(p.raw,p.digest,proof);
   await env.CHUNK.ensure(p.digest,0,p.chunkHash,proof,decode(p.bytes));
   return Response.json(await env.CHUNK.commit(p.digest,proof));
 }
 if(path==="/fixture-install"){return Response.json(await env.REGISTRY.getByName("lab").installPhysicalPolicy(p.policy,p.signature));}
 if(path==="/fixture-revoke"){await env.ENVELOPE_POLICY.setPolicy(p.delta,false,1);return Response.json({ok:true});}
 if(path==="/fixture-inventory"){return Response.json((await env.BUCKET.list()).objects.map(o=>({key:o.key,size:o.size})));}
 return new Response(null,{status:404});
}};`,resolveDir:process.cwd(),sourcefile:'physical-fixture.ts',loader:'ts'},bundle:true,format:'esm',platform:'browser',write:false})).outputFiles[0].text;
const identity=`import {WorkerEntrypoint} from "cloudflare:workers";
export class Identity extends WorkerEntrypoint{
 authenticateIntent(w,n,t,s,p,i){try{const q=JSON.parse(i);return w==="lab"&&n==="kilo"&&q.actor_node===n&&q.workspace===w&&t==="fixture"&&p==="A".repeat(86)?{workspace:w,nodeId:n}:null;}catch{return null;}}
 isProofRegisteredAndNotRevoked(w,n){return w==="lab"&&n==="kilo";}
}`;
const txt=(value:string)=>({type:'text',value});
const bind=(worker:string,exportName:string)=>({type:'worker',worker,exportName});
const ns=(exportName:string)=>({type:'durable-object',worker:'security',exportName});
const r2={type:'r2',name:'synthetic-physical-immutable'},staging={type:'r2',name:'synthetic-physical-staging'};
const worker=(name:string,contents:string,env:any,exports?:any)=>({config:{name,compatibilityDate:'2026-12-17',compatibilityFlags:['nodejs_compat','webcrypto_modern_algorithms'],env,exports,manifest:{mainModule:'worker.mjs',modulesRoot:process.cwd(),modules:{'worker.mjs':{type:'esm',contents}}}}});
const options=()=>({workers:[
 worker('front',front,{PHYSICAL:bind('security','PhysicalDeltaCoordinator'),ENVELOPE_POLICY:bind('security','KeyEnvelopePolicyManager'),ENVELOPE_PUBLISH:bind('security','KeyEnvelopePublisher'),CHUNK_POLICY:bind('security','ChunkPolicyManager'),CHUNK:bind('security','ChunkCoordinator'),BUCKET:r2,REGISTRY:ns('ChunkProgressRegistry')}),
 worker('security',security,{WORKSPACE_ID:txt(workspace),SYNC_AUTHORITY_STATUS_MODE:txt('production'),SYNC_AUTHORITY_GRAPH_ID:txt(graph),CHUNK_PROGRESS:ns('ChunkProgressRegistry'),KEY_ENVELOPE_REGISTRY:ns('KeyEnvelopeRegistry'),KEY_ENVELOPE_ENABLED:txt('true'),KEY_ENVELOPE_R2_REQUIRED:txt('true'),KEY_ENVELOPE_R2_MIRROR:bind('storage','PrivateKeyEnvelopeStorage'),SYNC_NODE_IDENTITY:bind('identity','Identity'),CHUNK_STORAGE:bind('storage','PrivateChunkStorage'),KEY_ENVELOPE_READINESS:bind('security','KeyEnvelopeReadiness'),CHUNK_RECEIPT_SIGNER:bind('security','ChunkReceiptSigner'),CHUNK_RECEIPT_PRIVATE_JWK:txt(jwk),PHYSICAL_DELTA_ENABLED:txt('true'),PHYSICAL_DELTA_POLICY_PUBLIC_JWK:txt(pin),KEY_ENVELOPE_POLICY_MANAGER:bind('security','KeyEnvelopePolicyManager'),PHYSICAL_DELTA_SIGNER:bind('security','PhysicalDeltaReceiptSigner'),PHYSICAL_DELTA_STORAGE:bind('storage','PrivatePhysicalDeltaStorage')},{ChunkProgressRegistry:{type:'durable-object',storage:'sqlite'},KeyEnvelopeRegistry:{type:'durable-object',storage:'sqlite'}}),
 worker('storage',storage,{IMMUTABLE:r2,STAGING:staging,KEY_ENVELOPE_REPLICA_AUTHORITY:bind('security','KeyEnvelopeReplicaAuthority'),CHUNK_LEASE_VERIFIER:bind('security','ChunkLeaseVerifier'),PHYSICAL_DELTA_ENABLED:txt('true'),SYNC_AUTHORITY_GRAPH_ID:txt(graph),PHYSICAL_DELTA_LEASE:bind('security','PhysicalDeltaLeaseVerifier')}),
 worker('identity',identity,{})
]});
const mf=new Miniflare(options() as any);
const b64=(b:Uint8Array)=>Buffer.from(b).toString('base64');
const setup={original,delta,baseGrant,snap:b64(snapBytes),deltaBytes:b64(deltaEnvelope),bytes:b64(baseBytes),raw:baseRaw,digest:baseDigest,chunkHash:manifest.chunkSHA256s[0]};
try{
 const request=await mf.dispatchFetch('https://synthetic.local/fixture-setup',{method:'POST',body:JSON.stringify(setup)});
 assert.equal(request.status,200,await request.clone().text());
 const root=await request.json();
 const chain={...deltaGrant,graphId:graph,rootReceiptSHA256:sha(JSON.stringify(root)),policyEpoch:1};
 const p={chain,baselineManifestSHA256:baseDigest,baselineKeyId:'snapshot',baselineKeyEpoch:1,baselinePolicyEpoch:1,recoveryFingerprint:recovery,baselineEnvelopeSHA256:original.envelopeSHA256,deltaEnvelopeSHA256:delta.envelopeSHA256,maxCipherBytes:8<<20,issuedAt:Math.floor(Date.now()/1000)-1,expiresAt:Math.floor(Date.now()/1000)+300};
 const signature=physicalSignatureText(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},owner.privateKey,new TextEncoder().encode(physicalPolicyDomain+JSON.stringify(p)))));
 const installed=await mf.dispatchFetch('https://synthetic.local/fixture-install',{method:'POST',body:JSON.stringify({policy:p,signature})});
 assert.equal(installed.status,200);assert.equal(await installed.json(),true);
 await mf.setOptions(options() as any);
 const seq={value:10};
 const call=(op:string,raw:string,bytes?:Uint8Array)=>{
   const action=op==='initialize'?'initialize_physical_delta':op==='status'?'physical_delta_status':op==='next'?'physical_delta_next':op==='read'?'physical_delta_read':op;
   const enc=(v:string)=>Buffer.from(v).toString('base64url'),body=bytes??new TextEncoder().encode(raw);
   return mf.dispatchFetch('https://synthetic.local/v1/physical-delta/'+op,{method:op==='publish'?'PUT':'POST',headers:{'content-type':bytes?'application/octet-stream':'application/json','content-length':String(body.length),'Wick-Physical-Intent':enc(JSON.stringify({action,workspace,actor_node:node,manifestSHA256:sha(raw)})),'Wick-Physical-Credential':enc(JSON.stringify({nodeId:node,token:'fixture',sequence:++seq.value,proof:'A'.repeat(86)})),...(bytes?{'Wick-Physical-Manifest':enc(raw)}:{})},body});
 };
 const rawChain=JSON.stringify(chain);
 assert.equal((await call('status',rawChain)).status,403);
 const init=await call('initialize',rawChain);assert.equal(init.status,200,await init.clone().text());
 assert.deepEqual(await init.json(),{generation:1,receiptSHA256:chain.rootReceiptSHA256});
 const encrypted=new Uint8Array(4096).fill(4),raw=JSON.stringify({...chain,generation:2,previousReceiptSHA256:chain.rootReceiptSHA256,cipherBytes:encrypted.length,cipherSHA256:sha(encrypted)});
 const absent=await call('receipt',raw);assert.equal(absent.status,404);assert.equal(absent.headers.get('Wick-Physical-Status'),'absent');
 const published=await call('publish',raw,encrypted);assert.equal(published.status,200,await published.clone().text());
 const receipt=await published.json();
 assert.deepEqual(await (await call('receipt',raw)).json(),receipt);
 assert.deepEqual(await (await call('publish',raw,encrypted)).json(),receipt);
 assert.deepEqual(await (await call('next',JSON.stringify({chain,generation:2}))).json(),{entry:{manifest:raw,receipt}});
 const read=await call('read',raw);assert.equal(read.status,200,await read.clone().text());assert.deepEqual(new Uint8Array(await read.arrayBuffer()),encrypted);
 const inv=await mf.dispatchFetch('https://synthetic.local/fixture-inventory',{method:'POST',body:'{}'});
 assert.equal((await inv.json() as any[]).filter(v=>v.key.startsWith('physical-delta/v1/')).length,1);
 await mf.dispatchFetch('https://synthetic.local/fixture-revoke',{method:'POST',body:JSON.stringify({delta})});
 assert.equal((await call('read',raw)).status,403);
 assert.equal((await call('receipt',raw)).status,403);
 console.log('PASS: actual three-worker private Workerd SQLite/R2 graph, original signed historical baseline, scoped delta policy, idempotent publication, detached ciphertext read, single object and revocation.');
}finally{await mf.dispose();}
