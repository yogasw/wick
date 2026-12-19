// Synthetic fixture only. Not imported by any deployed entrypoint.
import { consumeWithSessionProof, managementFingerprintToKMS } from "./session-proof.mjs";

function allowed(ok) {
  if (!ok) throw new Error("fixture_authority_denied");
}

export function createFixtureBridge(state, authority) {
  // Keys are approval IDs in one workspace's isolated fixture.
  const decisions = new Map();

  function owner(handle) {
    const session = authority.owner(handle);
    allowed(session?.active && session.mfa && session.role === "owner");
    return { role: "owner", workspace: session.workspace, subject: session.subject };
  }

  function node(handle) {
    const session = authority.node(handle);
    allowed(session?.active && session.role === "node");
    const enrolled = authority.enrolled(session.workspace, session.subject);
    allowed(enrolled?.active && enrolled.generation === session.generation);
    return {
      identity: { role: "node", workspace: session.workspace, subject: session.subject,
        recipient: managementFingerprintToKMS(enrolled.fingerprint) },
      jwk: enrolled.publicJWK,
      generation: enrolled.generation,
    };
  }

  return {
    async approve(handle, exact) {
      const actor = owner(handle);
      const result = await state.decide(actor, {
        id: exact.id, node: exact.node, scope: exact.scope, recipient: exact.recipient,
        bundle: exact.bundle, session: exact.session, decision: "approved",
      });
      decisions.set(result.id, { ownerHandle: handle, actor });
    },

    async consume(handle, input) {
      const { identity, jwk, generation } = node(handle);
      const decision = decisions.get(input.id);
      allowed(decision);
      return consumeWithSessionProof({
        consume: async (actor, binding) => {
          // Recheck both identities after signature verification. Real
          // cross-service revocation needs stronger integration than this
          // fixture's synchronous in-memory authority.
          const currentOwner = owner(decision.ownerHandle);
          allowed(currentOwner.workspace === actor.workspace &&
            currentOwner.subject === decision.actor.subject);
          const currentNode = node(handle);
          allowed(currentNode.generation === generation &&
            currentNode.identity.workspace === actor.workspace &&
            currentNode.identity.subject === actor.subject &&
            currentNode.identity.recipient === actor.recipient);
          return state.consume(actor, binding);
        },
      }, identity, input, jwk);
    },
  };
}
