// Authorization state only. This module does not hold or unwrap key material.
const RESOURCE_ID = /^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$/u;
const SHA256 = /^[a-f0-9]{64}$/u;
const MAX_TTL = 2 * 60_000;
const MAX_WINDOW = 32;
const SCOPES = new Set(["core", "secure_exchange", "sync"]);

export class ApprovalError extends Error {
  constructor(code) {
    super(code);
    this.code = code;
  }
}

function assert(condition, code) {
  if (!condition) throw new ApprovalError(code);
}

function id(value) {
  assert(typeof value === "string" && RESOURCE_ID.test(value), "invalid_id");
  return value;
}

function digest(value) {
  assert(typeof value === "string" && SHA256.test(value), "invalid_fingerprint");
  return value;
}

function actorFor(actor, role) {
  assert(actor?.role === role, "forbidden");
  id(actor.workspace);
  id(actor.subject);
  return actor;
}

function binding(input) {
  assert(SCOPES.has(input?.scope), "invalid_scope");
  return {
    scope: input.scope,
    bundle: digest(input.bundle),
    recipient: digest(input.recipient),
    session: digest(input.session),
  };
}

function nodeAuth(node, actor) {
  assert(node && !node.revoked && node.recipient === actor.recipient, "node_inactive");
  return node;
}

function pending(record, now) {
  assert(record && now < record.expiresAt, "expired_or_missing");
  return record;
}

function sameBinding(a, b) {
  return a.scope === b.scope && a.bundle === b.bundle &&
    a.recipient === b.recipient && a.session === b.session;
}

export class Approvals {
  constructor(workspace, store, now = Date.now, uuid = () => crypto.randomUUID()) {
    this.workspace = id(workspace);
    this.store = store;
    this.now = now;
    this.uuid = uuid;
  }

  require(actor, role) {
    actorFor(actor, role);
    assert(actor.workspace === this.workspace, "forbidden");
  }

  async register(actor, input) {
    this.require(actor, "owner");
    const node = id(input.node);
    const recipient = digest(input.recipient);
    assert(input.bundles && typeof input.bundles === "object" && !Array.isArray(input.bundles), "invalid_bundle_set");
    const entries = Object.entries(input.bundles);
    assert(entries.length > 0 && entries.every(([scope]) => SCOPES.has(scope)), "invalid_bundle_set");
    const bundles = Object.fromEntries(entries.map(([scope, value]) => [scope, digest(value)]));
    return this.store.transaction(async (tx) => {
      const key = `node:${node}`;
      const previous = await tx.get(key);
      assert(!previous?.permanentlyRevoked, "node_permanently_revoked");
      assert(!previous || previous.revoked, "node_already_registered");
      const record = {
        recipient, generation: (previous?.generation ?? 0) + 1,
        revoked: false, bundles, window: previous?.window ?? [],
      };
      await tx.put(key, record);
      return { node, generation: record.generation };
    });
  }

  async revoke(actor, input) {
    this.require(actor, "owner");
    const node = id(input.node);
    return this.store.transaction(async (tx) => {
      const key = `node:${node}`;
      const record = await tx.get(key);
      const permanent = input.permanent === true;
      assert(input.permanent === undefined || typeof input.permanent === "boolean", "invalid_revocation");
      assert(record || permanent, "unknown_node");
      if (!record) {
        await tx.put(key, { generation: 1, revoked: true, permanentlyRevoked: true, window: [] });
      } else if (!record.revoked || (permanent && !record.permanentlyRevoked)) {
        if (!record.revoked) record.generation++;
        record.revoked = true;
        if (permanent) record.permanentlyRevoked = true;
        await tx.put(key, record);
      }
      return { node, revoked: true };
    });
  }

  async request(actor, input) {
    this.require(actor, "node");
    const proposed = binding(input);
    assert(proposed.recipient === actor.recipient, "binding_mismatch");
    const ttl = input.ttlMs ?? MAX_TTL;
    assert(Number.isSafeInteger(ttl) && ttl > 0 && ttl <= MAX_TTL, "invalid_ttl");
    const requestID = id(this.uuid());
    return this.store.transaction(async (tx) => {
      const now = this.now();
      const key = `node:${actor.subject}`;
      const node = nodeAuth(await tx.get(key), actor);
      assert(node.bundles[proposed.scope] === proposed.bundle, "bundle_not_registered");
      const window = [];
      for (const entry of node.window) {
        if (entry.expiresAt <= now) await tx.delete(`request:${entry.id}`);
        else window.push(entry);
      }
      assert(window.length < MAX_WINDOW, "node_rate_limit");
      const record = {
        id: requestID, node: actor.subject, generation: node.generation,
        binding: proposed, createdAt: now, expiresAt: now + ttl, status: "pending",
      };
      const recordKey = `request:${requestID}`;
      assert(!await tx.get(recordKey), "duplicate_id");
      await tx.put(recordKey, record);
      node.window = [...window, { id: requestID, expiresAt: record.expiresAt }];
      await tx.put(key, node);
      return record;
    });
  }

  async inspect(actor, input) {
    this.require(actor, "owner");
    const requestID = id(input.id);
    return this.store.transaction(async (tx) => {
      const record = pending(await tx.get(`request:${requestID}`), this.now());
      const node = await tx.get(`node:${record.node}`);
      assert(node && !node.revoked && node.generation === record.generation, "node_inactive");
      return record;
    });
  }

  async decide(actor, input) {
    this.require(actor, "owner");
    assert(input.decision === "approved" || input.decision === "denied", "invalid_decision");
    const requestID = id(input.id);
    const expected = binding(input);
    const expectedNode = id(input.node);
    return this.store.transaction(async (tx) => {
      const key = `request:${requestID}`;
      const now = this.now();
      const record = pending(await tx.get(key), now);
      assert(record.status === "pending", "already_decided");
      assert(record.node === expectedNode && sameBinding(record.binding, expected), "binding_mismatch");
      const node = await tx.get(`node:${record.node}`);
      assert(node && !node.revoked && node.generation === record.generation, "node_inactive");
      record.status = input.decision;
      record.decidedAt = now;
      await tx.put(key, record);
      return record;
    });
  }

  async consume(actor, input) {
    this.require(actor, "node");
    const requestID = id(input.id);
    const expected = binding(input);
    return this.store.transaction(async (tx) => {
      const key = `request:${requestID}`;
      const now = this.now();
      const record = pending(await tx.get(key), now);
      assert(record.status === "approved", "not_approved");
      assert(record.node === actor.subject && sameBinding(record.binding, expected), "binding_mismatch");
      assert(expected.recipient === actor.recipient, "binding_mismatch");
      const node = nodeAuth(await tx.get(`node:${actor.subject}`), actor);
      assert(node.generation === record.generation, "node_inactive");
      record.status = "consumed";
      record.consumedAt = now;
      await tx.put(key, record);
      return record;
    });
  }
}

