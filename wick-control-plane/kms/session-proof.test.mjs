import test from "node:test";
import assert from "node:assert/strict";
import { consumeWithSessionProof, sessionTranscript } from "./session-proof.mjs";

test("proof binds exact approved session; invalid proof never reaches consume", async () => {
  const pair = await crypto.subtle.generateKey("Ed25519", false, ["sign", "verify"]);
  const other = await crypto.subtle.generateKey("Ed25519", false, ["sign", "verify"]);
  const actor = { role: "node", workspace: "test", subject: "node", recipient: "a".repeat(64) };
  const sessionPublicKey = crypto.getRandomValues(new Uint8Array(1216));
  const session = Buffer.from(await crypto.subtle.digest("SHA-256", sessionPublicKey)).toString("hex");
  const binding = { id: "request-1", scope: "core", bundle: "b".repeat(64), recipient: actor.recipient, session };
  const signature = new Uint8Array(await crypto.subtle.sign("Ed25519", pair.privateKey, sessionTranscript(actor, binding)));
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
    await assert.rejects(consumeWithSessionProof(state, actor, { ...input, ...altered }, pair.publicKey), /invalid_session_proof/);
  }
  await assert.rejects(consumeWithSessionProof(state, actor, input, other.publicKey), /invalid_session_proof/);
  assert.equal(attempts, 0);
  const result = await consumeWithSessionProof(state, actor, input, pair.publicKey);
  assert.deepEqual(result, { approval: "approved", hpkeRecipient: sessionPublicKey });
  assert.notEqual(result.hpkeRecipient, sessionPublicKey);
  await assert.rejects(consumeWithSessionProof(state, actor, input, pair.publicKey), /already consumed/);
});
