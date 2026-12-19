import { createStagingManifestIndex } from "./staging-manifest.mjs";
import {DurableObject, WorkerEntrypoint} from "cloudflare:workers";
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
  async putAndPublish(jwt, intent, ciphertext) {
    return createStagingAdapter(this.env).putAndPublish(jwt, intent, ciphertext);
  }
  async get(jwt, intent) {
    return createStagingAdapter(this.env).get(jwt, intent);
  }
}

export class StagingManifestRegistry extends DurableObject {
  constructor(ctx, env) {
    super(ctx, env);
    this.index = createStagingManifestIndex(ctx.storage, env);
  }
  async publish(scope, ref) {
    return this.index.publish(scope, ref);
  }
}
