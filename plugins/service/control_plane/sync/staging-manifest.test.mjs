import test from "node:test";
import assert from "node:assert/strict";
import { DatabaseSync } from "node:sqlite";
import { createCiphertextStore } from "./ciphertext-store.mjs";
import { createStagingManifestIndex } from "./staging-manifest.mjs";

test("verified stored bytes allow one monotonic publication and exact retry", async (t) => {
  const db = new DatabaseSync(":memory:");
  t.after(() => db.close());
  const sql = { exec(q,...args) {
    const stmt = db.prepare(q);
    if (stmt.columns().length) return {toArray:()=>stmt.all(...args)};
    stmt.run(...args); return {toArray:()=>[]};
  }};
  const storage = {sql,transactionSync(fn) {
    db.exec("BEGIN IMMEDIATE"); try { const result = fn(); db.exec("COMMIT"); return result; }
    catch (e) {db.exec("ROLLBACK"); throw e;}
  }};
  const bytes = new TextEncoder().encode("wick-snapshot-v1\0synthetic");
  const hash = await crypto.subtle.digest("SHA-256",bytes);
  const digest = Buffer.from(hash).toString("hex");
  const ref = "A".repeat(43);
  const scope = {workspace:"fixture",dataset:"all",source_node:"node-a",generation:1,key_version:1};
  let active = true;
  let body;
  let switchEpoch = false;
  let epoch = 1;
  const bucket = {async get() {
    if (switchEpoch) epoch++;
    return body && {body:new Blob([body]).stream(),size:body.length,checksums:{sha256:hash},
      customMetadata:{format:"wick-snapshot-v1"}};
  }};
  const store = createCiphertextStore({bucket,authorize:async req=>
    active && req.action==="put" && req.grantReference===ref && req.digest===digest && req.byteLength===bytes.length
      ? {...scope,key_version:epoch} : null});
  const env = {SYNC_STAGING_ENABLED:"true",WORKSPACE_ID:"fixture",CIPHERTEXT:store};
  const index = createStagingManifestIndex(storage,env);
  const pending = {...scope,key_version:1,digest,byteLength:bytes.length};
  await assert.rejects(index.publish(pending,ref));
  body = bytes;
  assert.equal((await index.publish(pending,ref)).created,true);
  assert.equal((await index.publish(pending,ref)).created,false);
  await assert.rejects(index.publish({...pending,generation:2},ref));
  await assert.rejects(index.publish({...pending,key_version:2},ref));
  switchEpoch = true;
  await assert.rejects(index.publish(pending,ref));
  assert.equal(epoch,2);
  active = false;
  await assert.rejects(index.publish(pending,ref));
  assert.equal(db.prepare("SELECT generation FROM snapshot_heads").get().generation,1);
});
