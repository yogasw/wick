// Synthetic provider exercise only. No node auth, receipt signing, public route,
// production data, or caller-controlled bucket/key/body is accepted here.
import {PROVIDER_STAGE_HARD_LIMIT, STREAM_FORMAT, stageMultipart} from "./stream-multipart.ts";
import type {DigestAccumulator} from "./stream-multipart.ts";
import {promoteV2} from "./stream-promotion.ts";

const MiB = 1024 * 1024;
const bytes = 185 * MiB;
const uuid = /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/u;
const checksum = (buffer: ArrayBuffer) => Array.from(new Uint8Array(buffer), v => v.toString(16).padStart(2,"0")).join("");
export interface CanaryEnv {
  STAGING: R2Bucket,
  IMMUTABLE: R2Bucket,
}
interface CanaryOptions {
  newDigest?: () => DigestAccumulator,
  fixedLength?: (n: number) => {readable: ReadableStream, writable: WritableStream},
  signal?: AbortSignal,
}

// Repeated random 1 MiB block: strictly synthetic bytes, not a Wick snapshot
// or encrypted data. Streams are bounded without assembling the whole object.
function payload(): Uint8Array {
  const block = new Uint8Array(MiB);
  for (let offset = 0; offset < block.length; offset += 65536) {
    crypto.getRandomValues(block.subarray(offset, offset + 65536));
  }
  return block;
}
function stream(block: Uint8Array): ReadableStream<Uint8Array> {
  let sent = 0;
  return new ReadableStream({pull(controller) {
    if (sent === bytes) return controller.close();
    sent += block.length;
    controller.enqueue(block);
  }});
}

