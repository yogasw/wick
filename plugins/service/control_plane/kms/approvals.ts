// Authorization state only. This module does not hold or unwrap key material.
const RESOURCE_ID = /^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$/u;
const SHA256 = /^[a-f0-9]{64}$/u;
const MAX_TTL = 2 * 60_000;
const MAX_WINDOW = 32;
const SCOPES = new Set(["core", "secure_exchange", "sync"]);

export type Scope = "core" | "secure_exchange" | "sync";
export type Role = "owner" | "node";

// Built by the gateway from verified server-side identities, never from
// caller input. Inputs arriving over RPC are still untrusted shapes.
export interface Actor {
  role: Role;
  workspace: string;
  subject: string;
  recipient?: string;
}

export interface Binding {
  scope: Scope;
  bundle: string;
  recipient: string;
  session: string;
}

interface WindowEntry {
  id: string;
  expiresAt: number;
}

export interface NodeRecord {
  recipient?: string;
  generation: number;
  revoked: boolean;
  permanentlyRevoked?: boolean;
  bundles?: Partial<Record<Scope, string>>;
  window: WindowEntry[];
}

export type RequestStatus = "pending" | "approved" | "denied" | "consumed";

export interface RequestRecord {
  id: string;
  node: string;
  generation: number;
  binding: Binding;
  createdAt: number;
  expiresAt: number;
  status: RequestStatus;
  decidedAt?: number;
  consumedAt?: number;
}

// The subset of Durable Object transactional storage this module uses.
export interface ApprovalTx {
  get<T = unknown>(key: string): Promise<T | undefined>;
  put<T>(key: string, value: T): Promise<void>;
  delete(key: string): Promise<boolean>;
}

export interface ApprovalStore {
  transaction<T>(closure: (tx: ApprovalTx) => Promise<T>): Promise<T>;
}

export type ApprovalInput = Record<string, unknown>;

export class ApprovalError extends Error {
  readonly code: string;

  constructor(code: string) {
    super(code);
    this.code = code;
  }
}

function assert(condition: unknown, code: string): asserts condition {
  if (!condition) throw new ApprovalError(code);
}

function id(value: unknown): string {
  assert(typeof value === "string" && RESOURCE_ID.test(value), "invalid_id");
  return value;
}

function digest(value: unknown): string {
  assert(typeof value === "string" && SHA256.test(value), "invalid_fingerprint");
  return value;
}

function isScope(value: unknown): value is Scope {
  return typeof value === "string" && SCOPES.has(value);
}

function actorFor(actor: Actor | undefined, role: Role): Actor {
  assert(actor?.role === role, "forbidden");
  id(actor.workspace);
  id(actor.subject);
  return actor;
}

function binding(input: ApprovalInput): Binding {
  assert(isScope(input?.scope), "invalid_scope");
  return {
    scope: input.scope,
    bundle: digest(input.bundle),
    recipient: digest(input.recipient),
    session: digest(input.session),
  };
}

function nodeAuth(node: NodeRecord | undefined, actor: Actor): NodeRecord {
  assert(node && !node.revoked && node.recipient === actor.recipient, "node_inactive");
  return node;
}

function pending(record: RequestRecord | undefined, now: number): RequestRecord {
  assert(record && now < record.expiresAt, "expired_or_missing");
  return record;
}

function sameBinding(a: Binding, b: Binding): boolean {
  return a.scope === b.scope && a.bundle === b.bundle &&
    a.recipient === b.recipient && a.session === b.session;
}

export class Approvals {
  readonly workspace: string;
  private readonly store: ApprovalStore;
  private readonly now: () => number;
  private readonly uuid: () => string;

  constructor(workspace: string, store: ApprovalStore, now: () => number = Date.now,
    uuid: () => string = () => crypto.randomUUID()) {
    this.workspace = id(workspace);
    this.store = store;
    this.now = now;
    this.uuid = uuid;
  }

  require(actor: Actor | undefined, role: Role): asserts actor is Actor {
    actorFor(actor, role);
    assert(actor!.workspace === this.workspace, "forbidden");
  }

  async register(actor: Actor, input: ApprovalInput): Promise<{ node: string; generation: number }> {
    this.require(actor, "owner");
    const node = id(input.node);
    const recipient = digest(input.recipient);
    const rawBundles = input.bundles;
    assert(rawBundles && typeof rawBundles === "object" && !Array.isArray(rawBundles), "invalid_bundle_set");
    const entries = Object.entries(rawBundles);
    assert(entries.length > 0 && entries.every(([scope]) => SCOPES.has(scope)), "invalid_bundle_set");
    const bundles: Partial<Record<Scope, string>> =
      Object.fromEntries(entries.map(([scope, value]) => [scope, digest(value)]));
    return this.store.transaction(async (tx) => {
      const key = `node:${node}`;
      const previous = await tx.get<NodeRecord>(key);
      assert(!previous?.permanentlyRevoked, "node_permanently_revoked");
      assert(!previous || previous.revoked, "node_already_registered");
      const record: NodeRecord = {
        recipient, generation: (previous?.generation ?? 0) + 1,
        revoked: false, bundles, window: previous?.window ?? [],
      };
      await tx.put(key, record);
      return { node, generation: record.generation };
    });
  }

