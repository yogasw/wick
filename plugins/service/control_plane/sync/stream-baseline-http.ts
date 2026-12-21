// Private adapter only. Do not bind this to a public Worker, a public
// bucket, or the legacy bounded-snapshot route.
import {stageMultipart, streamCipherLimit, STREAM_FORMAT} from "./stream-multipart.ts";
import {promoteV2} from "./stream-promotion.ts";
import type {DigestAccumulator, StageBucket} from "./stream-multipart.ts";
import type {PromotionDeps, PromotionResult} from "./stream-promotion.ts";

export interface BaselineMetadata {
  format: string, workspace: string, sender: string, receiver: string, dataset: string,
  snapshotId: string, keyId: string, keyEpoch: number, generation: number,
  expectedGeneration: number, plainBytes: number, cipherBytes: number, cipherSHA256: string,
}
export interface BaselineLease { requireCurrent(scope: Readonly<BaselineMetadata>): Promise<unknown> }
export interface BaselineAuthRequest {
  method: string, url: string, metadata: string | null, proof: string | null,
  scope: Readonly<BaselineMetadata>, signal: AbortSignal,
}
export interface BaselineHandlerOptions {
  endpoint: string,
  authenticate: (request: BaselineAuthRequest) => Promise<BaselineLease | null | undefined>,
  // Receipts come back from the trusted authority but are still checked field by field.
  findReceipt: (scope: Readonly<BaselineMetadata>, signal: AbortSignal) => Promise<unknown>,
  commitReceipt: (scope: Readonly<BaselineMetadata>, verified: PromotionResult, lease: BaselineLease,
    signal: AbortSignal) => Promise<unknown>,
  staging: StageBucket & Pick<R2Bucket, "get">,
  immutable: Pick<R2Bucket, "get" | "put">,
  maxCipherBytes?: number,
  digest?: () => DigestAccumulator,
  fixedLength?: PromotionDeps["fixedLength"],
}

const component=/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/u;
const hex=/^[a-f0-9]{64}$/u;
const proofRx=/^[ -~]{1,4096}$/u;
const metadataRx=/^[A-Za-z0-9_-]{1,2048}$/u;
const json=(obj: unknown,status=200,headers: Record<string, string>={})=>new Response(JSON.stringify(obj),{status,
  headers:{"content-type":"application/json","cache-control":"no-store",...headers}});
const reject=()=>json({error:"baseline_not_authorized"},403);

function parseMetadata(encoded: string | null,limit: number): Readonly<BaselineMetadata> {
  if (!metadataRx.test(encoded ?? "")) throw Error("invalid metadata");
  const padded=encoded!.replaceAll("-","+").replaceAll("_","/").padEnd(Math.ceil(encoded!.length/4)*4,"=");
  const raw=atob(padded);
  if(btoa(raw).replaceAll("+","-").replaceAll("/","_").replace(/=+$/u,"")!==encoded) throw Error("invalid metadata encoding");
  const {format,workspace,sender,receiver,dataset,snapshotId,keyId,keyEpoch,generation,
    expectedGeneration,plainBytes,cipherBytes,cipherSHA256}=JSON.parse(raw) as Record<string, any>;
  if(format!==STREAM_FORMAT||
    ![workspace,sender,receiver,dataset,snapshotId,keyId].every(x=>typeof x==="string"&&component.test(x))||
    ![keyEpoch,generation,plainBytes,cipherBytes].every(x=>Number.isSafeInteger(x)&&x>0)||
    keyEpoch>0xffffffff||expectedGeneration!==generation-1||cipherBytes<=plainBytes||cipherBytes>limit||
    cipherBytes>plainBytes+Math.floor(plainBytes/50)+1024||typeof cipherSHA256!=="string"||
    !hex.test(cipherSHA256)) throw Error("invalid metadata fields");
  const exact={format,workspace,sender,receiver,dataset,snapshotId,keyId,keyEpoch,generation,
    expectedGeneration,plainBytes,cipherBytes,cipherSHA256};
  if(raw!==JSON.stringify(exact)) throw Error("noncanonical private baseline metadata");
  return Object.freeze(exact);
}

function expectedRef(m: Readonly<BaselineMetadata>): string {
  return ["wick-snapshot-stream-immutable","v2",m.workspace,m.dataset,m.sender,m.receiver,
    String(m.generation),String(m.keyEpoch),m.cipherSHA256].join("/");
}

