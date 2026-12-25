import assert from "node:assert/strict";
import test from "node:test";
import {createHash,verify,createPublicKey} from "node:crypto";
import {signChunkClaims} from "./chunk-receipt-signer.ts";
import {DatabaseSync} from "node:sqlite";
import {createChunkProgress,parseManifest,productionGraphId} from "./chunk-progress.ts";
import {CHUNK_BYTES,CHUNK_AGGREGATE_LIMIT,CHUNK_MANIFEST_LIMIT} from "./bounded-chunk.ts";
import {STREAM_FORMAT,PROVIDER_STAGE_HARD_LIMIT} from "./stream-multipart.ts";
const hash=(s:string)=>createHash("sha256").update(s).digest("hex");
const p={workspace:"lab",sender:"s",receiver:"r",dataset:"db",keyId:"key",keyEpoch:1};
const m={format:STREAM_FORMAT,...p,snapshotId:"snap",generation:1,plainBytes:1048576,cipherBytes:1048577,cipherSHA256:"a".repeat(64),chunkSHA256s:["b".repeat(64),"c".repeat(64)]};
// Explicit canonical field order agreed with native sender.
const raw=JSON.stringify({format:m.format,workspace:m.workspace,sender:m.sender,receiver:m.receiver,dataset:m.dataset,snapshotId:m.snapshotId,keyId:m.keyId,keyEpoch:m.keyEpoch,generation:m.generation,plainBytes:m.plainBytes,cipherBytes:m.cipherBytes,cipherSHA256:m.cipherSHA256,chunkSHA256s:m.chunkSHA256s,graphId:"1".repeat(64),policyEpoch:1});
const digest=hash(raw);
test("private authority fences exact digest, requires all per-index evidence, CAS and durable retry",async()=>{
 const db=new DatabaseSync(":memory:");db.exec("CREATE TABLE state(k TEXT PRIMARY KEY,v TEXT)");
 const store:any={atomic(fn){db.exec("BEGIN IMMEDIATE");try{const result=fn(store);db.exec("COMMIT");return result;}catch(e){db.exec("ROLLBACK");throw e;}},
 get(k){const r=db.prepare("SELECT v FROM state WHERE k=?").get(k);return r?JSON.parse(r.v):undefined;},
 put(k,v){db.prepare("INSERT INTO state VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v").run(k,JSON.stringify(v));},
 remove(k){db.prepare("DELETE FROM state WHERE k=?").run(k)},
 list(prefix,limit){return db.prepare("SELECT k,v FROM state WHERE k LIKE ? LIMIT ?").all(prefix+"%",limit).map(r=>[r.k,JSON.parse(r.v)])}};
 let workspaceReady=true,workspaceChecks=0,replicaReady=true,replicaChecks=0,active=true,signs=0,verified=0,wrongEvidence=false,millis=1000000,reads=0,envelopeReady=false,envelopeDigest="d".repeat(64),recoveryFingerprint="e".repeat(64);
 const keys=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},true,["sign","verify"]);
 const publicKey=createPublicKey({key:await crypto.subtle.exportKey("jwk",keys.publicKey),format:"jwk"});
 const graph="1".repeat(64);
 let authority:any;
 authority=createChunkProgress({store,productionGraphId:productionGraphId("production",graph),authenticate:async(w,s,intent,credential)=>credential===intent&&w==="lab"&&["s","r"].includes(s),
 resolveEnvelope:async(scope)=>scope.purpose==="workspace-recovery"?workspaceReady?{...scope,recoveryFingerprint:"9".repeat(64),envelopeSHA256:"8".repeat(64)}:null:envelopeReady?{...scope,recoveryFingerprint,envelopeSHA256:envelopeDigest}:null,
 workspaceRecoveryEnabled:true,workspaceRecoveryRequired:true,
 verifyWorkspaceReplica:async(scope)=>{workspaceChecks++;return workspaceReady&&scope.recoveryFingerprint==="9".repeat(64);},
 verifyEnvelopeReplica:async(scope)=>{replicaChecks++;return replicaReady&&scope.envelopeSHA256===envelopeDigest;},
 live:async()=>active,transfer:async(phase,entry,lease)=>{await authority.authorizeLease(lease,entry,phase);if(phase==="verify")verified++;return {scope:wrongEvidence?{...entry,index:99}:entry,verified:phase==="verify"}},
 read:async(entry,lease)=>{await authority.authorizeLease(lease,entry,"read");reads++;return new Uint8Array(entry.index===0?CHUNK_BYTES:1);},
 sign:async(claims)=>{signs++;return signChunkClaims(claims,keys.privateKey,Math.floor(millis/1000))},now:()=>millis});
 const probe=(mode:"backup"|"restore",generation=1)=>({action:"verify_policy",workspace:"lab",actor_node:mode==="backup"?"s":"r",dataset:"db",sender:"s",receiver:"r",keyId:"key",keyEpoch:1,generation,recoveryFingerprint:"e".repeat(64),envelopeSHA256:"d".repeat(64),mode,graphId:graph,policyEpoch:1});
 const check=(v:any)=>authority.verifyPolicy(v,JSON.stringify(v));
 const proof=(action:string,index?:number,actor="s",manifestSHA256=digest)=>JSON.stringify({action,workspace:"lab",actor_node:actor,manifestSHA256,...(index===undefined?{}:{index,chunkSHA256:m.chunkSHA256s[index]})});
 await assert.rejects(authority.begin(raw,digest,proof("begin")));
 authority.setRule(p,true,0);
 await assert.rejects(check(probe("backup")));
 await assert.rejects(authority.receipt(raw,digest,proof("receipt")));
 await assert.rejects(authority.begin(raw,digest,proof("begin")));
 envelopeReady=true;
 const pre=await check(probe("backup"));
 assert.equal(pre.current,true);assert.equal(pre.headGeneration,0);assert.equal(pre.policyEpoch,1);assert.equal(pre.graphId,graph);
 await assert.rejects(check(probe("restore")));
 await assert.rejects(check({...probe("backup"),graphId:"2".repeat(64)}));
 await assert.rejects(check({...probe("backup"),actor_node:"r"}));
 await assert.rejects(check({...probe("backup"),policyEpoch:2}));
 await assert.rejects(check({...probe("backup"),policyEpoch:0}));
 await assert.rejects(check({...probe("backup"),envelopeSHA256:"f".repeat(64)}));
 await assert.rejects(check({...probe("backup"),recoveryFingerprint:"f".repeat(64)}));
 await assert.rejects(check(probe("backup",2)));
 await assert.rejects(authority.verifyPolicy(probe("backup"),"wrong-proof"));
 const {graphId: _g,policyEpoch: _e,...legacy}=JSON.parse(raw); const legacyRaw=JSON.stringify(legacy);
 await assert.rejects(authority.begin(legacyRaw,hash(legacyRaw),proof("begin",undefined,"s",hash(legacyRaw))));
 assert.equal(await authority.receipt(raw,digest,proof("receipt")),null);
 replicaReady=false;await assert.rejects(authority.begin(raw,digest,proof("begin")));replicaReady=true;
 workspaceReady=false;await assert.rejects(authority.begin(raw,digest,proof("begin")));workspaceReady=true;
 await authority.begin(raw,digest,proof("begin"));
 assert.equal(await authority.hasVerifiedBaseline("lab"),false);
 envelopeDigest="f".repeat(64);await assert.rejects(authority.begin(raw,digest,proof("begin")));
 await assert.rejects(authority.operation("stage",digest,0,m.chunkSHA256s[0],proof("stage",0)));
 envelopeDigest="d".repeat(64);recoveryFingerprint="c".repeat(64);
 await assert.rejects(authority.status(digest,0,m.chunkSHA256s[0],proof("status",0)));
 recoveryFingerprint="e".repeat(64);
 await assert.rejects(authority.status(digest,0,m.chunkSHA256s[0],"invalid-proof"));
 const other=raw.replace('"snapshotId":"snap"','"snapshotId":"other"');
 await assert.rejects(authority.begin(other,hash(other),JSON.stringify({action:"begin",workspace:"lab",actor_node:"s",manifestSHA256:hash(other)})));
 wrongEvidence=true;
 await assert.rejects(authority.operation("stage",digest,0,m.chunkSHA256s[0],proof("stage",0)));
 wrongEvidence=false;
 assert.deepEqual(await authority.status(digest,0,m.chunkSHA256s[0],proof("status",0)),{phase:0});
 await assert.rejects(authority.operation("verify",digest,0,m.chunkSHA256s[0],proof("verify",0)));
 await assert.rejects(authority.commit(digest,proof("commit")));
 await assert.rejects(authority.renewReceipt(raw,digest,proof("renew_receipt",undefined,"r")));
 await assert.rejects(authority.readChunk(digest,0,m.chunkSHA256s[0],proof("read_chunk",0,"r")));
 const preChunkReplicaChecks=replicaChecks,preChunkWorkspaceChecks=workspaceChecks;
 for(const i of [0,1])for(const phase of ["stage","promote","verify"])await authority.operation(phase,digest,i,m.chunkSHA256s[i],proof(phase,i));
 assert.equal(replicaChecks,preChunkReplicaChecks);assert.equal(workspaceChecks,preChunkWorkspaceChecks); // no per-chunk R2 readback
 assert.equal(verified,2);
 replicaReady=false;await assert.rejects(authority.commit(digest,proof("commit")));assert.equal(signs,0);replicaReady=true;
 workspaceReady=false;await assert.rejects(authority.commit(digest,proof("commit")));assert.equal(signs,0);workspaceReady=true;
 envelopeReady=false;await assert.rejects(authority.commit(digest,proof("commit")));envelopeReady=true;
 const receipt=await authority.commit(digest,proof("commit"));

 assert.equal(await authority.hasVerifiedBaseline("lab"),true);
 assert.equal((await check(probe("restore"))).headGeneration,1);
 assert.equal((await check(probe("backup",2))).headGeneration,1);
 assert.equal(await authority.hasVerifiedBaseline("wrong"),false);
 const head=store.list("chunk:verified-head:",16)[0];
 store.put(head[0],{...head[1],graphId:"2".repeat(64)});
 await assert.rejects(check(probe("restore")));await assert.rejects(check(probe("backup",2)));
 assert.equal(await authority.hasVerifiedBaseline("lab"),false);
 store.put(head[0],head[1]);
 assert.deepEqual(await authority.receipt(raw,digest,proof("receipt")),receipt);
 assert.deepEqual(await authority.commit(digest,proof("commit")),receipt);
 assert.equal(signs,1);
 assert.equal(verify("sha256",Buffer.from("wick/snapshot-chunk-receipt/v1\0"+JSON.stringify(receipt.claims)),publicKey,Buffer.from(receipt.signature,"base64")),true);
 await assert.rejects(authority.renewReceipt(raw,digest,proof("renew_receipt")));
 await assert.rejects(authority.readChunk(digest,0,m.chunkSHA256s[0],proof("read_chunk",0)));
 assert.deepEqual(await authority.renewReceipt(raw,digest,proof("renew_receipt",undefined,"r")),receipt);
 assert.equal((await authority.readChunk(digest,1,m.chunkSHA256s[1],proof("read_chunk",1,"r"))).length,1);
 assert.equal(reads,1);
 envelopeReady=false;
 await assert.rejects(check(probe("restore")));
 assert.equal(await authority.hasVerifiedBaseline("lab"),false);
 await assert.rejects(authority.readChunk(digest,0,m.chunkSHA256s[0],proof("read_chunk",0,"r")));
 await assert.rejects(authority.renewReceipt(raw,digest,proof("renew_receipt",undefined,"r")));
 await assert.rejects(authority.receipt(raw,digest,proof("receipt")));
 envelopeReady=true;
 await assert.rejects(authority.readChunk(digest,0,m.chunkSHA256s[1],proof("read_chunk",0,"r")));
 millis=1900000;
 await assert.rejects(authority.readChunk(digest,0,m.chunkSHA256s[0],proof("read_chunk",0,"r")));
 const renewed=await authority.renewReceipt(raw,digest,proof("renew_receipt",undefined,"r"));
 assert.deepEqual(renewed.claims.slice(0,14),receipt.claims.slice(0,14));
 assert.equal(renewed.claims[14],1900);assert.equal(renewed.claims[15],2800);
 assert.equal(signs,2);
 assert.deepEqual(await authority.renewReceipt(raw,digest,proof("renew_receipt",undefined,"r")),renewed);
 assert.equal(signs,2);
 assert.equal((await authority.readChunk(digest,0,m.chunkSHA256s[0],proof("read_chunk",0,"r"))).length,CHUNK_BYTES);
 // A later generation commits; recipient cannot renew or read older one.
 const next=JSON.stringify({...JSON.parse(raw),snapshotId:"next",generation:2}),nextDigest=hash(next);
 await authority.begin(next,nextDigest,proof("begin",undefined,"s",nextDigest));
 for(const i of [0,1])for(const phase of ["stage","promote","verify"])await authority.operation(phase,nextDigest,i,m.chunkSHA256s[i],proof(phase,i,"s",nextDigest));
 await authority.commit(nextDigest,proof("commit",undefined,"s",nextDigest));
 await assert.rejects(check(probe("restore")));
 assert.equal((await check(probe("restore",2))).headGeneration,2);
 await assert.rejects(authority.renewReceipt(raw,digest,proof("renew_receipt",undefined,"r")));
 await assert.rejects(authority.readChunk(digest,0,m.chunkSHA256s[0],proof("read_chunk",0,"r")));
 active=false;await assert.rejects(check(probe("restore",2)));assert.equal(await authority.hasVerifiedBaseline("lab"),false);await assert.rejects(authority.receipt(raw,digest,proof("receipt")));await assert.rejects(authority.renewReceipt(next,nextDigest,proof("renew_receipt",undefined,"r",nextDigest)));active=true;
 authority.setRule(p,false,1);assert.equal(await authority.hasVerifiedBaseline("lab"),false);authority.setRule(p,true,2);assert.equal(await authority.hasVerifiedBaseline("lab"),false);await assert.rejects(check(probe("backup",3)));
 const stale=JSON.stringify({...JSON.parse(raw),snapshotId:"stale-epoch",generation:3});
 await assert.rejects(authority.begin(stale,hash(stale),proof("begin",undefined,"s",hash(stale))));await assert.rejects(authority.receipt(raw,digest,proof("receipt")));
 db.close();
});

