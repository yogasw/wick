// Private v2 lab/provider seam. Returns evidence, not authority to publish.
import {streamCipherLimit,STREAM_FORMAT} from "./stream-multipart.ts";
import type {DigestAccumulator} from "./stream-multipart.ts";

export interface PromotionScope {
  format: string, workspace: string, dataset: string, sender: string, receiver: string,
  snapshotId: string, keyId: string, keyEpoch: number, generation: number, expectedGeneration: number,
  plainBytes: number, cipherBytes: number, cipherSHA256: string, stageRef: string, immutableRef: string,
}
export interface PromotionDeps {
  staging: Pick<R2Bucket, "get">,
  // Promotion always uses a streaming conditional create. Model exactly
  // that capability, including a null result for a rejected condition.
  dest: Pick<R2Bucket, "get"> & {
    put(key:string, body:ReadableStream, options:R2PutOptions & {onlyIf:Headers|R2Conditional}):Promise<R2Object|null>
  },
  authorize: (scope: Readonly<PromotionScope>) => unknown,
  fixedLength?: (n: number) => { readable: ReadableStream, writable: WritableStream },
  newDigest?: () => DigestAccumulator,
  signal?: AbortSignal,
  maxCipherBytes?: number,
}
export interface PromotionResult { immutableRef: string, scope: Readonly<PromotionScope>, created: boolean }
type Recorded = { key: string, size: number, customMetadata?: Record<string, string> };

const component=/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/u;
const uuid=/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/u;
const digest=/^[a-f0-9]{64}$/u;
const fail=()=>new Error("v2_promotion_not_authorized");
const hex=(b: ArrayBuffer): string=>Array.from(new Uint8Array(b),v=>v.toString(16).padStart(2,"0")).join("");

function canonical(raw: any, limit: number): PromotionScope {
  const {format,workspace,dataset,sender,receiver,snapshotId,keyId,keyEpoch,generation,expectedGeneration,plainBytes,cipherBytes,cipherSHA256,stageRef}=raw??{};
  if(format!==STREAM_FORMAT ||
    ![workspace,dataset,sender,receiver,snapshotId,keyId].every(v=>typeof v==="string"&&component.test(v)) ||
    ![keyEpoch,generation,plainBytes,cipherBytes].every(v=>Number.isSafeInteger(v)&&v>0) ||
    keyEpoch>0xffffffff || expectedGeneration!==generation-1 ||
    cipherBytes<=plainBytes || cipherBytes>limit ||
    cipherBytes>plainBytes+Math.floor(plainBytes/50)+1024 ||
    typeof cipherSHA256!=="string" || !digest.test(cipherSHA256) ||
    typeof stageRef!=="string") throw fail();
  const prefix=["wick-snapshot-stream-stage","v2",workspace,sender,receiver,""].join("/");
  if(!stageRef.startsWith(prefix)||!uuid.test(stageRef.slice(prefix.length))) throw fail();
  const immutableRef=["wick-snapshot-stream-immutable","v2",workspace,dataset,sender,receiver,
    String(generation),String(keyEpoch),cipherSHA256].join("/");
  if (Object.hasOwn(raw,"immutableRef") && raw.immutableRef!==immutableRef) throw fail();
  return {format,workspace,dataset,sender,receiver,snapshotId,keyId,keyEpoch,generation,expectedGeneration,plainBytes,cipherBytes,cipherSHA256,stageRef,immutableRef};
}

function shape(record: Recorded | null | undefined, ref: string, scope: PromotionScope): record is Recorded {
  return record?.key===ref && record.size===scope.cipherBytes &&
    record.customMetadata?.format===scope.format &&
    record.customMetadata?.digest===scope.cipherSHA256;
}

