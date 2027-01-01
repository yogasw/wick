import { createManifestIndex } from "./manifest-index.mjs";

export function scopedPublication(scope) {
  const { workspace, dataset, source_node, generation, key_version, digest, byteLength } = scope;
  return { workspace, dataset, source_node, generation, key_version, digest, byteLength };
}

// The coordinator is the only holder of the private manifest DO binding.
// The key version in the PUT intent must match the verified authority receipt.
export function createStagingManifestIndex(storage, env) {
  return createManifestIndex(storage, async (scope, grantReference) => {
    if (env.SYNC_STAGING_ENABLED !== "true" || scope?.workspace !== env.WORKSPACE_ID ||
        typeof env.CIPHERTEXT?.verifyStoredPut !== "function") return null;
    const receipt = await env.CIPHERTEXT.verifyStoredPut(grantReference, scope.digest, scope.byteLength);
    if (!receipt || receipt.digest !== scope.digest || receipt.size !== scope.byteLength ||
        ["workspace", "dataset", "source_node", "generation", "key_version"]
          .some((field) => scope[field] !== receipt.scope?.[field])) return null;
    // Receipt was re-read through the private storage boundary, never
    // supplied by the RPC caller. Expiry/revocation still races this local CAS
    // across services. This head is a staging index, not a restore approval.
    return { ...scope, expected_generation: scope.generation - 1 };
  });
}