test("maximum bounded chunk manifest fits 40 KiB; 513 chunks and over-limit bodies denied",async()=>{
  assert.equal(PROVIDER_STAGE_HARD_LIMIT,192*CHUNK_BYTES);
  const manifest={...JSON.parse(raw),plainBytes:CHUNK_AGGREGATE_LIMIT-CHUNK_BYTES,cipherBytes:CHUNK_AGGREGATE_LIMIT,chunkSHA256s:Array(512).fill("a".repeat(64))};
  const canonical=JSON.stringify(manifest);
  assert.ok(Buffer.byteLength(canonical)<CHUNK_MANIFEST_LIMIT);
  assert.equal(parseManifest(canonical).chunkSHA256s.length,512);
  assert.throws(()=>parseManifest(JSON.stringify({...manifest,cipherBytes:CHUNK_AGGREGATE_LIMIT+1,chunkSHA256s:Array(513).fill("a".repeat(64))})));
  assert.throws(()=>parseManifest(" ".repeat(CHUNK_MANIFEST_LIMIT+1)));
});

test("readiness graph is explicitly approved production only",()=>{
 assert.equal(productionGraphId(undefined,"1".repeat(64)),null);
 assert.equal(productionGraphId("development","1".repeat(64)),null);
 assert.equal(productionGraphId("production","fixture"),null);
 assert.equal(productionGraphId("production","1".repeat(64)),"1".repeat(64));
});


