import assert from "node:assert/strict";
import { test } from "node:test";
import { Approvals, MAX_UNLOCK_POLICY_TTL } from "./approvals.ts";

class TestStore {
  #serial = Promise.resolve();
  #state = new Map();

  transaction(apply) {
    const run = this.#serial.then(async () => {
      const tx = structuredClone(this.#state);
      const result = await apply({
        get: (key) => structuredClone(tx.get(key)),
        put: (key, value) => tx.set(key, structuredClone(value)),
        delete: (key) => tx.delete(key),
      });
      this.#state = tx;
      return result;
    });
    this.#serial = run.catch(() => {});
    return run;
  }
}

const owner = { role: "owner", workspace: "testing", subject: "alice" };
const recipient = "a".repeat(64);
const node = { role: "node", workspace: "testing", subject: "kilo-fixture", recipient };
const input = {
  scope: "core", bundle: "b".repeat(64), recipient, session: "c".repeat(64), ttlMs: 500,
};

const keyId="9".repeat(64),keyEpoch=7;
async function setup(withPin=false) {
  let now = 1000;
  let seq = 0;
  const state = new Approvals("testing", new TestStore(), () => now, () => `rid-${++seq}`);
  await state.register(owner, { node: node.subject, recipient, bundles: { core: input.bundle },...(withPin?{keyPins:{core:{keyId,keyEpoch}}}:{}) });
  return { state, now:()=>now, advance(delta) { now += delta; } };
}

function differs(code) {
  return (error) => error.code === code;
}

async function approve(state, id) {
  return state.decide(owner, { ...input, id, node: node.subject, decision: "approved" });
}

test("exact approval only, one consume even with concurrent callers", async () => {
  const { state } = await setup();
  const { id } = await state.request(node, input);
  await assert.rejects(state.consume(node, { ...input, id }), differs("not_approved"));
  await assert.rejects(state.decide(node, { ...input, id }), differs("forbidden"));
  const details = await state.inspect(owner, { id });
  assert.equal(details.binding.bundle, input.bundle);
  await assert.rejects(state.decide(owner, {
    ...input, id, node: node.subject, session: "d".repeat(64), decision: "approved",
  }), differs("binding_mismatch"));
  await approve(state, id);
  for (const replacement of [
    { session: "d".repeat(64) }, { bundle: "d".repeat(64) },
    { scope: "secure_exchange" }, { recipient: "d".repeat(64) },
  ]) {
    await assert.rejects(state.consume(node, { ...input, ...replacement, id }), differs("binding_mismatch"));
  }
  await assert.rejects(state.consume({ ...node, workspace: "other" }, { ...input, id }), differs("forbidden"));
  await assert.rejects(state.consume({ ...node, subject: "another-node" }, { ...input, id }), differs("binding_mismatch"));
  const results = await Promise.allSettled(Array.from({ length: 12 }, () => state.consume(node, { ...input, id })));
  assert.equal(results.filter((outcome) => outcome.status === "fulfilled").length, 1);
  assert.equal((await state.inspect(owner, { id })).status, "consumed");
});

test("expiry, denial, node revocation, and re-enrollment do not unlock", async () => {
  const { state, advance } = await setup();
  const a = await state.request(node, input);
  await approve(state, a.id);
  advance(500);
  await assert.rejects(state.consume(node, { ...input, id: a.id }), differs("expired_or_missing"));
  const b = await state.request(node, input);
  await state.decide(owner, { ...input, id: b.id, node: node.subject, decision: "denied" });
  await assert.rejects(approve(state, b.id), differs("already_decided"));
  const c = await state.request(node, input);
  await approve(state, c.id);
  await state.revoke(owner, { node: node.subject });
  await state.revoke(owner, { node: node.subject });
  await assert.rejects(state.consume(node, { ...input, id: c.id }), differs("node_inactive"));
  await state.register(owner, { node: node.subject, recipient, bundles: { core: input.bundle } });
  await assert.rejects(state.consume(node, { ...input, id: c.id }), differs("node_inactive"));
});

test("non-registered bundles and unbounded request windows fail closed", async () => {
  const { state, advance } = await setup();
  await assert.rejects(state.request(node, { ...input, ttlMs: 121_000 }), differs("invalid_ttl"));
  await assert.rejects(state.request(node, { ...input, bundle: "e".repeat(64) }), differs("bundle_not_registered"));
  await assert.rejects(state.request(node, { ...input, scope: "secure_exchange" }), differs("bundle_not_registered"));
  for (let i = 0; i < 32; i++) await state.request(node, input);
  await assert.rejects(state.request(node, input), differs("node_rate_limit"));
  advance(500);
  assert.ok((await state.request(node, input)).id);
});

