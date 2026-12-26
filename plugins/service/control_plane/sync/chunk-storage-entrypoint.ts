// Private R2 capability. No default fetch handler. The binding receives only
// a short scoped lease, never node token, policy administration, or signer.
import {WorkerEntrypoint} from "cloudflare:workers";
import {stageChunk,promoteChunk,verifyChunk,CHUNK_AGGREGATE_LIMIT,readBoundedCiphertext} from "./bounded-chunk.ts";
import {parseEnvelopeScope,envelopeReplicaRef,validEnvelopeBytes,KEY_ENVELOPE_MIN,KEY_ENVELOPE_LIMIT} from "./key-envelope-registry.ts";
type Phase="stage"|"promote"|"verify";
interface Env {
  STAGING:R2Bucket;
  IMMUTABLE:R2Bucket;
  // Only the private registry's committed-envelope capability grants
  // permission to mirror an already approved opaque ciphertext.
  KEY_ENVELOPE_REPLICA_AUTHORITY?:{committed(scope:unknown):Promise<boolean>};
  CHUNK_LEASE_VERIFIER?:{authorizeLease(lease:string,entry:unknown,phase:Phase):Promise<unknown>};
}
// A separately bound private capability. No grant issuance, arbitrary object
// path, or raw key access; it can only persist or verify the exact authorized
// encrypted envelope. The primary chunk transport remains unchanged.
export class PrivateKeyEnvelopeStorage extends WorkerEntrypoint<Env>{
  async mirror(raw:unknown,body:Uint8Array){
    const scope=parseEnvelopeScope(raw);
    if(!(body instanceof Uint8Array)||body.byteLength<KEY_ENVELOPE_MIN||body.byteLength>KEY_ENVELOPE_LIMIT)throw Error("key_envelope_replica_denied");
    const stable=Uint8Array.from(body);
    if(!await validEnvelopeBytes(scope,stable)||await this.env.KEY_ENVELOPE_REPLICA_AUTHORITY?.committed(scope)!==true)throw Error("key_envelope_replica_denied");
    const ref=await envelopeReplicaRef(scope);
    await this.env.IMMUTABLE.put(ref,stable,{
      onlyIf:new Headers({"If-None-Match":"*"}),sha256:scope.envelopeSHA256,
      httpMetadata:{contentType:"application/octet-stream"},
      customMetadata:{format:"wick-key-envelope-v1",digest:scope.envelopeSHA256}
    });
    if(!await this.verify(scope))throw Error("key_envelope_replica_missing");
    return {verified:true as const};
  }
  async verify(raw:unknown){
    const scope=parseEnvelopeScope(raw);
    if(await this.env.KEY_ENVELOPE_REPLICA_AUTHORITY?.committed(scope)!==true)throw Error("key_envelope_replica_denied");
    const ref=await envelopeReplicaRef(scope),object=await this.env.IMMUTABLE.get(ref);
    if(!object)return false;
    if(object.key!==ref||!Number.isSafeInteger(object.size)||object.size<KEY_ENVELOPE_MIN||object.size>KEY_ENVELOPE_LIMIT||
      object.customMetadata?.format!=="wick-key-envelope-v1"||object.customMetadata?.digest!==scope.envelopeSHA256){
      await object.body.cancel().catch(()=>{});
      throw Error("key_envelope_replica_metadata");
    }
    await readBoundedCiphertext(object.body,object.size,scope.envelopeSHA256);
    if(await this.env.KEY_ENVELOPE_REPLICA_AUTHORITY?.committed(scope)!==true)throw Error("key_envelope_replica_denied");
    return true;
  }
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