test("owner progress reports exact durable stages and bytes without manifest data",async()=>{
 const data=new Map<string,any>();
 const store:any={get:(k:string)=>data.get(k),put:(k:string,v:any)=>data.set(k,v),remove:(k:string)=>data.delete(k),atomic:(f:any)=>f(store),list:(p:string,max:number)=>[...data].filter(([k])=>k.startsWith(p)).slice(0,max)};
 const graph="1".repeat(64),workspace="lab",node="kilo";
 const manifest={format:STREAM_FORMAT,workspace,sender:node,receiver:node,dataset:"all",snapshotId:"snap",keyId:"key",keyEpoch:1,generation:1,plainBytes:CHUNK_BYTES,cipherBytes:CHUNK_BYTES+1,cipherSHA256:"a".repeat(64),chunkSHA256s:["b".repeat(64),"c".repeat(64)],graphId:graph,policyEpoch:1};
 const raw=JSON.stringify(manifest),digest=hash(raw);
 let core:any;
 const keys=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},false,["sign","verify"]);
 let t=1000000;
 core=createChunkProgress({store,productionGraphId:graph,authenticate:async()=>true,live:async()=>true,
 resolveEnvelope:async(scope)=>({...scope,recoveryFingerprint:"d".repeat(64),envelopeSHA256:"e".repeat(64)}),
 transfer:async(phase,entry,lease)=>{await core.authorizeLease(lease,entry,phase);return {scope:entry,verified:phase==="verify"}},
 sign:async(claims)=>signChunkClaims(claims,keys.privateKey,Math.floor(t/1000)),now:()=>t});
 const policy={workspace,sender:node,receiver:node,dataset:"all",keyId:"key",keyEpoch:1};
 core.setRule(policy,true,0);
 await core.begin(raw,digest,{});
 assert.deepEqual(core.backupProgress(workspace),[{nodeId:node,generation:1,totalChunks:2,stagedChunks:0,promotedChunks:0,verifiedChunks:0,cipherBytes:CHUNK_BYTES+1,verifiedBytes:0,startedAt:t,updatedAt:t,receiptCommitted:false}]);
 for(const phase of ["stage","promote","verify"]) {t+=1000;await core.operation(phase,digest,0,manifest.chunkSHA256s[0],{});}
 let [progress]=core.backupProgress(workspace);
 assert.equal(progress.verifiedChunks,1);assert.equal(progress.verifiedBytes,CHUNK_BYTES);assert.equal(progress.receiptCommitted,false);
 assert.equal(progress.updatedAt,t);assert.ok(!JSON.stringify(progress).includes(digest));
 for(const phase of ["stage","promote","verify"]) {t+=1000;await core.operation(phase,digest,1,manifest.chunkSHA256s[1],{});}
 assert.equal(core.backupProgress(workspace)[0].receiptCommitted,false);
 const signedReceipt=await core.commit(digest,{});
 const source=await core.joinSourceEvidence(workspace,node,"all",graph);assert.deepEqual(source,{workspace,sourceNode:node,dataset:"all",graphId:graph,manifestDigest:digest,receiptDigest:hash(JSON.stringify(signedReceipt)),generation:1,keyEpoch:1,recoveryFingerprint:"d".repeat(64),policyEpoch:1});
 await assert.rejects(core.joinSourceEvidence(workspace,node,"database",graph));await assert.rejects(core.joinSourceEvidence(workspace,"other","all",graph));await assert.rejects(core.joinSourceEvidence(workspace,node,"all","2".repeat(64)));
 [progress]=core.backupProgress(workspace);
 assert.equal(progress.verifiedBytes,CHUNK_BYTES+1);assert.equal(progress.receiptCommitted,true);
 assert.deepEqual(core.backupProgress("other"),[]);
 core.setRule(policy,false,1);
 assert.deepEqual(core.backupProgress(workspace),[]);await assert.rejects(core.joinSourceEvidence(workspace,node,"all",graph));
});

