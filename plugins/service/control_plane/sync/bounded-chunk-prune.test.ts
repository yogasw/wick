import test from "node:test";
import assert from "node:assert/strict";
import {pruneStagingChunks, pruneSupersededChunks, CHUNK_IMMUTABLE_PREFIX, CHUNK_STAGE_PREFIX} from "./bounded-chunk.ts";

function bucket(objects: {key: string; size: number; uploaded: Date}[]) {
  const live = new Map(objects.map(o => [o.key, o]));
  return {live, async list({prefix}: {prefix: string}) {
    return {objects: [...live.values()].filter(o => o.key.startsWith(prefix)), truncated: false};
  }, async delete(keys: string[]) { for (const k of keys) live.delete(k); }} as any;
}
const d = (c: string) => c.repeat(64);
const key = (base: string, manifest: string, i: number, ws = "ws-1") =>
  base + [ws, "all", "n1", "n1", "snap", "key", "1", "1", d("c"), manifest, String(i), d("e")].join("/");

test("superseded prune keeps the retained manifests and other workspaces, dry run by default", async () => {
  const b = bucket([
    {key: key(CHUNK_IMMUTABLE_PREFIX, d("a"), 0), size: 10, uploaded: new Date()},
    {key: key(CHUNK_IMMUTABLE_PREFIX, d("b"), 0), size: 20, uploaded: new Date()},
    {key: key(CHUNK_IMMUTABLE_PREFIX, d("b"), 0, "ws-2"), size: 30, uploaded: new Date()},
    {key: "wick-envelope/v1/ws-1/x", size: 5, uploaded: new Date()},
  ]);
  const dry = await pruneSupersededChunks(b, "ws-1", [d("a")]);
  assert.deepEqual([dry.dryRun, dry.matched, dry.deleted, dry.bytes], [true, 1, 0, 20]);
  assert.equal(b.live.size, 4);
  const real = await pruneSupersededChunks(b, "ws-1", [d("a")], {dryRun: false});
  assert.equal(real.deleted, 1);
  assert.ok(b.live.has(key(CHUNK_IMMUTABLE_PREFIX, d("a"), 0)) && b.live.has("wick-envelope/v1/ws-1/x"));
  await assert.rejects(pruneSupersededChunks(b, "ws-1", [] as string[]), /chunk_prune_keep_set_invalid/);
  await assert.rejects(pruneSupersededChunks(b, "../x", [d("a")]), /chunk_prune_workspace_invalid/);
});

test("staging prune deletes only copies older than the retention window", async () => {
  const now = Date.now();
  const b = bucket([
    {key: key(CHUNK_STAGE_PREFIX, d("a"), 0), size: 10, uploaded: new Date(now - 72 * 3600_000)},
    {key: key(CHUNK_STAGE_PREFIX, d("a"), 1), size: 10, uploaded: new Date(now - 3600_000)},
  ]);
  const r = await pruneStagingChunks(b, "ws-1", {now, dryRun: false});
  assert.equal(r.deleted, 1);
  assert.ok(b.live.has(key(CHUNK_STAGE_PREFIX, d("a"), 1)));
  await assert.rejects(pruneStagingChunks(b, "ws-1", {maxAgeMs: 1000}), /chunk_prune_retention_too_short/);
});
