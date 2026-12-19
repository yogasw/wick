// SQLite authority for private, short-lived ciphertext operation grants.
import { MAX_CIPHERTEXT_BYTES } from "./ciphertext-store.mjs";

export const MAX_GRANT_TTL_MS = 120_000;
const ACTIVE_LIMIT = 4096;
const ID = /^[A-Za-z0-9._-]{1,128}$/;
const DIGEST = /^[a-f0-9]{64}$/;
// The final base64url character of exactly 32 bytes has two zero padding bits.
const REF = /^[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]$/;
const FIELDS = [
  "action", "workspace", "dataset", "source_node", "actor_node",
  "generation", "key_version", "digest",
];

export class AuthorityError extends Error {
  constructor(code) {
    super(code);
    this.name = "AuthorityError";
    this.code = code;
  }
}

function validID(value) {
  return typeof value === "string" && ID.test(value) && value !== "." && value !== "..";
}

function validDigest(value) {
  return typeof value === "string" && DIGEST.test(value);
}

function validSize(size) {
  return Number.isSafeInteger(size) && size > 17 && size <= MAX_CIPHERTEXT_BYTES;
}

function exactKeys(value, fields) {
  return value !== null && typeof value === "object" && !Array.isArray(value) &&
    Object.keys(value).length === fields.length && fields.every((key) => Object.hasOwn(value, key));
}

function intentFields(action) {
  return action === "put" ? [...FIELDS, "byteLength"] : FIELDS;
}

function validateIntent(value) {
  const action = value?.action;
  const fields = intentFields(action);
  if (!exactKeys(value, fields) ||
      !["put", "get"].includes(action) ||
      ![value.workspace, value.dataset, value.source_node, value.actor_node].every(validID) ||
      !Number.isSafeInteger(value.generation) || value.generation < 1 ||
      !Number.isInteger(value.key_version) || value.key_version < 1 || value.key_version > 0xffffffff ||
      !validDigest(value.digest) ||
      (action === "put" && (value.actor_node !== value.source_node || !validSize(value.byteLength)))) {
    throw new AuthorityError("invalid_grant_intent");
  }
  return Object.fromEntries(fields.map((key) => [key, value[key]]));
}

function validateDecision(decision, now) {
  const fields = intentFields(decision?.action);
  if (!exactKeys(decision, [...fields, "expires_at"]) ||
      !Number.isSafeInteger(decision.expires_at) || decision.expires_at <= now ||
      decision.expires_at - now > MAX_GRANT_TTL_MS) {
    throw new AuthorityError("invalid_grant_decision");
  }
  const { expires_at, ...intent } = decision;
  return { ...validateIntent(intent), expires_at };
}

function assertPolicyReference(reference) {
  // A reference to trusted coordinator state, not an Access JWT, browser
  // credential or a node bearer. Never store it in the authority registry.
  if (typeof reference !== "string" || !REF.test(reference)) {
    throw new AuthorityError("invalid_policy_reference");
  }
}

