import assert from "node:assert/strict";
import {createHash} from "node:crypto";
import test from "node:test";
import {runProviderCanary} from "./provider-canary.ts";
import {fixture} from "./provider-canary-fixture.ts";
function newDigest() {
  const h = createHash("sha256");
  let resolve: (value: ArrayBuffer) => void;
  const digest = new Promise<ArrayBuffer>(r => {resolve = r;});
  const stream = new WritableStream<Uint8Array>({write(data){h.update(data);},close(){resolve(Uint8Array.from(h.digest()).buffer);}});
  return Object.assign(stream,{digest});
}
const runId = "a2345678-1234-4234-8234-123456789abc";
const options = {newDigest,fixedLength:()=>new TransformStream()};
test("185 MiB private fixture reconciles ACK loss, verifies and deletes only exact keys", async () => {
  const f = fixture(newDigest);
  const result = await runProviderCanary(f.env,runId,options);
  assert.equal(result.status,"passed");
  assert.deepEqual(f.counters,{parts:24,completed:1,create:1,tries:2,reads:1,deletes:2});
  assert.deepEqual([...f.objects.keys()],[`wick-r2-canary/v1/${runId}/run.json`]);
  assert.equal(f.markerWrites.at(-1).status,"passed");
  assert.equal((await runProviderCanary(f.env,runId,options)).status,"already_claimed");
  assert.equal(f.counters.create,1);
});
test("unavailable reconciliation preserves only known candidate data and claim", async () => {
  const f = fixture(newDigest,true);
  const result = await runProviderCanary(f.env,runId,options);
  assert.equal(result.status,"failed_requires_review");
  assert.equal(f.counters.deletes,0);
  assert.equal(f.objects.size,3);
  assert.equal(f.markerWrites.at(-1).status,"failed_requires_review");
  assert.equal((await runProviderCanary(f.env,runId,options)).status,"already_claimed");
  assert.equal(f.counters.tries,2);
  await assert.rejects(runProviderCanary(f.env,"invalid",options), /invalid_canary_configuration/);
});
