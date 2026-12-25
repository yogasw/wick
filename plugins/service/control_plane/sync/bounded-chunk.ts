// Private prototype; no public ingress, grant signing, scheduler or production
// integration. One operation per invocation, one bounded ciphertext chunk.
// The authorizer must retrieve immutable, independently authenticated manifest
// entries from trusted durable policy, never echo the caller's input.
import {STREAM_FORMAT, type StreamScope} from "./stream-multipart.ts";

export const CHUNK_BYTES = 1024 * 1024;
// Aggregate bound for this independent chunk protocol only. No invocation
// accepts more than one chunk; the legacy multipart cap is untouched.
export const CHUNK_AGGREGATE_LIMIT = 512 * CHUNK_BYTES;
export const CHUNK_MANIFEST_LIMIT = 40 * 1024;
export function chunkCipherLimit(value: unknown = CHUNK_AGGREGATE_LIMIT): number {
  if (!Number.isSafeInteger(value) || (value as number)<=0 || (value as number)>CHUNK_AGGREGATE_LIMIT) {
    throw Error("bounded_chunk_invalid_cipher_limit");
  }
  return value as number;
}
const component = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/u;
const digest = /^[0-9a-f]{64}$/u;
const hex = (value: ArrayBuffer) => [...new Uint8Array(value)].map(v=>v.toString(16).padStart(2,"0")).join("");
const reject = () => Error("bounded_chunk_not_authorized");
export interface ChunkScope extends StreamScope {
  manifestSHA256: string, index: number, chunkSHA256: string,
}
export interface ChunkIdentity extends ChunkScope {
  chunkBytes: number, stageRef: string, immutableRef: string,
}
type Bucket = Pick<R2Bucket,"head"|"get"|"put">;
export interface ChunkDeps {
  staging: Bucket, immutable: Bucket,
  authorize: (entry: Readonly<ChunkIdentity>) => unknown,
  signal?: AbortSignal, maxCipherBytes?: number,
}

