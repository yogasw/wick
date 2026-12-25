// Private opt-in contract. There is deliberately no Worker binding or route.
import { consumeWithSessionProof, managementFingerprintToKMS } from "./session-proof.ts";
import type { ExchangeBinding } from "./session-proof.ts";
import type { Actor, Scope } from "./approvals.ts";

const identifier = /^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$/u;
const digest = /^[a-f0-9]{64}$/u;

export interface ResolvedExchange {
  nodeActive: boolean;
  ownerSessionActive: boolean;
  ownerMFA: boolean;
  authorizationKind?:"manual-passkey"|"trusted-device-policy";
  authorizationActive?:boolean;
  status: string;
  epoch: number;
  witness: string;
  workspace: string;
  node: string;
  enrolledJWK: unknown;
  fingerprint: string;
  exchange?: Partial<Record<keyof ExchangeBinding, unknown>>;
}

export interface ConsumeRequest {
  exchange: Readonly<ExchangeBinding>;
  witness: string;
  epoch: number;
  workspace: string;
  node: string;
  fingerprint: string;
}

export interface ProofAuthority {
  inspectExchange(handle: string, exchange: Readonly<ExchangeBinding>): Promise<ResolvedExchange | null | undefined>;
  consumeIfCurrent(handle: string, request: ConsumeRequest): Promise<{ id?: unknown; status?: unknown } | null | undefined>;
}

function assert(ok: unknown): asserts ok {
  if (!ok) throw new Error("proof_authority_denied");
}

const isScope = (value: unknown): value is Scope =>
  value === "core" || value === "secure_exchange" || value === "sync";

export function createProofAuthority(authority: ProofAuthority) {
  assert(typeof authority?.inspectExchange === "function" &&
    typeof authority?.consumeIfCurrent === "function");

  return async function consume(nodeSessionHandle: unknown, input: unknown) {
    // Only the exact exchange and a proof are accepted from the requester.
    // No actor, JWK, epoch, or owner evidence comes from that request.
    assert(typeof nodeSessionHandle === "string" && nodeSessionHandle.length > 0 &&
      nodeSessionHandle.length <= 1024 && input && typeof input === "object");
    const { id, scope, bundle, recipient, session, signature, sessionPublicKey } = input as Record<string, unknown>;
    assert(typeof id === "string" && identifier.test(id) && isScope(scope) &&
      typeof bundle === "string" && digest.test(bundle) &&
      typeof recipient === "string" && digest.test(recipient) &&
      typeof session === "string" && digest.test(session) &&
      signature instanceof Uint8Array && signature.byteLength === 64 &&
      sessionPublicKey instanceof Uint8Array && sessionPublicKey.byteLength === 1216);
    const exchange: Readonly<ExchangeBinding> = Object.freeze({ id, scope, bundle, recipient, session });
    const proof = Uint8Array.from(signature);
    const publicRecipient = Uint8Array.from(sessionPublicKey);
    const resolved = await authority.inspectExchange(nodeSessionHandle, exchange);
    assert(resolved?.nodeActive === true && (resolved.ownerSessionActive === true||((resolved.authorizationKind==="manual-passkey"||resolved.authorizationKind==="trusted-device-policy")&&resolved.authorizationActive===true)) &&
      resolved.ownerMFA === true && resolved.status === "approved" &&
      Number.isSafeInteger(resolved.epoch) && resolved.epoch > 0 &&
      typeof resolved.witness === "string" && resolved.witness.length > 0 &&
      resolved.witness.length <= 1024 && typeof resolved.workspace === "string" &&
      identifier.test(resolved.workspace) && typeof resolved.node === "string" &&
      identifier.test(resolved.node) &&
      Object.entries(exchange).every(([k, v]) => resolved.exchange?.[k as keyof ExchangeBinding] === v));

    const { witness, epoch, workspace, node, enrolledJWK, fingerprint } = resolved;
    assert(managementFingerprintToKMS(fingerprint) === recipient);
    const identity: Actor = { role: "node", workspace, subject: node, recipient };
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
