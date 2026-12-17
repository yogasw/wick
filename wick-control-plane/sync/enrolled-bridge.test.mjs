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
  const env = {WORKSPACE_ID:"fixture",ENROLLED_SYNC_STAGING:"true",SYNC_STAGING_ENABLED:"true",
    SYNC_STAGING_INTENTS:JSON.stringify([scope]),SYNC_STAGING_POLICY_KEY:token()};
  const reg = new Registry({storage:store},env);
  const secret = token();
  const node = {id:"receiver",sequence:0,revokedAt:null,tokenHash:await digest(secret)};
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
