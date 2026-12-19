import { DurableObject, WorkerEntrypoint } from "cloudflare:workers";
import { AuthorityError, createGrantIssuer, createGrantRegistry } from "./authority.mjs";

function registry(env) {
  if (!env.GRANT_REGISTRY) throw new AuthorityError("authority_unconfigured");
  // A grant bears no workspace identifier; hashing and lookup must occur
  // inside this one private registry before any scope can be known.
  return env.GRANT_REGISTRY.getByName("wick-snapshot-grants-v1");
}

// Bind only to trusted management/coordinator code. The RPC entrypoint name
// is the capability boundary. Do not bind this entrypoint to R2.
export class SnapshotGrantIssuer extends WorkerEntrypoint {
  async issueSnapshot(intent, policyReference) {
    if (typeof this.env.SYNC_POLICY?.authorizeSnapshotIssue !== "function") {
      throw new AuthorityError("authority_unconfigured");
    }
    const stub = registry(this.env);
    return createGrantIssuer({
      authorizeIssue: (value, reference) => this.env.SYNC_POLICY.authorizeSnapshotIssue(value, reference),
      issueTrusted: (decision) => stub.issueTrusted(decision),
    }).issueSnapshot(intent, policyReference);
  }

  async revokeGrant(reference) {
    await registry(this.env).revokeGrant(reference);
  }

  async revokeNode(workspace, node) {
    await registry(this.env).revokeNode(workspace, node);
  }

  async retireDataset(workspace, dataset) {
    await registry(this.env).retireDataset(workspace, dataset);
  }
}

// R2 receives only this verification capability. There is no method for
// obtaining a grant, changing a node's authorization, or accessing R2 here.
export class SnapshotGrantVerifier extends WorkerEntrypoint {
  async authorizeSnapshot(request) {
    return registry(this.env).authorizeSnapshot(request);
  }
}

// Not a service binding: this storage class is private to the two named
// entrypoints. No fetch or default/public route is exported.
export class SyncGrantRegistry extends DurableObject {
  constructor(ctx, env) {
    super(ctx, env);
    this.grants = createGrantRegistry(ctx.storage);
  }

  async issueTrusted(decision) {
    return this.grants.issueTrusted(decision);
  }

  async authorizeSnapshot(request) {
    return this.grants.authorizeSnapshot(request);
  }

  async revokeGrant(reference) {
    await this.grants.revokeGrant(reference);
  }

  async revokeNode(workspace, node) {
    this.grants.revokeNode(workspace, node);
  }

  async retireDataset(workspace, dataset) {
    this.grants.retireDataset(workspace, dataset);
  }
}

// Management gets only the capability to permanently fence a node. It
// cannot mint, inspect, or revoke individual grants through this binding.
export class SnapshotNodeRevoker extends WorkerEntrypoint {
  async revokeNode(workspace, node) {
    await registry(this.env).revokeNode(workspace, node);
    return {workspace, node, revoked:true};
  }
}
