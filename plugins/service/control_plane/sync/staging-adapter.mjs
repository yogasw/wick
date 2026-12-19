import { scopedPublication } from "./staging-manifest.mjs";
import { bytes, encode, verifyOwner } from "../worker/src/auth.mjs";
import { enrolledSyncAuthMode } from "../worker/src/device-proof.mjs";
import { MAX_CIPHERTEXT_BYTES } from "./ciphertext-store.mjs";

const ID = /^[A-Za-z0-9._-]{1,128}$/;
const DIGEST = /^[a-f0-9]{64}$/;
const REF = /^[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]$/;
const SLOT = 5000;
const enc = new TextEncoder();

function denied() {
  return new Error("snapshot operation not authorized");
}

function normalize(input) {
  if (!input || typeof input !== "object") throw denied();
  const { action, workspace, dataset, source_node, actor_node, generation, key_version, digest, byteLength } = input;
  const scope = { action, workspace, dataset, source_node, actor_node, generation, key_version, digest };
  if (action === "put") scope.byteLength = byteLength;
  if (!["put", "get"].includes(action) ||
      Object.keys(input).length !== Object.keys(scope).length ||
      Object.keys(scope).some((key) => !Object.hasOwn(input, key)) ||
      ![workspace, dataset, source_node, actor_node].every((id) => typeof id === "string" && ID.test(id) && id !== "." && id !== "..") ||
      !Number.isSafeInteger(generation) || generation <= 0 ||
      !Number.isSafeInteger(key_version) || key_version <= 0 || key_version > 0xffffffff ||
      typeof digest !== "string" || !DIGEST.test(digest) ||
      (action === "put" && (actor_node !== source_node || !Number.isSafeInteger(byteLength) ||
        byteLength <= 17 || byteLength > MAX_CIPHERTEXT_BYTES))) throw denied();
  return scope;
}

// Temporary staging policy: explicit immutable scope. This is not a substitute
// for enrolled node state or the eventual workspace/dataset policy registry.
function allow(env, input) {
  const scope = normalize(input);
  if (env.SYNC_STAGING_ENABLED !== "true" || scope.workspace !== env.WORKSPACE_ID) throw denied();
  const config = env.SYNC_STAGING_INTENTS;
  if (typeof config !== "string" || config.length > 16384) throw denied();
  const allowed = JSON.parse(config);
  if (!Array.isArray(allowed) || allowed.length > 64) throw denied();
  const canonical = JSON.stringify(scope);
  if (!allowed.map((value) => JSON.stringify(normalize(value))).includes(canonical)) throw denied();
  return scope;
}

async function macKey(env, usage) {
  const key = env.SYNC_STAGING_POLICY_KEY;
  if (typeof key !== "string" || !REF.test(key)) throw denied();
  return crypto.subtle.importKey("raw", bytes(key), { name: "HMAC", hash: "SHA-256" }, false, [usage]);
}

