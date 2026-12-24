import assert from "node:assert/strict";
import { readFileSync, mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Miniflare } from "miniflare";
import { build } from "esbuild";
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
const working = process.cwd();
const built = await build({entryPoints:["worker.ts"], bundle:true, platform:"browser", external:["node:crypto","crypto"], format:"esm", write:false});
const config = mkdtempSync(join(tmpdir(), "wick-interop-"));
const previousConfig = process.env.XDG_CONFIG_HOME;
let mf;
try {
  process.env.XDG_CONFIG_HOME = config;
  mkdirSync(join(config, "cloudflare", "dev-registry"), { recursive: true });
  await verifyEnvelopeReplica();
  if(process.argv.includes("--replica-only")) process.exitCode=0;
  else {
  mf = new Miniflare({workers:[{config:{
  name:"fixture",compatibilityDate:"2026-12-17",compatibilityFlags:["nodejs_compat","webcrypto_modern_algorithms"],env:{FIXTURE_R2:{type:"r2",name:"rkms-existing-format-fixture"}},
  manifest:{mainModule:"worker.mjs",modulesRoot:working,modules:{"worker.mjs":{type:"esm",contents:built.outputFiles[0].text}}},
}}]});
  const response = await mf.dispatchFetch("https://synthetic.local/vectors", {method:"POST",body:readFileSync(0,"utf8")});
  if (!response.ok) throw new Error("Worker fixture failed: " + await response.text());
  const result = await response.json();
  assert.equal(result.kemId, 0x647a);
  assert.equal(result.encSize, 1120);
  assert.equal(result.privateKeySize, 32);
  console.error("Workerd rewrapped both Go bundle contexts and the unchanged existing R2 snapshot keyset; source key not available.");
  process.stdout.write(JSON.stringify(result));
  }
} finally {
  try { await mf?.dispose(); } finally {
    if (previousConfig === undefined) delete process.env.XDG_CONFIG_HOME;
    else process.env.XDG_CONFIG_HOME = previousConfig;
    rmSync(config, { recursive: true, force: true });
  }
}