test("permanent revocation is idempotent and blocks both existing and future enrollments", async () => {
  const { state } = await setup();
  const { id } = await state.request(node, input);
  await approve(state, id);
  for (const candidate of [node.subject, "not-yet-enrolled"]) {
    await assert.rejects(state.revoke(node, { node: candidate, permanent: true }), differs("forbidden"));
    for (let i = 0; i < 2; i++) {
      assert.deepEqual(await state.revoke(owner, { node: candidate, permanent: true }),
        { node: candidate, revoked: true });
    }
    await assert.rejects(state.register(owner, { node: candidate, recipient, bundles: { core: input.bundle } }),
      differs("node_permanently_revoked"));
  }
  await assert.rejects(state.consume(node, { ...input, id }), differs("node_inactive"));
});



function policy(now,over={}){
  return {workspace:owner.workspace,node:node.subject,scope:"core",recipient,bundle:input.bundle,generation:1,keyId,keyEpoch,
    mode:"auto",expiresAt:now+5000,expectedRevision:0,...over};
}
function routine(over={}){
  return {action:"request_routine_unlock",workspace:owner.workspace,actor_node:node.subject,...input,keyId,keyEpoch,...over};
}

test("manual remains default; only exact owner grant makes proof-verified routine metadata approved",async()=>{
 const {state,now}=await setup(true);
 const r=routine();
 assert.equal((await state.requestRoutine(node,r)).status,"pending");
 await assert.rejects(state.setUnlockPolicy(node,policy(now())),differs("forbidden"));
 await assert.rejects(state.setUnlockPolicy(owner,policy(now(),{scope:"sync"})),differs("invalid_unlock_policy"));
 await assert.rejects(state.setUnlockPolicy(owner,policy(now(),{keyEpoch:keyEpoch+1})),differs("key_not_registered"));
 await assert.rejects(state.setUnlockPolicy(owner,policy(now(),{expiresAt:now()+MAX_UNLOCK_POLICY_TTL+1})),differs("invalid_policy_expiry"));
 assert.deepEqual(await state.setUnlockPolicy(owner,policy(now())),{revision:1});
 await assert.rejects(state.setUnlockPolicy(owner,policy(now())),differs("stale_policy_revision"));
 assert.equal((await state.request(node,{...input,trusted:true,mode:"auto"})).status,"pending");
 for(const invalid of [{keyId:"7".repeat(64)},{keyEpoch:keyEpoch+1},{bundle:"7".repeat(64)}]){
   await assert.rejects(state.requestRoutine(node,routine(invalid)));
 }
 const exact=await state.requestRoutine(node,r);
 assert.equal(exact.status,"approved");
 assert.deepEqual(exact.autoApproval,{policyRevision:1,keyId,keyEpoch});
 await assert.rejects(state.requestRoutine(node,r),differs("unlock_session_replayed"));
 await assert.rejects(state.consume(node,{...input,session:"f".repeat(64),id:exact.id}),differs("binding_mismatch"));
 // Direct consume is unit-test only; live Worker still does not route it.
 const results=await Promise.allSettled(Array.from({length:5},()=>state.consume(node,{...input,id:exact.id})));
 assert.equal(results.filter(x=>x.status==="fulfilled").length,1);
});

test("manual switch, expiry, revocation and new generation invalidate outstanding auto approval",async()=>{
 const {state,now,advance}=await setup(true);
 await state.setUnlockPolicy(owner,policy(now()));
 const a=await state.requestRoutine(node,routine());
 await state.setUnlockPolicy(owner,policy(now(),{mode:"manual",expiresAt:null,expectedRevision:1}));
 await assert.rejects(state.consume(node,{...input,id:a.id}),differs("unlock_policy_inactive"));
 assert.equal((await state.requestRoutine(node,routine({session:"e".repeat(64)}))).status,"pending");
 await state.setUnlockPolicy(owner,policy(now(),{expiresAt:now()+100,expectedRevision:2}));
 const b=await state.requestRoutine(node,routine({session:"f".repeat(64)}));
 assert.equal(b.expiresAt,now()+100);
 advance(100);
 await assert.rejects(state.consume(node,{...b.binding,id:b.id}),differs("expired_or_missing"));
 assert.equal((await state.requestRoutine(node,routine({session:"1".repeat(64)}))).status,"pending");
 await state.setUnlockPolicy(owner,policy(now(),{expectedRevision:3}));
 const c=await state.requestRoutine(node,routine({session:"2".repeat(64)}));
 await state.revoke(owner,{node:node.subject});
 await state.register(owner,{node:node.subject,recipient,bundles:{core:input.bundle},keyPins:{core:{keyId,keyEpoch}}});
 await assert.rejects(state.consume(node,{...c.binding,id:c.id}),differs("node_inactive"));
 await assert.rejects(state.setUnlockPolicy(owner,policy(now(),{expectedRevision:4})),differs("node_inactive"));
 assert.equal((await state.requestRoutine(node,routine({session:"3".repeat(64)}))).status,"pending");
});