// The durable marker is an exclusive per-run claim. Never remove it while
// this scheduled version can still execute. It also records exact keys before
// touching them, enabling an operator to reconcile an uncertain result without
// listing or deleting arbitrary objects.
export async function runProviderCanary(env: CanaryEnv, runId: string,
    {newDigest = () => new crypto.DigestStream("SHA-256"), fixedLength, signal}: CanaryOptions = {}) {
  if (!uuid.test(runId) || !env.STAGING || !env.IMMUTABLE || env.STAGING === env.IMMUTABLE) {
    throw Error("invalid_canary_configuration");
  }
  const marker = `wick-r2-canary/v1/${runId}/run.json`;
  const workspace = `r2-canary-${runId}`;
  let stageRef: string | null = null;
  let immutableRef: string | null = null;
  let uploadId: string | null = null;
  let stageOwned = false;
  let immutableOwned = false;
  let phase = "claimed";
  const report = (status: string) => ({runId, status, phase, bytes, stageRef, immutableRef});
  const persist = async (status: string, first = false) => {
    const result = await env.STAGING.put(marker, JSON.stringify({...report(status), uploadId}), {
      ...(first ? {onlyIf: new Headers({"If-None-Match": "*"})} : {}),
      httpMetadata: {contentType: "application/json"},
    });
    return Boolean(result);
  };
  signal?.throwIfAborted();
  if (!await persist("running", true)) return {status: "already_claimed", runId};
  try {
    const block = payload();
    const hasher = newDigest();
    void hasher.digest.catch(() => {});
    await stream(block).pipeTo(hasher, {signal});
    const cipherSHA256 = checksum(await hasher.digest);
    const scope = Object.freeze({format: STREAM_FORMAT, workspace, sender: "synthetic-source",
      receiver: "synthetic-receiver", dataset: "synthetic", snapshotId: runId, keyId: "synthetic-key",
      keyEpoch: 1, generation: 1, plainBytes: bytes - MiB, cipherBytes: bytes, cipherSHA256});
    phase = "staging";
    const stage = {
      head: (key: string) => env.STAGING.head(key),
      async createMultipartUpload(key: string, options: Parameters<R2Bucket["createMultipartUpload"]>[1]) {
        const prefix = `wick-snapshot-stream-stage/v2/${workspace}/${scope.sender}/${scope.receiver}/`;
        if (stageRef !== null || !key.startsWith(prefix) || !uuid.test(key.slice(prefix.length))) {
          throw Error("unexpected_stage_key");
        }
        stageRef = key;
        if (!await persist("running")) throw Error("marker_write_failed");
        const upload = await env.STAGING.createMultipartUpload(key, options);
        uploadId = upload.uploadId;
        try {
          if (!await persist("running")) throw Error("marker_write_failed");
        } catch(error) {
          // We have an exact upload handle; abort only this new attempt.
          await upload.abort();
          throw error;
        }
        return upload;
      },
    };
    const staged = await stageMultipart({bucket: stage, authorize: () => scope, digest: newDigest,
      maxCipherBytes: PROVIDER_STAGE_HARD_LIMIT, signal}, scope, stream(block));
    stageOwned = true;
    if (staged.key !== stageRef) throw Error("stage_receipt_mismatch");
    immutableRef = ["wick-snapshot-stream-immutable", "v2", workspace, scope.dataset, scope.sender,
      scope.receiver, "1", "1", cipherSHA256].join("/");
    const request = Object.freeze({...scope, stageRef: staged.key, immutableRef, expectedGeneration: 0});
    phase = "conditional_create";
    if (!await persist("running")) throw Error("marker_write_failed");
    if (await env.IMMUTABLE.head(immutableRef)) throw Error("unexpected_existing_canary_object");
    let writes = 0;
    let conditionalRejected = false;
    const dest = {
      get: (key: string) => {
        if (key !== immutableRef) throw Error("unexpected_get_key");
        return env.IMMUTABLE.get(key);
      },
      async put(key: string, body: ReadableStream, options: R2PutOptions & {onlyIf:Headers|R2Conditional}) {
        if (key !== immutableRef || ++writes > 2) throw Error("unexpected_put_key");
        const result = await env.IMMUTABLE.put(key, body, options);
        if (writes === 1) {
          // Simulated lost ACK only AFTER the actual successful provider write.
          // A genuine ambiguous provider response is not treated as success.
          if (!result || result.key !== key || result.size !== bytes) throw Error("first_put_not_confirmed");
          immutableOwned = true;
          throw Error("synthetic_ack_loss");
        }
        conditionalRejected = result === null;
        return result;
      },
    };
    const deps = {staging: {get: (key: string) => {
      if (key !== stageRef) throw Error("unexpected_stage_read_key");
      return env.STAGING.get(key);
    }}, dest, authorize: () => request, maxCipherBytes: PROVIDER_STAGE_HARD_LIMIT,
      newDigest, fixedLength, signal};
    let uncertain = false;
    try { await promoteV2(deps, request); } catch(error) {
      uncertain = error instanceof Error && error.message === "v2_promotion_commit_uncertain" && immutableOwned;
    }
    if (!uncertain) throw Error("expected_simulated_ack_loss_not_observed");
    phase = "conditional_retry_and_readback";
    const promoted = await promoteV2(deps, request);
    if (!conditionalRejected || promoted.created || promoted.immutableRef !== immutableRef || writes !== 2) {
      throw Error("conditional_retry_not_verified");
    }
    phase = "exact_cleanup";
    // Only after exact conditional retry and full SHA-256 readback succeeded.
    // Never delete an object on an ambiguous provider response.
    if (!stageOwned || !immutableOwned || !stageRef || !immutableRef) throw Error("ownership_unconfirmed");
    await env.STAGING.delete(stageRef);
    await env.IMMUTABLE.delete(immutableRef);
    if (await env.STAGING.head(stageRef) || await env.IMMUTABLE.head(immutableRef)) throw Error("cleanup_unconfirmed");
    phase = "complete";
    if (!await persist("passed")) throw Error("marker_write_failed");
    return report("passed");
  } catch {
    // Preserve exact candidate keys for safe operator reconciliation. Neither
    // marker nor error response contains data, secrets, or provider errors.
    try { await persist("failed_requires_review"); } catch { /* existing marker remains claimed */ }
    return report("failed_requires_review");
  }
}