export function createStagingAdapter(env, { now = Date.now, owner = verifyOwner, nodeIdentity = null } = {}) {
  const syncMode = nodeIdentity ? enrolledSyncAuthMode(env) : null;
  const deviceProof = syncMode === "proof-v1";
  // Keep proof-issued references separate from legacy/device and owner
  // references, even if an operator accidentally configures the same key.
  const domain = nodeIdentity ? "enrolled:" + syncMode : "owner";
  const payload = (scope, slot) => enc.encode(JSON.stringify(["wick-staging-sync-intent-v2", domain, slot, scope]));
  async function authorizeSnapshotIssue(input, reference) {
    try {
      const scope = allow(env, input);
      if (typeof reference !== "string" || !REF.test(reference)) return null;
      if (nodeIdentity && !syncMode) return null;
      if (nodeIdentity) {
        const active = deviceProof
          ? await nodeIdentity.isProofRegisteredAndNotRevoked(scope.workspace, scope.actor_node)
          : await nodeIdentity.isRegisteredAndNotRevoked(scope.workspace, scope.actor_node);
        if (!active) return null;
      }
      const key = await macKey(env, "verify");
      const current = now();
      const slot = Math.floor(current / SLOT);
      for (const permitted of [slot, slot - 1]) {
        if (await crypto.subtle.verify("HMAC", key, bytes(reference), payload(scope, permitted))) {
          return { ...scope, expires_at: (permitted + 2) * SLOT };
        }
      }
    } catch {
      return null;
    }
    return null;
  }

  async function run(jwt, input, action, ciphertext, publish = false) {
    if (nodeIdentity && !syncMode) throw denied();
    if (!nodeIdentity && (typeof jwt !== "string" || jwt.length > 16384 || !jwt)) throw denied();
    const scope = allow(env, input);
    if (scope.action !== action ||
        (action === "put" && (!(ciphertext instanceof ArrayBuffer) || ciphertext.byteLength !== scope.byteLength))) {
      throw denied();
    }
    // This is private RPC, not a browser HTTP handler. JWT is verified at
    // the application and bound to configured issuer, audience and owner.
    if (nodeIdentity) {
      if (!jwt || typeof jwt !== "object" || jwt.nodeId !== scope.actor_node) throw denied();
      let current;
      if (deviceProof) {
        if (Object.keys(jwt).length !== 4 || !["nodeId","token","sequence","proof"].every(key => Object.hasOwn(jwt,key)) ||
            typeof jwt.proof !== "string" || jwt.proof.length !== 86) throw denied();
        current = await nodeIdentity.authenticateIntent(scope.workspace, jwt.nodeId, jwt.token,
          jwt.sequence, jwt.proof, JSON.stringify(scope));
      } else {
        current = await nodeIdentity.authenticate(scope.workspace, jwt.nodeId, jwt.token, jwt.sequence);
      }
      if (current?.workspace !== scope.workspace || current?.nodeId !== scope.actor_node) throw denied();
    } else {
      const req = new Request("https://internal.invalid/", { headers: { "cf-access-jwt-assertion": jwt } });
      if (!await owner(req, env)) throw denied();
    }
    const issuer = env.SNAPSHOT_ISSUER;
    const storage = env.CIPHERTEXT;
    if (typeof issuer?.issueSnapshot !== "function" || typeof issuer?.revokeGrant !== "function" ||
        typeof storage?.[action] !== "function") throw denied();
    if (publish && !env.STAGING_MANIFESTS) throw denied();
    const key = await macKey(env, "sign");
    const ref = encode(new Uint8Array(await crypto.subtle.sign("HMAC", key, payload(scope, Math.floor(now() / SLOT)))));
    const grant = await issuer.issueSnapshot(scope, ref);
    if (typeof grant?.grantReference !== "string" || !REF.test(grant.grantReference)) throw denied();
    try {
      if (action === "get") return await storage.get(grant.grantReference, scope.digest);
      const receipt = await storage.put(grant.grantReference, scope.digest, ciphertext);
      if (!publish) return receipt;
      if (receipt?.digest !== scope.digest || receipt.size !== scope.byteLength) throw denied();
      return await env.STAGING_MANIFESTS.getByName("staging-snapshot-heads-v1")
        .publish(scopedPublication(scope), grant.grantReference);
    } finally {
      // Do not obscure an ambiguous storage result if revoke is unavailable.
      // The grant and its HMAC reference share the same tiny expiry window.
      try {
        await issuer.revokeGrant(grant.grantReference);
      } catch {
        // No logging of references or authorization headers.
      }
    }
  }

  return Object.freeze({
    authorizeSnapshotIssue,
    put: (jwt, scope, ciphertext) => run(jwt, scope, "put", ciphertext),
    putAndPublish: (jwt, scope, ciphertext) => run(jwt, scope, "put", ciphertext, true),
    get: (jwt, scope) => run(jwt, scope, "get"),
  });
}
