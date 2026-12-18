import { WorkerEntrypoint } from "cloudflare:workers";
import { MAX_SYNC_INTENT_BYTES, SYNC_PROOF_PATH } from "./device-proof.mjs";

export class RegistrySyncIdentity extends WorkerEntrypoint {
  async #registry(workspace, nodeId, token, sequence, live, proof = null, intent = null, signed = false) {
    if (this.env.ENROLLED_SYNC_STAGING !== "true" || workspace !== this.env.WORKSPACE_ID ||
        typeof nodeId !== "string" || !this.env.REGISTRY) return null;
    if (!live && (typeof token !== "string" || !Number.isSafeInteger(sequence) || sequence <= 0)) return null;
    if (signed && !live && (typeof proof !== "string" || proof.length !== 86 ||
        typeof intent !== "string" || intent.length > MAX_SYNC_INTENT_BYTES ||
        new TextEncoder().encode(intent).byteLength > MAX_SYNC_INTENT_BYTES)) return null;
    const headers = {"x-wick-workspace":workspace,"x-wick-node":nodeId};
    if (!live) {
      headers.authorization = "Bearer " + token;
      headers["x-wick-sequence"] = String(sequence);
    }
    if (signed && !live) {
      headers["content-type"] = "application/json";
      headers["x-wick-device-proof"] = proof;
    }
    const path = (signed ? SYNC_PROOF_PATH : "/__wick-private/enrolled-sync") + (live ? "/live" : "");
    const stub = this.env.REGISTRY.get(this.env.REGISTRY.idFromName(workspace));
    const response = await stub.fetch(new Request("https://internal.invalid" + path,{method:"POST",headers,body:signed && !live ? intent : undefined}));
    return response.ok ? response.json() : null;
  }
  async authenticate(workspace,nodeId,token,sequence) {
    return this.#registry(workspace,nodeId,token,sequence,false);
  }
  async authenticateIntent(workspace,nodeId,token,sequence,proof,intent) {
    return this.#registry(workspace,nodeId,token,sequence,false,proof,intent,true);
  }
  // Metadata-only liveness; must never act as authentication.
  async isProofRegisteredAndNotRevoked(workspace,nodeId) {
    return !!await this.#registry(workspace,nodeId,null,null,true,null,null,true);
  }
  // Metadata-only liveness; not authentication or an authorization decision.
  async isRegisteredAndNotRevoked(workspace,nodeId) {
    return !!await this.#registry(workspace,nodeId,null,null,true);
  }
}

export { Registry, default } from "./index.mjs";
