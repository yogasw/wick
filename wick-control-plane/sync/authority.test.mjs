import assert from "node:assert/strict";
import { DatabaseSync } from "node:sqlite";
import test from "node:test";
import { createCiphertextStore, MAX_CIPHERTEXT_BYTES } from "./ciphertext-store.mjs";
import { createGrantIssuer, createGrantRegistry, MAX_GRANT_TTL_MS } from "./authority.mjs";

function sqlite(db) {
  return {
    sql: {
      exec(query, ...params) {
        const statement = db.prepare(query);
        if (statement.columns().length) return { toArray: () => statement.all(...params) };
        statement.run(...params);
        return { toArray: () => [] };
      },
    },
    transactionSync(callback) {
      db.exec("BEGIN IMMEDIATE");
      try {
        const result = callback();
        db.exec("COMMIT");
        return result;
      } catch (err) {
        db.exec("ROLLBACK");
        throw err;
      }
    },
  };
}

const start = 1_850_000_000_000;
const policyRef = "A".repeat(43);
const snapshot = Object.freeze({
  action: "put", workspace: "work", dataset: "connectors", source_node: "node-a",
  actor_node: "node-a", generation: 5, key_version: 2, digest: "a".repeat(64),
  byteLength: 77,
});

function setup(t) {
  const db = new DatabaseSync(":memory:");
  t.after(() => db.close());
  let clock = start;
  const now = () => clock;
  const storage = sqlite(db);
  const registry = createGrantRegistry(storage, { now });
  const makeIssuer = (authorizeIssue) => createGrantIssuer({ authorizeIssue, issueTrusted: registry.issueTrusted, now });
  const issuer = makeIssuer(async (intent, reference) => reference === policyRef
    ? { ...intent, expires_at: now() + 30_000 } : null);
  return { db, registry, makeIssuer, issuer, now, advance: (delta) => { clock += delta; },
    restart: () => createGrantRegistry(storage, { now }) };
}

function assertCode(err, code) {
  return err?.code === code;
}

async function authorize(registry, ref, overrides = {}) {
  return registry.authorizeSnapshot({
    action: "put", grantReference: ref, digest: snapshot.digest, byteLength: snapshot.byteLength, ...overrides,
  });
}

test("exact scoped capability is hashed, persists, and denies forged requests", async (t) => {
  const { db, issuer, restart } = setup(t);
  const { grantReference, expiresAt } = await issuer.issueSnapshot(snapshot, policyRef);
  assert.equal(grantReference.length, 43);
  assert.equal(expiresAt, start + 30_000);
  const registry = restart();
  assert.deepEqual(await authorize(registry, grantReference), {
    workspace: "work", dataset: "connectors", source_node: "node-a", generation: 5, key_version: 2,
  });
  const rows = db.prepare("SELECT * FROM snapshot_grants").all();
  assert.equal(rows.length, 1);
  assert.match(rows[0].ref_hash, /^[a-f0-9]{64}$/);
  assert.ok(!JSON.stringify(rows).includes(grantReference));
  assert.equal(rows[0].key_version, 2);
  for (const bad of [
    { action: "get" },
    { byteLength: snapshot.byteLength - 1 },
    { workspace: "other" },
    { generation: 6 },
    { digest: "b".repeat(64) },
    { grantReference: "B".repeat(42) + "A" },
  ]) assert.equal(await authorize(registry, grantReference, bad), null);
});

test("issue policy is mandatory, bounded and must return the exact canonical intent", async (t) => {
  const { db, issuer, makeIssuer } = setup(t);
  assert.throws(() => createGrantIssuer({}), (err) => assertCode(err, "authority_unconfigured"));
  await assert.rejects(issuer.issueSnapshot(snapshot, "B".repeat(42) + "A"), (err) => assertCode(err, "not_authorized"));
  for (const mismatch of [
    { workspace: "another" },
    { dataset: "another" },
    { actor_node: "other", source_node: "other" },
    { generation: 6 },
    { key_version: 3 },
    { digest: "f".repeat(64) },
    { byteLength: snapshot.byteLength + 1 },
  ]) {
    const fake = makeIssuer(async (intent) => ({ ...intent, expires_at: start + 1000, ...mismatch }));
    await assert.rejects(fake.issueSnapshot(snapshot, policyRef), (err) => assertCode(err, "grant_decision_mismatch"));
  }
  const invalid = makeIssuer(async (intent) => ({ ...intent, expires_at: start + MAX_GRANT_TTL_MS + 1 }));
  await assert.rejects(invalid.issueSnapshot(snapshot, policyRef), (err) => assertCode(err, "invalid_grant_decision"));
  for (const override of [
    { dataset: ".." }, { generation: 0 }, { actor_node: "not-the-source" },
    { byteLength: MAX_CIPHERTEXT_BYTES + 1 }, { fromBrowser: true },
  ]) await assert.rejects(issuer.issueSnapshot({ ...snapshot, ...override }, policyRef),
    (err) => assertCode(err, "invalid_grant_intent"));
  assert.equal(db.prepare("SELECT count(*) AS count FROM snapshot_grants").get().count, 0);
});