async function verifyReadback(dest: Pick<R2Bucket, "get">, scope: PromotionScope, newDigest: () => DigestAccumulator, signal?: AbortSignal): Promise<void> {
  const found=await dest.get(scope.immutableRef);
  if(!shape(found,scope.immutableRef,scope) ||
      !(found!.checksums?.sha256 instanceof ArrayBuffer) ||
      hex(found!.checksums.sha256)!==scope.cipherSHA256 || !found!.body?.getReader) {
    try { await found?.body?.cancel(); } catch { /* storage owns teardown */ }
    throw new Error("v2_promotion_readback_metadata_mismatch");
  }
  const h=newDigest();
  void h.digest.catch(()=>{});
  let size=0;
  const bound=new TransformStream<unknown, Uint8Array>({transform(chunk,c){
    if(!(chunk instanceof Uint8Array) || chunk.byteLength===0 ||
        size+chunk.byteLength>scope.cipherBytes) throw new Error("v2_promotion_readback_size");
    size+=chunk.byteLength;
    c.enqueue(chunk);
  }});
  await found!.body.pipeThrough(bound).pipeTo(h,{signal});
  if(size!==scope.cipherBytes || hex(await h.digest)!==scope.cipherSHA256) {
    throw new Error("v2_promotion_readback_mismatch");
  }
}

// authorize must recheck independently authenticated source, exact grant and
// destination retention; this module cannot prove actual retention or policy.
export async function promoteV2({staging,dest,authorize,
    fixedLength = n=>new FixedLengthStream(n),
    newDigest = ()=>new crypto.DigestStream("SHA-256"), signal, maxCipherBytes}: PromotionDeps, requested: unknown): Promise<PromotionResult> {
  if(staging===dest || typeof staging?.get!=="function" || typeof dest?.get!=="function" ||
      typeof dest?.put!=="function" || typeof authorize!=="function") throw fail();
  const limit=streamCipherLimit(maxCipherBytes);
  const s=Object.freeze(canonical(requested,limit));
  const current=async()=>{
    signal?.throwIfAborted();
    const approved=await authorize(s) as {immutableRef?: unknown} | null | undefined;
    if(!approved || approved.immutableRef!==s.immutableRef ||
       JSON.stringify(canonical(approved,limit))!==JSON.stringify(s)) throw fail();
  };
  await current();
  const source=await staging.get(s.stageRef);
  if(!shape(source,s.stageRef,s)||!source!.body?.pipeTo){
    try { await source?.body?.cancel(); } catch { /* storage owns teardown */ }
    throw new Error("v2_promotion_stage_mismatch");
  }
  try { await current(); } catch(e) {
    try { await source!.body.cancel(); } catch { /* storage owns teardown */ }
    throw e;
  }
  const transport=fixedLength(s.cipherBytes);
  const local=new AbortController();
  const useSignal=signal ? AbortSignal.any([signal,local.signal]) : local.signal;
  const piped=source!.body.pipeTo(transport.writable,{signal:useSignal});
  void piped.catch(()=>{});
  // A rejected condition need not consume the transport body. Cancel the
  // readable side when available so pending backpressure can unwind; an
  // opaque provider holding a reader must own its own deadline/cleanup.
  const stopPipe=async()=>{
    if(!transport.readable.locked)await transport.readable.cancel().catch(()=>{});
    local.abort();
  };
  let written: R2Object | null;
  try {
    written=await dest.put(s.immutableRef,transport.readable,{
      onlyIf:new Headers({"If-None-Match":"*"}),
      sha256:s.cipherSHA256,
      httpMetadata:{contentType:"application/octet-stream"},
      customMetadata:{format:s.format,digest:s.cipherSHA256},
    });
  } catch(error){
    await stopPipe();
    // On a lost provider ACK, a retry reconciles by conditional create and
    // authenticated read-back. This invocation never returns a receipt.
    throw new Error("v2_promotion_commit_uncertain",{cause:error});
  }
  if(!written) {
    await stopPipe();
  } else {
    await piped;
    if(!shape(written,s.immutableRef,s))throw new Error("v2_promotion_receipt_mismatch");
  }
  await current();
  await verifyReadback(dest,s,newDigest,signal);
  await current();
  return {immutableRef:s.immutableRef,scope:s,created:Boolean(written)};
}