  async revoke(actor: Actor, input: ApprovalInput): Promise<{ node: string; revoked: true }> {
    this.require(actor, "owner");
    const node = id(input.node);
    return this.store.transaction(async (tx) => {
      const key = `node:${node}`;
      const record = await tx.get<NodeRecord>(key);
      const permanent = input.permanent === true;
      assert(input.permanent === undefined || typeof input.permanent === "boolean", "invalid_revocation");
      assert(record || permanent, "unknown_node");
      if (!record) {
        const tombstone: NodeRecord = { generation: 1, revoked: true, permanentlyRevoked: true, window: [] };
        await tx.put(key, tombstone);
      } else if (!record.revoked || (permanent && !record.permanentlyRevoked)) {
        if (!record.revoked) record.generation++;
        record.revoked = true;
        if (permanent) record.permanentlyRevoked = true;
        await tx.put(key, record);
      }
      return { node, revoked: true as const };
    });
  }

  async request(actor: Actor, input: ApprovalInput): Promise<RequestRecord> {
    this.require(actor, "node");
    const proposed = binding(input);
    assert(proposed.recipient === actor.recipient, "binding_mismatch");
    const ttl = input.ttlMs ?? MAX_TTL;
    assert(Number.isSafeInteger(ttl) && typeof ttl === "number" && ttl > 0 && ttl <= MAX_TTL, "invalid_ttl");
    const requestID = id(this.uuid());
    return this.store.transaction(async (tx) => {
      const now = this.now();
      const key = `node:${actor.subject}`;
      const node = nodeAuth(await tx.get<NodeRecord>(key), actor);
      assert(node.bundles?.[proposed.scope] === proposed.bundle, "bundle_not_registered");
      const window: WindowEntry[] = [];
      for (const entry of node.window) {
        if (entry.expiresAt <= now) await tx.delete(`request:${entry.id}`);
        else window.push(entry);
      }
      assert(window.length < MAX_WINDOW, "node_rate_limit");
      const record: RequestRecord = {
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

  async inspect(actor: Actor, input: ApprovalInput): Promise<RequestRecord> {
    this.require(actor, "owner");
    const requestID = id(input.id);
    return this.store.transaction(async (tx) => {
      const record = pending(await tx.get<RequestRecord>(`request:${requestID}`), this.now());
      const node = await tx.get<NodeRecord>(`node:${record.node}`);
      assert(node && !node.revoked && node.generation === record.generation, "node_inactive");
      return record;
    });
  }

  async decide(actor: Actor, input: ApprovalInput): Promise<RequestRecord> {
    this.require(actor, "owner");
    const decision = input.decision;
    assert(decision === "approved" || decision === "denied", "invalid_decision");
    const requestID = id(input.id);
    const expected = binding(input);
    const expectedNode = id(input.node);
    return this.store.transaction(async (tx) => {
      const key = `request:${requestID}`;
      const now = this.now();
      const record = pending(await tx.get<RequestRecord>(key), now);
      assert(record.status === "pending", "already_decided");
      assert(record.node === expectedNode && sameBinding(record.binding, expected), "binding_mismatch");
      const node = await tx.get<NodeRecord>(`node:${record.node}`);
      assert(node && !node.revoked && node.generation === record.generation, "node_inactive");
      record.status = decision;
      record.decidedAt = now;
      await tx.put(key, record);
      return record;
    });
  }

  async consume(actor: Actor, input: ApprovalInput): Promise<RequestRecord> {
    this.require(actor, "node");
    const requestID = id(input.id);
    const expected = binding(input);
    return this.store.transaction(async (tx) => {
      const key = `request:${requestID}`;
      const now = this.now();
      const record = pending(await tx.get<RequestRecord>(key), now);
      assert(record.status === "approved", "not_approved");
      assert(record.node === actor.subject && sameBinding(record.binding, expected), "binding_mismatch");
      assert(expected.recipient === actor.recipient, "binding_mismatch");
      const node = nodeAuth(await tx.get<NodeRecord>(`node:${actor.subject}`), actor);
      assert(node.generation === record.generation, "node_inactive");
      record.status = "consumed";
      record.consumedAt = now;
      await tx.put(key, record);
      return record;
    });
  }
}

export type ApprovalOperation = "register" | "revoke" | "request" | "inspect" | "decide";
