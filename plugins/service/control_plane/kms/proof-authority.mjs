// Private opt-in contract. There is deliberately no Worker binding or route.
import { consumeWithSessionProof, managementFingerprintToKMS } from "./session-proof.mjs";

const identifier = /^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$/u;
const digest = /^[a-f0-9]{64}$/u;

function assert(ok) {
  if (!ok) throw new Error("proof_authority_denied");
}

export function createProofAuthority(authority) {
  assert(typeof authority?.inspectExchange === "function" &&
    typeof authority?.consumeIfCurrent === "function");

  return async function consume(nodeSessionHandle, input) {
    // Only the exact exchange and a proof are accepted from the requester.
    // No actor, JWK, epoch, or owner evidence comes from that request.
    assert(typeof nodeSessionHandle === "string" && nodeSessionHandle.length > 0 &&
      nodeSessionHandle.length <= 1024 && input && typeof input === "object");
    const { id, scope, bundle, recipient, session, signature, sessionPublicKey } = input;
    assert(typeof id === "string" && identifier.test(id) &&
      ["core", "secure_exchange", "sync"].includes(scope) &&
      [bundle, recipient, session].every((v) => typeof v === "string" && digest.test(v)) &&
      signature instanceof Uint8Array && signature.byteLength === 64 &&
      sessionPublicKey instanceof Uint8Array && sessionPublicKey.byteLength === 1216);
    const exchange = Object.freeze({ id, scope, bundle, recipient, session });
    const proof = Uint8Array.from(signature);
    const publicRecipient = Uint8Array.from(sessionPublicKey);
    const resolved = await authority.inspectExchange(nodeSessionHandle, exchange);
    assert(resolved?.nodeActive === true && resolved.ownerSessionActive === true &&
      resolved.ownerMFA === true && resolved.status === "approved" &&
      Number.isSafeInteger(resolved.epoch) && resolved.epoch > 0 &&
      typeof resolved.witness === "string" && resolved.witness.length > 0 &&
      resolved.witness.length <= 1024 && typeof resolved.workspace === "string" &&
      identifier.test(resolved.workspace) && typeof resolved.node === "string" &&
      identifier.test(resolved.node) && Object.entries(exchange).every(([k, v]) => resolved.exchange?.[k] === v));

    const { witness, epoch, workspace, node, enrolledJWK, fingerprint } = resolved;
    assert(managementFingerprintToKMS(fingerprint) === recipient);
    const identity = { role: "node", workspace, subject: node, recipient };
    return consumeWithSessionProof({
      consume: async () => {
        // A single authoritative operation MUST atomically recheck the
        // enrolled epoch, node/owner sessions and exact approved exchange
        // identified by witness, and consume it. Never approximate it with
        // an active-only lookup followed by an independent state write.
        const approval = await authority.consumeIfCurrent(nodeSessionHandle, {
          exchange, witness, epoch, workspace, node, fingerprint,
        });
        assert(approval?.id === id && approval.status === "consumed");
        return approval;
      },
    }, identity, { ...exchange, signature: proof, sessionPublicKey: publicRecipient }, enrolledJWK);
  };
}
