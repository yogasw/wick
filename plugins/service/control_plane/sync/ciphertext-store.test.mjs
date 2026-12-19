import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import test from "node:test";

import { createCiphertextStore, MAX_CIPHERTEXT_BYTES } from "./ciphertext-store.mjs";

const GRANT = "a".repeat(32);
const DIGEST_ZERO = "0".repeat(64);
const SCOPE = {
  workspace: "wick-lab",
  dataset: "connector",
  source_node: "node_a",
  generation: 2,
};

function envelope(value = "test ciphertext") {
  return new TextEncoder().encode("wick-snapshot-v1\0" + value).buffer;
}

function hash(bytes) {
  return createHash("sha256").update(Buffer.from(bytes)).digest("hex");
}

class FixtureR2 {
  objects = new Map();
  calls = [];

  async put(key, bytes, options) {
    this.calls.push(["put", key]);
    assert.equal(options.onlyIf.get("If-None-Match"), "*");
    assert.equal(hash(bytes), options.sha256);
    assert.equal(options.httpMetadata.contentType, "application/octet-stream");
    if (this.objects.has(key)) {
      return null;
    }
    const entry = {
      data: bytes.slice(),
      size: bytes.byteLength,
      customMetadata: options.customMetadata,
      checksums: { sha256: new Uint8Array(Buffer.from(options.sha256, "hex")).buffer },
    };
    this.objects.set(key, entry);
    return entry;
  }

  async get(key) {
    this.calls.push(["get", key]);
    const entry = this.objects.get(key);
    return entry ? {
      ...entry,
      body: new ReadableStream({
        start(controller) {
          controller.enqueue(entry.data);
          controller.close();
        },
      }),
    } : null;
  }
}

function setup(authorize = ({ grantReference }) => grantReference === GRANT ? SCOPE : null) {
  const bucket = new FixtureR2();
  const store = createCiphertextStore({ bucket, authorize: async (request) => authorize(request) });
  return { bucket, store };
}

test("deduplicates concurrent PUT without overwriting, then reads verified bytes", async () => {
  const { bucket, store } = setup();
  const bytes = envelope();
  const digest = hash(bytes);
  const results = await Promise.all([store.put(GRANT, digest, bytes), store.put(GRANT, digest, bytes)]);
  assert.deepEqual(results.map((r) => r.created).sort(), [false, true]);
  assert.equal(results[0].size, bytes.byteLength);
  assert.equal(bucket.objects.size, 1);
  assert.deepEqual(await store.get(GRANT, digest), bytes);
  const [key] = bucket.objects.keys();
  assert.equal(key, `wick-snapshots/v1/wick-lab/connector/node_a/2/${digest}`);
});

test("denied actions and invalid scope never touch R2", async () => {
  const { bucket, store } = setup(({ action }) => action === "get" ? null : SCOPE);
  const bytes = envelope();
  const digest = hash(bytes);
  await assert.rejects(store.get(GRANT, digest), { code: "not_authorized" });
  assert.deepEqual(bucket.calls, []);

  const invalid = setup(() => ({ ...SCOPE, dataset: "../window", generation: 0 }));
  await assert.rejects(invalid.store.put(GRANT, digest, bytes), { code: "invalid_authorization_scope" });
  assert.deepEqual(invalid.bucket.calls, []);
});

test("authority supplies scope per action; other generations and workspaces cannot read this digest", async () => {
  let readScope = { ...SCOPE, generation: SCOPE.generation + 1 };
  const { store } = setup(({ action, ...request }) => {
    assert.equal("workspace" in request, false);
    assert.equal("dataset" in request, false);
    assert.equal("source_node" in request, false);
    assert.equal("generation" in request, false);
    return action === "get" ? readScope : SCOPE;
  });
  const bytes = envelope();
  const digest = hash(bytes);
  await store.put(GRANT, digest, bytes);
  assert.equal(await store.get(GRANT, digest), null);
  readScope = { ...SCOPE, workspace: "other-workspace" };
  assert.equal(await store.get(GRANT, digest), null);
});

test("rejects malformed input, oversize, plaintext and mismatched digests before R2", async () => {
  const { bucket, store } = setup();
  const bytes = envelope();
  await assert.rejects(store.put(GRANT, DIGEST_ZERO, bytes), { code: "integrity_mismatch" });
  await assert.rejects(store.put(GRANT, "../../secret", bytes), { code: "invalid_request" });
  await assert.rejects(store.put("replayed?", hash(bytes), bytes), { code: "invalid_request" });
  await assert.rejects(store.put(GRANT, DIGEST_ZERO, new ArrayBuffer(MAX_CIPHERTEXT_BYTES + 1)), { code: "invalid_size" });
  await assert.rejects(store.put(GRANT, DIGEST_ZERO, new TextEncoder().encode("not an encrypted Wick snapshot").buffer), { code: "invalid_ciphertext" });
  assert.deepEqual(bucket.calls, []);
});

test("corrupt stored object is not returned or silently repaired during a retry", async () => {
  const { bucket, store } = setup();
  const bytes = envelope();
  const digest = hash(bytes);
  await store.put(GRANT, digest, bytes);
  const [entry] = bucket.objects.values();
  const old = entry.data.at(-1);
  entry.data[entry.data.length - 1] = old ^ 1;
  await assert.rejects(store.get(GRANT, digest), { code: "integrity_mismatch" });
  await assert.rejects(store.put(GRANT, digest, bytes), { code: "integrity_mismatch" });
  assert.equal(entry.data.at(-1), old ^ 1);
});

test("truncated or longer responses cannot pass a trusted object size", async () => {
  const { bucket, store } = setup();
  const bytes = envelope();
  const digest = hash(bytes);
  await store.put(GRANT, digest, bytes);
  const [entry] = bucket.objects.values();
  entry.size++;
  await assert.rejects(store.get(GRANT, digest), { code: "integrity_mismatch" });
  entry.size -= 2;
  await assert.rejects(store.get(GRANT, digest), { code: "integrity_mismatch" });
});

test("failed precondition with no readable object does not trigger a fallback PUT", async () => {
  const bucket = new FixtureR2();
  let puts = 0;
  bucket.put = async () => { puts++; return null; };
  const store = createCiphertextStore({ bucket, authorize: async () => SCOPE });
  const bytes = envelope();
  await assert.rejects(store.put(GRANT, hash(bytes), bytes), { code: "storage_conflict" });
  assert.equal(puts, 1);
});
