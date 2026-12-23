// Private immutable reader. No staging binding, writer, grant issuance,
// signer or public HTTP route. Only a scoped recipient read lease works.
import {WorkerEntrypoint} from "cloudflare:workers";
import {readImmutableChunk} from "./bounded-chunk.ts";
interface Env {
  IMMUTABLE:R2Bucket;
  CHUNK_READ_LEASE_VERIFIER?:{authorizeReadLease(lease:string,entry:unknown):Promise<unknown>};
}
export class PrivateChunkReader extends WorkerEntrypoint<Env>{
  async read(entry:unknown,lease:string){
    if(typeof this.env.CHUNK_READ_LEASE_VERIFIER?.authorizeReadLease!=="function")throw Error("chunk_reader_unconfigured");
    return readImmutableChunk({immutable:this.env.IMMUTABLE,
      authorize:scope=>this.env.CHUNK_READ_LEASE_VERIFIER!.authorizeReadLease(lease,scope)},entry);
  }
}
