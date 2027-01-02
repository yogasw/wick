// Private R2 capability. No default fetch handler. The binding receives only
// a short scoped lease, never node token, policy administration, or signer.
import {WorkerEntrypoint} from "cloudflare:workers";
import {stageChunk,promoteChunk,verifyChunk,pruneStagingChunks,pruneSupersededChunks,CHUNK_AGGREGATE_LIMIT} from "./bounded-chunk.ts";
import {createPrivateEnvelopeReplica,createRebaselineEnvelopeReplica} from "./key-envelope-storage.ts";
type Phase="stage"|"promote"|"verify";
interface Env {
  STAGING:R2Bucket;
  IMMUTABLE:R2Bucket;
  // Only the private registry's committed-envelope capability grants
  // permission to mirror an already approved opaque ciphertext.
  KEY_ENVELOPE_REPLICA_AUTHORITY?:{committed(scope:unknown):Promise<boolean>;
      mirrorWritable(scope:unknown):Promise<boolean>;
      rebaselineCommitted?(approval:unknown,scope:unknown):Promise<boolean>};
  CHUNK_LEASE_VERIFIER?:{authorizeLease(lease:string,entry:unknown,phase:Phase):Promise<unknown>};
}
// A separately bound private capability. No grant issuance, arbitrary object
// path, or raw key access; it can only persist or verify the exact authorized
// encrypted envelope. The primary chunk transport remains unchanged.
export class PrivateKeyEnvelopeStorage extends WorkerEntrypoint<Env>{
  rebaselineReady(){return !!this.env.IMMUTABLE&&typeof this.env.KEY_ENVELOPE_REPLICA_AUTHORITY?.rebaselineCommitted==="function";}

  mirrorRebaseline(approval:unknown,scope:unknown,bytes:Uint8Array){
    if(typeof this.env.KEY_ENVELOPE_REPLICA_AUTHORITY?.rebaselineCommitted!=="function")throw Error("rebaseline_unavailable");
    return createRebaselineEnvelopeReplica(this.env.IMMUTABLE,(a,s)=>
      this.env.KEY_ENVELOPE_REPLICA_AUTHORITY!.rebaselineCommitted!(a,s)).mirror(approval,scope,bytes);
  }
  verifyRebaseline(approval:unknown,scope:unknown){
    if(typeof this.env.KEY_ENVELOPE_REPLICA_AUTHORITY?.rebaselineCommitted!=="function")throw Error("rebaseline_unavailable");
    return createRebaselineEnvelopeReplica(this.env.IMMUTABLE,(a,s)=>
      this.env.KEY_ENVELOPE_REPLICA_AUTHORITY!.rebaselineCommitted!(a,s)).verify(approval,scope);
  }

  mirror(raw:unknown,body:Uint8Array){
    return createPrivateEnvelopeReplica(this.env.IMMUTABLE,
      async scope=>await this.env.KEY_ENVELOPE_REPLICA_AUTHORITY?.committed(scope)===true,
      async scope=>await this.env.KEY_ENVELOPE_REPLICA_AUTHORITY?.mirrorWritable(scope)===true).mirror(raw,body);
  }
  verify(raw:unknown){
    return createPrivateEnvelopeReplica(this.env.IMMUTABLE,
      async scope=>await this.env.KEY_ENVELOPE_REPLICA_AUTHORITY?.committed(scope)===true,
      async scope=>await this.env.KEY_ENVELOPE_REPLICA_AUTHORITY?.mirrorWritable(scope)===true).verify(raw);
  }
  verifyDiagnostic(raw:unknown){
    return createPrivateEnvelopeReplica(this.env.IMMUTABLE,
      async scope=>await this.env.KEY_ENVELOPE_REPLICA_AUTHORITY?.committed(scope)===true,
      async scope=>await this.env.KEY_ENVELOPE_REPLICA_AUTHORITY?.mirrorWritable(scope)===true).verifyDiagnostic(raw);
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
  // Cleanup only: fixed key prefixes, workspace-scoped, dry run by default.
  // The caller (chunk authority) supplies the retained manifest set.
  pruneStaging(workspace:string,opts?:{dryRun?:boolean;maxAgeMs?:number}){
    return pruneStagingChunks(this.env.STAGING,workspace,{dryRun:opts?.dryRun!==false,...(opts?.maxAgeMs?{maxAgeMs:opts.maxAgeMs}:{})});
  }
  pruneSuperseded(workspace:string,keep:string[],opts?:{dryRun?:boolean}){
    if(this.env.STAGING===this.env.IMMUTABLE)throw Error("chunk_storage_unconfigured");
    return pruneSupersededChunks(this.env.IMMUTABLE,workspace,keep,{dryRun:opts?.dryRun!==false});
  }
}
