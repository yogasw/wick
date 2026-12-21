import { WorkerEntrypoint } from "cloudflare:workers";
import { createCiphertextStore, StorageError } from "./ciphertext-store.ts";
import type { AuthorizationRequest, AuthorizedScope, CiphertextStore } from "./ciphertext-store.ts";

export interface CiphertextEnv {
  SNAPSHOT_BUCKET: R2Bucket,
  SYNC_AUTHORITY?: { authorizeSnapshot(request: AuthorizationRequest): Promise<AuthorizedScope | null> },
}

// Bind this named entrypoint as a private service only. There is intentionally
// no fetch handler or public default export.
export class CiphertextService extends WorkerEntrypoint<CiphertextEnv> {
  async put(grantReference: string, digest: string, ciphertext: ArrayBuffer) {
    return this.#store().put(grantReference, digest, ciphertext);
  }

  async verifyStoredPut(ref: string, digest: string, size: number) {
    return this.#store().verifyStoredPut(ref, digest, size);
  }

  async get(grantReference: string, digest: string) {
    return this.#store().get(grantReference, digest);
  }

  #store(): CiphertextStore {
    if (typeof this.env.SYNC_AUTHORITY?.authorizeSnapshot !== "function") {
      throw new StorageError("storage_unconfigured");
    }
    return createCiphertextStore({
      bucket: this.env.SNAPSHOT_BUCKET,
      authorize: (request) => this.env.SYNC_AUTHORITY!.authorizeSnapshot(request),
    });
  }
}
