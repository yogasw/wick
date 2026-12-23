import { WorkerEntrypoint } from "cloudflare:workers";
import { createStagingAdapter } from "./staging-adapter.ts";
import { enrolledSyncAuthMode } from "../worker/src/device-proof.ts";
import type { NodeIdentity, StagingAdapter, StagingCredential, StagingEnv } from "./staging-adapter.ts";

export interface EnrolledEnv extends StagingEnv {
  SYNC_NODE_IDENTITY?: Partial<NodeIdentity>,
}

function adapter(env: EnrolledEnv): StagingAdapter {
  const identity = env.SYNC_NODE_IDENTITY;
  if (env.ENROLLED_SYNC_STAGING !== "true") throw new Error("enrolled staging sync not configured");
  const mode = enrolledSyncAuthMode(env);
  if (mode === "proof-v1") {
    if (typeof identity?.authenticateIntent !== "function" ||
        typeof identity?.isProofRegisteredAndNotRevoked !== "function") throw new Error("enrolled proof sync unavailable");
    return createStagingAdapter(env,{nodeIdentity:identity as NodeIdentity});
  }
  if (mode !== "legacy" || typeof identity?.authenticate !== "function" ||
      typeof identity?.isRegisteredAndNotRevoked !== "function") throw new Error("enrolled staging sync not configured");
  return createStagingAdapter(env,{nodeIdentity:identity as NodeIdentity});
}

export class EnrolledSnapshotPolicy extends WorkerEntrypoint<EnrolledEnv> {
  async authorizeSnapshotIssue(intent: unknown,ref: unknown) {
    return adapter(this.env).authorizeSnapshotIssue(intent,ref);
  }
}
export class EnrolledSnapshotCoordinator extends WorkerEntrypoint<EnrolledEnv> {
  async put(identity: StagingCredential,intent: unknown,ciphertext: ArrayBuffer) {
    return adapter(this.env).put(identity,intent,ciphertext);
  }
  async get(identity: StagingCredential,intent: unknown) {
    return adapter(this.env).get(identity,intent);
  }
}
