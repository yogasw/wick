// Private, unpublished v2 staging. Do not bind this module to a public route.
export const STREAM_FORMAT = "wick/snapshot-stream/v2-aes256-gcm-hkdf-sha256-4k";
export const PROVIDER_STAGE_LIMIT = 160 * 1024 * 1024;
// Larger trials require trusted deployment configuration; request fields never raise this.
export const PROVIDER_STAGE_HARD_LIMIT = 192 * 1024 * 1024;
export function streamCipherLimit(value: unknown = PROVIDER_STAGE_LIMIT): number {
  if (!Number.isSafeInteger(value) || (value as number) <= 0 || (value as number) > PROVIDER_STAGE_HARD_LIMIT) {
    throw new Error("stream_provider_invalid_cipher_limit");
  }
  return value as number;
}
const PART = 8 * 1024 * 1024;
const component = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/u;
const digestFormat = /^[0-9a-f]{64}$/u;
const hex = (b: ArrayBuffer): string => Array.from(new Uint8Array(b),v=>v.toString(16).padStart(2,"0")).join("");
const denied = () => new Error("stream_stage_not_authorized");

export interface StreamScope {
  format: string, workspace: string, sender: string, receiver: string, dataset: string,
  snapshotId: string, keyId: string, keyEpoch: number, generation: number,
  plainBytes: number, cipherBytes: number, cipherSHA256: string,
}
export interface DigestAccumulator extends WritableStream<Uint8Array> { digest: Promise<ArrayBuffer> }
export type StageBucket = Pick<R2Bucket, "createMultipartUpload" | "head">;
export interface StageDeps {
  bucket: StageBucket,
  authorize: (scope: Readonly<StreamScope>) => unknown,
  digest?: () => DigestAccumulator,
  signal?: AbortSignal,
  maxCipherBytes?: number,
}
export interface StagedUpload { key: string, scope: Readonly<StreamScope>, attemptId: string }

function normalize(raw: unknown, limit: number): StreamScope {
  const {format, workspace, sender, receiver, dataset, snapshotId, keyId,
    keyEpoch, generation, plainBytes, cipherBytes, cipherSHA256} = (raw ?? {}) as Record<string, any>;
  if (format !== STREAM_FORMAT ||
      ![workspace,sender,receiver,dataset,snapshotId,keyId].every(x=>typeof x==="string" && component.test(x)) ||
      ![keyEpoch,generation,plainBytes,cipherBytes].every(x=>Number.isSafeInteger(x) && x>0) ||
      keyEpoch>0xffffffff || cipherBytes<=plainBytes || cipherBytes>limit ||
      cipherBytes>plainBytes+Math.floor(plainBytes/50)+1024 ||
      typeof cipherSHA256!=="string"||!digestFormat.test(cipherSHA256)) throw denied();
  return {format,workspace,sender,receiver,dataset,snapshotId,keyId,keyEpoch,generation,plainBytes,cipherBytes,cipherSHA256};
}

function nativeDigest(): DigestAccumulator { return new crypto.DigestStream("SHA-256"); }

// The private adapter receives a reader from the authorized source, not an
// arbitrary remote URL. The authorizer must return the exact current scope
// from trusted registry/policy; reflecting caller input is not authorization.
export async function stageMultipart({bucket,authorize,digest=nativeDigest, signal, maxCipherBytes}: StageDeps, requested: unknown, source: ReadableStream<unknown>): Promise<StagedUpload> {
  const limit = streamCipherLimit(maxCipherBytes);
  const requestedScope = Object.freeze(normalize(requested, limit));
  const expected=JSON.stringify(requestedScope);
  const requireCurrent=async()=>{
    signal?.throwIfAborted();
    if (JSON.stringify(normalize(await authorize(requestedScope), limit)) !== expected) throw denied();
  };
  if (typeof bucket?.createMultipartUpload!=="function" || typeof bucket?.head!=="function" ||
      typeof authorize!=="function" || typeof source?.getReader!=="function") throw denied();
  await requireCurrent();
  // R2 complete has no conditional-create option. Use a new random private
  // attempt key; never complete against a canonical or reused key.
  const key=["wick-snapshot-stream-stage","v2",requestedScope.workspace,
    requestedScope.sender,requestedScope.receiver,crypto.randomUUID()].join("/");
  if(await bucket.head(key))throw new Error("stream_stage_key_exists");
  const upload=await bucket.createMultipartUpload(key,{
    httpMetadata:{contentType:"application/octet-stream"},
    customMetadata:{format:STREAM_FORMAT,digest:requestedScope.cipherSHA256},
  });
  let reader: ReadableStreamDefaultReader<unknown> | undefined, hasher: WritableStreamDefaultWriter<Uint8Array> | undefined, committing=false;
  try {
    const accumulator=digest();
    hasher=accumulator.getWriter();
    const finalDigest=accumulator.digest;
    // Do not create an unhandled rejection when an interrupted upload aborts.
    void finalDigest.catch(()=>{});
    reader=source.getReader();
    const part = new Uint8Array(PART), uploaded: R2UploadedPart[]=[];
    let used=0, received=0;
    for (;;) {
      signal?.throwIfAborted();
      const next=await reader.read();
      if(next.done)break;
      const chunk=next.value;
      if(!(chunk instanceof Uint8Array) || chunk.byteLength>PART) throw new Error("stream_stage_invalid_chunk");
      if(chunk.length===0)throw new Error("stream_stage_empty_chunk");
      if(received+chunk.length>requestedScope.cipherBytes)throw new Error("stream_stage_too_large");
      received+=chunk.length;
      await hasher.write(chunk);
      for(let off=0;off<chunk.length;){
        const n=Math.min(PART-used,chunk.length-off);
        part.set(chunk.subarray(off,off+n),used); off+=n; used+=n;
        if(used===PART){
          await requireCurrent();
          uploaded.push(await upload.uploadPart(uploaded.length+1,part));
          used=0;
        }
      }
    }
    if(received!==requestedScope.cipherBytes)throw new Error("stream_stage_truncated");
    await hasher.close();
    if(hex(await finalDigest)!==requestedScope.cipherSHA256)throw new Error("stream_stage_digest_mismatch");
    if(used){
      await requireCurrent();
      uploaded.push(await upload.uploadPart(uploaded.length+1,part.subarray(0,used)));
    }
    await requireCurrent();
    // A rejected completion RPC may already have committed. Do not blindly
    // retry or delete; it remains unpublished and requires orphan lifecycle.
    committing=true;
    const object=await upload.complete(uploaded);
    if(object?.key!==key || object.size!==received)throw new Error("stream_stage_receipt_mismatch");
    return {key,scope:requestedScope,attemptId:upload.uploadId};
  } catch(err){
    if(!committing) {
      try { await upload.abort(); } catch { throw new Error("stream_stage_abort_uncertain",{cause:err}); }
    } else {
      throw new Error("stream_stage_commit_uncertain",{cause:err});
    }
    throw err;
  } finally {
    if(reader) {
      try { await reader.cancel(); } catch { /* transport owns disposal */ }
      reader.releaseLock();
    }
    if(hasher) {
      try { await hasher.abort(); } catch { /* already finalized */ }
      hasher.releaseLock();
    }
  }
}
