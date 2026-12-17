import { DurableObject, WorkerEntrypoint } from "cloudflare:workers";
import { Approvals, ApprovalError } from "./approvals.mjs";

const operations = new Set(["register", "revoke", "request", "inspect", "decide", "consume"]);
const workspaceID = /^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$/u;

// Bind this named entrypoint only to the private, authenticated gateway.
// The caller is trusted to construct actor from verified identity and role,
// never from user-supplied JSON or unverified headers.
export class ApprovalRPC extends WorkerEntrypoint {
  async apply(operation, actor, input) {
    if (!operations.has(operation) || typeof actor?.workspace !== "string" ||
        !workspaceID.test(actor.workspace)) return { error: "invalid_request" };
    const stub = this.env.APPROVAL_STATE.get(this.env.APPROVAL_STATE.idFromName(actor.workspace));
    return stub.apply(operation, actor, input);
  }
}

export class ApprovalState extends DurableObject {
  async apply(operation, actor, input) {
    if (!operations.has(operation) || !input || typeof input !== "object" ||
        this.ctx.id.name !== actor?.workspace) return { error: "invalid_request" };
    const state = new Approvals(this.ctx.id.name, this.ctx.storage);
    try {
      return { result: await state[operation](actor, input) };
    } catch (error) {
      if (error instanceof ApprovalError) return { error: error.code };
      throw error;
    }
  }
}

// No public approval or key endpoint. Capability discovery explicitly says
// the live encryption bridges aren't available in this foundation.
export default {
  async fetch(request) {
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
};