function protectedReceipt(record: any,m: Readonly<BaselineMetadata>) {
  const {grant,signature}=record??{};
  const s=grant?.scope;
  const now=Math.floor(Date.now()/1000);
  if(!Number.isSafeInteger(grant?.issued_at_unix)||!Number.isSafeInteger(grant?.expires_at_unix)||
    grant.issued_at_unix>now||grant.expires_at_unix<=now||grant.expires_at_unix-grant.issued_at_unix>900||
    grant?.format!==m.format||grant.storage_ref!==expectedRef(m)||grant.generation!==m.generation||
    grant.expected_generation!==m.expectedGeneration||grant.key_epoch!==m.keyEpoch||
    grant.cipher_bytes!==m.cipherBytes||grant.cipher_sha256!==m.cipherSHA256||
    s?.Workspace!==m.workspace||s?.Sender!==m.sender||s?.Receiver!==m.receiver||s?.Dataset!==m.dataset||
    s?.SnapshotID!==m.snapshotId||s?.KeyID!==m.keyId||s?.PlainBytes!==m.plainBytes||
    typeof signature!=="string"||!/^[A-Za-z0-9+/]{1,108}={0,2}$/u.test(signature)) {
    throw Error("receipt does not match exact baseline");
  }
  // The source independently verifies signature/expiry. Only a durable
  // verified-publication receipt returned by the trusted authority is input.
  return {grant:{format:grant.format,storage_ref:grant.storage_ref,expected_generation:grant.expected_generation,
    scope:{Workspace:s.Workspace,Sender:s.Sender,Receiver:s.Receiver,SnapshotID:s.SnapshotID,Dataset:s.Dataset,
      KeyID:s.KeyID,PlainBytes:s.PlainBytes},
    generation:grant.generation,key_epoch:grant.key_epoch,cipher_bytes:grant.cipher_bytes,cipher_sha256:grant.cipher_sha256,
    issued_at_unix:grant.issued_at_unix,expires_at_unix:grant.expires_at_unix},signature};
}

// authenticate verifies a fresh proof bound to the exact method, URL and
// metadata. It returns a lease whose requireCurrent() rechecks current
// source/recipient/epoch/registration policy (returning literal true only on
// success) without replaying that proof.
// findReceipt MUST return null only for authoritative absence, not on outage.
// commitReceipt must monotonic-CAS an immutable promoted grant and sign or
// return the existing idempotent receipt. Never reflect user data as policy.
export function privateBaselineHandler({endpoint,authenticate,findReceipt,commitReceipt,
    staging,immutable,maxCipherBytes,digest,fixedLength}: BaselineHandlerOptions): (request: Request) => Promise<Response> {
  const base=new URL(endpoint);
  const limit=streamCipherLimit(maxCipherBytes);
  if(base.protocol!=="https:"||base.username||base.password||base.search||base.hash||
    base.pathname==="/"||base.pathname.endsWith("/")||
    ![authenticate,findReceipt,commitReceipt].every(x=>typeof x==="function")||!staging||!immutable||(staging as unknown)===immutable) {
    throw Error("invalid private baseline configuration");
  }
  return async (request: Request): Promise<Response>=>{
    const isLookup=request.method==="POST"&&request.url===base.href+"/receipt";
    const isUpload=request.method==="PUT"&&request.url===base.href+"/ciphertext";
    if(!isLookup&&!isUpload) return json({error:"not_found"},404);
    const metadata=request.headers.get("Wick-Baseline-Metadata");
    const proof=request.headers.get("Wick-Baseline-Proof");
    let m!: Readonly<BaselineMetadata>, lease: BaselineLease | null | undefined, current!: () => Promise<void>;
    try {
      if(!proofRx.test(proof??"")||(isLookup&&request.body!==null)) return reject();
      m=parseMetadata(metadata,limit);
      if(isUpload&&(request.headers.get("content-type")!=="application/octet-stream"||
        request.headers.get("content-length")!==String(m.cipherBytes)||!request.body)) return reject();
      lease=await authenticate({method:request.method,url:request.url,metadata,proof,scope:m,signal:request.signal});
      if(typeof lease?.requireCurrent!=="function") return reject();
      current=async()=>{
        request.signal.throwIfAborted();
        if(await lease!.requireCurrent(m)!==true) throw Error("baseline lease is no longer current");
      };
      await current();
    } catch {return reject();}
    try {
      const existing=await findReceipt(m,request.signal);
      await current();
      if(existing!==null) return json(protectedReceipt(existing,m));
      if(isLookup) return json({status:"absent"},404,{"Wick-Baseline-Status":"absent"});
      const staged=await stageMultipart({bucket:staging,
        authorize:async scope=>{await current(); return scope;},digest,
        signal:request.signal,maxCipherBytes:limit},m,request.body!);
      const verified=await promoteV2({staging,dest:immutable,
        authorize:async scope=>{await current(); return scope;},fixedLength,newDigest:digest,
        signal:request.signal,maxCipherBytes:limit},{...m,stageRef:staged.key});
      await current();
      const receipt=await commitReceipt(m,verified,lease!,request.signal);
      await current();
      return json(protectedReceipt(receipt,m));
    } catch {
      // Missing authorization, provider ambiguity or receipt mismatch is not
      // absence. No marker, credentials, partial results or metadata escape.
      return json({error:"baseline_unavailable"},503);
    }
  };
}
