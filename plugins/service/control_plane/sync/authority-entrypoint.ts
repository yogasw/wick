import { DurableObject, WorkerEntrypoint } from "cloudflare:workers";
import { AuthorityError, createGrantIssuer, createGrantRegistry } from "./authority.ts";
import type { GrantDecision, GrantIntent, GrantRegistry, IssuedGrant } from "./authority.ts";

type RegistryStub = {
  [K in keyof GrantRegistry]: (...args: Parameters<GrantRegistry[K]>) => Promise<Awaited<ReturnType<GrantRegistry[K]>>>
};
export interface AuthorityEnv {
  GRANT_REGISTRY?: { getByName(name: string): RegistryStub },
  SYNC_POLICY?: { authorizeSnapshotIssue(intent: Readonly<GrantIntent>, reference: string): Promise<GrantDecision | null> },
}

function registry(env: AuthorityEnv): RegistryStub {
  if (!env.GRANT_REGISTRY) throw new AuthorityError("authority_unconfigured");
  // A grant bears no workspace identifier; hashing and lookup must occur
  // inside this one private registry before any scope can be known.
  return env.GRANT_REGISTRY!.getByName("wick-snapshot-grants-v1");
}

// Bind only to trusted management/coordinator code. The RPC entrypoint name
// is the capability boundary. Do not bind this entrypoint to R2.
export class SnapshotGrantIssuer extends WorkerEntrypoint<AuthorityEnv> {
  async issueSnapshot(intent: unknown, policyReference: unknown): Promise<IssuedGrant> {
    if (typeof this.env.SYNC_POLICY?.authorizeSnapshotIssue !== "function") {
      throw new AuthorityError("authority_unconfigured");
    }
    const stub = registry(this.env);
    return createGrantIssuer({
      authorizeIssue: (value, reference) => this.env.SYNC_POLICY!.authorizeSnapshotIssue(value, reference),
      issueTrusted: (decision) => stub.issueTrusted(decision),
    }).issueSnapshot(intent, policyReference);
  }

  async revokeGrant(reference: unknown) {
    await registry(this.env).revokeGrant(reference);
  }

  async revokeNode(workspace: unknown, node: unknown) {
    await registry(this.env).revokeNode(workspace, node);
  }

  async retireDataset(workspace: unknown, dataset: unknown) {
    await registry(this.env).retireDataset(workspace, dataset);
  }
}

// R2 receives only this verification capability. There is no method for
// obtaining a grant, changing a node's authorization, or accessing R2 here.
export class SnapshotGrantVerifier extends WorkerEntrypoint<AuthorityEnv> {
  async authorizeSnapshot(request: unknown) {
    return registry(this.env).authorizeSnapshot(request);
  }
}

// Not a service binding: this storage class is private to the two named
// entrypoints. No fetch or default/public route is exported.
export class SyncGrantRegistry extends DurableObject<AuthorityEnv> {
  grants: GrantRegistry;
  constructor(ctx: DurableObjectState, env: AuthorityEnv) {
    super(ctx, env);
    this.grants = createGrantRegistry(ctx.storage);
  }

  async issueTrusted(decision: unknown) {
    return this.grants.issueTrusted(decision);
  }

  async authorizeSnapshot(request: unknown) {
    return this.grants.authorizeSnapshot(request);
  }

  async revokeGrant(reference: unknown) {
    await this.grants.revokeGrant(reference);
  }

  async revokeNode(workspace: unknown, node: unknown) {
    this.grants.revokeNode(workspace, node);
  }

  async retireDataset(workspace: unknown, dataset: unknown) {
    this.grants.retireDataset(workspace, dataset);
  }
}

// Management gets only the capability to permanently fence a node. It
// cannot mint, inspect, or revoke individual grants through this binding.
export class SnapshotNodeRevoker extends WorkerEntrypoint<AuthorityEnv> {
  async revokeNode(workspace: unknown, node: unknown) {
    await registry(this.env).revokeNode(workspace, node);
    return {workspace, node, revoked:true};
  }
}
