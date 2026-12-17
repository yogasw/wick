import { WorkerEntrypoint } from "cloudflare:workers";
import { createStagingAdapter } from "./staging-adapter.mjs";

function adapter(env) {
  const identity = env.SYNC_NODE_IDENTITY;
  if (env.ENROLLED_SYNC_STAGING !== "true") throw new Error("enrolled staging sync not configured");
  if (env.ENROLLED_SYNC_DEVICE_PROOF === "true") {
    if (typeof identity?.authenticateIntent !== "function" ||
        typeof identity?.isProofRegisteredAndNotRevoked !== "function") throw new Error("enrolled proof sync unavailable");
    return createStagingAdapter(env,{nodeIdentity:identity,deviceProof:true});
  }
  if (env.ENROLLED_SYNC_DEVICE_PROOF !== undefined || typeof identity?.authenticate !== "function" ||
      typeof identity?.isRegisteredAndNotRevoked !== "function") throw new Error("enrolled staging sync not configured");
  return createStagingAdapter(env,{nodeIdentity:identity});
}

export class EnrolledSnapshotPolicy extends WorkerEntrypoint {
  async authorizeSnapshotIssue(intent,ref) {
    return adapter(this.env).authorizeSnapshotIssue(intent,ref);
  }
}
export class EnrolledSnapshotCoordinator extends WorkerEntrypoint {
  async put(identity,intent,ciphertext) {
    return adapter(this.env).put(identity,intent,ciphertext);
  }
  async get(identity,intent) {
    return adapter(this.env).get(identity,intent);
  }
}
