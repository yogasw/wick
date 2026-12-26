import test from 'node:test';
import assert from 'node:assert/strict';
import {DatabaseSync} from 'node:sqlite';
import {createChunkProgress} from './chunk-progress.ts';
import {createPhysicalRuntime} from './physical-delta-runtime.ts';
import type {PhysicalRuntimeEnv} from './physical-delta-runtime.ts';
import {createPhysicalStorage} from './physical-delta-storage.ts';
import {physicalHex,physicalPolicyDomain,physicalSignatureText} from './physical-delta-policy.ts';
import {signPhysicalReceipt,verifyPhysicalReceipt,verifyHistoricalPhysicalRoot} from './physical-delta-signer.ts';
import {signChunkClaims} from './chunk-receipt-signer.ts';
import {privatePhysicalDeltaHTTP} from './physical-delta-http.ts';
import {canonicalPhysicalChain,orderedPhysicalRPCChain,physicalReceiptBody,parsePhysicalManifest,createPhysicalAuthority} from './physical-delta-authority.ts';
import type {PhysicalChain} from './physical-delta-authority.ts';
import type {PhysicalDeltaRPC} from './physical-delta-http.ts';
import {STREAM_FORMAT} from './stream-multipart.ts';
const workspace='lab',node='kilo',graph='a'.repeat(64),recovery='b'.repeat(64),snapshotEnvelope='c'.repeat(64),deltaEnvelope='d'.repeat(64);
const sha=physicalHex;
const enc=new TextEncoder();
// Model object-valued results and arguments crossing private RPC boundaries.
function reordered<T extends object>(v:T):T {return Object.fromEntries(Object.entries(v).reverse()) as T;}
function storeFixture(){
  const db=new DatabaseSync(':memory:');db.exec('CREATE TABLE state(k TEXT PRIMARY KEY,v TEXT)');
  const store:any={atomic(fn:any){db.exec('BEGIN IMMEDIATE');try{const v=fn(store);db.exec('COMMIT');return v;}catch(e){db.exec('ROLLBACK');throw e;}},get(k:string){const r=db.prepare('SELECT v FROM state WHERE k=?').get(k) as any;return r?JSON.parse(r.v):undefined;},put(k:string,v:any){db.prepare('INSERT OR REPLACE INTO state VALUES(?,?)').run(k,JSON.stringify(v));},remove(k:string){db.prepare('DELETE FROM state WHERE k=?').run(k);},list(p:string,l:number){return db.prepare('SELECT k,v FROM state WHERE substr(k,1,?)=? LIMIT ?').all(p.length,p,l).map((v:any)=>[v.k,JSON.parse(v.v)])}};
  return {db,store};
}
test('actual signed historical baseline, scoped owner config, machine proof, immutable receipt chain and authenticated replay',async()=>{
  const {db,store}=storeFixture();
  try{
    const signing=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);
    const privateJWK=JSON.stringify(await crypto.subtle.exportKey('jwk',signing.privateKey));
    const owner=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);
    const {kty,crv,x,y}=await crypto.subtle.exportKey('jwk',owner.publicKey);
    const ownerPin=JSON.stringify({kty,crv,x,y});
    let now=Date.now(),active=true,mirrored=true,deltaMirrored=true,wrongEnvelope=false;
    const backing=new Map<string,Uint8Array>();let writes=0,lose=false;
    const b=new Uint8Array(1025).fill(9),policyBase={workspace,sender:node,receiver:node,dataset:'all',keyId:'snapshot',keyEpoch:1};
    const manifest={format:STREAM_FORMAT,workspace,sender:node,receiver:node,dataset:'all',snapshotId:'base',keyId:'snapshot',keyEpoch:1,generation:1,plainBytes:1024,cipherBytes:b.length,cipherSHA256:await sha(b),chunkSHA256s:[await sha(b)],graphId:graph,policyEpoch:1};
    const rawBaseline=JSON.stringify(manifest),baselineDigest=await sha(rawBaseline);
    let baseline:ReturnType<typeof createChunkProgress>;
    baseline=createChunkProgress({store,productionGraphId:graph,now:()=>now,
      authenticate:async(_w,n,i,c)=>n===node&&i===c,live:async(_w,n)=>active&&n===node,
      resolveEnvelope:async q=>({...q,recoveryFingerprint:recovery,envelopeSHA256:snapshotEnvelope}),
      verifyPhysicalReplica:async()=>mirrored,
      transfer:async(op,e,lease)=>{await baseline.authorizeLease(lease,e,op);return {scope:e,verified:op==='verify'};},
      sign:c=>signChunkClaims(c,signing.privateKey,Math.floor(now/1000))
    });
    const oldProof=(action:string,index?:number)=>JSON.stringify({action,workspace,actor_node:node,manifestSHA256:baselineDigest,...(index===undefined?{}:{index,chunkSHA256:manifest.chunkSHA256s[index]})});
    baseline.setRule(policyBase,true,0);
    await baseline.begin(rawBaseline,baselineDigest,oldProof('begin'));
    await baseline.ensure(baselineDigest,0,manifest.chunkSHA256s[0],oldProof('ensure',0),b);
    const root=await baseline.commit(baselineDigest,oldProof('commit'));
    assert.equal(await verifyHistoricalPhysicalRoot(root,privateJWK),true);
    now+=901_000;
    // Renewing normal read authorization does not destroy exact historical root.
    await baseline.renewReceipt(rawBaseline,baselineDigest,oldProof('renew_receipt'));
    const chain:PhysicalChain={workspace,sender:node,receiver:node,dataset:'sqlite-db',keyId:'delta',keyEpoch:1,graphId:graph,rootReceiptSHA256:await sha(JSON.stringify(root)),policyEpoch:1};
    const p={chain,baselineManifestSHA256:baselineDigest,baselineKeyId:'snapshot',baselineKeyEpoch:1,baselinePolicyEpoch:1,recoveryFingerprint:recovery,baselineEnvelopeSHA256:snapshotEnvelope,deltaEnvelopeSHA256:deltaEnvelope,maxCipherBytes:1024,issuedAt:Math.floor(Date.now()/1000)-10,expiresAt:Math.floor(Date.now()/1000)+60};
    const signed=async(policy:typeof p)=>physicalSignatureText(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},owner.privateKey,enc.encode(physicalPolicyDomain+JSON.stringify(policy)))));
    let runtime:ReturnType<typeof createPhysicalRuntime>;
    const storage=createPhysicalStorage({
      put:async(key,bytes)=>{if(!backing.has(key)){backing.set(key,Uint8Array.from(bytes));writes++;}if(lose){lose=false;throw Error('lost storage ACK');}},
      get:async key=>{const bytes=backing.get(key);return bytes?{size:bytes.length,arrayBuffer:async()=>Uint8Array.from(bytes).buffer}:null;}
    },graph,(...args)=>runtime.authorizePhysicalStorage(...args));
    const seen=new Set<number>();
    let rootChecks=0;
    const env:PhysicalRuntimeEnv={
      WORKSPACE_ID:workspace,SYNC_AUTHORITY_GRAPH_ID:graph,SYNC_AUTHORITY_STATUS_MODE:'production',PHYSICAL_DELTA_ENABLED:'true',
      PHYSICAL_DELTA_POLICY_PUBLIC_JWK:ownerPin,KEY_ENVELOPE_POLICY_MANAGER:{initialApproved:async()=>true},
      SYNC_NODE_IDENTITY:{
        authenticateIntent:async(w,n,t,s,proof,i)=>{if(w!==workspace||n!==node||t!==i||proof!=='A'.repeat(86)||seen.has(Number(s)))return null;seen.add(Number(s));return {workspace:w,nodeId:n};},
        isProofRegisteredAndNotRevoked:async(w,n)=>active&&w===workspace&&n===node,
      },
      KEY_ENVELOPE_READINESS:{resolveCommitted:async q=>reordered({...q,recoveryFingerprint:recovery,envelopeSHA256:wrongEnvelope?snapshotEnvelope:deltaEnvelope}),verifyReplica:async()=>deltaMirrored},
      PHYSICAL_DELTA_STORAGE:{put:async (...args)=>reordered(await storage.put(...args)),read:storage.read},PHYSICAL_DELTA_SIGNER:{sign:body=>signPhysicalReceipt(body,privateJWK),verify:(body,s)=>verifyPhysicalReceipt(body,s,privateJWK),verifyRoot:r=>{rootChecks++;return verifyHistoricalPhysicalRoot(r,privateJWK);}}
    };
    runtime=createPhysicalRuntime(env,store,q=>baseline.physicalBaselineEvidence(q));
    const rpc:PhysicalDeltaRPC={
      initialize:async(c,credential)=>reordered(await runtime.ensureInitialized(reordered(c),credential)),
      status:async(c,credential)=>reordered(await runtime.status(reordered(c),credential)),
      receipt:async(raw,credential)=>{const r=await runtime.getReceipt(raw,credential);return r&&reordered(r);},
      publish:async(...args)=>reordered(await runtime.publish(...args)),
      next:async(c,generation,credential)=>{
        const r=await runtime.next(reordered(c),generation,credential);
        return r&&reordered({...r,receipt:reordered(r.receipt)});
      },
      read:runtime.download
    };
    const http=privatePhysicalDeltaHTTP('https://machine.test/v1/physical-delta',rpc,workspace);
    let sequence=0;
    async function call(op:string,raw:string,bytes?:Uint8Array,actor=node,rollbackProof=false){
      const action=op==='initialize'?'initialize_physical_delta':op==='status'?'physical_delta_status':op==='next'?'physical_delta_next':op==='read'?'physical_delta_read':op;
      const intent=JSON.stringify({action,workspace,actor_node:actor,manifestSHA256:await sha(raw)});
      const to64=(v:string)=>Buffer.from(v).toString('base64url');
      const cred={nodeId:actor,token:intent,sequence:rollbackProof?sequence:++sequence,proof:'A'.repeat(86)};
      const body=bytes??enc.encode(raw);
      return http(new Request('https://machine.test/v1/physical-delta/'+op,{method:op==='publish'?'PUT':'POST',headers:{'content-type':bytes?'application/octet-stream':'application/json','content-length':String(body.length),'Wick-Physical-Intent':to64(intent),'Wick-Physical-Credential':to64(JSON.stringify(cred)),...(bytes?{'Wick-Physical-Manifest':to64(raw)}:{})},body}));
    }
    const rawChain=JSON.stringify(chain),wrong={...p,chain:{...chain,rootReceiptSHA256:'f'.repeat(64)}};
    assert.equal(await runtime.installPhysicalPolicy(wrong,await signed(wrong)),false);
    assert.equal((await call('initialize',rawChain)).status,403);
    assert.equal(await runtime.eligiblePhysicalPolicy(p),true);
    assert.equal(await runtime.installPhysicalPolicy(p,'A'.repeat(86)),false);
    assert.equal(await runtime.installPhysicalPolicy(p,await signed(p)),true);
    assert.equal(await runtime.installPhysicalPolicy(p,await signed(p)),true);
    mirrored=false;assert.equal((await call('initialize',rawChain)).status,403);mirrored=true;
    deltaMirrored=false;assert.equal((await call('initialize',rawChain)).status,403);deltaMirrored=true;
    wrongEnvelope=true;assert.equal((await call('initialize',rawChain)).status,403);wrongEnvelope=false;
    rootChecks=0;
    const initialized=await call('initialize',rawChain);assert.equal(initialized.status,200);
    assert.equal(rootChecks,1,"initialize must perform one complete fresh root/current graph check");
    const expectedRoot=JSON.stringify({generation:1,receiptSHA256:chain.rootReceiptSHA256});
    assert.equal(await initialized.text(),expectedRoot);
    assert.equal(await (await call('status',rawChain)).text(),expectedRoot);
    assert.equal(rootChecks,2);
    assert.equal(await (await call('initialize',rawChain)).text(),expectedRoot);
    assert.equal(rootChecks,3,'idempotent existing root still rechecks fresh evidence once');
    assert.equal((await call('initialize',rawChain,undefined,node,true)).status,403);
    assert.equal(rootChecks,3,'replayed proof must not reach root check');
    const delta=new Uint8Array(512).fill(5);
    const raw=JSON.stringify({...chain,generation:2,previousReceiptSHA256:chain.rootReceiptSHA256,cipherBytes:delta.length,cipherSHA256:await sha(delta)});
    const absent=await call('receipt',raw);assert.equal(absent.status,404);assert.equal(absent.headers.get('Wick-Physical-Status'),'absent');
    lose=true;assert.equal((await call('publish',raw,delta)).status,403);assert.equal(backing.size,1);
    runtime=createPhysicalRuntime(env,store,q=>baseline.physicalBaselineEvidence(q)); // durable state survives worker restart
    // Existing request handler references old instance, but both share durable state.
    assert.equal((await call('receipt',raw)).status,404);
    const accepted=await call('publish',raw,delta);assert.equal(accepted.status,200);
    const receiptBytes=await accepted.text();
    const receipt=JSON.parse(receiptBytes) as {body:string,signature:string};
    assert.equal(receiptBytes,JSON.stringify({body:receipt.body,signature:receipt.signature}));
    assert.equal(await verifyPhysicalReceipt(receipt.body,receipt.signature,privateJWK),true);
    assert.equal(writes,1);
    assert.equal(await (await call('receipt',raw)).text(),JSON.stringify({body:receipt.body,signature:receipt.signature}));
    assert.deepEqual(await (await call('publish',raw,delta)).json(),receipt);assert.equal(writes,1);
    const next=await call('next',JSON.stringify({chain,generation:2}));
    assert.equal(await next.text(),JSON.stringify({entry:{manifest:raw,receipt:{body:receipt.body,signature:receipt.signature}}}));
    assert.equal(await (await call('status',rawChain)).text(),JSON.stringify({generation:2,receiptSHA256:await sha(JSON.stringify(receipt))}));
    const read=await call('read',raw);assert.deepEqual(new Uint8Array(await read.arrayBuffer()),delta);
    assert.equal((await call('read',raw,undefined,'other')).status,403);
    const over=new Uint8Array(1025),tooLarge=JSON.stringify({...chain,generation:3,previousReceiptSHA256:await sha(JSON.stringify(receipt)),cipherBytes:over.length,cipherSHA256:await sha(over)});
    assert.equal((await call('publish',tooLarge,over)).status,403);
    const nextDelta=new Uint8Array([1,2,3]),rawNext=JSON.stringify({...chain,generation:3,previousReceiptSHA256:await sha(JSON.stringify(receipt)),cipherBytes:nextDelta.length,cipherSHA256:await sha(nextDelta)});
    assert.equal((await call('publish',rawNext,nextDelta)).status,200);
    assert.equal(backing.size,2);
    active=false;assert.equal((await call('read',raw)).status,403);assert.equal((await call('receipt',raw)).status,403);
  }finally{db.close();}
});

