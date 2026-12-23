import { createManifestIndex } from "./manifest-index.ts";
import type { ManifestIndex, ManifestStorage } from "./manifest-index.ts";
import type { CiphertextStore } from "./ciphertext-store.ts";

export interface StagingScope {
  workspace: string, dataset: string, source_node: string,
  generation: number, key_version: number, digest: string, byteLength: number,
}
export interface StagingManifestEnv {
  SYNC_STAGING_ENABLED?: string,
  WORKSPACE_ID?: string,
  CIPHERTEXT?: Pick<CiphertextStore, "verifyStoredPut">,
}

export function scopedPublication(scope: StagingScope): StagingScope {
  const { workspace, dataset, source_node, generation, key_version, digest, byteLength } = scope;
  return { workspace, dataset, source_node, generation, key_version, digest, byteLength };
}

// The coordinator is the only holder of the private manifest DO binding.
// The key version in the PUT intent must match the verified authority receipt.
export function createStagingManifestIndex(storage: ManifestStorage, env: StagingManifestEnv): ManifestIndex<StagingScope, string> {
  return createManifestIndex<StagingScope, string>(storage, async (scope, grantReference) => {
    if (env.SYNC_STAGING_ENABLED !== "true" || scope?.workspace !== env.WORKSPACE_ID ||
        typeof env.CIPHERTEXT?.verifyStoredPut !== "function") return null;
    const receipt = await env.CIPHERTEXT!.verifyStoredPut(grantReference, scope.digest, scope.byteLength);
    if (!receipt || receipt.digest !== scope.digest || receipt.size !== scope.byteLength ||
        (["workspace", "dataset", "source_node", "generation", "key_version"] as const)
          .some((field) => scope[field] !== receipt.scope?.[field])) return null;
    // Receipt was re-read through the private storage boundary, never
    // supplied by the RPC caller. Expiry/revocation still races this local CAS
    // across services. This head is a staging index, not a restore approval.
    return { ...scope, expected_generation: scope.generation - 1 };
  });
}
