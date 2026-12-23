// Private R2 capability. No default fetch handler. The binding receives only
// a short scoped lease, never node token, policy administration, or signer.
import {WorkerEntrypoint} from "cloudflare:workers";
import {stageChunk,promoteChunk,verifyChunk,CHUNK_AGGREGATE_LIMIT} from "./bounded-chunk.ts";
type Phase="stage"|"promote"|"verify";
interface Env {
  STAGING:R2Bucket;
  IMMUTABLE:R2Bucket;
  CHUNK_LEASE_VERIFIER?:{authorizeLease(lease:string,entry:unknown,phase:Phase):Promise<unknown>};
}
export class PrivateChunkStorage extends WorkerEntrypoint<Env> {
  async transfer(phase:Phase,entry:unknown,lease:string,body?:Uint8Array) {
    if(typeof this.env.CHUNK_LEASE_VERIFIER?.authorizeLease!=="function")throw Error("chunk_storage_unconfigured");
    const deps={staging:this.env.STAGING,immutable:this.env.IMMUTABLE,maxCipherBytes:CHUNK_AGGREGATE_LIMIT,
      authorize:(scope:unknown)=>this.env.CHUNK_LEASE_VERIFIER!.authorizeLease(lease,scope,phase)};
    if(phase==="stage"&&body instanceof Uint8Array)return stageChunk(deps,entry,body);
    if(phase==="promote"&&body===undefined)return promoteChunk(deps,entry);
    if(phase==="verify"&&body===undefined)return verifyChunk(deps,entry);
    throw Error("chunk_storage_operation_invalid");
  }
}