function randomReference() {
  const bytes = crypto.getRandomValues(new Uint8Array(32));
  return btoa(String.fromCharCode(...bytes)).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

async function hashReference(raw) {
  const hash = await crypto.subtle.digest("SHA-256",
    new TextEncoder().encode("wick-snapshot-grant:v1\0" + raw));
  return Array.from(new Uint8Array(hash), (byte) => byte.toString(16).padStart(2, "0")).join("");
}

export function createGrantIssuer({ authorizeIssue, issueTrusted, now = Date.now }) {
  if (typeof authorizeIssue !== "function" || typeof issueTrusted !== "function") {
    throw new AuthorityError("authority_unconfigured");
  }
  return Object.freeze({
    async issueSnapshot(input, policyReference) {
      const intent = Object.freeze(validateIntent(input));
      assertPolicyReference(policyReference);
      const policyDecision = await authorizeIssue(intent, policyReference);
      if (policyDecision == null) throw new AuthorityError("not_authorized");
      const decision = validateDecision(policyDecision, now());
      // Even trusted policy must decide the exact intent, not silently
      // substitute a different object or widen its operation.
      if (intentFields(intent.action).some((key) => intent[key] !== decision[key])) {
        throw new AuthorityError("grant_decision_mismatch");
      }
      return issueTrusted(decision);
    },
  });
}

function first(sql, query, ...args) {
  return sql.exec(query, ...args).toArray()[0];
}

function isBlocked(sql, workspace, actor, dataset) {
  return Boolean(first(sql, "SELECT 1 FROM snapshot_grant_revoked_nodes WHERE workspace=? AND node=?",
    workspace, actor) ||
    first(sql, "SELECT 1 FROM snapshot_grant_retired_datasets WHERE workspace=? AND dataset=?",
      workspace, dataset));
}

function createSchema(sql) {
  sql.exec("CREATE TABLE IF NOT EXISTS snapshot_grants (" +
    "ref_hash TEXT PRIMARY KEY, action TEXT NOT NULL, workspace TEXT NOT NULL, dataset TEXT NOT NULL, " +
    "source_node TEXT NOT NULL, actor_node TEXT NOT NULL, generation INTEGER NOT NULL, " +
    "key_version INTEGER NOT NULL, digest TEXT NOT NULL, byte_length INTEGER, expires_at INTEGER NOT NULL) WITHOUT ROWID");
  sql.exec("CREATE INDEX IF NOT EXISTS snapshot_grants_expiry ON snapshot_grants(expires_at)");
  sql.exec("CREATE INDEX IF NOT EXISTS snapshot_grants_actor ON snapshot_grants(workspace,actor_node)");
  sql.exec("CREATE INDEX IF NOT EXISTS snapshot_grants_dataset ON snapshot_grants(workspace,dataset)");
  sql.exec("CREATE TABLE IF NOT EXISTS snapshot_grant_revoked_nodes (workspace TEXT NOT NULL, " +
    "node TEXT NOT NULL, PRIMARY KEY(workspace,node)) WITHOUT ROWID");
  sql.exec("CREATE TABLE IF NOT EXISTS snapshot_grant_retired_datasets (workspace TEXT NOT NULL, " +
    "dataset TEXT NOT NULL, PRIMARY KEY(workspace,dataset)) WITHOUT ROWID");
}

export function createGrantRegistry(storage, { now = Date.now } = {}) {
  const sql = storage.sql;
  createSchema(sql);

  async function issueTrusted(decision) {
    // Clone and check before the async crypto boundary. Recheck expiration
    // and fences inside the commit, after the digest is available.
    const value = validateDecision(decision, now());
    const grantReference = randomReference();
    const hash = await hashReference(grantReference);
    return storage.transactionSync(() => {
      const current = now();
      validateDecision(value, current);
      if (isBlocked(sql, value.workspace, value.actor_node, value.dataset)) {
        throw new AuthorityError("not_authorized");
      }
      sql.exec("DELETE FROM snapshot_grants WHERE expires_at <= ?", current);
      const count = first(sql, "SELECT count(*) AS count FROM snapshot_grants").count;
      if (count >= ACTIVE_LIMIT) throw new AuthorityError("grant_capacity");
      sql.exec("INSERT INTO snapshot_grants (ref_hash,action,workspace,dataset,source_node,actor_node," +
        "generation,key_version,digest,byte_length,expires_at) VALUES (?,?,?,?,?,?,?,?,?,?,?)",
      hash, value.action, value.workspace, value.dataset, value.source_node, value.actor_node,
      value.generation, value.key_version, value.digest, value.byteLength ?? null, value.expires_at);
      return { grantReference, expiresAt: value.expires_at };
    });
  }

  async function authorizeSnapshot(request) {
    const action = request?.action;
    const fields = action === "put"
      ? ["action", "grantReference", "digest", "byteLength"] : ["action", "grantReference", "digest"];
    if (!exactKeys(request, fields) || !["put", "get"].includes(action) ||
        typeof request.grantReference !== "string" || !REF.test(request.grantReference) ||
        !validDigest(request.digest) || (action === "put" && !validSize(request.byteLength))) {
      return null;
    }
    const { digest, byteLength } = request;
    const hash = await hashReference(request.grantReference);
    return storage.transactionSync(() => {
      const row = first(sql, "SELECT * FROM snapshot_grants WHERE ref_hash=? AND expires_at>?", hash, now());
      if (!row || row.action !== action || row.digest !== digest ||
          (action === "put" && row.byte_length !== byteLength) ||
          isBlocked(sql, row.workspace, row.actor_node, row.dataset)) return null;
      return {
        workspace: row.workspace, dataset: row.dataset, source_node: row.source_node,
        generation: row.generation,
        key_version: row.key_version,
      };
    });
  }

  async function revokeGrant(reference) {
    if (typeof reference !== "string" || !REF.test(reference)) throw new AuthorityError("invalid_grant_reference");
    const hash = await hashReference(reference);
    storage.transactionSync(() => sql.exec("DELETE FROM snapshot_grants WHERE ref_hash=?", hash));
  }

  function revokeNode(workspace, node) {
    if (![workspace, node].every(validID)) throw new AuthorityError("invalid_revocation_scope");
    storage.transactionSync(() => {
      sql.exec("INSERT OR IGNORE INTO snapshot_grant_revoked_nodes (workspace,node) VALUES (?,?)", workspace, node);
      sql.exec("DELETE FROM snapshot_grants WHERE workspace=? AND actor_node=?", workspace, node);
    });
  }

  function retireDataset(workspace, dataset) {
    if (![workspace, dataset].every(validID)) throw new AuthorityError("invalid_revocation_scope");
    storage.transactionSync(() => {
      sql.exec("INSERT OR IGNORE INTO snapshot_grant_retired_datasets (workspace,dataset) VALUES (?,?)", workspace, dataset);
      sql.exec("DELETE FROM snapshot_grants WHERE workspace=? AND dataset=?", workspace, dataset);
    });
  }

  return Object.freeze({ issueTrusted, authorizeSnapshot, revokeGrant, revokeNode, retireDataset });
}