test('machine physical responses reject malformed RPC shapes and wrong signed scope',async()=>{
  const chain:PhysicalChain={workspace,sender:node,receiver:node,dataset:'sqlite-db',keyId:'delta',
    keyEpoch:1,graphId:graph,rootReceiptSHA256:'e'.repeat(64),policyEpoch:1};
  const rawChain=JSON.stringify(chain);
  const data=new Uint8Array([1]);
  const raw=JSON.stringify({...chain,generation:2,previousReceiptSHA256:chain.rootReceiptSHA256,
    cipherBytes:data.length,cipherSHA256:await sha(data)});
  const body=physicalReceiptBody(await sha(raw),parsePhysicalManifest(raw));
  const receipt={body,signature:'A'.repeat(86)};
  let head:unknown={receiptSHA256:chain.rootReceiptSHA256,generation:1};
  let result:unknown=reordered(receipt);
  let delivery:unknown={receipt:reordered(receipt),manifest:raw};
  const rpc:PhysicalDeltaRPC={
    initialize:async()=>head as Awaited<ReturnType<PhysicalDeltaRPC['initialize']>>,
    status:async()=>head as Awaited<ReturnType<PhysicalDeltaRPC['status']>>,
    receipt:async()=>result as Awaited<ReturnType<PhysicalDeltaRPC['receipt']>>,
    publish:async()=>result as Awaited<ReturnType<PhysicalDeltaRPC['publish']>>,
    next:async()=>delivery as Awaited<ReturnType<PhysicalDeltaRPC['next']>>,
    read:async()=>data,
  };
  const http=privatePhysicalDeltaHTTP('https://machine.test/v1/physical-delta',rpc,workspace);
  async function call(op:string,payload:string,bytes?:Uint8Array){
    const action=({initialize:'initialize_physical_delta',status:'physical_delta_status',next:'physical_delta_next'} as Record<string,string>)[op]??op;
    const intent=JSON.stringify({action,workspace,actor_node:node,manifestSHA256:await sha(payload)});
    const to64=(v:string)=>Buffer.from(v).toString('base64url');
    const cred={nodeId:node,token:intent,sequence:1,proof:'A'.repeat(86)};
    const content=bytes??enc.encode(payload);
    return http(new Request('https://machine.test/v1/physical-delta/'+op,{method:op==='publish'?'PUT':'POST',
      headers:{'content-type':bytes?'application/octet-stream':'application/json','content-length':String(content.length),
        'Wick-Physical-Intent':to64(intent),'Wick-Physical-Credential':to64(JSON.stringify(cred)),
        ...(bytes?{'Wick-Physical-Manifest':to64(payload)}:{})},body:content}));
  }
  assert.equal(await (await call('initialize',rawChain)).text(),JSON.stringify({generation:1,receiptSHA256:chain.rootReceiptSHA256}));
  assert.throws(()=>canonicalPhysicalChain(reordered(chain)));
  assert.deepEqual(orderedPhysicalRPCChain(reordered(chain)),chain);
  for(const invalid of [{...chain,extra:true},{...chain,graphId:[graph]},
    {...chain,keyEpoch:'1'},{...chain,keyId:undefined}]){
    assert.throws(()=>orderedPhysicalRPCChain(invalid));
  }
  assert.throws(()=>parsePhysicalManifest(raw.replace('"previousReceiptSHA256":"'+chain.rootReceiptSHA256+'"',
    '"previousReceiptSHA256":["'+chain.rootReceiptSHA256+'"]')));
  for(const invalid of [null,{generation:1},{generation:1,receiptSHA256:graph},
    {generation:0,receiptSHA256:graph},{generation:1.5,receiptSHA256:graph},
    {generation:Number.MAX_SAFE_INTEGER+1,receiptSHA256:graph},{generation:'1',receiptSHA256:graph},
    {generation:1,receiptSHA256:chain.rootReceiptSHA256,extra:true}]){
    head=invalid;assert.equal((await call('status',rawChain)).status,403);
  }
  const nextRaw=JSON.stringify({chain,generation:2});
  assert.equal(await (await call('next',nextRaw)).text(),JSON.stringify({entry:{manifest:raw,receipt}}));
  assert.equal(await (await call('receipt',raw)).text(),JSON.stringify(receipt));
  assert.equal(await (await call('publish',raw,data)).text(),JSON.stringify(receipt));
  delivery=null;assert.equal(await (await call('next',nextRaw)).text(),'{"entry":null}');
  result=null;assert.equal((await call('receipt',raw)).status,404);
  for(const invalid of [{body},{...receipt,extra:true},{...receipt,body:body+' '},
    {...receipt,signature:'A'.repeat(85)+'B'},{...receipt,signature:'A'.repeat(85)}]){
    result=invalid;assert.equal((await call('receipt',raw)).status,403);
    assert.equal((await call('publish',raw,data)).status,403);
  }
  for(const invalid of [{manifest:raw,receipt,extra:true},{manifest:raw,receipt:{...receipt,body:body+' '}},
    {manifest:raw.replace('"generation":2','"generation":3'),receipt},
    {manifest:raw.replace('"keyId":"delta"','"keyId":"other"'),receipt}]){
    delivery=invalid;assert.equal((await call('next',nextRaw)).status,403);
  }
});

