import { createStagingManifestIndex } from "./staging-manifest.ts";
import {DurableObject, WorkerEntrypoint} from "cloudflare:workers";
import {createStagingAdapter} from "./staging-adapter.ts";
import type {StagingCredential, StagingEnv} from "./staging-adapter.ts";
import type {ManifestIndex} from "./manifest-index.ts";
import type {StagingScope} from "./staging-manifest.ts";

// Both entrypoints are private; do not configure a route.
export class StagingSnapshotPolicy extends WorkerEntrypoint<StagingEnv> {
  async authorizeSnapshotIssue(intent: unknown, ref: unknown) {
    return createStagingAdapter(this.env).authorizeSnapshotIssue(intent, ref);
  }
}
export class StagingSnapshotCoordinator extends WorkerEntrypoint<StagingEnv> {
  async put(jwt: StagingCredential, intent: unknown, ciphertext: ArrayBuffer) {
    return createStagingAdapter(this.env).put(jwt, intent, ciphertext);
  }
  async putAndPublish(jwt: StagingCredential, intent: unknown, ciphertext: ArrayBuffer) {
    return createStagingAdapter(this.env).putAndPublish(jwt, intent, ciphertext);
  }
  async get(jwt: StagingCredential, intent: unknown) {
    return createStagingAdapter(this.env).get(jwt, intent);
  }
}

export class StagingManifestRegistry extends DurableObject<StagingEnv> {
  index: ManifestIndex<StagingScope, string>;
  constructor(ctx: DurableObjectState, env: StagingEnv) {
    super(ctx, env);
    this.index = createStagingManifestIndex(ctx.storage, env);
  }
  async publish(scope: StagingScope, ref: string) {
    return this.index.publish(scope, ref);
  }
}
