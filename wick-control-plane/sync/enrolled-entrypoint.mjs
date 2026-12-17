import { WorkerEntrypoint } from "cloudflare:workers";
import { createStagingAdapter } from "./staging-adapter.mjs";

function adapter(env) {
  const identity = env.SYNC_NODE_IDENTITY;
  if (env.ENROLLED_SYNC_STAGING !== "true" || typeof identity?.authenticate !== "function" ||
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
