import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { Miniflare } from "miniflare";
import {unlockPolicyDigest} from "./approvals.ts";
import { build } from "esbuild";

const root = fileURLToPath(new URL(".", import.meta.url));
const compatibilityDate = "2026-12-17";
const gateway = `
  export default { async fetch(request, env) {
    const { operation, actor, input, credential } = await request.json();
    if(operation==="routine-fixture")return Response.json(await env.KMS.requestRoutine(input,credential));
    return Response.json(await env.KMS.apply(operation, actor, input));
  } };
`;

function worker(name, content, env, modules = {}) {
  const exports = name === "kms"
    ? { ApprovalState: { type: "durable-object", storage: "sqlite" }, OwnerWitnessFixture:{type:"durable-object",storage:"sqlite"} }
    : undefined;
  return {
    config: {
      name, compatibilityDate, compatibilityFlags: ["nodejs_compat", "webcrypto_modern_algorithms"], env, exports,
      manifest: {
        mainModule: "worker.mjs", modulesRoot: root,
        modules: { "worker.mjs": { type: "esm", contents: content }, ...modules },
      },
    },
  };
}

// Use the same package-pinned HPKE implementation as the integrated
// private Workerd fixture, rather than maintaining a parallel import graph.
const bundledWorker = (await build({
  entryPoints: [fileURLToPath(new URL("worker.ts", import.meta.url))],
  bundle: true,
  platform: "browser",
  external: ["cloudflare:workers", "node:crypto", "crypto"],
  format: "esm",
  write: false,
})).outputFiles[0].text;

// Synthetic trusted proof provider. The real enrolled P-256 sequence
// verifier is tested in worker/test/registry.test.ts; this isolates the KMS
// boundary and tests canonical intent forwarding and rejected replay.
const identityFixture = `
  import {WorkerEntrypoint} from "cloudflare:workers";
  const used=new Set();
  export class Identity extends WorkerEntrypoint {
    authenticateIntent(w,n,t,s,p,intent){
      if(w!=="lab"||n!=="paired"||t!=="fixture-token"||p!=="A".repeat(86)||used.has(s))return null;
      const i=JSON.parse(intent);
      if(i.action!=="request_routine_unlock"||i.workspace!==w||i.actor_node!==n||i.keyId!=="d".repeat(64)||i.keyEpoch!==2)return null;
      used.add(s);return {workspace:w,nodeId:n};
    }
    isProofRegisteredAndNotRevoked(w,n){return w==="lab"&&n==="paired";}
  }
`;
// Mock only the already-verified passkey ceremony. The production DO method
// requires one exact, one-use nonce; step-up tests verify real passkey and
// witness generation independently.
const witnessFixture=`
  import {DurableObject as WitnessDO} from "cloudflare:workers";
  export class OwnerWitnessFixture extends WitnessDO {
    seed(nonce,pd,owner){return this.ctx.storage.put("fixture",{nonce,pd,owner});}
    consumeUnlockPolicyApproval(nonce,pd,owner){
      return this.ctx.storage.transaction(async tx=>{
        const a=await tx.get("fixture");
        if(!a||a.nonce!==nonce||a.pd!==pd||a.owner!==owner)return false;
        await tx.delete("fixture");return true;
      });
    }
  }
`;
const mf = new Miniflare({
  workers: [
    worker("kms", bundledWorker+witnessFixture, {
      APPROVAL_STATE: { type: "durable-object", worker: "kms", exportName: "ApprovalState" },
      WORKSPACE_ID:{type:"text",value:"lab"},ACCESS_OWNER_SUB:{type:"text",value:"owner"},
      OWNER_POLICY_STEPUP_STATE:{type:"durable-object",worker:"kms",exportName:"OwnerWitnessFixture"},
      KMS_UNLOCK_POLICY_ENABLED:{type:"text",value:"true"},
      SYNC_NODE_IDENTITY:{type:"worker",worker:"identity",exportName:"Identity"},
    }),
    worker("identity",identityFixture,{}),
    worker("owner", gateway, {
      KMS: { type: "worker", worker: "kms", exportName: "OwnerApprovalRPC" },
    }),
    worker("management", gateway, {
      KMS: { type: "worker", worker: "kms", exportName: "ManagementNodeRevoker" },
    }),
    worker("node", gateway, {
      KMS: { type: "worker", worker: "kms", exportName: "NodeApprovalRPC" },
    }),
  ],
});

async function send(worker, operation, actor, input) {
  const response = await worker.fetch("https://fixture.internal/", {
    method: "POST", body: JSON.stringify({ operation, actor, input }),
  });
  return response.json();
}

