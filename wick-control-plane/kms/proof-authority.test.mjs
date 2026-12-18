import assert from "node:assert/strict";
import { test } from "node:test";
import { createProofAuthority } from "./proof-authority.mjs";
import { sessionTranscript } from "./session-proof.mjs";

test("only a signed exact exchange can reach atomic consumption", async () => {
  const algorithm = { name: "ECDSA", namedCurve: "P-256" };
  const key = await crypto.subtle.generateKey(algorithm, true, ["sign", "verify"]);
  const { x, y } = await crypto.subtle.exportKey("jwk", key.publicKey);
  const enrolledJWK = { crv: "P-256", kty: "EC", x, y };
  const digest = async (data) => Buffer.from(await crypto.subtle.digest("SHA-256", data));
  const pin = await digest(new TextEncoder().encode(JSON.stringify(enrolledJWK)));
  const fingerprint = pin.toString("base64url");
  const recipient = pin.toString("hex");
  const sessionPublicKey = crypto.getRandomValues(new Uint8Array(1216));
  const session = (await digest(sessionPublicKey)).toString("hex");
  const identity = { role: "node", workspace:"fixture", subject:"node", recipient };
  const exchange = { id:"one", scope:"core", bundle:"a".repeat(64), recipient, session };
  const signature = new Uint8Array(await crypto.subtle.sign({name:"ECDSA",hash:"SHA-256"},
    key.privateKey, sessionTranscript(identity, exchange)));
  const input = { ...exchange, signature, sessionPublicKey };

  let revoked = false;
  let ownerActive = true;
  let ownerMFA = true;
  let epoch = 7;
  let used = false;
  let advance = false;
  let calls = 0;
  const witness = "fixture-owner-session:decision:one";
  const exact = (candidate) => Object.entries(exchange).every(([k,v]) => candidate[k] === v);
  const consume = createProofAuthority({
    async inspectExchange(handle) {
      if (handle !== "enrolled-session") return null;
      const snapshot = { nodeActive: !revoked, ownerSessionActive: ownerActive, ownerMFA,
        status: used ? "consumed" : "approved", epoch, witness,
        workspace: "fixture", node: "node", enrolledJWK, fingerprint, exchange };
      if (advance) epoch++;
      return snapshot;
    },
    async consumeIfCurrent(handle, expected) {
      calls++;
      assert.equal(handle, "enrolled-session");
      assert.equal(expected.workspace, "fixture");
      assert.equal(expected.node, "node");
      assert.equal(expected.fingerprint, fingerprint);
      if (revoked || !ownerActive || !ownerMFA || used || expected.witness !== witness ||
          expected.epoch !== epoch || !exact(expected.exchange)) return null;
      used = true;
      return { id:"one", status:"consumed" };
    },
  });

  assert.throws(() => createProofAuthority({}), /proof_authority_denied/);
  await assert.rejects(consume("fake", input), /proof_authority_denied/);
  await assert.rejects(consume("enrolled-session", {...input, bundle:"b".repeat(64)}), /proof_authority_denied/);
  await assert.rejects(consume("enrolled-session", {...input, signature:new Uint8Array(64), enrolledJWK}), /invalid_session_proof/);
  ownerMFA = false;
  await assert.rejects(consume("enrolled-session", input), /proof_authority_denied/);
  ownerMFA = true;
  revoked = true;
  await assert.rejects(consume("enrolled-session", input), /proof_authority_denied/);
  revoked = false;
  assert.equal(calls, 0);
  advance = true;
  await assert.rejects(consume("enrolled-session", input), /proof_authority_denied/);
  assert.equal(used, false);
  advance = false;
  const outcomes = await Promise.allSettled(Array.from({ length:8 }, () => consume("enrolled-session", input)));
  assert.equal(outcomes.filter((o) => o.status === "fulfilled").length, 1);
  assert.deepEqual(outcomes.find((o) => o.status === "fulfilled").value.hpkeRecipient, sessionPublicKey);
});