test("legacy registrations cannot silently become auto-approved",async()=>{
 const {state,now}=await setup();
 await assert.rejects(state.setUnlockPolicy(owner,policy(now())),differs("key_not_registered"));
 const r=await state.request(node,input);
 assert.equal(r.status,"pending");
 await approve(state,r.id);
 assert.equal((await state.consume(node,{...input,id:r.id})).status,"consumed");
});

test("atomic RKMS release witnesses bind an actual signer, encrypted bundle, owner decision, and policy epoch",async()=>{
 const pair=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},true,["sign","verify"]),{x,y}=await crypto.subtle.exportKey("jwk",pair.publicKey);
 const jwk={kty:"EC",crv:"P-256",x,y},pinDigest=Buffer.from(await crypto.subtle.digest("SHA-256",new TextEncoder().encode(JSON.stringify({crv:"P-256",kty:"EC",x,y}))));
 const signer={fingerprint:pinDigest.toString("base64url"),jwk};
 const recipient=pinDigest.toString("hex"),scope="core",keyId="9".repeat(64),keyEpoch=4;
 const ciphertext=crypto.getRandomValues(new Uint8Array(1200)),bundle=Buffer.from(await crypto.subtle.digest("SHA-256",ciphertext)).toString("hex");
 let now=1000,n=0;
 const state=new Approvals("testing",new TestStore(),()=>now,()=>`release-${++n}`);
 const o={role:"owner",workspace:"testing",subject:"owner"},a={role:"node",workspace:"testing",subject:"node",recipient};
 await state.register(o,{node:"node",recipient,bundles:{core:bundle},keyPins:{core:{keyId,keyEpoch}},encryptedBundles:{core:Buffer.from(ciphertext).toString("base64url")}});
 const sessionPublicKey=crypto.getRandomValues(new Uint8Array(1216)),session=Buffer.from(await crypto.subtle.digest("SHA-256",sessionPublicKey)).toString("hex");
 const raw={action:"request_routine_unlock",workspace:"testing",actor_node:"node",scope,bundle,recipient,session,keyId,keyEpoch,ttlMs:500};
 await assert.rejects(state.requestRoutine(a,raw,{...signer,fingerprint:"A".repeat(43)}));
 const old=await state.requestRoutine(a,raw,signer);
 await state.decide(o,{...old.binding,id:old.id,node:"node",decision:"approved"});
 await assert.rejects(state.inspectRelease(a,{...old.binding,id:old.id}),differs("manual_owner_witness_required"));
 const req=await state.requestRoutine(a,raw,signer);
 const proposal={...req.binding,workspace:"testing",node:"node",id:req.id,generation:1,keyId,keyEpoch,decision:"approved"};
 await assert.rejects(state.decideManual(a,proposal),differs("forbidden"));
 await assert.rejects(state.decideManual(o,{...proposal,session:"1".repeat(64)}));
 await state.decideManual(o,proposal);
 const exch={id:req.id,...req.binding};
 const {sessionTranscript}=await import("./session-proof.ts");
 const signature=new Uint8Array(await crypto.subtle.sign({name:"ECDSA",hash:"SHA-256"},pair.privateKey,sessionTranscript(a,exch)));
 const {createProofAuthority}=await import("./proof-authority.ts");
 let resolved;const consume=createProofAuthority({inspectExchange:async(_,e)=>resolved=await state.inspectRelease(a,e),consumeIfCurrent:async(_,w)=>state.consumeRelease(a,w.exchange,w.epoch,w.witness)});
 await assert.rejects(consume("node",{...exch,sessionPublicKey,signature:new Uint8Array(64)}));
 const result=await consume("node",{...exch,sessionPublicKey,signature});
 assert.equal(result.approval.status,"consumed");assert.equal(result.approval.ciphertext,Buffer.from(ciphertext).toString("base64url"));
 await assert.rejects(consume("node",{...exch,sessionPublicKey,signature}));
 assert.equal(await state.releaseStillCurrent(a,exch,resolved.epoch,resolved.witness),true);
 await state.revoke(o,{node:"node"});
 await assert.rejects(state.releaseStillCurrent(a,exch,resolved.epoch,resolved.witness));
});