try {
  const recipient = "a".repeat(64);
  const bundle = "b".repeat(64);
  const session = "c".repeat(64);
  const owner = { workspace: "lab", subject: "owner" };
  const node = { workspace: "lab", subject: "paired", recipient };
  const register = { node: "paired", recipient, bundles: { core: bundle },keyPins:{core:{keyId:"d".repeat(64),keyEpoch:2}} };
  const bindings = { scope: "core", bundle, recipient, session };
  const o = await mf.getWorker("owner");
  const n = await mf.getWorker("node");
  const management = await mf.getWorker("management");

  const caps = await mf.dispatchFetch("https://kms.example/v1/capabilities");
  assert.equal((await caps.json()).remote_unlock, false);
  const publicRoute = await mf.dispatchFetch("https://kms.example/approve", { method: "POST" });
  assert.equal(publicRoute.status, 404);
  assert.equal((await send(n, "register", { ...node, role: "owner" }, register)).error, "invalid_request");
  assert.deepEqual((await send(o, "register", owner, register)).result, { node: "paired", generation: 1 });
  const { result: request } = await send(n, "request", node, bindings);
  assert.equal(request.status, "pending");
  const exact = { ...bindings, id: request.id };
  const decision = { ...exact, node: "paired", decision: "approved" };
  assert.equal((await send(n, "decide", { ...node, role: "owner" }, decision)).error, "invalid_request");
  assert.equal((await send(o, "decide", owner, decision)).result.status, "approved");
  assert.deepEqual(await send(n, "consume", node, exact), { error: "invalid_request" });
  const ns = await mf.getDurableObjectNamespace("APPROVAL_STATE", "kms");
  const stub = ns.get(ns.idFromName("lab"));
  assert.equal((await stub.apply("consume", { ...node, role: "node" }, exact)).error, "invalid_request");
  assert.equal((await send(o, "inspect", owner, { id: exact.id })).result.status, "approved");
  const proposal={workspace:"lab",node:"paired",scope:"core",recipient,bundle,generation:1,keyId:"d".repeat(64),keyEpoch:2,
    mode:"auto",expiresAt:Date.now()+60_000,expectedRevision:0};
  // Neither owner nor machine named RPC allows arbitrary policy mutation.
  assert.deepEqual(await send(n,"setUnlockPolicy",node,proposal),{error:"invalid_request"});
  assert.deepEqual(await send(o,"setUnlockPolicy",owner,proposal),{error:"invalid_request"});
  const nonce="N".repeat(43);
  const actor={...owner,role:"owner"};
  assert.equal((await stub.setUnlockPolicy(actor,proposal,nonce)).error,"invalid_request");
  const witnessNS=await mf.getDurableObjectNamespace("OWNER_POLICY_STEPUP_STATE","kms");
  await witnessNS.get(witnessNS.idFromName("lab")).seed(nonce,await unlockPolicyDigest(proposal,"lab"),"owner");
  assert.equal((await stub.setUnlockPolicy({...actor,subject:"other"},proposal,nonce)).error,"invalid_request");
  assert.equal((await stub.setUnlockPolicy(actor,{...proposal,keyEpoch:3},nonce)).error,"invalid_request");
  assert.equal((await stub.setUnlockPolicy(actor,proposal,nonce)).result.revision,1);
  assert.equal((await stub.setUnlockPolicy(actor,proposal,nonce)).error,"invalid_request");
  const intent={action:"request_routine_unlock",workspace:"lab",actor_node:"paired",...bindings,keyId:"d".repeat(64),keyEpoch:2,ttlMs:5000};
  async function routine(i,c){const response=await n.fetch("https://fixture.internal/",{method:"POST",body:JSON.stringify({operation:"routine-fixture",input:i,credential:c})});return response.json();}
  const credential={nodeId:"paired",token:"fixture-token",sequence:1,proof:"A".repeat(86)};
  assert.deepEqual(await routine(intent,{...credential,token:"wrong"}),{error:"invalid_request"});
  assert.deepEqual(await routine({...intent,keyEpoch:3},credential),{error:"invalid_request"});
  const auto=await routine(intent,credential);
  assert.equal(auto.result.status,"approved");
  assert.deepEqual(auto.result.autoApproval,{policyRevision:1,keyId:intent.keyId,keyEpoch:2});
  assert.deepEqual(await routine(intent,credential),{error:"invalid_request"});
  assert.deepEqual(await routine(intent,{...credential,sequence:2}),{error:"unlock_session_replayed"});
  assert.equal((await send(n,"request",node,{...bindings,trusted:true})).result.status,"pending");
  // Even an auto-approved row never gains consume RPC or public release.
  assert.deepEqual(await send(n,"consume",node,{...auto.result.binding,id:auto.result.id}),{error:"invalid_request"});
  assert.equal((await stub.apply("consume",{...node,role:"node"},{...auto.result.binding,id:auto.result.id})).error,"invalid_request");
  const dead = { node: "future-node", permanent: true };
  assert.deepEqual(await send(management, "decide", owner, decision), { error: "invalid_request" });
  assert.deepEqual(await send(management, "revoke", owner, { node: dead.node }), { error: "invalid_request" });
  // Management's revoker echoes the workspace so the registry fan-out can
  // match the acknowledgement to its own workspace before marking it done.
  assert.deepEqual((await send(management, "revoke", owner, dead)).result,
    { node: dead.node, revoked: true, workspace: owner.workspace });
  assert.deepEqual(await send(o, "register", owner, { ...register, node: dead.node }), { error: "node_permanently_revoked" });
  console.log("Worker/SQLite Durable Object RPC smoke passed");
} finally {
  await mf.dispose();
}