test("expiry, individual revocation, dataset retirement and scoped node revocation persist", async (t) => {
  const { registry, issuer, advance, restart } = setup(t);
  const g1 = await issuer.issueSnapshot(snapshot, policyRef);
  await registry.revokeGrant(g1.grantReference);
  assert.equal(await authorize(registry, g1.grantReference), null);
  const g2 = await issuer.issueSnapshot(snapshot, policyRef);
  advance(30_000);
  assert.equal(await authorize(registry, g2.grantReference), null);

  const g3 = await issuer.issueSnapshot(snapshot, policyRef);
  const g4 = await issuer.issueSnapshot({ ...snapshot, workspace: "independent" }, policyRef);
  registry.revokeNode("work", "node-a");
  const resumed = restart();
  assert.equal(await authorize(resumed, g3.grantReference), null);
  await assert.rejects(issuer.issueSnapshot(snapshot, policyRef), (err) => assertCode(err, "not_authorized"));
  assert.ok(await authorize(resumed, g4.grantReference));

  const { byteLength: _, ...scope } = snapshot;
  const read = { ...scope, action: "get", actor_node: "node-b" };
  const g5 = await issuer.issueSnapshot(read, policyRef);
  const readRequest = { action: "get", grantReference: g5.grantReference, digest: read.digest };
  assert.equal((await resumed.authorizeSnapshot(readRequest)).source_node, "node-a");
  registry.retireDataset("work", "connectors");
  assert.equal(await resumed.authorizeSnapshot(readRequest), null);
  await assert.rejects(issuer.issueSnapshot(read, policyRef), (err) => assertCode(err, "not_authorized"));
  assert.ok(await authorize(resumed, g4.grantReference));
});

test("revocation during an in-flight policy check cannot mint a usable grant", async (t) => {
  const { registry, makeIssuer } = setup(t);
  let release, reached;
  const gate = new Promise((resolve) => { release = resolve; });
  const waiting = new Promise((resolve) => { reached = resolve; });
  const issuer = makeIssuer(async (intent) => {
    reached();
    await gate;
    return { ...intent, expires_at: start + 30_000 };
  });
  const pending = issuer.issueSnapshot(snapshot, policyRef);
  await waiting;
  registry.revokeNode("work", "node-a");
  release();
  await assert.rejects(pending, (err) => assertCode(err, "not_authorized"));
});

test("R2 adapter receives no scope from caller and rejects before object access after revoke", async (t) => {
  const { registry, issuer } = setup(t);
  const data = new TextEncoder().encode("wick-snapshot-v1\0fixture-ciphertext").buffer;
  const hash = await crypto.subtle.digest("SHA-256", data);
  const digest = Array.from(new Uint8Array(hash), (byte) => byte.toString(16).padStart(2, "0")).join("");
  const grant = await issuer.issueSnapshot({ ...snapshot, digest, byteLength: data.byteLength }, policyRef);
  const calls = [];
  const r2 = createCiphertextStore({
    authorize: registry.authorizeSnapshot,
    bucket: {
      async put(key, bytes) {
        calls.push(key);
        return { size: bytes.byteLength, customMetadata: { format: "wick-snapshot-v1" }, checksums: { sha256: hash } };
      },
    },
  });
  const result = await r2.put(grant.grantReference, digest, data);
  assert.equal(result.created, true);
  assert.deepEqual(calls, ["wick-snapshots/v1/work/connectors/node-a/5/" + digest]);
  await registry.revokeGrant(grant.grantReference);
  await assert.rejects(r2.put(grant.grantReference, digest, data), (err) => assertCode(err, "not_authorized"));
  assert.equal(calls.length, 1);
});
