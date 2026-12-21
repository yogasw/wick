// Synthetic fixture only. Not imported by any deployed entrypoint.
import { consumeWithSessionProof, managementFingerprintToKMS } from "./session-proof.ts";
import type { SessionProofInput } from "./session-proof.ts";
import type { Actor, Approvals, ApprovalInput, Scope } from "./approvals.ts";

interface Session {
  active: boolean;
  role: string;
  workspace: string;
  subject: string;
  mfa?: boolean;
  generation?: number;
}

interface Enrolled {
  active: boolean;
  generation: number;
  fingerprint: string;
  publicJWK: unknown;
}

export interface FixtureAuthority {
  owner(handle: string): Session | undefined;
  node(handle: string): Session | undefined;
  enrolled(workspace: string, subject: string): Enrolled | undefined;
}

export interface ExactApproval {
  id: string;
  node: string;
  scope: Scope;
  recipient: string;
  bundle: string;
  session: string;
}

function allowed(ok: unknown): asserts ok {
  if (!ok) throw new Error("fixture_authority_denied");
}

export function createFixtureBridge(state: Approvals, authority: FixtureAuthority) {
  // Keys are approval IDs in one workspace's isolated fixture.
  const decisions = new Map<string, { ownerHandle: string; actor: Actor }>();

  function owner(handle: string): Actor {
    const session = authority.owner(handle);
    allowed(session?.active && session.mfa && session.role === "owner");
    return { role: "owner", workspace: session.workspace, subject: session.subject };
  }

  function node(handle: string) {
    const session = authority.node(handle);
    allowed(session?.active && session.role === "node");
    const enrolled = authority.enrolled(session.workspace, session.subject);
    allowed(enrolled?.active && enrolled.generation === session.generation);
    const identity: Actor = { role: "node", workspace: session.workspace, subject: session.subject,
      recipient: managementFingerprintToKMS(enrolled.fingerprint) };
    return { identity, jwk: enrolled.publicJWK, generation: enrolled.generation };
  }

  return {
    async approve(handle: string, exact: ExactApproval): Promise<void> {
      const actor = owner(handle);
      const result = await state.decide(actor, {
        id: exact.id, node: exact.node, scope: exact.scope, recipient: exact.recipient,
        bundle: exact.bundle, session: exact.session, decision: "approved",
      });
      decisions.set(result.id, { ownerHandle: handle, actor });
    },

    async consume(handle: string, input: SessionProofInput) {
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
          return state.consume(actor, binding as unknown as ApprovalInput);
        },
      }, identity, input, jwk);
    },
  };
}
