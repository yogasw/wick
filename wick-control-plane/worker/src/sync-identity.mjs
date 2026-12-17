import { WorkerEntrypoint } from "cloudflare:workers";

export class RegistrySyncIdentity extends WorkerEntrypoint {
  async #registry(workspace, nodeId, token, sequence, live) {
    if (this.env.ENROLLED_SYNC_STAGING !== "true" || workspace !== this.env.WORKSPACE_ID ||
        typeof nodeId !== "string" || !this.env.REGISTRY) return null;
    if (!live && (typeof token !== "string" || !Number.isSafeInteger(sequence) || sequence <= 0)) return null;
    const headers = {"x-wick-workspace":workspace,"x-wick-node":nodeId};
    if (!live) {
      headers.authorization = "Bearer " + token;
      headers["x-wick-sequence"] = String(sequence);
    }
    const path = "/__wick-private/enrolled-sync" + (live ? "/live" : "");
    const stub = this.env.REGISTRY.get(this.env.REGISTRY.idFromName(workspace));
    const response = await stub.fetch(new Request("https://internal.invalid" + path,{method:"POST",headers}));
    return response.ok ? response.json() : null;
  }
  async authenticate(workspace,nodeId,token,sequence) {
    return this.#registry(workspace,nodeId,token,sequence,false);
  }
  // Metadata-only liveness; not authentication or an authorization decision.
  async isRegisteredAndNotRevoked(workspace,nodeId) {
    return !!await this.#registry(workspace,nodeId,null,null,true);
  }
}

export { Registry, default } from "./index.mjs";