function canonical(raw: any, limit: number): ChunkIdentity {
  const {format,workspace,dataset,sender,receiver,snapshotId,keyId,keyEpoch,generation,plainBytes,cipherBytes,cipherSHA256,manifestSHA256,index,chunkSHA256}=raw??{};
  if(format!==STREAM_FORMAT ||
    ![workspace,dataset,sender,receiver,snapshotId,keyId].every(v=>typeof v==="string"&&component.test(v)) ||
    ![keyEpoch,generation,plainBytes,cipherBytes].every(v=>Number.isSafeInteger(v)&&v>0) ||
    keyEpoch>0xffffffff || cipherBytes<=plainBytes || cipherBytes>limit ||
    cipherBytes>plainBytes+Math.floor(plainBytes/50)+1024 ||
    ![cipherSHA256,manifestSHA256,chunkSHA256].every(v=>typeof v==="string"&&digest.test(v)) ||
    !Number.isSafeInteger(index)||index<0||index>=Math.ceil(cipherBytes/CHUNK_BYTES)) throw reject();
  const chunkBytes=Math.min(CHUNK_BYTES,cipherBytes-index*CHUNK_BYTES);
  const suffix=[workspace,dataset,sender,receiver,snapshotId,keyId,String(generation),String(keyEpoch),cipherSHA256,manifestSHA256,String(index),chunkSHA256].join("/");
  const stageRef="wick-chunk-stage/v1/"+suffix;
  const immutableRef="wick-chunk-immutable/v1/"+suffix;
  // Components are ASCII; R2 keys are limited to 1024 bytes.
  if(stageRef.length>1024||immutableRef.length>1024)throw reject();
  for(const [key,value] of Object.entries({chunkBytes,stageRef,immutableRef})) {
    if(Object.hasOwn(raw,key)&&raw[key]!==value)throw reject();
  }
  return {format,workspace,dataset,sender,receiver,snapshotId,keyId,keyEpoch,generation,plainBytes,cipherBytes,cipherSHA256,manifestSHA256,index,chunkSHA256,chunkBytes,stageRef,immutableRef};
}
function evidence(record: R2Object|null, key: string, s: ChunkIdentity) {
  return record?.key===key && record.size===s.chunkBytes &&
    record.customMetadata?.format===s.format && record.customMetadata?.manifest===s.manifestSHA256 &&
    record.customMetadata?.index===String(s.index) &&
    record.checksums?.sha256 instanceof ArrayBuffer && hex(record.checksums.sha256)===s.chunkSHA256;
}
async function context(deps: ChunkDeps, raw: unknown) {
  const {staging,immutable,authorize,signal,maxCipherBytes}=deps;
  if(!staging||!immutable||staging===immutable||typeof authorize!=="function")throw reject();
  const limit=chunkCipherLimit(maxCipherBytes), s=Object.freeze(canonical(raw,limit));
  const current=async()=>{
    signal?.throwIfAborted();
    if(JSON.stringify(canonical(await authorize(s),limit))!==JSON.stringify(s))throw reject();
  };
  await current();
  return {s,current};
}
const options=(s: ChunkIdentity): R2PutOptions=>({
  onlyIf:new Headers({"If-None-Match":"*"}), sha256:s.chunkSHA256,
  httpMetadata:{contentType:"application/octet-stream"},
  customMetadata:{format:s.format,manifest:s.manifestSHA256,index:String(s.index)},
});
async function checkedBytes(object: R2ObjectBody|null, key: string, s: ChunkIdentity, signal?: AbortSignal) {
  if(!evidence(object,key,s)||!object?.body?.getReader) {
    await object?.body?.cancel().catch(()=>{});
    throw Error("bounded_chunk_metadata_mismatch");
  }
  return readBoundedCiphertext(object.body,s.chunkBytes,s.chunkSHA256,signal);
}
// Shared by chunk and encrypted recovery-envelope readback. Callers must
// validate the provider's claimed size against their own hard limit first.
export async function readBoundedCiphertext(body:ReadableStream<Uint8Array>,length:number,digest:string,signal?:AbortSignal) {
  if(!Number.isSafeInteger(length)||length<=0||length>CHUNK_BYTES||! /^[0-9a-f]{64}$/.test(digest))throw Error("bounded_chunk_size");
  // Bound allocation regardless of claimed size or underlying stream behaviour.
  const reader=body.getReader(), bytes=new Uint8Array(length);
  let count=0;
  try {
    for(;;){
      signal?.throwIfAborted();
      const next=await reader.read();
      if(next.done)break;
      if(!(next.value instanceof Uint8Array)||!next.value.length||count+next.value.length>bytes.length)throw Error("bounded_chunk_size");
      bytes.set(next.value,count);
      count+=next.value.length;
    }
  }catch(error){await reader.cancel().catch(()=>{});throw error;}
  finally{reader.releaseLock();}
  if(count!==bytes.length||hex(await crypto.subtle.digest("SHA-256",bytes))!==digest)throw Error("bounded_chunk_digest_mismatch");
  return bytes;
}
// Only this entry's stage can be written, never an arbitrary key.
export async function stageChunk(deps: ChunkDeps, raw: unknown, body: Uint8Array) {
  const {s,current}=await context(deps,raw);
  if(!(body instanceof Uint8Array)||body.byteLength!==s.chunkBytes)throw Error("bounded_chunk_size");
  const stable=Uint8Array.from(body);
  if(hex(await crypto.subtle.digest("SHA-256",stable))!==s.chunkSHA256)throw Error("bounded_chunk_digest_mismatch");
  await current();
  const result=await deps.staging.put(s.stageRef,stable,options(s));
  const record=result??await deps.staging.head(s.stageRef);
  if(!evidence(record,s.stageRef,s))throw Error("bounded_chunk_stage_mismatch");
  await current();
  return {scope:s,created:result!==null};
}
// A lost provider ACK is recovered by HEAD on a new, independently authorized
// call. It does not re-upload the full object or report a publication receipt.
export async function promoteChunk(deps: ChunkDeps, raw: unknown) {
  const {s,current}=await context(deps,raw);
  const existing=await deps.immutable.head(s.immutableRef);
  if(existing){
    if(!evidence(existing,s.immutableRef,s))throw Error("bounded_chunk_immutable_mismatch");
    await current();
    return {scope:s,created:false};
  }
  const bytes=await checkedBytes(await deps.staging.get(s.stageRef),s.stageRef,s,deps.signal);
  await current();
  const result=await deps.immutable.put(s.immutableRef,bytes,options(s));
  const record=result??await deps.immutable.head(s.immutableRef);
  if(!evidence(record,s.immutableRef,s))throw Error("bounded_chunk_immutable_mismatch");
  await current();
  return {scope:s,created:result!==null};
}
// Kept as a separate operation: verify actual bytes, not custom metadata.
// Durable authority must persist and fence each index before committing a
// final signed manifest; this evidence is NOT an immutable publication receipt.
export async function verifyChunk(deps: ChunkDeps, raw: unknown) {
  const {s,current}=await context(deps,raw);
  await checkedBytes(await deps.immutable.get(s.immutableRef),s.immutableRef,s,deps.signal);
  await current();
  return {scope:s,verified:true as const};
}


// A distinct read-only capability. It cannot see staging or write either
// bucket. The trusted recipient lease is validated before and after reading
// the exact committed chunk, including independent byte digest verification.
export async function readImmutableChunk({immutable,authorize,signal}:{
  immutable:Pick<R2Bucket,"get">,
  authorize:(entry:Readonly<ChunkIdentity>)=>unknown,
  signal?:AbortSignal,
}, raw:unknown):Promise<Uint8Array> {
  const limit=CHUNK_AGGREGATE_LIMIT,s=Object.freeze(canonical(raw,limit));
  const current=async()=>{
    signal?.throwIfAborted();
    if(JSON.stringify(canonical(await authorize(s),limit))!==JSON.stringify(s))throw reject();
  };
  if(!immutable||typeof immutable.get!=="function"||typeof authorize!=="function")throw reject();
  await current();
  const bytes=await checkedBytes(await immutable.get(s.immutableRef),s.immutableRef,s,signal);
  await current();
  return bytes;
}