test("compact exact chunk resumes durable phases without storage replay and rechecks revocation",async()=>{
 const data=new Map<string,any>();
 const store:any={get:(k:string)=>data.get(k),put:(k:string,v:any)=>data.set(k,v),remove:(k:string)=>data.delete(k),atomic:(f:any)=>f(store),list:(p:string,max:number)=>[...data].filter(([k])=>k.startsWith(p)).slice(0,max)};
 const graph="1".repeat(64), bytes=new Uint8Array(CHUNK_BYTES).fill(17), tail=new Uint8Array([23]);
 const digestBytes=(b:Uint8Array)=>createHash("sha256").update(b).digest("hex");
 const manifest={...JSON.parse(raw),chunkSHA256s:[digestBytes(bytes),digestBytes(tail)]};
 const canonical=JSON.stringify(manifest),d=hash(canonical);
 const phases:string[]=[];let failVerify=true,active=true,revokeAfterStage=false;
 let core:any;
 core=createChunkProgress({store,productionGraphId:graph,
 authenticate:async(w,s,intent,c)=>w===p.workspace&&s===p.sender&&intent===c,live:async()=>active,
 resolveEnvelope:async(scope)=>({...scope,recoveryFingerprint:"d".repeat(64),envelopeSHA256:"e".repeat(64)}),
 transfer:async(phase,entry,lease,body)=>{
  await core.authorizeLease(lease,entry,phase);
  phases.push(phase+":"+entry.index);
  if(phase==="stage")assert.equal(digestBytes(body!),entry.chunkSHA256);
  if(phase==="verify"&&failVerify)throw Error("lost verification");
  if(phase==="stage"&&revokeAfterStage)active=false;
  return {scope:entry,verified:phase==="verify"};
 },
 sign:async()=>{throw Error("receipt must not be signed by ensure");}});
 const proof=(action:string,index?:number)=>JSON.stringify({action,workspace:p.workspace,actor_node:p.sender,manifestSHA256:d,...(index===undefined?{}:{index,chunkSHA256:manifest.chunkSHA256s[index]})});
 core.setRule(p,true,0);
 assert.equal((await core.begin(canonical,d,proof("begin"))).progress,"00");
 await assert.rejects(core.ensure(d,0,manifest.chunkSHA256s[0],proof("stage",0),bytes));
 await assert.rejects(core.ensure(d,0,manifest.chunkSHA256s[0],proof("ensure",0),new Uint8Array(CHUNK_BYTES)));
 assert.deepEqual(phases,[]);
 await assert.rejects(core.ensure(d,0,manifest.chunkSHA256s[0],proof("ensure",0),bytes));
 assert.equal((await core.begin(canonical,d,proof("begin"))).progress,"20");
 assert.deepEqual(phases,["stage:0","promote:0","verify:0"]);
 failVerify=false;
 await core.ensure(d,0,manifest.chunkSHA256s[0],proof("ensure",0),bytes);
 assert.equal((await core.begin(canonical,d,proof("begin"))).progress,"30");
 await core.ensure(d,0,manifest.chunkSHA256s[0],proof("ensure",0),bytes);
 assert.deepEqual(phases,["stage:0","promote:0","verify:0","verify:0"]);
 revokeAfterStage=true;
 await assert.rejects(core.ensure(d,1,manifest.chunkSHA256s[1],proof("ensure",1),tail));
 assert.equal(phases.at(-1),"stage:1");
 assert.ok(!phases.includes("promote:1"));
 active=true;revokeAfterStage=false;
 assert.equal((await core.begin(canonical,d,proof("begin"))).progress,"30");
 const rangeHash=hash(manifest.chunkSHA256s.join(""));
 const rangeProof=JSON.stringify({action:"ensure_range",workspace:p.workspace,actor_node:p.sender,manifestSHA256:d,index:0,chunkSHA256:rangeHash,count:2});
 const joined=new Uint8Array(CHUNK_BYTES+1);joined.set(bytes);joined.set(tail,CHUNK_BYTES);
 await assert.rejects(core.ensureRange(d,0,rangeHash,2,proof("ensure",0),joined));
 await assert.rejects(core.ensureRange(d,0,rangeHash,5,rangeProof,joined));
 joined[CHUNK_BYTES]=0;
 await assert.rejects(core.ensureRange(d,0,rangeHash,2,rangeProof,joined));
 joined[CHUNK_BYTES]=tail[0];
 const before=phases.length;
 await core.ensureRange(d,0,rangeHash,2,rangeProof,joined);
 assert.deepEqual(phases.slice(before),["stage:1","promote:1","verify:1"]);
 assert.equal((await core.begin(canonical,d,proof("begin"))).progress,"33");
});
