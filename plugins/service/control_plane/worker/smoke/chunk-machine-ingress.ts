// Isolated actual Workerd test: exact native machine ingress -> private
// coordinator -> real enrolled proof Registry SQLite DO -> progress SQLite DO.
// Storage is a synthetic mock and signing keys are freshly generated here.
import assert from "node:assert/strict";
import {spawn} from "node:child_process";
import {once} from "node:events";
import {mkdtemp,mkdir,rm,writeFile} from "node:fs/promises";
import {tmpdir} from "node:os";
import {join} from "node:path";
import {writeModule} from "../../tools/worker-module.ts";
import {digest,encode,enrollmentInput} from "../src/auth.ts";
import {deviceProofInput,SYNC_PROOF_PATH} from "../src/device-proof.ts";
import {STREAM_FORMAT} from "../../sync/stream-multipart.ts";
const cwd=await mkdtemp(join(tmpdir(),"wick-chunk-ingress-"));
const port=Number(process.env.WORKERD_TEST_PORT??"19864");
const workspace="fixture",owner="https://gate.example.test",machine="https://devices.example.test",base="/v1/chunks";
const issuer="https://fixture.cloudflareaccess.com",enc=new TextEncoder();
const ec={name:"ECDSA",namedCurve:"P-256"},sig={name:"ECDSA",hash:"SHA-256"};
const rsa={name:"RSASSA-PKCS1-v1_5",modulusLength:2048,publicExponent:Uint8Array.from([1,0,1]),hash:"SHA-256"};
const access=await crypto.subtle.generateKey(rsa,true,["sign","verify"]);
const jwk={...await crypto.subtle.exportKey("jwk",access.publicKey),kid:"fixture"};
const now=Math.floor(Date.now()/1000);
const prefix=[{alg:"RS256",kid:jwk.kid},{iss:issuer,sub:"fixture-owner",aud:["fixture-aud"],type:"app",email:"fixture@example.test",iat:now,exp:now+300}].map(v=>encode(enc.encode(JSON.stringify(v)))).join(".");
const jwt=prefix+"."+encode(new Uint8Array(await crypto.subtle.sign(rsa,access.privateKey,enc.encode(prefix))));
const receiptKey=await crypto.subtle.generateKey(ec,true,["sign","verify"]);
const receiptJWK=JSON.stringify(await crypto.subtle.exportKey("jwk",receiptKey.privateKey));
const payload=new Uint8Array(100).fill(72);
const hex=async(b:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",b)),x=>x.toString(16).padStart(2,"0")).join("");
const chunkSHA256=await hex(payload);
let proc,closed;
try{
 await mkdir(join(cwd,"sync"));await mkdir(join(cwd,"worker/src"),{recursive:true});await mkdir(join(cwd,"state"));
 const group=["worker/src/index","worker/src/store","worker/src/auth","worker/src/device-proof","worker/src/revocation","worker/src/sync-identity","worker/src/machine-ingress","worker/src/database-join","worker/src/join-token","worker/src/owner-policy-stepup-http","sync/storage-metadata","sync/backup-progress","sync/baseline-policy-contract","sync/logical-mapping-registry","sync/logical-data-match","sync/join-r2-restore-policy","sync/join-r2-private-http","sync/key-envelope-registry","sync/logical-apply-permit","sync/logical-mapping-setup-http","sync/join-challenge-http","sync/logical-private-http"];
 const chunk=["sync/chunk-progress-entrypoint","sync/chunk-progress","sync/key-envelope-registry","sync/key-envelope-entrypoint","sync/key-envelope-private-http","sync/chunk-private-http","sync/private-device-http","sync/chunk-policy-probe","sync/chunk-receipt-entrypoint","sync/chunk-receipt-signer","sync/bounded-chunk","sync/stream-multipart"];
 for(const n of [...group,...chunk])await writeModule(new URL("../../"+n+".ts",import.meta.url),join(cwd,n+".mjs"));
 await writeFile(join(cwd,"jwks.mjs"),"export default {fetch(){return Response.json("+JSON.stringify({keys:[jwk]})+");}}");
 await writeFile(join(cwd,"storage.mjs"),`
 import {WorkerEntrypoint} from "cloudflare:workers";
 import {stageChunk,promoteChunk,verifyChunk,readImmutableChunk} from "./sync/bounded-chunk.mjs";
 const bucket=()=>{const records=new Map();return {
 async head(k){return records.get(k)||null;},async get(k){const v=records.get(k);return v?{...v,body:new Blob([v.data]).stream()}:null;},
 async put(k,data,o){if(records.has(k))return null;const v={key:k,size:data.length,data:data.slice(),checksums:{sha256:await crypto.subtle.digest("SHA-256",data)},customMetadata:o.customMetadata};records.set(k,v);return v;}
 }};
 const staging=bucket(),immutable=bucket();
 export class Storage extends WorkerEntrypoint {async transfer(phase,entry,lease,body){const deps={staging,immutable,authorize:s=>this.env.LEASE.authorizeLease(lease,s,phase)};if(phase==="stage")return stageChunk(deps,entry,body);if(phase==="promote")return promoteChunk(deps,entry);return verifyChunk(deps,entry);}}
 export class Reader extends WorkerEntrypoint {async read(entry,lease){return readImmutableChunk({immutable,authorize:s=>this.env.READ_LEASE.authorizeReadLease(lease,s)},entry);}}
 `);
 await writeFile(join(cwd,"front.mjs"),`
 import {withMachineIngress} from "./worker/src/machine-ingress.mjs";
 export default {async fetch(req,env,ctx){
   const incoming=new URL(req.url);
   // These fixture-only paths create synthetic identities and owner-approved
   // scope. They are not present in the production ingress module.
   if(incoming.pathname.startsWith("/fixture/manage/"))return env.MGMT.fetch(new Request("https://gate.example.test"+incoming.pathname.slice("/fixture/manage".length),req));
   if(incoming.pathname==="/fixture/policy"){const p=await req.json();return Response.json(await env.MANAGER.setRule(p,true,0));}
   if(incoming.pathname==="/fixture/envelope-policy"){const {scope,enabled,expectedRevision}=await req.json();return Response.json(await env.ENVELOPE_POLICY.setPolicy(scope,enabled,expectedRevision));}
   const mode=req.headers.get("x-fixture-mode"), origin=req.headers.get("x-fixture-origin")??"https://devices.example.test";
   const target=new Request(origin+incoming.pathname+incoming.search,req);
   target.headers.delete("x-fixture-mode");target.headers.delete("x-fixture-origin");
   const config={...env,WORKSPACE_ID:"fixture",DASHBOARD_ORIGIN:"https://gate.example.test",GATE_MACHINE_ORIGIN:"https://devices.example.test",
    NODE_REQUEST_AUTH:mode==="legacy"?"legacy":"proof-v1",GATE_MACHINE_INGRESS_ENABLED:"true",
    GATE_CHUNK_INGRESS_ENABLED:mode==="disabled"?"false":"true",ENROLLED_SYNC_CHUNK_IDENTITY:"true",CHUNK_COORDINATOR:mode==="missing"?undefined:env.COORD,
    CHUNK_RECIPIENT_COORDINATOR:env.RECIPIENT,GATE_KEY_ENVELOPE_INGRESS_ENABLED:mode==="key-disabled"?"false":"true",
    KEY_ENVELOPE_PUBLISHER:mode==="key-missing"?undefined:env.ENVELOPE_PUBLISH,KEY_ENVELOPE_RECIPIENT:env.ENVELOPE_READ,GATE_MACHINE_RATE_LIMITER:mode==="missing-limit"?undefined:{limit:async()=>({success:mode!=="limited"})}};
   return withMachineIngress({fetch(){return new Response(null,{status:418})}}).fetch(target,config,ctx);
 }};
 `);
 const mods=(list:string[])=>list.map(n=>`(name="${n}.mjs",esModule=embed "${n}.mjs")`).join(",");
 const binding=(n:string,s:string,e?:string)=>`(name="${n}",service=(name="${s}"${e?',entrypoint="'+e+'"':''}))`;
 const vars=(o:Record<string,string>)=>Object.entries(o).map(([n,v])=>`(name="${n}",text=${JSON.stringify(v)})`);
 const worker=(n:string,list:string[],bindings:string[],extra="")=>`(name="${n}",worker=(compatibilityDate="2026-12-17",modules=[${mods(list)}], bindings=[${bindings.join(",")}]${extra}))`;
 const authority=worker("authority",[...chunk.filter(n=>!n.includes("receipt")&&!n.includes("private-http")&&!n.includes("key-envelope-entrypoint")),"worker/src/store"],
 [...vars({WORKSPACE_ID:workspace}),'(name="CHUNK_PROGRESS",durableObjectNamespace=(className="ChunkProgressRegistry"))',binding("SYNC_NODE_IDENTITY","management","RegistryChunkIdentity"),binding("KEY_ENVELOPE_READINESS","envelopes","KeyEnvelopeReadiness"),
 binding("CHUNK_STORAGE","storage","Storage"),binding("CHUNK_READER","storage","Reader"),binding("CHUNK_RECEIPT_SIGNER","signer","ChunkReceiptSigner")],
 ',durableObjectNamespaces=[(className="ChunkProgressRegistry",uniqueKey="fixture-chunk-progress",enableSql=true)],durableObjectStorage=(localDisk="disk")');
 const management=worker("management",["worker/src/sync-identity",...group.filter(n=>["worker/src/index","worker/src/store","worker/src/auth","worker/src/device-proof","worker/src/revocation","worker/src/database-join","worker/src/join-token","sync/storage-metadata","sync/backup-progress"].includes(n))],
 [...vars({WORKSPACE_ID:workspace,DASHBOARD_ORIGIN:owner,ACCESS_TEAM_URL:issuer,ACCESS_AUDIENCE:"fixture-aud",ACCESS_OWNER_SUB:"fixture-owner",NODE_REQUEST_AUTH:"proof-v1",ENROLLED_SYNC_CHUNK_IDENTITY:"true"}),
 '(name="REGISTRY",durableObjectNamespace=(className="Registry"))'],
 ',globalOutbound="jwks",durableObjectNamespaces=[(className="Registry",uniqueKey="fixture-machine-enrollment",enableSql=true)],durableObjectStorage=(localDisk="disk")');
 const envelopes=worker("envelopes",["sync/key-envelope-entrypoint","sync/key-envelope-registry","worker/src/store"],
 [...vars({WORKSPACE_ID:workspace,KEY_ENVELOPE_ENABLED:"true"}),'(name="KEY_ENVELOPE_REGISTRY",durableObjectNamespace=(className="KeyEnvelopeRegistry"))',binding("SYNC_NODE_IDENTITY","management","RegistryChunkIdentity")],
 ',durableObjectNamespaces=[(className="KeyEnvelopeRegistry",uniqueKey="fixture-envelope-state",enableSql=true)],durableObjectStorage=(localDisk="disk")');
 const services=[authority,management,envelopes,worker("jwks",["jwks"],[]),
 worker("storage",["storage","sync/bounded-chunk","sync/stream-multipart"],[binding("LEASE","authority","ChunkLeaseVerifier"),binding("READ_LEASE","authority","ChunkReadLeaseVerifier")]),
 worker("signer",["sync/chunk-receipt-entrypoint","sync/chunk-receipt-signer","sync/bounded-chunk","sync/stream-multipart"],vars({CHUNK_RECEIPT_PRIVATE_JWK:receiptJWK})),
 worker("front",["front",...group.filter(n=>!n.includes("sync-identity")),"sync/chunk-private-http","sync/private-device-http","sync/chunk-policy-probe","sync/key-envelope-private-http","sync/key-envelope-registry","sync/bounded-chunk","sync/stream-multipart"],
 [binding("MGMT","management"),binding("MANAGER","authority","ChunkPolicyManager"),binding("COORD","authority","ChunkCoordinator"),binding("RECIPIENT","authority","ChunkRecipientCoordinator"),binding("ENVELOPE_POLICY","envelopes","KeyEnvelopePolicyManager"),binding("ENVELOPE_PUBLISH","envelopes","KeyEnvelopePublisher"),binding("ENVELOPE_READ","envelopes","KeyEnvelopeRecipient")]),
 '(name="disk",disk=(path="state",writable=true))'];
 await writeFile(join(cwd,"config.capnp"),'using Workerd=import "/workerd/workerd.capnp";\nconst config:Workerd.Config=(services=['+services.join(",")+'],sockets=[(name="test",address="127.0.0.1:'+port+'",http=(),service="front")]);');
 proc=spawn(process.env.WORKERD_BIN??"workerd",["serve","config.capnp","config"],{cwd});closed=once(proc,"close");let output="",timer;
 const ready=new Promise(resolve=>{const f=buf=>{output+=buf;if(output.includes("Listening on"))resolve();};proc.stdout.on("data",f);proc.stderr.on("data",f);});
 try{await Promise.race([ready,closed.then(()=>{throw Error(output)}),new Promise((_,reject)=>{timer=setTimeout(()=>reject(Error("Workerd startup timeout "+output)),30000)})]);}finally{clearTimeout(timer);}
 const local="http://127.0.0.1:"+port;
 async function fixture(path:string,body:unknown,headers:Record<string,string>={}){
  const r=await fetch(local+path,{method:"POST",headers:{"content-type":"application/json",...headers},body:JSON.stringify(body)});
  assert.ok(r.ok,"fixture "+path+" "+r.status+" "+await r.clone().text());return r.json();
 }
 async function enroll(label:string){
  const key=await crypto.subtle.generateKey(ec,true,["sign","verify"]);
  const publicKey=await crypto.subtle.exportKey("jwk",key.publicKey);
  const fingerprint=await digest(JSON.stringify({crv:"P-256",kty:"EC",x:publicKey.x,y:publicKey.y}));
  const {ticket}=await fixture("/fixture/manage/v1/pairings",{label,fingerprint},{"cf-access-jwt-assertion":jwt,origin:owner});
  const platform="linux",proof=encode(new Uint8Array(await crypto.subtle.sign(sig,key.privateKey,enrollmentInput(workspace,ticket,fingerprint,platform))));
  const result=await fixture("/fixture/manage/v1/enroll",{ticket,fingerprint,platform,proof,publicKey});
  return {nodeId:result.node.id,token:result.token,key:key.privateKey,seq:0};
 }
 const sender=await enroll("fixture-kilo-only"),receiver=sender,other=await enroll("fixture-unauthorized-device");
 const policy={workspace,sender:sender.nodeId,receiver:receiver.nodeId,dataset:"db",keyId:"key",keyEpoch:1};
 assert.equal(await fixture("/fixture/policy",policy),1);
 const manifest={format:STREAM_FORMAT,workspace,sender:sender.nodeId,receiver:receiver.nodeId,dataset:"db",snapshotId:"fixture-snapshot",keyId:"key",keyEpoch:1,generation:1,plainBytes:99,cipherBytes:100,cipherSHA256:chunkSHA256,chunkSHA256s:[chunkSHA256]};
 const raw=JSON.stringify(manifest),manifestSHA256=await hex(enc.encode(raw));
 async function auth(action:string,device=sender,opts:{mode?:string,origin?:string,path?:string,method?:string,wrongProof?:boolean,replay?:boolean}={}){
  const indexed=["status","stage","promote","verify","read_chunk"].includes(action);
  const intent=JSON.stringify({action,workspace,actor_node:device.nodeId,manifestSHA256,...(indexed?{index:0,chunkSHA256}:{})});
  if(!opts.replay)device.seq++;
  const proof=encode(new Uint8Array(await crypto.subtle.sign(sig,opts.wrongProof?other.key:device.key,
    await deviceProofInput(workspace,device.nodeId,"POST",SYNC_PROOF_PATH,String(device.seq),await digest(device.token),enc.encode(intent)))));
  const credential={nodeId:device.nodeId,token:device.token,sequence:device.seq,proof};
  const body=["receipt","begin","renew_receipt"].includes(action)?raw:action==="stage"?payload:undefined;
  const headers:Record<string,string>={"cf-connecting-ip":"203.0.113.2","Wick-Chunk-Intent":Buffer.from(intent).toString("base64url"),"Wick-Chunk-Credential":Buffer.from(JSON.stringify(credential)).toString("base64url")};
  if(body!==undefined)headers["content-type"]=action==="stage"?"application/octet-stream":"application/json";
  if(opts.mode)headers["x-fixture-mode"]=opts.mode;
  if(opts.origin)headers["x-fixture-origin"]=opts.origin;
  return fetch(local+(opts.path??base+"/"+action),{method:opts.method??(action==="stage"?"PUT":"POST"),headers,body:body as BodyInit});
 }
 for(const [opts,status] of [[{mode:"disabled"},404],[{mode:"missing"},503],[{mode:"legacy"},503],[{mode:"missing-limit"},503],[{mode:"limited"},429],[{origin:owner},404],[{path:base+"/receipt?query=1"},404]] as const){
  assert.equal((await auth("receipt",sender,opts)).status,status);
 }
 assert.equal((await auth("receipt",sender,{wrongProof:true})).status,403);
 // Existing explicit chunk policy without committed recovery envelope denies
 // even a genuine enrolled proof; absence must not request upload.
 const unready=await auth("receipt");assert.equal(unready.status,403);assert.equal(unready.headers.get("Wick-Chunk-Status"),null);
 const envelope=crypto.getRandomValues(new Uint8Array(1300));
 const envelopeScope={purpose:"snapshot",...policy,recoveryFingerprint:"a".repeat(64),envelopeSHA256:await hex(envelope)};
 assert.deepEqual(await fixture("/fixture/envelope-policy",{scope:envelopeScope,enabled:true,expectedRevision:0}),{revision:1});
 async function envelopeAuth(action:string,device=sender,opts:{mode?:string,origin?:string,path?:string,method?:string,wrongProof?:boolean,replay?:boolean}={}){
  const intent=JSON.stringify({action,workspace,actor_node:device.nodeId,purpose:envelopeScope.purpose,dataset:envelopeScope.dataset,sender:envelopeScope.sender,receiver:envelopeScope.receiver,keyId:envelopeScope.keyId,keyEpoch:envelopeScope.keyEpoch,recoveryFingerprint:envelopeScope.recoveryFingerprint,envelopeSHA256:envelopeScope.envelopeSHA256});
  if(!opts.replay)device.seq++;
  const proof=encode(new Uint8Array(await crypto.subtle.sign(sig,opts.wrongProof?other.key:device.key,await deviceProofInput(workspace,device.nodeId,"POST",SYNC_PROOF_PATH,String(device.seq),await digest(device.token),enc.encode(intent)))));
  const credential={nodeId:device.nodeId,token:device.token,sequence:device.seq,proof};
  const headers:Record<string,string>={"cf-connecting-ip":"203.0.113.2","Wick-Key-Intent":Buffer.from(intent).toString("base64url"),"Wick-Key-Credential":Buffer.from(JSON.stringify(credential)).toString("base64url")};
  if(action==="store_key_envelope")headers["content-type"]="application/octet-stream";
  if(opts.mode)headers["x-fixture-mode"]=opts.mode;if(opts.origin)headers["x-fixture-origin"]=opts.origin;
  return fetch(local+(opts.path??"/v1/key-envelopes/"+action),{method:opts.method??(action==="store_key_envelope"?"PUT":"POST"),headers,body:action==="store_key_envelope"?envelope:undefined});
 }
 for(const [opts,status] of [[{mode:"key-disabled"},404],[{mode:"key-missing"},503],[{mode:"legacy"},503],[{mode:"limited"},429],[{origin:owner},404],[{path:"/v1/key-envelopes/read_key_envelope?x=1"},404]] as const){
   assert.equal((await envelopeAuth("read_key_envelope",sender,opts)).status,status);
 }
 const missing=await envelopeAuth("read_key_envelope");
 assert.equal(missing.status,404);assert.equal(missing.headers.get("Wick-Key-Status"),"absent");
 const wrong=await envelopeAuth("read_key_envelope",sender,{wrongProof:true});
 assert.equal(wrong.status,403);assert.equal(wrong.headers.get("Wick-Key-Status"),null);
 assert.equal((await envelopeAuth("read_key_envelope",other)).status,403);
 const published=await envelopeAuth("store_key_envelope");assert.equal(published.status,200);
 assert.deepEqual(await published.json(),{envelopeSHA256:envelopeScope.envelopeSHA256,stored:true,created:true});
 assert.equal((await envelopeAuth("store_key_envelope",sender,{replay:true})).status,403);
 const repeated=await envelopeAuth("store_key_envelope");assert.equal(repeated.status,200);
 assert.deepEqual(await repeated.json(),{envelopeSHA256:envelopeScope.envelopeSHA256,stored:true,created:false});
 const recovered=await envelopeAuth("read_key_envelope");assert.equal(recovered.status,200);
 assert.equal(recovered.headers.get("content-length"),String(envelope.length));assert.deepEqual(new Uint8Array(await recovered.arrayBuffer()),envelope);
 // A real test graph with genuine enrollment and committed envelope must
 // never satisfy a production native current-policy preflight.
 const preflight={action:"verify_policy",workspace,actor_node:sender.nodeId,dataset:policy.dataset,sender:policy.sender,receiver:policy.receiver,keyId:policy.keyId,keyEpoch:policy.keyEpoch,generation:1,recoveryFingerprint:envelopeScope.recoveryFingerprint,envelopeSHA256:envelopeScope.envelopeSHA256,mode:"backup",graphId:"1".repeat(64),policyEpoch:1};
 const preflightRaw=JSON.stringify(preflight),preSeq=++sender.seq;
 const preProof=encode(new Uint8Array(await crypto.subtle.sign(sig,sender.key,await deviceProofInput(workspace,sender.nodeId,"POST",SYNC_PROOF_PATH,String(preSeq),await digest(sender.token),enc.encode(preflightRaw)))));
 const probeResponse=await fetch(local+base+"/verify_policy",{method:"POST",headers:{"cf-connecting-ip":"203.0.113.2","Wick-Chunk-Intent":Buffer.from(preflightRaw).toString("base64url"),"Wick-Chunk-Credential":Buffer.from(JSON.stringify({nodeId:sender.nodeId,token:sender.token,sequence:preSeq,proof:preProof})).toString("base64url")}});
 assert.equal(probeResponse.status,403);
 const absent=await auth("receipt");
 assert.equal(absent.status,404);assert.equal(absent.headers.get("Wick-Chunk-Status"),"absent");
 assert.equal((await auth("receipt",sender,{replay:true})).status,403);
 assert.equal((await auth("begin")).status,204);
 assert.equal((await auth("stage")).status,204);
 assert.equal((await auth("promote")).status,204);
 assert.equal((await auth("verify")).status,204);
 assert.equal((await auth("commit")).status,200);
 assert.equal((await auth("read_chunk",other)).status,403);
 assert.equal((await auth("renew_receipt",receiver)).status,200);
 const restored=await auth("read_chunk",receiver);
 assert.equal(restored.status,200);assert.equal(restored.headers.get("content-length"),"100");
 assert.deepEqual(new Uint8Array(await restored.arrayBuffer()),payload);
 assert.deepEqual(await fixture("/fixture/envelope-policy",{scope:envelopeScope,enabled:false,expectedRevision:1}),{revision:2});
 assert.equal((await auth("renew_receipt",receiver)).status,403);
 assert.equal((await auth("read_chunk",receiver)).status,403);
 assert.equal((await envelopeAuth("read_key_envelope",receiver)).status,403);
 console.log("PASS: actual Workerd machine ingress, proof-only real enrolled Registry RPC + machine envelope publish/read + separate committed envelope/progress DOs, single-device signed receipt and immutable read, envelope revoke fence (synthetic storage)");
}finally{proc?.kill();await closed?.catch(()=>{});await rm(cwd,{recursive:true,force:true});}

