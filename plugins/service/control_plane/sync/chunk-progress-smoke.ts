// Actual local Workerd named RPC + SQLite DO + private handler; storage and
// enrollment are synthetic isolated doubles. No Cloudflare provider calls.
import assert from "node:assert/strict";
import {spawn} from "node:child_process";
import {once} from "node:events";
import {mkdtemp,mkdir,rm,writeFile,readFile} from "node:fs/promises";
import {tmpdir} from "node:os";
import {join,posix} from "node:path";
import {writeModule} from "../tools/worker-module.ts";
const cwd=await mkdtemp(join(tmpdir(),"wick-chunk-progress-"));
const port=Number(process.env.WORKERD_TEST_PORT??"19861");
let proc,closed;
try{
 await mkdir(join(cwd,"sync"));await mkdir(join(cwd,"worker/src"),{recursive:true});await mkdir(join(cwd,"state"));
 const names=["sync/chunk-progress-entrypoint","sync/chunk-progress","sync/key-envelope-registry","sync/chunk-private-http","sync/private-device-http","sync/chunk-policy-probe","sync/chunk-receipt-entrypoint","sync/chunk-receipt-signer","sync/bounded-chunk","sync/stream-multipart","worker/src/store"];
 for(const n of names)await writeModule(new URL("../"+n+".ts",import.meta.url),join(cwd,n+".mjs"));
 const key=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},true,["sign","verify"]);
 const jwk=JSON.stringify(await crypto.subtle.exportKey("jwk",key.privateKey));
 await writeFile(join(cwd,"identity.mjs"),`
 import {WorkerEntrypoint} from "cloudflare:workers";
 export class Identity extends WorkerEntrypoint {
 async authenticateIntent(w,n,t,s,p,i){return w==="lab"&&t==="fixture"&&p==="A".repeat(86)&&JSON.parse(i).workspace===w&&JSON.parse(i).actor_node===n?{workspace:w,nodeId:n}:null;}
 async isProofRegisteredAndNotRevoked(w,n){return w==="lab"&&["s","r"].includes(n);}
 }
 // Explicit synthetic key-envelope readiness fixture ONLY. Production uses
 // the separate private KeyEnvelopeReadiness named RPC.
 let joinAccess=null;
 export class JoinAccess extends WorkerEntrypoint{
  set(a){joinAccess=a;return true;}
  authorize(p,c){if(!joinAccess||p.actor!=="r"||p.recipientNode!=="r"||p.ticketHash!==joinAccess.intent.ticketHash||p.manifestDigest!==joinAccess.intent.manifestDigest||c.nodeId!=="r"||c.token!=="fixture")throw Error("fixture denied");return joinAccess;}
  revalidate(a){return joinAccess!==null&&JSON.stringify(a)===JSON.stringify(joinAccess);}
  revoke(){joinAccess=null;return true;}
 }
 export class EnvelopeReadiness extends WorkerEntrypoint {
 async resolveCommitted(scope){return {...scope,recoveryFingerprint:"a".repeat(64),envelopeSHA256:"b".repeat(64)};}
 }`);
 await writeFile(join(cwd,"storage.mjs"),`
 import {WorkerEntrypoint} from "cloudflare:workers";
 import {stageChunk,promoteChunk,verifyChunk,readImmutableChunk} from "./sync/bounded-chunk.mjs";
 const bucket=()=>{const records=new Map();return {
 async head(k){return records.get(k)||null;},
 async get(k){const v=records.get(k);return v?{...v,body:new Blob([v.data]).stream()}:null;},
 async put(k,data,o){if(records.has(k))return null;const v={key:k,size:data.length,data:data.slice(),checksums:{sha256:await crypto.subtle.digest("SHA-256",data)},customMetadata:o.customMetadata};records.set(k,v);return v;}
 }};
 const staging=bucket(),immutable=bucket();
 export class Storage extends WorkerEntrypoint {
 async transfer(phase,entry,lease,body){const deps={staging,immutable,authorize:s=>this.env.LEASE.authorizeLease(lease,s,phase)};if(phase==="stage")return stageChunk(deps,entry,body);if(phase==="promote")return promoteChunk(deps,entry);return verifyChunk(deps,entry);}
 }
 export class Reader extends WorkerEntrypoint {
 async read(entry,lease){return readImmutableChunk({immutable,authorize:s=>this.env.READ_LEASE.authorizeReadLease(lease,s)},entry);}
 }`);
 await writeFile(join(cwd,"front.mjs"),`
 import {privateChunkHTTP} from "./sync/chunk-private-http.mjs";
 import {STREAM_FORMAT} from "./sync/stream-multipart.mjs";
 export default {async fetch(req,env){
 const enc=new TextEncoder(),hex=b=>Array.from(new Uint8Array(b),v=>v.toString(16).padStart(2,"0")).join("");
 const sha=async b=>hex(await crypto.subtle.digest("SHA-256",b));
 const b64=s=>btoa(s).replaceAll("+","-").replaceAll("/","_").replace(/=+$/u,"");
 const firstChunk=new Uint8Array(1024*1024).fill(72),tail=new Uint8Array(100).fill(23),payload=new Uint8Array(firstChunk.length+tail.length);payload.set(firstChunk);payload.set(tail,firstChunk.length);
 const digest=await sha(firstChunk),tailDigest=await sha(tail),rangeDigest=await sha(enc.encode(digest+tailDigest));
 const m={format:STREAM_FORMAT,workspace:"lab",sender:"s",receiver:"r",dataset:"db",snapshotId:"snap",keyId:"key",keyEpoch:1,generation:1,plainBytes:payload.length-1,cipherBytes:payload.length,cipherSHA256:await sha(payload),chunkSHA256s:[digest,tailDigest],graphId:"1".repeat(64),policyEpoch:1};
 const raw=JSON.stringify(m),manifestSHA256=await sha(enc.encode(raw)),base="https://private.test/chunks";
 const handle=privateChunkHTTP(base,env.COORD,env.RECIPIENT);
 let seq=0;
 async function call(action,opts={}){
 let indexed=["status","stage","promote","verify","ensure_range","read_chunk"].includes(action);
 const actor=opts.actor??(["renew_receipt","read_chunk"].includes(action)?"r":"s");
 const intent={action,workspace:"lab",actor_node:actor,manifestSHA256,...(indexed?{index:0,chunkSHA256:action==="ensure_range"?rangeDigest:digest}:{}),...(action==="ensure_range"?{count:2}:{}),...opts.intent};
 const headers={"Wick-Chunk-Intent":b64(JSON.stringify(intent)),"Wick-Chunk-Credential":b64(JSON.stringify({nodeId:actor,token:opts.bad?"wrong":"fixture",sequence:++seq,proof:"A".repeat(86)}))};
 const body=["receipt","begin","renew_receipt"].includes(action)?enc.encode(opts.raw??raw):action==="stage"?firstChunk:action==="ensure_range"?payload:null;
 if(body){headers["content-length"]=String(body.length);headers["content-type"]=(action==="stage"||action==="ensure_range")?"application/octet-stream":"application/json";}
 const response=await handle(new Request(base+"/"+action,{method:(action==="stage"||action==="ensure_range")?"PUT":"POST",headers,body}));
 return response;
 }
 async function probe(mode,actor=mode==="backup"?"s":"r",graphId="1".repeat(64),policyEpoch=1){
   const intent={action:"verify_policy",workspace:"lab",actor_node:actor,dataset:"db",sender:"s",receiver:"r",keyId:"key",keyEpoch:1,generation:1,recoveryFingerprint:"a".repeat(64),envelopeSHA256:"b".repeat(64),mode,graphId,policyEpoch};
   return handle(new Request(base+"/verify_policy",{method:"POST",headers:{"Wick-Chunk-Intent":b64(JSON.stringify(intent)),"Wick-Chunk-Credential":b64(JSON.stringify({nodeId:actor,token:"fixture",sequence:++seq,proof:"A".repeat(86)}))}}));
 }
 function expect(r,n){if(r.status!==n)throw Error("expected "+n+" got "+r.status);}
 const readiness=async expected=>{const value=await env.STATUS.readiness();if(value.status!==expected||value.graphId!=="1".repeat(64)||Object.keys(value).length!==5)throw Error("wrong authority readiness");};
 await readiness("linked");
 await env.MANAGER.setRule({workspace:"lab",sender:"s",receiver:"r",dataset:"db",keyId:"key",keyEpoch:1},true,0);
 const pre=await probe("backup");expect(pre,200);if((await pre.json()).headGeneration!==0)throw Error("wrong preflight head");
 expect(await probe("restore"),403);expect(await probe("backup","s","1".repeat(64),2),403);expect(await probe("backup","r"),403);expect(await probe("backup","s","2".repeat(64)),403);
 expect(await call("receipt",{bad:true}),403);
 expect(await call("receipt"),404);
 const begun=await call("begin");expect(begun,204);if(begun.headers.get("Wick-Chunk-Ensure")!=="v2"||begun.headers.get("Wick-Chunk-Progress")!=="00")throw Error("compact negotiation missing");
 expect(await call("verify"),403);
 expect(await call("renew_receipt"),403);
 expect(await call("read_chunk"),403);
 expect(await call("stage"),204);
 expect(await call("stage"),204);
 expect(await call("promote"),204);
 expect(await call("ensure_range",{bad:true}),403);
 expect(await call("ensure_range"),204);
 const resumed=await call("begin");expect(resumed,204);if(resumed.headers.get("Wick-Chunk-Progress")!=="33")throw Error("range progress missing");
 const progress=await call("status");expect(progress,200);if((await progress.json()).phase!==3)throw Error("missing progress");
 const first=await call("commit");expect(first,200);const receipt=await first.json();
 await readiness("verified");
 const current=await probe("restore");expect(current,200);if((await current.json()).headGeneration!==1)throw Error("wrong restore preflight");
 const retry=await call("receipt");expect(retry,200);if(JSON.stringify(await retry.json())!==JSON.stringify(receipt))throw Error("retry receipt changed");
 expect(await call("renew_receipt",{actor:"s"}),403);
 expect(await call("read_chunk",{actor:"s"}),403);
 const renewed=await call("renew_receipt");expect(renewed,200);
 if(JSON.stringify(await renewed.json())!==JSON.stringify(receipt))throw Error("unexpired receipt retry changed");
 const restored=await call("read_chunk");expect(restored,200);
 const actual=new Uint8Array(await restored.arrayBuffer());
 if(restored.headers.get("content-length")!==String(firstChunk.length)||restored.headers.get("content-type")!=="application/octet-stream"||actual.some((b,i)=>b!==firstChunk[i])||actual.length!==firstChunk.length)throw Error("wrong readback");
 await env.MANAGER.setRule({workspace:"lab",sender:"s",receiver:"r",dataset:"db",keyId:"key",keyEpoch:1},false,1);
 await readiness("linked");
 expect(await probe("restore"),403);
 expect(await call("renew_receipt"),403);expect(await call("read_chunk"),403);
 // A new cross-device reader must use the original same-node manifest and
 // original receipt; normal recipient API still requires source proof.
 const original={...m,receiver:"s",dataset:"all",snapshotId:"join-snap"},originalRaw=JSON.stringify(original),originalDigest=await sha(enc.encode(originalRaw));
 await env.MANAGER.setRule({workspace:"lab",sender:"s",receiver:"s",dataset:"all",keyId:"key",keyEpoch:1},true,0);
 expect(await call("begin",{raw:originalRaw,intent:{manifestSHA256:originalDigest}}),204);
 expect(await call("ensure_range",{intent:{manifestSHA256:originalDigest}}),204);
 const r=await call("commit",{intent:{manifestSHA256:originalDigest}});expect(r,200);const oldReceipt=await r.json();
 const ticketHash="T".repeat(43),intent={kind:"r2-existing-baseline",workspace:"lab",graphId:original.graphId,ticketHash,sourceNode:"s",recipientNode:"r",sourceRecoveryFingerprint:"a".repeat(64),recipientFingerprint:"R".repeat(43),recipientRecoveryFingerprint:"c".repeat(64),dataset:"all",manifestDigest:originalDigest,receiptDigest:await sha(enc.encode(JSON.stringify(oldReceipt))),generation:1,keyEpoch:1,policyEpoch:1,expiresAt:Date.now()+60000};
 expect(await call("read_chunk",{intent:{manifestSHA256:originalDigest}}),403);
 await env.JOIN_ACCESS.set({intent,envelopeDigest:"d".repeat(64)});
 const get={actor:"r",action:"read-manifest",ticketHash,manifestDigest:originalDigest,recipientNode:"r"},cred={nodeId:"r",token:"fixture",sequence:++seq,proof:"A".repeat(86)};
 const joined=await env.JOIN_READER.readManifest(get,cred);
 if(JSON.stringify(joined.manifest)!==originalRaw||JSON.stringify(joined.receipt)!==JSON.stringify(oldReceipt))throw Error("original read scope changed");
 const chunk=await env.JOIN_READER.readChunk({...get,action:"read-chunk",index:0,chunkDigest:digest},cred);
 if(chunk.length!==firstChunk.length||chunk.some((b,i)=>b!==firstChunk[i]))throw Error("wrong R2 join read");
 await env.JOIN_ACCESS.revoke();let denied=false;try{await env.JOIN_READER.readChunk({...get,action:"read-chunk",index:0,chunkDigest:digest},cred)}catch{denied=true}if(!denied)throw Error("revoked join read accepted");
 return Response.json({passed:true,receipt});
 }};`);
 const mods=(list:string[])=>list.map(n=>`(name="${n}.mjs",esModule=embed "${n}.mjs")`).join(",");
 const name=(n:string,s:string,e:string)=>`(name="${n}",service=(name="${s}",entrypoint="${e}"))`;
 const worker=(n:string,list:string[],bindings:string,extra="")=>`(name="${n}",worker=(compatibilityDate="2026-12-17"${n==="authority"&&mergeSigner?',compatibilityFlags=["nodejs_compat","webcrypto_modern_algorithms"]':""},modules=[${mods(list)}], bindings=[${bindings}]${extra}))`;

 const mergeSigner=process.env.WICK_THREE_WORKER_SECURITY_TEST==="true";
 const consolidate=mergeSigner||process.env.WICK_CONSOLIDATED_CONTROL_TEST==="true";
 async function bundle(entry:string){
  const seen=new Set<string>();async function walk(p:string){if(seen.has(p))return;seen.add(p);const n=p.replace(/\.ts$/,".mjs");await mkdir(join(cwd,posix.dirname(n)),{recursive:true});await writeModule(new URL("../"+p,import.meta.url),join(cwd,n));const b=await readFile(join(cwd,n),"utf8");for(const m of b.matchAll(/(?:from\s*|import\s*)["'](\.{1,2}\/[^"']+\.mjs)["']/g))await walk(posix.normalize(posix.join(posix.dirname(p),m[1])).replace(/\.mjs$/,".ts"));}
  await walk(entry);return [...seen].map(p=>p.replace(/\.ts$/,""));
 }
 const authorityModules=consolidate?await bundle(mergeSigner?"sync/three-worker-security-entrypoint.ts":"sync/consolidated-control-entrypoint.ts"):names.filter(n=>!n.includes("receipt")&&!n.includes("private-http"));
 const signerModules=consolidate?await bundle("sync/compact-signing-entrypoint.ts"):["sync/chunk-receipt-entrypoint","sync/chunk-receipt-signer","sync/bounded-chunk","sync/stream-multipart"];
 const extraNamespaces=consolidate?[ "JoinAuthorityRegistry","LogicalMappingRegistry","LogicalPolicyRegistry","LogicalSyncRegistry",...(mergeSigner?["KeyEnvelopeRegistry","OwnerPolicyStepUpState","ApprovalState"]:[])].map(c=>',(className="'+c+'",uniqueKey="physical-smoke-'+c+'",enableSql=true)').join(""):"";
 const authority=worker("authority",authorityModules,
 [`(name="WORKSPACE_ID",text="lab")`,`(name="SYNC_AUTHORITY_STATUS_MODE",text="production")`,`(name="SYNC_AUTHORITY_GRAPH_ID",text="${"1".repeat(64)}")`,`(name="CHUNK_PROGRESS",durableObjectNamespace=(className="ChunkProgressRegistry"))`,name("SYNC_NODE_IDENTITY","identity","Identity"),'(name="JOIN_R2_RESTORE_ENABLED",text="true")',name("JOIN_R2_RESTORE_ACCESS","identity","JoinAccess"),name("KEY_ENVELOPE_READINESS","identity","EnvelopeReadiness"),name("CHUNK_STORAGE","storage","Storage"),name("CHUNK_READER","storage","Reader"),name("CHUNK_RECEIPT_SIGNER",mergeSigner?"authority":"signer","ChunkReceiptSigner"),...(mergeSigner?[`(name="CHUNK_RECEIPT_PRIVATE_JWK",text=${JSON.stringify(jwk)})`]:[])].join(","),
 ',durableObjectNamespaces=[(className="ChunkProgressRegistry",uniqueKey="fixture-chunk-progress",enableSql=true)'+extraNamespaces+'],durableObjectStorage=(localDisk="disk")');
 const services=[authority,worker("identity",["identity"],""),worker("storage",["storage","sync/bounded-chunk","sync/stream-multipart"],[name("LEASE","authority","ChunkLeaseVerifier"),name("READ_LEASE","authority","ChunkReadLeaseVerifier")].join(",")),
 ...(mergeSigner?[]:[worker("signer",signerModules,`(name="CHUNK_RECEIPT_PRIVATE_JWK",text=${JSON.stringify(jwk)})`)]),
 worker("front",["front","sync/chunk-private-http","sync/private-device-http","sync/chunk-policy-probe","sync/bounded-chunk","sync/stream-multipart"],[name("MANAGER","authority","ChunkPolicyManager"),name("COORD","authority","ChunkCoordinator"),name("RECIPIENT","authority","ChunkRecipientCoordinator"),name("STATUS","authority","ChunkAuthorityStatus"),name("JOIN_READER","authority","JoinR2ChunkReader"),name("JOIN_ACCESS","identity","JoinAccess")].join(",")),
 '(name="disk",disk=(path="state",writable=true))'];
 await writeFile(join(cwd,"config.capnp"),'using Workerd=import "/workerd/workerd.capnp";\nconst config:Workerd.Config=(services=['+services.join(",")+'],sockets=[(name="test",address="127.0.0.1:'+port+'",http=(),service="front")]);');
 proc=spawn(process.env.WORKERD_BIN??"workerd",["serve","config.capnp","config"],{cwd});closed=once(proc,"close");let output="",timer;
 const ready=new Promise(resolve=>{const f=buf=>{output+=buf;if(output.includes("Listening on"))resolve();};proc.stdout.on("data",f);proc.stderr.on("data",f);});
 try{await Promise.race([ready,closed.then(()=>{throw Error(output)}),new Promise((_,reject)=>{timer=setTimeout(()=>reject(Error(output)),10000)})]);}finally{clearTimeout(timer);}
 const r=await fetch("http://127.0.0.1:"+port,{signal:AbortSignal.timeout(30000)});
 assert.equal(r.status,200,output+"\n"+await r.clone().text());
 const result=await r.json();assert.equal(result.passed,true);
 console.log("PASS: actual Workerd "+(consolidate?"consolidated physical/logical authority and signer, ":"")+"private RPC/SQLite DO reentrant storage/read leases + recipient HTTP receipt; synthetic identity/storage and signer key");
}finally{proc?.kill();await closed?.catch(()=>{});await rm(cwd,{recursive:true,force:true});}

