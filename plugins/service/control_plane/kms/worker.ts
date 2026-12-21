import { DurableObject, WorkerEntrypoint } from "cloudflare:workers";
import { Approvals, ApprovalError } from "./approvals.ts";
import type { Actor, ApprovalInput, ApprovalOperation, Role } from "./approvals.ts";

export interface KmsEnv {
  APPROVAL_STATE: DurableObjectNamespace<ApprovalState>;
}

export type ApprovalResponse = { result: unknown } | { error: string };

const ownerOperations = new Set<string>(["register", "revoke", "inspect", "decide"]);
// Consumption stays fail-closed until a private entrypoint can independently
// resolve the enrolled signer and call consumeWithSessionProof. Neither the
// gateway nor a direct Durable Object call may take the unproved path.
const nodeOperations = new Set<string>(["request"]);
const workspaceID = /^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$/u;

type ActorClaim = Omit<Actor, "role">;

// Bind the owner and node entrypoints to different trust boundaries. In
// particular, the node gateway must not be able to invoke OwnerApprovalRPC.
async function forward(env: KmsEnv, operation: string, actor: ActorClaim | undefined, input: unknown,
  role: Role): Promise<ApprovalResponse> {
  const allowed = role === "owner" ? ownerOperations : nodeOperations;
  if (!allowed.has(operation) || typeof actor?.workspace !== "string" ||
      !workspaceID.test(actor.workspace)) return { error: "invalid_request" };
  const stub = env.APPROVAL_STATE.get(env.APPROVAL_STATE.idFromName(actor.workspace));
  return stub.apply(operation, { ...actor, role }, input) as Promise<ApprovalResponse>;
}

export class OwnerApprovalRPC extends WorkerEntrypoint<KmsEnv> {
  async apply(operation: string, actor: ActorClaim, input: unknown): Promise<ApprovalResponse> {
    return forward(this.env, operation, actor, input, "owner");
  }
}

export class NodeApprovalRPC extends WorkerEntrypoint<KmsEnv> {
  async apply(operation: string, actor: ActorClaim, input: unknown): Promise<ApprovalResponse> {
    return forward(this.env, operation, actor, input, "node");
  }
}

// Give management only permanent node revocation, not the owner's approval
// and registration powers.
export class ManagementNodeRevoker extends WorkerEntrypoint<KmsEnv> {
  async apply(operation: string, actor: ActorClaim, input: unknown): Promise<ApprovalResponse> {
    const request = input as { node?: unknown; permanent?: unknown } | null | undefined;
    if (operation !== "revoke" || request?.permanent !== true) return { error: "invalid_request" };
    const response = await forward(this.env, "revoke", actor, { node: request.node, permanent: true }, "owner");
    return "result" in response && response.result
      ? { result: { ...(response.result as object), workspace: actor.workspace } }
      : response;
  }
}

export class ApprovalState extends DurableObject<KmsEnv> {
  async apply(operation: string, actor: Actor, input: unknown): Promise<ApprovalResponse> {
    const allowed = actor?.role === "owner" ? ownerOperations : nodeOperations;
    if (!allowed.has(operation) || !input || typeof input !== "object" ||
        this.ctx.id.name !== actor?.workspace) return { error: "invalid_request" };
    const state = new Approvals(this.ctx.id.name, this.ctx.storage);
    try {
      return { result: await state[operation as ApprovalOperation](actor, input as ApprovalInput) };
    } catch (error) {
      if (error instanceof ApprovalError) return { error: error.code };
      throw error;
    }
  }
}

// No public approval or key endpoint. Capability discovery explicitly says
// the live encryption bridges aren't available in this foundation.
export default {
  async fetch(request: Request): Promise<Response> {
    const url = new URL(request.url);
    if (request.method !== "GET" || url.pathname !== "/v1/capabilities") {
      return new Response(null, { status: 404 });
    }
    return Response.json({
      version: 1,
      approval_state: true,
      remote_unlock: false,
      hybrid_hpke: false,
    }, { headers: { "Cache-Control": "no-store" } });
  },
} satisfies ExportedHandler<KmsEnv>;
