// Internal ciphertext storage. This module does not authenticate a caller,
// decrypt an envelope, publish a manifest or decide which revision is current.

export const MAX_CIPHERTEXT_BYTES = 33 * 1024 * 1024;
const MAGIC = new TextEncoder().encode("wick-snapshot-v1\0");
const ID = /^[A-Za-z0-9._-]{1,128}$/;
const DIGEST = /^[a-f0-9]{64}$/;
const GRANT_REF = /^[A-Za-z0-9_-]{32,256}$/;
const HEX = "0123456789abcdef";

/**
 * @typedef {Readonly<{
 *   workspace: string,
 *   dataset: string,
 *   source_node: string,
 *   generation: number,
 *   key_version: number,
 * }>} AuthorizedScope
 *
 * @typedef {Readonly<{
 *   action: "put" | "get",
 *   grantReference: string,
 *   digest: string,
 *   byteLength?: number,
 * }>} AuthorizationRequest
 */

export class StorageError extends Error {
  constructor(code) {
    super(code);
    this.name = "StorageError";
    this.code = code;
  }
}

/**
 * @param {{
 *   bucket: Pick<R2Bucket, "get" | "put">,
 *   authorize: (request: AuthorizationRequest) => Promise<AuthorizedScope | null>,
 * }} deps
 */
export function createCiphertextStore({ bucket, authorize }) {
  if (!bucket || typeof authorize !== "function") {
    throw new StorageError("storage_unconfigured");
  }

  return Object.freeze({
    async put(grantReference, digest, ciphertext) {
      validateRequest(grantReference, digest);
      if (!(ciphertext instanceof ArrayBuffer)) {
        throw new StorageError("invalid_ciphertext");
      }
      validateSize(ciphertext.byteLength);
      const bytes = new Uint8Array(ciphertext.slice(0));
      validateMagic(bytes);
      const options = { action: "put", grantReference, digest, byteLength: bytes.byteLength };
      const key = await authorizeKey(authorize, options);
      await verifyDigest(bytes, digest);

      // R2 evaluates If-None-Match and the write atomically. Never use a head
      // followed by unconditional put: two valid callers can race.
      const written = await bucket.put(key, bytes, {
        onlyIf: new Headers({ "If-None-Match": "*" }),
        sha256: digest,
        httpMetadata: { contentType: "application/octet-stream" },
        customMetadata: { format: "wick-snapshot-v1" },
      });
      if (written) {
        verifyRecord(written, digest, bytes.byteLength);
        return { digest, size: written.size, created: true };
      }

      // Check the actual stored bytes, not just the existence of the key.
      // A missing or inconsistent record is a storage error, not permission
      // to repair it by overwriting immutable data.
      const existing = await readVerified(bucket, key, digest);
      if (!existing || existing.byteLength !== bytes.byteLength ||
          existing.some((value, i) => value !== bytes[i])) {
        throw new StorageError("storage_conflict");
      }
      return { digest, size: existing.byteLength, created: false };
    },

    async verifyStoredPut(grantReference, digest, byteLength) {
      validateRequest(grantReference, digest);
      validateSize(byteLength);
      const request = Object.freeze({ action: "put", grantReference, digest, byteLength });
      const scope = await authorize(request);
      const key = await authorizeKey(() => scope, request);
      const existing = await readVerified(bucket, key, digest);
      if (!existing || existing.byteLength !== byteLength) return null;
      const latest = await authorize(request);
      if (!latest || !Number.isInteger(scope.key_version) || scope.key_version < 1 || scope.key_version > 0xffffffff || ["workspace", "dataset", "source_node", "generation", "key_version"]
        .some((field) => scope[field] !== latest[field])) return null;
      return { scope, digest, size: byteLength };
    },

    async get(grantReference, digest) {
      validateRequest(grantReference, digest);
      const key = await authorizeKey(authorize, { action: "get", grantReference, digest });
      const existing = await readVerified(bucket, key, digest);
      return existing?.buffer ?? null;
    },
  });
}

function validateRequest(grantReference, digest) {
  if (typeof grantReference !== "string" || !GRANT_REF.test(grantReference) ||
      typeof digest !== "string" || !DIGEST.test(digest)) {
    throw new StorageError("invalid_request");
  }
}

function validateSize(size) {
  if (!Number.isSafeInteger(size) || size <= MAGIC.byteLength || size > MAX_CIPHERTEXT_BYTES) {
    throw new StorageError("invalid_size");
  }
}

function validateMagic(bytes) {
  if (MAGIC.some((value, i) => value !== bytes[i])) {
    throw new StorageError("invalid_ciphertext");
  }
}

async function authorizeKey(authorize, request) {
  const scope = await authorize(Object.freeze(request));
  if (!scope) {
    throw new StorageError("not_authorized");
  }
  const { workspace, dataset, source_node: source, generation } = scope;
  if (![workspace, dataset, source].every(validID) ||
      !Number.isSafeInteger(generation) || generation <= 0) {
    throw new StorageError("invalid_authorization_scope");
  }
  return ["wick-snapshots", "v1", workspace, dataset, source, String(generation), request.digest].join("/");
}

function validID(value) {
  return typeof value === "string" && ID.test(value) && value !== "." && value !== "..";
}

async function verifyDigest(bytes, digest) {
  const calculated = new Uint8Array(await crypto.subtle.digest("SHA-256", bytes));
  if (hex(calculated) !== digest) {
    throw new StorageError("integrity_mismatch");
  }
}

function hex(bytes) {
  let out = "";
  for (const b of bytes) {
    out += HEX[b >>> 4] + HEX[b & 15];
  }
  return out;
}

function verifyRecord(record, digest, size) {
  validateSize(record.size);
  if (record.size !== size || record.customMetadata?.format !== "wick-snapshot-v1" ||
      !(record.checksums?.sha256 instanceof ArrayBuffer) ||
      hex(new Uint8Array(record.checksums.sha256)) !== digest) {
    throw new StorageError("integrity_mismatch");
  }
}

async function readVerified(bucket, key, digest) {
  const record = await bucket.get(key);
  if (!record) {
    return null;
  }
  try {
    verifyRecord(record, digest, record.size);
    if (!record.body) {
      throw new StorageError("integrity_mismatch");
    }
  } catch (err) {
    await record.body?.cancel().catch(() => {});
    throw err;
  }
  const bytes = await readExactly(record.body, record.size);
  validateMagic(bytes);
  await verifyDigest(bytes, digest);
  return bytes;
}

async function readExactly(body, size) {
  const reader = body.getReader();
  const bytes = new Uint8Array(size);
  let offset = 0;
  let ended = false;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) {
        ended = true;
        break;
      }
      if (!(value instanceof Uint8Array) || value.byteLength > size - offset) {
        throw new StorageError("integrity_mismatch");
      }
      bytes.set(value, offset);
      offset += value.byteLength;
    }
    if (offset !== size) {
      throw new StorageError("integrity_mismatch");
    }
    return bytes;
  } finally {
    if (!ended) {
      await reader.cancel().catch(() => {});
    }
    reader.releaseLock();
  }
}
