// Private named service binding only. No default fetch handler or public RPC.
import {WorkerEntrypoint} from 'cloudflare:workers';
import {createLogicalStorage} from './logical-storage.ts';
import type {Blob} from './logical-sync.ts';
interface Env { LOGICAL_IMMUTABLE:R2Bucket; LOGICAL_SYNC_GRAPH_ID?:string; LOGICAL_LEASE_VERIFIER?:{authorizeLease(lease:string,blob:Blob,operation:'publish'|'read',revisionId:string):Promise<unknown>} }
export class PrivateLogicalStorage extends WorkerEntrypoint<Env>{
 #adapter(){if(!this.env.LOGICAL_SYNC_GRAPH_ID||!this.env.LOGICAL_IMMUTABLE||typeof this.env.LOGICAL_LEASE_VERIFIER?.authorizeLease!=='function')throw Error('logical_storage_unconfigured');return createLogicalStorage(this.env.LOGICAL_IMMUTABLE,(...args)=>this.env.LOGICAL_LEASE_VERIFIER!.authorizeLease(...args),this.env.LOGICAL_SYNC_GRAPH_ID);}
 put(blob:Blob,lease:string,body:Uint8Array){return this.#adapter().put(blob,lease,body);}
 read(blob:Blob,lease:string){return this.#adapter().read(blob,lease);}
}
