import assert from "node:assert/strict";
import { readFileSync, mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Miniflare } from "miniflare";
import { build } from "esbuild";
import {createHash} from "node:crypto";
import {XWing} from "@hpke/hybridkem-x-wing";
// Reuse the real private registry + Storage entrypoints against actual local
// Workerd SQLite and R2. No production routes, keys or bucket are involved.
async function verifyEnvelopeReplica() {
  const buildModule=async (path:string)=>(await build({entryPoints:[path],bundle:true,platform:"browser",external:["cloudflare:workers"],format:"esm",write:false})).outputFiles[0].text;
  const registry=await buildModule("../../sync/key-envelope-entrypoint.ts");
  const storage=await buildModule("../../sync/chunk-storage-entrypoint.ts");
  const identity=`import { WorkerEntrypoint } from "cloudflare:workers";
  export class Identity extends WorkerEntrypoint {
    async authenticateIntent(w,n,t,s,p,i){
      const v=JSON.parse(i);
      return w==="lab"&&n==="kilo"&&v.workspace===w&&v.actor_node===n&&t==="fixture"&&p==="fixture"?{workspace:w,nodeId:n}:null;
    }
    async isProofRegisteredAndNotRevoked(w,n){return w==="lab"&&n==="kilo";}
  }`;
  const publicBytes=crypto.getRandomValues(new Uint8Array(1216));
  const custodyPublic=Buffer.from(publicBytes).toString("base64url");
  const custodyFingerprint=Buffer.from(await crypto.subtle.digest("SHA-256",publicBytes)).toString("hex");
  const front=`export default {async fetch(req,env){
    const bytes=crypto.getRandomValues(new Uint8Array(1300));
    const sha=async b=>Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",b)),v=>v.toString(16).padStart(2,"0")).join("");
    const scope={purpose:"snapshot",workspace:"lab",dataset:"db",sender:"kilo",receiver:"kilo",keyId:"key",keyEpoch:1,recoveryFingerprint:"a".repeat(64),envelopeSHA256:await sha(bytes)};
    const credential={nodeId:"kilo",token:"fixture",sequence:1,proof:"fixture"};
    const query=Object.fromEntries(Object.entries(scope).filter(([k])=>k!=="recoveryFingerprint"&&k!=="envelopeSHA256"));
    const check=(v,m)=>{if(!v)throw Error(m);};
    const denied=async fn=>{let rejected=false;try{await fn();}catch{rejected=true;}check(rejected,"expected denial");};
    await denied(()=>env.PUBLISH.publish(scope,bytes,credential));
    await denied(()=>env.MIRROR.mirror(scope,bytes));
    check((await env.BUCKET.list()).objects.length===0,"unapproved envelope reached R2");
    await env.POLICY.setPolicy(scope,true,0);
    await denied(()=>env.MIRROR.mirror(scope,bytes));
    await denied(()=>env.PUBLISH.publish(scope,bytes,{...credential,nodeId:"other"}));
    check((await env.PUBLISH.publish(scope,bytes,credential)).created,"first publish");
    const objects=(await env.BUCKET.list()).objects;check(objects.length===1,"one R2 envelope");
    check((await env.READY.resolveCommitted(query)).envelopeSHA256===scope.envelopeSHA256&&await env.READY.verifyReplica(scope)===true,"exact policy and R2 replica");
    check(await sha(await (await env.BUCKET.get(objects[0].key)).arrayBuffer())===scope.envelopeSHA256,"exact ciphertext");
    check(!(await env.PUBLISH.publish(scope,bytes,credential)).created,"exact retry");
    check((await env.BUCKET.list()).objects.length===1,"retry duplicated object");
    await denied(()=>env.MIRROR.mirror({...scope,receiver:"other"},bytes));
    await denied(()=>env.MIRROR.mirror(scope,new Uint8Array(bytes.length)));
    await denied(()=>env.MIRROR.read(scope)); // no ciphertext read RPC
    await env.BUCKET.delete(objects[0].key); // synthetic fixture simulates loss
    check(await env.READY.verifyReplica(scope)===false,"missing R2 copy claimed ready");
    check(!(await env.PUBLISH.publish(scope,bytes,credential)).created,"lost replica retry");
    check(await env.READY.verifyReplica(scope)===true,"retry repaired R2 copy");
    await env.BUCKET.put(objects[0].key,new Uint8Array(bytes.length),{customMetadata:{format:"wick-key-envelope-v1",digest:scope.envelopeSHA256}});
    await denied(()=>env.READY.verifyReplica(scope));
    await denied(()=>env.PUBLISH.publish(scope,bytes,credential)); // never overwrite
    const wsBytes=crypto.getRandomValues(new Uint8Array(1300));
    const custody={...scope,purpose:"workspace-recovery",receiver:"workspace-recovery",recoveryFingerprint:env.CUSTODY_FINGERPRINT,envelopeSHA256:await sha(wsBytes)};
    await denied(()=>env.PUBLISH.publish(custody,wsBytes,credential));
    await denied(()=>env.POLICY.setPolicy({...custody,recoveryFingerprint:"f".repeat(64)},true,0));
    await env.POLICY.setPolicy(custody,true,0);
    check((await env.PUBLISH.publish(custody,wsBytes,credential)).created,"workspace deposit");
    check(await env.READY.verifyReplica(custody)===true,"workspace encrypted replica verified");
    check((await env.BUCKET.list()).objects.length===2,"workspace and source envelope separate");
    await denied(()=>env.READ.read(custody,{...credential,nodeId:"workspace-recovery"}));
    check(!(await env.PUBLISH.publish(custody,wsBytes,credential)).created,"workspace exact retry");
    await env.POLICY.setPolicy(scope,false,1);
    await denied(()=>env.READY.verifyReplica(custody));
    await denied(()=>env.MIRROR.verify(scope));
    return Response.json({passed:true});
  }};`;
  const bind=(worker:string,exportName:string)=>({type:"worker" as const,worker,exportName});
  const r2={type:"r2" as const,name:"synthetic-key-envelope-replica"};
  const worker=(name:string,contents:string,env:Record<string,unknown>,exports?:Record<string,unknown>)=>({config:{name,compatibilityDate:"2026-12-17",env,exports,manifest:{mainModule:"worker.mjs",modulesRoot:process.cwd(),modules:{"worker.mjs":{type:"esm",contents}}}}});
  const test=new Miniflare({workers:[
    worker("front",front,{POLICY:bind("registry","KeyEnvelopePolicyManager"),PUBLISH:bind("registry","KeyEnvelopePublisher"),READY:bind("registry","KeyEnvelopeReadiness"),MIRROR:bind("storage","PrivateKeyEnvelopeStorage"),READ:bind("registry","KeyEnvelopeRecipient"),CUSTODY_FINGERPRINT:{type:"text",value:custodyFingerprint},BUCKET:r2}),
    worker("registry",registry,{WORKSPACE_ID:{type:"text",value:"lab"},KEY_ENVELOPE_ENABLED:{type:"text",value:"true"},WORKSPACE_RECOVERY_DEPOSIT_ENABLED:{type:"text",value:"true"},WORKSPACE_RECOVERY_PUBLIC:{type:"text",value:custodyPublic},WORKSPACE_RECOVERY_FINGERPRINT:{type:"text",value:custodyFingerprint},KEY_ENVELOPE_R2_REQUIRED:{type:"text",value:"true"},KEY_ENVELOPE_R2_MIRROR:bind("storage","PrivateKeyEnvelopeStorage"),SYNC_NODE_IDENTITY:bind("identity","Identity"),KEY_ENVELOPE_REGISTRY:{type:"durable-object",worker:"registry",exportName:"KeyEnvelopeRegistry"}},{KeyEnvelopeRegistry:{type:"durable-object",storage:"sqlite"}}),
    worker("storage",storage,{IMMUTABLE:r2,KEY_ENVELOPE_REPLICA_AUTHORITY:bind("registry","KeyEnvelopeReplicaAuthority")}),
    worker("identity",identity,{})
  ] as any});
  try {
    const response=await test.dispatchFetch("https://synthetic.local/replica");
    assert.equal(response.status,200,await response.clone().text());
    assert.deepEqual(await response.json(),{passed:true});
    console.error("PASS: production private envelope RPC mirrored exact ciphertext into R2, rejects loss/tampering/revocation and repairs exact retry.");
  } finally {await test.dispose();}
}
// Actual private custody release RPC + existing registry/Storage Workerd
// graph. The synthetic source secret is never included in the vector.
async function verifyWorkspaceRelease(vector:any){
 const r=vector.R2,hash=(b:Uint8Array|string)=>createHash("sha256").update(b).digest("hex");
 const asBytes=(b:string)=>Uint8Array.from(Buffer.from(b,"base64"));
 const b64url=(b:Uint8Array)=>Buffer.from(b).toString("base64url");
 const seed=asBytes(vector.Secret),kem=new XWing(),kp=await kem.generateKeyPairDerand(seed);
 const pin=b64url(new Uint8Array(await kem.serializePublicKey(kp.publicKey)));
 const recipientPublic=b64url(asBytes(vector.OtherPublic));
 const graph="a".repeat(64),schema="9".repeat(64);
 const scope=(s:any,purpose:string,wire:string)=>({purpose,workspace:s.Workspace,dataset:s.Dataset,sender:s.Sender,receiver:s.Receiver,keyId:s.KeyID,keyEpoch:s.KeyEpoch,recoveryFingerprint:s.RecoveryFingerprint,envelopeSHA256:hash(asBytes(wire))});
 const source=scope(r.SourceScope,"snapshot",r.SourceWire),custody=scope(r.KMScope,"workspace-recovery",r.KeysetWire);
 const manifestDigest=hash(asBytes(r.Ciphertext)),receiptDigest=hash("synthetic exact receipt "+manifestDigest);
 const intent={kind:"r2-existing-baseline",workspace:"lab",graphId:graph,ticketHash:"T".repeat(43),sourceNode:source.sender,recipientNode:r.TargetScope.Receiver,sourceRecoveryFingerprint:source.recoveryFingerprint,recipientFingerprint:"R".repeat(43),recipientRecoveryFingerprint:r.TargetScope.RecoveryFingerprint,dataset:source.dataset,manifestDigest,receiptDigest,generation:1,keyEpoch:source.keyEpoch,policyEpoch:1,expiresAt:Date.now()+30*60_000,workspaceRecoveryFingerprint:custody.recoveryFingerprint,workspaceRecoveryEnvelopeSHA256:custody.envelopeSHA256,workspaceRecoveryKeyId:custody.keyId};
 const evidence={workspace:intent.workspace,graphId:graph,sourceNode:intent.sourceNode,dataset:intent.dataset,manifestDigest,receiptDigest,generation:1,keyEpoch:intent.keyEpoch,policyEpoch:1,recoveryFingerprint:source.recoveryFingerprint,workspaceRecoveryFingerprint:custody.recoveryFingerprint,workspaceRecoveryEnvelopeSHA256:custody.envelopeSHA256,workspaceRecoveryKeyId:custody.keyId};
 const sign=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},true,["sign","verify"]),jwk=await crypto.subtle.exportKey("jwk",sign.privateKey);
 const signingInput=JSON.stringify(["wick-join-r2-restore-v1",intent.workspace,intent.graphId,intent.ticketHash,intent.sourceNode,intent.recipientNode,intent.sourceRecoveryFingerprint,intent.recipientFingerprint,intent.recipientRecoveryFingerprint,intent.dataset,intent.manifestDigest,intent.receiptDigest,intent.generation,intent.keyEpoch,intent.policyEpoch,intent.expiresAt,"workspace-recovery",intent.workspaceRecoveryFingerprint,intent.workspaceRecoveryEnvelopeSHA256,intent.workspaceRecoveryKeyId]);
 const signature=b64url(new Uint8Array(await crypto.subtle.sign({name:"ECDSA",hash:"SHA-256"},sign.privateKey,new TextEncoder().encode(signingInput))));
 const module=async(path:string)=>(await build({entryPoints:[path],bundle:true,platform:"browser",external:["cloudflare:workers","node:crypto","crypto"],format:"esm",write:false})).outputFiles[0].text;
 const front=`export default {async fetch(req,env){
  const f=await req.json(),decode=s=>Uint8Array.from(atob(s),c=>c.charCodeAt(0));
  const credential={nodeId:f.source.sender,token:"fixture",sequence:1,proof:"fixture"};
  const denied=async fn=>{let rejected=false;try{await fn()}catch{rejected=true}if(!rejected)throw Error("unexpected authorization")};
  await denied(()=>env.REWRAP.rewrap(f.intent,f.signature,f.recipientPublic));
  await env.POLICY.setPolicy(f.source,true,0);
  await env.PUBLISH.publish(f.source,decode(f.sourceWire),credential);
  await env.POLICY.setPolicy(f.custody,true,0);
  await env.PUBLISH.publish(f.custody,decode(f.custodyWire),credential);
  if(await env.READY.verifyReplica(f.custody)!==true)throw Error("workspace replica missing");
  await denied(()=>env.REWRAP.rewrap({...f.intent,workspaceRecoveryEnvelopeSHA256:"f".repeat(64)},f.signature,f.recipientPublic));
  await denied(()=>env.REWRAP.rewrap(f.intent,"A".repeat(86),f.recipientPublic));
  await denied(()=>env.REWRAP.rewrap(f.intent,f.signature,"invalid"));
  const out=await env.REWRAP.rewrap(f.intent,f.signature,f.recipientPublic);
  if(out.schemaDigest!==f.schema)throw Error("wrong schema pin");
  await env.POLICY.setPolicy(f.source,false,1);
  await denied(()=>env.REWRAP.rewrap(f.intent,f.signature,f.recipientPublic));
  return Response.json({wire:btoa(String.fromCharCode(...out.body))});
 }};`;
 const id=`import {WorkerEntrypoint} from "cloudflare:workers";
 export class Identity extends WorkerEntrypoint{
  async authenticateIntent(w,n,t,s,p,i){const q=JSON.parse(i);return w==="lab"&&n==="source"&&t==="fixture"&&p==="fixture"&&q.actor_node===n?{workspace:w,nodeId:n}:null}
  async isProofRegisteredAndNotRevoked(w,n){return w==="lab"&&["source","recipient"].includes(n)}
 }
 export class Evidence extends WorkerEntrypoint{
  async evidence(w,s,d,g){const q=JSON.parse(this.env.EVIDENCE);return w===q.workspace&&s===q.sourceNode&&d===q.dataset&&g===q.graphId?q:null}
 }`;
 const bind=(worker:string,exportName:string)=>({type:"worker",worker,exportName}),txt=(value:string)=>({type:"text",value});
 const ns={type:"durable-object",worker:"registry",exportName:"KeyEnvelopeRegistry"};
 const r2={type:"r2",name:"synthetic-workspace-release"};
 const common={WORKSPACE_ID:txt("lab"),JOIN_GRAPH_ID:txt(graph),JOIN_SIGNING_JWK:txt(JSON.stringify(jwk)),WORKSPACE_RECOVERY_PUBLIC:txt(pin),WORKSPACE_RECOVERY_FINGERPRINT:txt(custody.recoveryFingerprint),WORKSPACE_RECOVERY_DEPOSIT_ENABLED:txt("true"),WORKSPACE_RECOVERY_RELEASE_ENABLED:txt("true")};
 const worker=(name:string,contents:string,env:any,exports?:any,flags?:string[])=>({config:{name,compatibilityDate:"2026-12-17",compatibilityFlags:flags,env,exports,manifest:{mainModule:"worker.mjs",modulesRoot:process.cwd(),modules:{"worker.mjs":{type:"esm",contents}}}}});
 const test=new Miniflare({workers:[
  worker("front",front,{POLICY:bind("registry","KeyEnvelopePolicyManager"),PUBLISH:bind("registry","KeyEnvelopePublisher"),READY:bind("registry","KeyEnvelopeReadiness"),REWRAP:bind("security","WorkspaceRecoveryRewrapper")}),
  worker("registry",await module("../../sync/key-envelope-entrypoint.ts"),{...common,KEY_ENVELOPE_ENABLED:txt("true"),KEY_ENVELOPE_R2_REQUIRED:txt("true"),KEY_ENVELOPE_R2_MIRROR:bind("storage","PrivateKeyEnvelopeStorage"),SYNC_NODE_IDENTITY:bind("identity","Identity"),KEY_ENVELOPE_REGISTRY:ns},{KeyEnvelopeRegistry:{type:"durable-object",storage:"sqlite"}}),
  worker("storage",await module("../../sync/chunk-storage-entrypoint.ts"),{IMMUTABLE:r2,KEY_ENVELOPE_REPLICA_AUTHORITY:bind("registry","KeyEnvelopeReplicaAuthority")}),
  worker("identity",id,{EVIDENCE:txt(JSON.stringify(evidence))}),
  worker("security",await module("../workspace-recovery-rewrap.ts"),{...common,WORKSPACE_RECOVERY_PRIVATE:txt(b64url(seed)),BASELINE_POLICY_DEVICE_PIN:txt(JSON.stringify({node_id:source.sender,graph_id:graph,key_id:source.keyId,recovery_fingerprint:source.recoveryFingerprint,expected_schema:schema})),KEY_ENVELOPE_REGISTRY:ns,JOIN_SOURCE_BASELINE_EVIDENCE:bind("identity","Evidence")},undefined,["nodejs_compat","webcrypto_modern_algorithms"])
 ] as any});
 seed.fill(0);
 try{const response=await test.dispatchFetch("https://synthetic.local/release",{method:"POST",body:JSON.stringify({source,custody,intent,signature,recipientPublic,schema,sourceWire:r.SourceWire,custodyWire:r.KeysetWire})});
  assert.equal(response.status,200,await response.clone().text());const out=await response.json() as {wire:string};
  console.error("PASS: actual private workspace rewrapper + KeyEnvelopeRegistry + R2, exact signed permit, no source secret, scope/tamper/revoke checks.");
  return out.wire;
 }finally{await test.dispose();}
}
const working = process.cwd();
const built = await build({entryPoints:["worker.ts"], bundle:true, platform:"browser", external:["cloudflare:workers","node:crypto","crypto"], format:"esm", write:false});
const config = mkdtempSync(join(tmpdir(), "wick-interop-"));
const previousConfig = process.env.XDG_CONFIG_HOME;
let mf;
try {
  process.env.XDG_CONFIG_HOME = config;
  mkdirSync(join(config, "cloudflare", "dev-registry"), { recursive: true });
  const input=process.argv.includes("--replica-only")?null:readFileSync(0,"utf8");
  await verifyEnvelopeReplica();
  if(!input) process.exitCode=0;
  else {
  const releaseWire=await verifyWorkspaceRelease(JSON.parse(input));
  mf = new Miniflare({workers:[{config:{
  name:"fixture",compatibilityDate:"2026-12-17",compatibilityFlags:["nodejs_compat","webcrypto_modern_algorithms"],env:{FIXTURE_R2:{type:"r2",name:"rkms-existing-format-fixture"}},
  manifest:{mainModule:"worker.mjs",modulesRoot:working,modules:{"worker.mjs":{type:"esm",contents:built.outputFiles[0].text}}},
}}]});
  const response = await mf.dispatchFetch("https://synthetic.local/vectors", {method:"POST",body:input});
  if (!response.ok) throw new Error("Worker fixture failed: " + await response.text());
  const result = await response.json();
  assert.equal(result.kemId, 0x647a);
  assert.equal(result.encSize, 1120);
  assert.equal(result.privateKeySize, 32);
  console.error("Workerd rewrapped both Go bundle contexts and the unchanged existing R2 snapshot keyset; source key not available.");
  result.R2.RecipientWire=releaseWire;
  process.stdout.write(JSON.stringify(result));
  }
} finally {
  try { await mf?.dispose(); } finally {
    if (previousConfig === undefined) delete process.env.XDG_CONFIG_HOME;
    else process.env.XDG_CONFIG_HOME = previousConfig;
    rmSync(config, { recursive: true, force: true });
  }
}
