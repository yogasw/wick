import assert from "node:assert/strict";
import { test } from "node:test";
import { Approvals } from "./approvals.mjs";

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

async function setup() {
  let now = 1000;
  let seq = 0;
  const state = new Approvals("testing", new TestStore(), () => now, () => `rid-${++seq}`);
  await state.register(owner, { node: node.subject, recipient, bundles: { core: input.bundle } });
  return { state, advance(delta) { now += delta; } };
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

