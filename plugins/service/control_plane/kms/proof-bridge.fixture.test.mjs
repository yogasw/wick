import { test } from "node:test";
import assert from "node:assert/strict";
import { Approvals } from "./approvals.mjs";
import { createFixtureBridge } from "./proof-bridge.fixture.mjs";
import { managementFingerprintToKMS, sessionTranscript } from "./session-proof.mjs";

function fixtureStore() {
  const values = new Map();
  let previous = Promise.resolve();
  return { transaction(fn) {
    const next = previous.then(async () => {
      const writes = structuredClone(values);
      const output = await fn({ get: (k) => writes.get(k), put: (k, v) => writes.set(k, v) });
      values.clear();
      for (const [k, v] of writes) values.set(k, v);
      return output;
    });
    previous = next.catch(() => {});
    return next;
  } };
}

test("fixture authority binds approval to owner MFA session and enrolled node proof", async () => {
  const algorithm = { name: "ECDSA", namedCurve: "P-256" };
  const signatureAlgorithm = { name: "ECDSA", hash: "SHA-256" };
  const key = await crypto.subtle.generateKey(algorithm, true, ["sign", "verify"]);
  const { x, y } = await crypto.subtle.exportKey("jwk", key.publicKey);
  const publicJWK = { crv: "P-256", kty: "EC", x, y };
  const digest = async (bytes) => Buffer.from(await crypto.subtle.digest("SHA-256", bytes));
  const fingerprint = (await digest(new TextEncoder().encode(JSON.stringify(publicJWK)))).toString("base64url");
  const recipient = managementFingerprintToKMS(fingerprint);
  const workspace = "lab";
  const owner = { workspace, subject: "owner", role: "owner", active: true, mfa: true };
  const node = { workspace, subject: "node", role: "node", active: true, generation: 1 };
  const enrolled = { publicJWK, fingerprint, generation: 1, active: true };
  const state = new Approvals(workspace, fixtureStore());
  const bridge = createFixtureBridge(state, {
    owner: (handle) => handle === "owner-handle" && owner,
    node: (handle) => handle === "node-handle" && node,
    enrolled: (w, n) => w === workspace && n === node.subject && enrolled,
  });
  const bundle = "a".repeat(64);
  let suite, recipientKey;
  if (process.env.WICK_FIXTURE_HPKE === "1") {
    const { CipherSuite, HkdfSha256, Aes256Gcm } = await import("./interop/node_modules/@hpke/core/esm/mod.js");
    const { XWing } = await import("./interop/node_modules/@hpke/hybridkem-x-wing/esm/mod.js");
    suite = new CipherSuite({ kem: new XWing(), kdf: new HkdfSha256(), aead: new Aes256Gcm() });
    recipientKey = await suite.kem.generateKeyPair();
  }
  const sessionPublicKey = suite
    ? new Uint8Array(await suite.kem.serializePublicKey(recipientKey.publicKey))
    : crypto.getRandomValues(new Uint8Array(1216));
  const session = (await digest(sessionPublicKey)).toString("hex");
  const fields = { scope: "core", bundle, session, recipient };
  const identity = { ...node, recipient };
  await state.register(owner, { node: node.subject, recipient, bundles: { core: bundle } });
  const { id } = await state.request(identity, fields);
  const binding = { ...fields, id };
  const exact = { ...binding, node: node.subject };
  owner.mfa = false;
  await assert.rejects(bridge.approve("owner-handle", exact), /fixture_authority_denied/);
  owner.mfa = true;
  await assert.rejects(bridge.approve("owner-handle", { ...exact, bundle: "b".repeat(64) }), /binding_mismatch/);
  await bridge.approve("owner-handle", exact);
  const signature = new Uint8Array(await crypto.subtle.sign(signatureAlgorithm, key.privateKey, sessionTranscript(identity, binding)));
  const input = { ...binding, sessionPublicKey, signature };
  await assert.rejects(bridge.consume("fake-node", input), /fixture_authority_denied/);
  owner.active = false;
  await assert.rejects(bridge.consume("node-handle", input), /fixture_authority_denied/);
  owner.active = true;
  enrolled.generation = 2;
  await assert.rejects(bridge.consume("node-handle", input), /fixture_authority_denied/);
  enrolled.generation = 1;
  await assert.rejects(bridge.consume("node-handle", { ...input, signature: new Uint8Array(64) }), /invalid_session_proof/);
  assert.equal((await state.inspect(owner, { id })).status, "approved");
  const results = await Promise.allSettled(Array.from({ length: 8 }, () => bridge.consume("node-handle", input)));
  assert.equal(results.filter((r) => r.status === "fulfilled").length, 1);
  const verifiedRecipient = results.find((r) => r.status === "fulfilled").value.hpkeRecipient;
  assert.deepEqual(verifiedRecipient, sessionPublicKey);
  if (suite) {
    const key = await suite.kem.deserializePublicKey(verifiedRecipient);
    const info = new TextEncoder().encode("wick/kms/synthetic-proof-bridge/v1");
    const aad = sessionTranscript(identity, binding);
    const payload = crypto.getRandomValues(new Uint8Array(32));
    const { enc, ct } = await suite.seal({ recipientPublicKey: key, info }, payload, aad);
    const opened = await suite.open({ recipientKey: recipientKey.privateKey, info, enc }, ct, aad);
    assert.deepEqual(new Uint8Array(opened), payload);
    const wrong = await suite.kem.generateKeyPair();
    await assert.rejects(suite.open({ recipientKey: wrong.privateKey, info, enc }, ct, aad));
    await assert.rejects(suite.open({ recipientKey: recipientKey.privateKey, info, enc }, ct, new Uint8Array([0])));
  }
});
