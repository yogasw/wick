import assert from "node:assert/strict";
import { readFileSync, mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Miniflare } from "miniflare";
import { build } from "esbuild";
import {createHash} from "node:crypto";
import {XWing} from "@hpke/hybridkem-x-wing";
import {CipherSuite,HkdfSha256,Aes256Gcm} from "@hpke/core";
import {sessionTranscript,coreBundleInfo,coreReleaseInfo,coreReleaseReceiptInput} from "../session-proof.ts";
import {manualUnlockDigest,unlockPolicyDigest,registrationDigest} from "../approvals.ts";
import {prepareNativeMigration} from "./native-migration.ts";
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
// Genuine private ApprovalState release using an encrypted synthetic core
// bundle, actual P-256 session signature and ephemeral X-Wing receiver.
async function verifyCoreRelease(nativeMode=false) {
 const kem=new XWing(),suite=new CipherSuite({kem,kdf:new HkdfSha256(),aead:new Aes256Gcm()});
 const hash=(v:Uint8Array)=>createHash("sha256").update(v).digest("hex"),b64=(v:Uint8Array)=>Buffer.from(v).toString("base64url");
 const seed=crypto.getRandomValues(new Uint8Array(32)),kms=await kem.generateKeyPairDerand(seed),pub=new Uint8Array(await kem.serializePublicKey(kms.publicKey)),keyId=hash(pub),keyEpoch=1;
 const signing=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},true,["sign","verify"]),{x,y}=await crypto.subtle.exportKey("jwk",signing.publicKey);
 const receiptSigner=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},true,["sign","verify"]),receiptPrivate=await crypto.subtle.exportKey("jwk",receiptSigner.privateKey);
 const signer={fingerprint:Buffer.from(hash(new TextEncoder().encode(JSON.stringify({crv:"P-256",kty:"EC",x,y}))),"hex").toString("base64url"),jwk:{kty:"EC",crv:"P-256",x,y}};
 const owner={workspace:"lab",subject:"owner"},node={workspace:"lab",subject:"paired",recipient:Buffer.from(signer.fingerprint,"base64url").toString("hex")};
 const scope="core" as const,info={workspace:"lab",node:"paired",scope,keyId,keyEpoch};
 const material=crypto.getRandomValues(new Uint8Array(64)),encrypted=await suite.seal({recipientPublicKey:kms.publicKey,info:coreBundleInfo(info)},material);
 const cipher=new Uint8Array(encrypted.enc.byteLength+encrypted.ct.byteLength);cipher.set(new Uint8Array(encrypted.enc));cipher.set(new Uint8Array(encrypted.ct),encrypted.enc.byteLength);
 const native=nativeMode?await prepareNativeMigration(pub,node.recipient,keyId,keyEpoch,receiptSigner.publicKey):null;
 const bundle=native?.registration.intent.proposal.bundles.core??hash(cipher),register={node:"paired",recipient:node.recipient,bundles:native?.registration.intent.proposal.bundles??{core:bundle},keyPins:native?{core:{keyId,keyEpoch},secure_exchange:{keyId,keyEpoch}}:{core:{keyId,keyEpoch}},encryptedBundles:native?.registration.encryptedBundles??{core:b64(cipher)}};
 const source=await build({entryPoints:["../worker.ts"],bundle:true,platform:"browser",external:["cloudflare:workers","node:crypto","crypto"],format:"esm",write:false});
 const code=source.outputFiles[0].text+`
 import {DurableObject as WitnessDO} from "cloudflare:workers";
 export class Witness extends WitnessDO{
  seed(nonce,pd,owner){return this.ctx.storage.put("fixture",{nonce,pd,owner});}
  consumeUnlockPolicyApproval(nonce,pd,owner){return this.ctx.storage.transaction(async tx=>{const a=await tx.get("fixture");if(!a||a.nonce!==nonce||a.pd!==pd||a.owner!==owner)return false;await tx.delete("fixture");return true;});}
 }`;
 const identity=`import {WorkerEntrypoint} from "cloudflare:workers";const used=new Set();
 export class Identity extends WorkerEntrypoint{
  authenticateIntent(w,n,t,s,p,i){const v=JSON.parse(i);if(w!=="lab"||n!=="paired"||t!=="fixture"||p!=="A".repeat(86)||used.has(s)||v.workspace!==w||v.actor_node!==n||!["request_routine_unlock","consume_routine_unlock","stage_kms_registration"].includes(v.action))return null;used.add(s);return {workspace:w,nodeId:n,signer:JSON.parse(this.env.SIGNER)};}
  isProofRegisteredAndNotRevoked(w,n){return w==="lab"&&n==="paired";}
 }`;
 const front=`export default {async fetch(req,env){const q=await req.json();if(q.op==="register")return Response.json(await env.OWNER.apply("register",q.actor,q.input));
 if(q.op==="stage")return Response.json(await env.NODE.stageRegistration(q.input,q.cred,q.bundles));
 if(q.op==="candidate")return Response.json(await env.APPROVAL.getByName("lab").registrationCandidate({...q.actor,role:"owner"},q.node));
 if(q.op==="routine")return Response.json(await env.NODE.requestRoutine(q.input,q.cred));if(q.op==="release")return Response.json(await env.NODE.releaseRoutine(q.input,q.cred,q.public,q.signature));
 if(q.op==="approve-registration"){if(q.witness)await env.WITNESS.getByName("lab").seed(q.nonce,q.digest,q.actor.subject);return Response.json(await env.APPROVAL.getByName("lab").approveRegistration({...q.actor,role:"owner"},q.input,q.nonce));}
 if(q.op==="manual"||q.op==="policy"){await env.WITNESS.getByName("lab").seed(q.nonce,q.digest,q.actor.subject);const s=env.APPROVAL.getByName("lab");return Response.json(q.op==="manual"?await s.decideManual({...q.actor,role:"owner"},q.input,q.nonce):await s.setUnlockPolicy({...q.actor,role:"owner"},q.input,q.nonce));}
 if(q.op==="revoke")return Response.json(await env.OWNER.apply("revoke",q.actor,q.input));return new Response(null,{status:404})}};`;
 const bind=(worker:string,exportName:string)=>({type:"worker",worker,exportName}),txt=(value:string)=>({type:"text",value}),ns=(exportName:string)=>({type:"durable-object",worker:"security",exportName});
 const worker=(name:string,contents:string,env:any,exports?:any,flags?:string[])=>({config:{name,compatibilityDate:"2026-12-17",compatibilityFlags:flags,env,exports,manifest:{mainModule:"worker.mjs",modulesRoot:process.cwd(),modules:{"worker.mjs":{type:"esm",contents}}}}});
 const mf=new Miniflare({workers:[
  worker("front",front,{OWNER:bind("security","OwnerApprovalRPC"),NODE:bind("security","NodeApprovalRPC"),APPROVAL:ns("ApprovalState"),WITNESS:ns("Witness")}),
  worker("security",code,{APPROVAL_STATE:ns("ApprovalState"),OWNER_POLICY_STEPUP_STATE:ns("Witness"),WORKSPACE_ID:txt("lab"),ACCESS_OWNER_SUB:txt("owner"),KMS_UNLOCK_POLICY_ENABLED:txt("true"),KMS_CORE_RELEASE_ENABLED:txt("true"),KMS_REGISTRATION_ENABLED:txt("true"),WORKSPACE_RECOVERY_PRIVATE:txt(b64(seed)),WORKSPACE_RECOVERY_PUBLIC:txt(b64(pub)),WORKSPACE_RECOVERY_FINGERPRINT:txt(keyId),WORKSPACE_RECOVERY_KEY_EPOCH:txt(String(keyEpoch)),JOIN_SIGNING_JWK:txt(JSON.stringify(receiptPrivate)),SYNC_NODE_IDENTITY:bind("identity","Identity")},{ApprovalState:{type:"durable-object",storage:"sqlite"},Witness:{type:"durable-object",storage:"sqlite"}},["nodejs_compat","webcrypto_modern_algorithms"]),
  worker("identity",identity,{SIGNER:txt(JSON.stringify(signer))})
 ] as any});
 seed.fill(0);
 let sequence=0;const cred=()=>({nodeId:"paired",token:"fixture",sequence:++sequence,proof:"A".repeat(86)}),send=async(q:any)=>(await mf.dispatchFetch("https://synthetic.local/",{method:"POST",body:JSON.stringify(q)})).json() as Promise<any>;
 try{
  assert.ok((await send({op:"register",actor:owner,input:register})).error);
  const proposal={workspace:"lab",node:"paired",recipient:node.recipient,keyId,keyEpoch,expectedGeneration:0,bundles:register.bundles};
  const intent={action:"stage_kms_registration",workspace:"lab",actor_node:"paired",proposal};
  const stage=async(bundles:any)=>send({op:"stage",input:intent,cred:cred(),bundles});
  assert.ok((await stage({core:b64(new Uint8Array(1200))})).error);
  const staged=await stage(register.encryptedBundles);
  assert.deepEqual(staged.result?.proposal,proposal);
  assert.deepEqual((await send({op:"candidate",actor:owner,node:"paired"})).result,{candidate:staged.result,registration:null});
  assert.equal(JSON.stringify(staged.result).includes(register.encryptedBundles.core),false);
  const approveRegistration=async(p:any,witness:boolean,digestValue:string)=>send({
    op:"approve-registration",actor:owner,input:p,nonce:"R".repeat(43),digest:digestValue,witness,
  });
  assert.ok((await approveRegistration(proposal,false,"")).error);
  assert.ok((await approveRegistration({...proposal,keyEpoch:2},true,await registrationDigest(proposal,"lab"))).error);
  assert.deepEqual((await approveRegistration(proposal,true,await registrationDigest(proposal,"lab"))).result,{generation:1});
  assert.ok((await approveRegistration(proposal,true,await registrationDigest(proposal,"lab"))).error);
  const registered=(await send({op:"candidate",actor:owner,node:"paired"})).result;
  assert.equal(registered.candidate,null);assert.equal(registered.registration.generation,1);assert.equal(registered.registration.scopes[0].keyId,keyId);
  console.error("PASS: proof-bound encrypted registration, no generic owner bypass or self-approval, exact one-use owner witness.");
  if(native){
    const scope="secure_exchange",bundle=register.bundles[scope];
    const policy={workspace:"lab",node:"paired",scope,recipient:node.recipient,bundle,generation:1,keyId,keyEpoch,mode:"auto",expiresAt:Date.now()+120000,expectedRevision:0};
    assert.deepEqual((await send({op:"policy",actor:owner,input:policy,nonce:"P".repeat(43),digest:await unlockPolicyDigest(policy,"lab")})).result,{revision:1});
    await native.serve(async(scope,sp)=>{
      const bundle=register.bundles[scope],session=hash(sp);
      const request={action:"request_routine_unlock",workspace:"lab",actor_node:"paired",scope,bundle,recipient:node.recipient,session,keyId,keyEpoch,ttlMs:120000};
      const requested=await send({op:"routine",input:request,cred:cred()});assert.ok(requested.result,requested.error);
      const record=requested.result;
      const binding={id:record.id,scope,bundle,recipient:node.recipient,session};
      if(scope==="core"){
        assert.equal(record.status,"pending");
        const manual={workspace:"lab",node:"paired",id:record.id,generation:1,scope,bundle,recipient:node.recipient,session,keyId,keyEpoch,decision:"approved"};
        assert.deepEqual((await send({op:"manual",actor:owner,input:manual,nonce:"M".repeat(43),digest:await manualUnlockDigest(manual,"lab")})).result,{approved:true});
      }else assert.equal(record.status,"approved");
      const signature=b64(new Uint8Array(await crypto.subtle.sign({name:"ECDSA",hash:"SHA-256"},signing.privateKey,sessionTranscript({...node,role:"node"},binding))));
      const release=()=>send({op:"release",input:{action:"consume_routine_unlock",workspace:"lab",actor_node:"paired",...binding,keyId,keyEpoch},cred:cred(),public:b64(sp),signature});
      const result=await release();assert.equal(result.result?.status,"released",result.error);
      assert.ok((await release()).error);
      return {...result.result,workspace:"lab",node:"paired",recipient:node.recipient,session,bundle};
    });
    await native.reopen();
    await native.reopen();
    assert.ok((await send({op:"revoke",actor:owner,input:{node:"paired",permanent:true}})).result);
    await native.revoked();
    return;
  }
  async function session(){
    const pair=await kem.generateKeyPair(),sp=new Uint8Array(await kem.serializePublicKey(pair.publicKey)),s=hash(sp);
    const request={action:"request_routine_unlock",workspace:"lab",actor_node:"paired",scope,bundle,recipient:node.recipient,session:s,keyId,keyEpoch,ttlMs:120000};
    const result=await send({op:"routine",input:request,cred:cred()});assert.ok(result.result,result.error);
    const record=result.result,e={id:record.id,scope,bundle,recipient:node.recipient,session:s},sig=b64(new Uint8Array(await crypto.subtle.sign({name:"ECDSA",hash:"SHA-256"},signing.privateKey,sessionTranscript({...node,role:"node"},e))));
    const release={action:"consume_routine_unlock",workspace:"lab",actor_node:"paired",...e,keyId,keyEpoch};
    return {record,pair,sp,sig,release};
  }
  const a=await session();assert.equal(a.record.status,"pending");
  const pending=(await send({op:"candidate",actor:owner,node:"paired"})).result.registration.pending;
  assert.equal(pending.length,1);assert.equal(pending[0].proposal.id,a.record.id);
  assert.equal(JSON.stringify(pending).includes(register.encryptedBundles.core),false);
  const release=(s:any,signature=s.sig)=>send({op:"release",input:s.release,cred:cred(),public:b64(s.sp),signature});
  assert.ok((await release(a)).error);
  const manual={workspace:"lab",node:"paired",id:a.record.id,generation:1,scope,bundle,recipient:node.recipient,session:a.record.binding.session,keyId,keyEpoch,decision:"approved"};
  assert.deepEqual((await send({op:"manual",actor:owner,input:manual,nonce:"M".repeat(43),digest:await manualUnlockDigest(manual,"lab")})).result,{approved:true});
  assert.ok((await release(a,"A".repeat(86))).error);
  async function open(s:any){const res=await release(s);assert.equal(res.result?.status,"released",res.error);
    const got=Uint8Array.from(Buffer.from(res.result.ciphertext,"base64url"));
    assert.ok(await crypto.subtle.verify({name:"ECDSA",hash:"SHA-256"},receiptSigner.publicKey,Buffer.from(res.result.receiptSignature,"base64url"),coreReleaseReceiptInput({...info,id:s.record.id,bundle,recipient:node.recipient,session:s.record.binding.session,cipherSHA256:hash(got),expiresAt:res.result.expiresAt})));
    const plain=new Uint8Array(await suite.open({recipientKey:s.pair.privateKey,info:coreReleaseInfo({...info,id:s.record.id,bundle,recipient:node.recipient,session:s.record.binding.session}),enc:got.slice(0,kem.encSize)},got.slice(kem.encSize)));
    assert.deepEqual(plain,material);plain.fill(0);assert.ok((await release(s)).error);
  }
  await open(a);
  const policy={workspace:"lab",node:"paired",scope,recipient:node.recipient,bundle,generation:1,keyId,keyEpoch,mode:"auto",expiresAt:Date.now()+60000,expectedRevision:0};
  assert.deepEqual((await send({op:"policy",actor:owner,input:policy,nonce:"P".repeat(43),digest:await unlockPolicyDigest(policy,"lab")})).result,{revision:1});
  const b=await session();assert.equal(b.record.status,"approved");await open(b);
  const autoView=(await send({op:"candidate",actor:owner,node:"paired"})).result.registration;
  assert.equal(autoView.scopes[0].mode,"auto");assert.equal(autoView.pending.length,0);
  assert.ok(autoView.scopes[0].remainingUses<128);
  const c=await session();assert.equal(c.record.status,"approved");
  await send({op:"revoke",actor:owner,input:{node:"paired",permanent:true}});
  assert.ok((await release(c)).error);
  console.error("PASS: private Workerd core bundle release, manual passkey witness and bounded auto policy, actual P256/XWing, exact 64-byte scoped material, no replay/revoked release.");
 }finally{material.fill(0);await native?.close();await mf.dispose();}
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
  await verifyCoreRelease();
  if(process.argv.includes("--native-migration")) await verifyCoreRelease(true);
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
