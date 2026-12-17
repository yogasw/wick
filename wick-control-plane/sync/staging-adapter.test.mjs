import test from "node:test";
import assert from "node:assert/strict";
import { DatabaseSync } from "node:sqlite";
import { createGrantIssuer, createGrantRegistry } from "./authority.mjs";
import { createStagingAdapter } from "./staging-adapter.mjs";
import { encode, verifyOwner } from "../worker/src/auth.mjs";

test("signed synthetic Access identity, exact scope, grant lease and revoke", async (t) => {
  const db = new DatabaseSync(":memory:");
  t.after(() => db.close());
  const registry = createGrantRegistry({
    sql: { exec(sql, ...params) {
      const stmt = db.prepare(sql);
      if (stmt.columns().length) return { toArray: () => stmt.all(...params) };
      stmt.run(...params); return { toArray: () => [] };
    } },
    transactionSync(fn) {
      db.exec("BEGIN IMMEDIATE");
      try { const output = fn(); db.exec("COMMIT"); return output; }
      catch (err) { db.exec("ROLLBACK"); throw err; }
    },
  });
  const statement = {action:"put", workspace:"fixture", dataset:"all", source_node:"node-a",
    actor_node:"node-a", generation:1, key_version:1, digest:"a".repeat(64), byteLength:32};
  const env = {
    SYNC_STAGING_ENABLED:"true", WORKSPACE_ID:"fixture", SYNC_STAGING_INTENTS:JSON.stringify([statement]),
    SYNC_STAGING_POLICY_KEY:encode(crypto.getRandomValues(new Uint8Array(32))),
    ACCESS_TEAM_URL:"https://fixture.cloudflareaccess.com", ACCESS_AUDIENCE:"snapshot-fixture", ACCESS_OWNER_SUB:"owner",
  };
  const algo = {name:"RSASSA-PKCS1-v1_5",hash:"SHA-256",modulusLength:2048,publicExponent:Uint8Array.of(1,0,1)};
  const signing = await crypto.subtle.generateKey(algo,true,["sign","verify"]);
  const jwk = {...await crypto.subtle.exportKey("jwk",signing.publicKey),kid:"fixture"};
  const enc = new TextEncoder();
  const encoded = [{alg:"RS256",kid:"fixture"},{iss:env.ACCESS_TEAM_URL,sub:"owner",
    email:"owner@example.test",type:"app",aud:[env.ACCESS_AUDIENCE],exp:Math.floor(Date.now()/1000)+90}]
    .map((value)=>encode(enc.encode(JSON.stringify(value)))).join(".");
  const jwt = encoded+"."+encode(new Uint8Array(await crypto.subtle.sign(algo,signing.privateKey,enc.encode(encoded))));
  const adapter = createStagingAdapter(env,{owner:(req,opts)=>verifyOwner(req,opts,{fetchKeys:async()=>[jwk]})});
  env.SNAPSHOT_ISSUER = {...createGrantIssuer({
    authorizeIssue:adapter.authorizeSnapshotIssue,issueTrusted:registry.issueTrusted,
  }), revokeGrant:registry.revokeGrant};
  let granted, operations = 0;
  env.CIPHERTEXT = {
    async put(grantReference,digest,data) {
      granted = {action:"put",grantReference,digest,byteLength:data.byteLength};
      const scope = await registry.authorizeSnapshot(granted);
      assert.equal(scope.workspace,"fixture");
      assert.equal(scope.generation,1);
      operations++;
      return {digest,size:data.byteLength,created:true};
    },
  };
  assert.equal(await adapter.authorizeSnapshotIssue(statement,"A".repeat(43)),null);
  await assert.rejects(adapter.put("synthetic-wrong-token",statement,new ArrayBuffer(32)));
  await assert.rejects(adapter.put(jwt,{...statement,generation:2},new ArrayBuffer(32)));
  await assert.rejects(adapter.put(jwt,statement,new ArrayBuffer(31)));
  assert.equal(operations,0);
  const response = await adapter.put(jwt,statement,new ArrayBuffer(32));
  assert.deepEqual(response,{digest:statement.digest,size:32,created:true});
  assert.equal(await registry.authorizeSnapshot(granted),null);
  assert.equal(operations,1);
  env.SYNC_STAGING_ENABLED = "false";
  await assert.rejects(adapter.put(jwt,statement,new ArrayBuffer(32)));
  assert.equal(operations,1);
});
