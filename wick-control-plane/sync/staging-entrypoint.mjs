import {WorkerEntrypoint} from "cloudflare:workers";
import {createStagingAdapter} from "./staging-adapter.mjs";

// Both entrypoints are private; do not configure a route.
export class StagingSnapshotPolicy extends WorkerEntrypoint {
  async authorizeSnapshotIssue(intent, ref) {
    return createStagingAdapter(this.env).authorizeSnapshotIssue(intent, ref);
  }
}
export class StagingSnapshotCoordinator extends WorkerEntrypoint {
  async put(jwt, intent, ciphertext) {
    return createStagingAdapter(this.env).put(jwt, intent, ciphertext);
  }
  async get(jwt, intent) {
    return createStagingAdapter(this.env).get(jwt, intent);
  }
}
