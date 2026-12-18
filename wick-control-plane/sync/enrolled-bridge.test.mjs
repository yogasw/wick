import { DatabaseSync } from "node:sqlite";
import assert from "node:assert/strict";
import test from "node:test";
import { createStagingAdapter } from "./staging-adapter.mjs";
import { createGrantRegistry, createGrantIssuer } from "./authority.mjs";
import worker, { Registry } from "../worker/src/index.mjs";
import { digest, token } from "../worker/src/auth.mjs";

test("enrolled node identity gates exact storage grants and rejects replay", async (t) => {
  const db = new DatabaseSync(":memory:");
  t.after(() => db.close());
  const store = {sql:{exec(q,...args) {
    const stmt = db.prepare(q);
    if (stmt.columns().length) return {toArray:()=>stmt.all(...args)};
    stmt.run(...args); return {toArray:()=>[]};
  }},transactionSync(fn) {
    db.exec("BEGIN IMMEDIATE");
    try {const value = fn(); db.exec("COMMIT"); return value;}
    catch(e) {db.exec("ROLLBACK"); throw e;}
  }};
  const scope = {action:"get",workspace:"fixture",dataset:"all",source_node:"source",actor_node:"receiver",
    generation:1,key_version:1,digest:"a".repeat(64)};
  const env = {WORKSPACE_ID:"fixture",NODE_REQUEST_AUTH:"legacy",ENROLLED_SYNC_DEVICE_PROOF:"legacy",ENROLLED_SYNC_STAGING:"true",SYNC_STAGING_ENABLED:"true",
    SYNC_STAGING_INTENTS:JSON.stringify([scope]),SYNC_STAGING_POLICY_KEY:token()};
  const reg = new Registry({storage:store},env);
  const secret = token();
  const node = {id:"receiver",sequence:0,revokedAt:null,legacyDeviceAuthExplicit:true,tokenHash:await digest(secret)};
  reg.store.put("node:receiver",node);
  const call = (live, workspace, nodeId, value, sequence) =>
    reg.fetch(new Request("https://internal.invalid/__wick-private/enrolled-sync"+(live?"/live":""),{
      method:"POST",headers:{"x-wick-workspace":workspace,"x-wick-node":nodeId,
        authorization:"Bearer "+value,"x-wick-sequence":String(sequence)}
    }));
  let operations = 0;
  const adapter = createStagingAdapter(env,{nodeIdentity:{
    async authenticate(...args) {const result=await call(false,...args);return result.ok?result.json():null;},
    async isRegisteredAndNotRevoked(...args) {return (await call(true,...args)).ok;},
  }});
  const grants = createGrantRegistry(store);
  env.SNAPSHOT_ISSUER = {...createGrantIssuer({authorizeIssue:adapter.authorizeSnapshotIssue,issueTrusted:grants.issueTrusted}),
    revokeGrant:grants.revokeGrant};
  env.CIPHERTEXT = {async get(ref,digest) {
    assert.equal((await grants.authorizeSnapshot({action:"get",grantReference:ref,digest})).workspace,"fixture");
    operations++;
    return new ArrayBuffer(0);
  }};
  const identity = {nodeId:"receiver",token:secret,sequence:1};
  const rejected = await worker.fetch(new Request("https://edge.example/__wick-private/enrolled-sync",{method:"POST"}),env);
  assert.equal(rejected.status,404);
  await assert.rejects(adapter.get({...identity,token:token()},scope));
  await assert.rejects(adapter.get(identity,{...scope,source_node:"unapproved"}));
  await adapter.get(identity,scope);
  await assert.rejects(adapter.get(identity,scope));
  reg.store.put("node:receiver",{...node,revokedAt:Date.now()});
  await assert.rejects(adapter.get({...identity,sequence:2},scope));
  assert.equal(operations,1);
});

test("missing proof config selects signed sync; malformed config never falls back", async () => {
  const scope = {action:"get",workspace:"fixture",dataset:"all",source_node:"source",actor_node:"receiver",
    generation:1,key_version:1,digest:"a".repeat(64)};
  const env = {WORKSPACE_ID:"fixture",SYNC_STAGING_ENABLED:"true",
    SYNC_STAGING_INTENTS:JSON.stringify([scope]),SYNC_STAGING_POLICY_KEY:token()};
  let proofCalls = 0;
  const identity = {nodeId:"receiver",token:token(),sequence:1,proof:"B".repeat(86)};
  const nodeIdentity = {
    async authenticate() {assert.fail("bearer-only identity was consulted");},
    async isRegisteredAndNotRevoked() {assert.fail("bearer-only liveness was consulted");},
    async authenticateIntent(workspace,nodeId,bearer,sequence,proof,json) {
      assert.equal(workspace,"fixture"); assert.equal(nodeId,"receiver");
      assert.equal(bearer,identity.token); assert.equal(sequence,1);
      assert.equal(proof,identity.proof); assert.deepEqual(JSON.parse(json),scope);
      proofCalls++;
      return null;
    },
  };
  for (const mode of [undefined, "proof-v1", "true", "", "false", null, true]) {
    if (mode === undefined) delete env.ENROLLED_SYNC_DEVICE_PROOF;
    else env.ENROLLED_SYNC_DEVICE_PROOF = mode;
    const adapter = createStagingAdapter(env,{nodeIdentity});
    await assert.rejects(adapter.get({nodeId:identity.nodeId,token:identity.token,sequence:1},scope));
    await assert.rejects(adapter.get(identity,scope));
  }
  assert.equal(proofCalls,3);
});

test("a legacy grant reference is never accepted by the proof policy with the same key", async () => {
  const scope = {action:"get",workspace:"fixture",dataset:"all",source_node:"source",actor_node:"receiver",
    generation:1,key_version:1,digest:"a".repeat(64)};
  const env = {WORKSPACE_ID:"fixture",SYNC_STAGING_ENABLED:"true",ENROLLED_SYNC_DEVICE_PROOF:"legacy",
    SYNC_STAGING_INTENTS:JSON.stringify([scope]),SYNC_STAGING_POLICY_KEY:token()};
  const coordinator = createStagingAdapter(env,{now:()=>10_000,nodeIdentity:{
    async authenticate() {return {workspace:"fixture",nodeId:"receiver"};},
    async isRegisteredAndNotRevoked() {return true;},
  }});
  const proofPolicy = createStagingAdapter({...env,ENROLLED_SYNC_DEVICE_PROOF:"proof-v1"},{now:()=>10_000,nodeIdentity:{
    async isProofRegisteredAndNotRevoked() {return true;},
  }});
  let covered = false;
  env.SNAPSHOT_ISSUER = {
    async issueSnapshot(i,reference) {
      assert.ok(await coordinator.authorizeSnapshotIssue(i,reference));
      assert.equal(await proofPolicy.authorizeSnapshotIssue(i,reference),null);
      covered = true;
      return null;
    },
    async revokeGrant() {},
  };
  env.CIPHERTEXT = {async get() {assert.fail("test must not issue a grant or read storage");}};
  await assert.rejects(coordinator.get({nodeId:"receiver",token:token(),sequence:1},scope));
  assert.equal(covered,true);
});
