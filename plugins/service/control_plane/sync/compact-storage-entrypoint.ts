// Upgrade the existing private ciphertext storage worker. Preserve the
// physical staging/promote RPC and add the independently graph-pinned
// logical immutable R2 adapter. No keys, policy manager or public fetch.
export {PrivateChunkStorage,PrivateKeyEnvelopeStorage} from './chunk-storage-entrypoint.ts';
export {PrivateLogicalStorage} from './logical-storage-entrypoint.ts';
// Both read-only inspection and authenticated immutable read keep distinct
// named capability bindings. This replaces the separate reader/metadata
// Workers once the production reads are verified and rollback is retained.
export {PrivateChunkReader} from './chunk-reader-entrypoint.ts';
export {StorageMetadata} from './storage-metadata-entrypoint.ts';

export {PrivatePhysicalDeltaStorage} from "./physical-delta-storage-entrypoint.ts";
