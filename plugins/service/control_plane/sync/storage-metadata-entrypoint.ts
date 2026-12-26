import { WorkerEntrypoint } from "cloudflare:workers";
import { cachedStorageUsage } from "./storage-metadata.ts";

interface MetadataEnv {
  METADATA_BUCKET: R2Bucket;
  // Deployment preflight verifies this label matches the actual binding.
  METADATA_BUCKET_NAME?: string;
  TEMPORARY_METADATA_BUCKET?: R2Bucket;
  TEMPORARY_METADATA_BUCKET_NAME?: string;
}

// A named, read-only metadata capability. The eventual reviewed storage
// worker can re-export this entrypoint. No ciphertext read/write API or
// default public handler is exposed.
export class StorageMetadata extends WorkerEntrypoint<MetadataEnv> {
  async usage() {
    return cachedStorageUsage(this.env.METADATA_BUCKET, this.env.METADATA_BUCKET_NAME ?? "");
  }
  async temporaryUsage() {
    const bucket = this.env.TEMPORARY_METADATA_BUCKET;
    const name = this.env.TEMPORARY_METADATA_BUCKET_NAME;
    if (!bucket && !name) return null;
    if (!bucket || !name || name === this.env.METADATA_BUCKET_NAME) throw new Error('storage_metadata_unconfigured');
    return cachedStorageUsage(bucket, name);
  }
}
