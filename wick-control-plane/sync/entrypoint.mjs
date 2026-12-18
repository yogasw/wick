import { WorkerEntrypoint } from "cloudflare:workers";
import { createCiphertextStore, StorageError } from "./ciphertext-store.mjs";

// Bind this named entrypoint as a private service only. There is intentionally
// no fetch handler or public default export.
export class CiphertextService extends WorkerEntrypoint {
  async put(grantReference, digest, ciphertext) {
    return this.#store().put(grantReference, digest, ciphertext);
  }

  async verifyStoredPut(ref, digest, size) {
    return this.#store().verifyStoredPut(ref, digest, size);
  }

  async get(grantReference, digest) {
    return this.#store().get(grantReference, digest);
  }

  #store() {
    if (typeof this.env.SYNC_AUTHORITY?.authorizeSnapshot !== "function") {
      throw new StorageError("storage_unconfigured");
    }
    return createCiphertextStore({
      bucket: this.env.SNAPSHOT_BUCKET,
      authorize: (request) => this.env.SYNC_AUTHORITY.authorizeSnapshot(request),
    });
  }
}
