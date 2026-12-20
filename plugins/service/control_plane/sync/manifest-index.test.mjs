import assert from "node:assert/strict";
import { DatabaseSync } from "node:sqlite";
import test from "node:test";
import { createManifestIndex } from "./manifest-index.mjs";

function fixture(t) {
  const sql = new DatabaseSync(":memory:");
  t.after(() => sql.close());
  const storage = {
    sql: { exec(query, ...args) {
      const statement = sql.prepare(query);
      if (/^SELECT/i.test(query)) return { toArray: () => statement.all(...args) };
      return statement.run(...args);
    } },
    transactionSync(fn) {
      sql.exec("BEGIN IMMEDIATE");
      try {
        const result = fn();
        sql.exec("COMMIT");
        return result;
      } catch (error) {
        sql.exec("ROLLBACK");
        throw error;
      }
    },
  };
  const decisions = new Map();
  const adapter = createManifestIndex(storage, async (grant, receipt) => {
    const authorized = decisions.get(grant);
    return authorized && authorized.digest === receipt?.digest ? authorized : null;
  });
  return { adapter, sql, decisions };
}

const base = { workspace: "lab", dataset: "all", source_node: "node-a", generation: 1, key_version: 1,
  expected_generation: 0, digest: "a".repeat(64) };

test("authority and storage receipt are required before pointer publication", async (t) => {
  const { adapter, sql, decisions } = fixture(t);
  await assert.rejects(adapter.publish("unknown", base), { code: "not_authorized" });
  decisions.set("valid", base);
  await assert.rejects(adapter.publish("valid", { digest: "b".repeat(64) }), { code: "not_authorized" });
  assert.equal(sql.prepare("SELECT COUNT(*) AS n FROM snapshot_heads").get().n, 0);
});

test("one publication wins and late receipts cannot move the head backwards", async (t) => {
  const { adapter, sql, decisions } = fixture(t);
  decisions.set("first", base);
  const second = { ...base, generation: 2, expected_generation: 1, key_version: 2, digest: "b".repeat(64) };
  decisions.set("second", second);
  await assert.rejects(adapter.publish("second", second), { code: "stale_manifest_publication" });
  const results = await Promise.all([adapter.publish("first", base), adapter.publish("first", base)]);
  assert.deepEqual(results.map((x) => x.created).sort(), [false, true]);
  assert.equal((await adapter.publish("second", second)).created, true);
  await assert.rejects(adapter.publish("first", base), { code: "stale_manifest_publication" });
  const rollback = { ...base, generation: 3, expected_generation: 2, digest: "c".repeat(64) };
  decisions.set("rollback", rollback);
  await assert.rejects(adapter.publish("rollback", rollback), { code: "stale_manifest_publication" });
  assert.equal(sql.prepare("SELECT generation FROM snapshot_heads").get().generation, 2);
});
