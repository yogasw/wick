// Read-only, bounded R2 usage observation for a dedicated deployment bucket.
// No object key, body, account credential, or arbitrary caller-supplied prefix
// crosses this boundary. Listing is an observation, not a billing statement.
const BUCKET_NAME = /^[a-z0-9][a-z0-9-]{1,62}[a-z0-9]$/;
const PAGE_LIMIT = 1000;
const MAX_PAGES = 5;
const CACHE_MS = 60_000;

export interface StorageUsage {
  bucketName: string;
  bytes: number;
  objects: number;
  complete: boolean;
  checkedAt: number;
}

interface BucketList {
  list(options: {limit: number, cursor?: string, include: []}): Promise<{
    objects: Array<{size: number}>;
    truncated: boolean;
    cursor?: string;
  }>;
}

type Cache = {name: string, until: number, promise: Promise<StorageUsage>};
const caches = new WeakMap<object, Cache>();

function validCount(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0;
}

export function validStorageUsage(value: unknown, now: number): value is StorageUsage {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return false;
  const x = value as StorageUsage;
  return Object.keys(x).length === 5 && typeof x.bucketName === 'string' && BUCKET_NAME.test(x.bucketName) &&
    validCount(x.bytes) && validCount(x.objects) && x.objects <= PAGE_LIMIT * MAX_PAGES &&
    typeof x.complete === 'boolean' && validCount(x.checkedAt) && x.checkedAt <= now + 5_000 &&
    x.checkedAt >= now - 120_000;
}

export async function observeStorage(bucket: BucketList, bucketName: string, now = Date.now): Promise<StorageUsage> {
  if (!bucket || typeof bucket.list !== 'function' || !BUCKET_NAME.test(bucketName)) {
    throw new Error('storage_metadata_unconfigured');
  }
  let bytes = 0;
  let objects = 0;
  let cursor: string | undefined;
  const seen = new Set<string>();
  for (let pageIndex = 0; pageIndex < MAX_PAGES; pageIndex++) {
    const page = await bucket.list({limit: PAGE_LIMIT, include: [], ...(cursor && {cursor})});
    if (!page || !Array.isArray(page.objects) || page.objects.length > PAGE_LIMIT ||
        typeof page.truncated !== 'boolean') throw new Error('storage_metadata_invalid');
    for (const obj of page.objects) {
      if (!obj || !validCount(obj.size) || !Number.isSafeInteger(bytes + obj.size)) {
        throw new Error('storage_metadata_invalid');
      }
      bytes += obj.size;
      objects++;
    }
    if (!page.truncated) return {bucketName, bytes, objects, complete: true, checkedAt: now()};
    if (typeof page.cursor !== 'string' || !page.cursor || seen.has(page.cursor)) {
      throw new Error('storage_metadata_invalid');
    }
    cursor = page.cursor;
    seen.add(cursor);
  }
  // Report a lower bound rather than showing a partial scan as the full size.
  return {bucketName, bytes, objects, complete: false, checkedAt: now()};
}

export function cachedStorageUsage(bucket: BucketList, bucketName: string, now = Date.now): Promise<StorageUsage> {
  if (!bucket || typeof bucket !== 'object') return Promise.reject(new Error('storage_metadata_unconfigured'));
  const cached = caches.get(bucket);
  if (cached?.name === bucketName && cached.until > now()) return cached.promise;
  const promise = observeStorage(bucket, bucketName, now);
  const entry = {name: bucketName, until: now() + CACHE_MS, promise};
  caches.set(bucket, entry);
  // A provider failure is never treated as an empty bucket or stale success.
  void promise.catch(() => { if (caches.get(bucket) === entry) caches.delete(bucket); });
  return promise;
}
