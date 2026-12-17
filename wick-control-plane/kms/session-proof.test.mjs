import test from "node:test";
import assert from "node:assert/strict";
import { consumeWithSessionProof, managementFingerprintToKMS, sessionTranscript } from "./session-proof.mjs";

test("proof binds exact approved session; invalid proof never reaches consume", async () => {
  const pair = await crypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, true, ["sign", "verify"]);
  const other = await crypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, true, ["sign", "verify"]);
  const jwk = await crypto.subtle.exportKey("jwk", pair.publicKey);
  const otherJWK = await crypto.subtle.exportKey("jwk", other.publicKey);
  const { x, y } = jwk;
  const tmp = new Uint8Array(await crypto.subtle.digest("SHA-256",
    new TextEncoder().encode(JSON.stringify({ crv: "P-256", kty: "EC", x, y }))));
  const managementDigest = Buffer.from(tmp).toString("base64url");
  const recipient = managementFingerprintToKMS(managementDigest);
  assert.equal(recipient, Buffer.from(tmp).toString("hex"));
  for (const bad of [managementDigest + "=", managementDigest.slice(0, -1) + "B", recipient]) {
    assert.throws(() => managementFingerprintToKMS(bad), /invalid_session_proof/);
  };
  const actor = { role: "node", workspace: "test", subject: "node", recipient };
  const sessionPublicKey = crypto.getRandomValues(new Uint8Array(1216));
  const session = Buffer.from(await crypto.subtle.digest("SHA-256", sessionPublicKey)).toString("hex");
  const binding = { id: "request-1", scope: "core", bundle: "b".repeat(64), recipient: actor.recipient, session };
  const signature = new Uint8Array(await crypto.subtle.sign({ name: "ECDSA", hash: "SHA-256" }, pair.privateKey, sessionTranscript(actor, binding)));
  const input = { ...binding, signature, sessionPublicKey };
  let attempts = 0;
  const state = { async consume(identity, request) {
    assert.deepEqual(identity, actor);
    assert.deepEqual(request, binding);
    if (attempts++ !== 0) throw new Error("already consumed");
    return "approved";
  } };
  for (const altered of [
    { id: "request-2" }, { scope: "sync" }, { bundle: "c".repeat(64) },
    { sessionPublicKey: new Uint8Array(1216) }, { signature: new Uint8Array(64) },
  ]) {
    await assert.rejects(consumeWithSessionProof(state, actor, { ...input, ...altered }, jwk), /invalid_session_proof/);
  }
  await assert.rejects(consumeWithSessionProof(state, actor, input, otherJWK), /invalid_session_proof/);
  assert.equal(attempts, 0);
  const result = await consumeWithSessionProof(state, actor, input, jwk);
  assert.deepEqual(result, { approval: "approved", hpkeRecipient: sessionPublicKey });
  assert.notEqual(result.hpkeRecipient, sessionPublicKey);
  await assert.rejects(consumeWithSessionProof(state, actor, input, jwk), /already consumed/);
});