test('machine initialization requires both separate authorities unless explicitly combined',async()=>{
  const chain:PhysicalChain={workspace,sender:node,receiver:node,dataset:'sqlite-db',keyId:'delta',
    keyEpoch:1,graphId:graph,rootReceiptSHA256:'e'.repeat(64),policyEpoch:1};
  const {db,store}=storeFixture();
  const calls:string[]=[];
  let proof=true,root=true,current=true,combined=true,revokeBeforeCommit=false;
  const d={
    store,
    authenticate:async()=>{calls.push('proof');return proof;},
    approveRoot:async()=>{calls.push('root');return root;},
    authorize:async()=>{calls.push('current');return current;},
    storeAndVerify:async()=>{throw Error('unexpected storage');},
    sign:async()=>{throw Error('unexpected sign');},
    verifySignature:async()=>false,
  };
  try{
    const legacy=createPhysicalAuthority(d);
    current=false;
    await assert.rejects(legacy.ensureInitialized(chain,'proof'));
    assert.deepEqual(calls.splice(0),['proof','root','current']);
    assert.equal(store.list('physical:chain:',10).length,0);
    root=false;current=true;
    await assert.rejects(legacy.ensureInitialized(chain,'proof'));
    assert.deepEqual(calls.splice(0),['proof','root']);
    assert.equal(store.list('physical:chain:',10).length,0);
    const authority=createPhysicalAuthority({...d,authorizeRootAndCurrent:async()=>{
      calls.push('combined');
      if(revokeBeforeCommit)authority.revoke(chain);
      return combined;
    }});
    proof=false;await assert.rejects(authority.ensureInitialized(chain,'proof'));
    assert.deepEqual(calls.splice(0),['proof']);
    proof=true;combined=false;await assert.rejects(authority.ensureInitialized(chain,'proof'));
    assert.deepEqual(calls.splice(0),['proof','combined']);
    assert.equal(store.list('physical:chain:',10).length,0);
    combined=true;
    const expected={generation:1,receiptSHA256:chain.rootReceiptSHA256};
    assert.deepEqual(await authority.ensureInitialized(chain,'proof'),expected);
    assert.deepEqual(calls.splice(0),['proof','combined']);
    const before=JSON.stringify(store.list('physical:chain:',10));
    assert.deepEqual(await authority.ensureInitialized(chain,'proof'),expected);
    assert.deepEqual(calls.splice(0),['proof','combined']);
    assert.equal(JSON.stringify(store.list('physical:chain:',10)),before);
    await assert.rejects(authority.ensureInitialized({...chain,policyEpoch:2},'proof'));
    assert.deepEqual(calls.splice(0),['proof','combined']);
    revokeBeforeCommit=true;
    await assert.rejects(authority.ensureInitialized(chain,'proof'));
    revokeBeforeCommit=false;
    await assert.rejects(authority.ensureInitialized(chain,'proof'));
    assert.deepEqual(calls.splice(0),['proof','combined','proof','combined']);
  }finally{db.close();}
});
