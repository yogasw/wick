// Bind to private Security coordinator only. Reuses existing immutable bucket.
import {WorkerEntrypoint} from 'cloudflare:workers';
import {createPhysicalStorage} from './physical-delta-storage.ts';
interface Env {
  PHYSICAL_DELTA_ENABLED?:string;
  SYNC_AUTHORITY_GRAPH_ID?:string;
  IMMUTABLE:R2Bucket;
  PHYSICAL_DELTA_LEASE?:{authorizePhysicalStorage(lease:string,raw:string,op:'publish'|'read'):Promise<boolean>};
}
export class PrivatePhysicalDeltaStorage extends WorkerEntrypoint<Env>{
  #adapter(){
    const e=this.env;
    if(e.PHYSICAL_DELTA_ENABLED!=='true'||!e.SYNC_AUTHORITY_GRAPH_ID||!e.IMMUTABLE||!e.PHYSICAL_DELTA_LEASE)throw Error('physical_delta_unavailable');
    return createPhysicalStorage(e.IMMUTABLE,e.SYNC_AUTHORITY_GRAPH_ID,(...args)=>e.PHYSICAL_DELTA_LEASE!.authorizePhysicalStorage(...args));
  }
  put(raw:string,lease:string,body:Uint8Array){return this.#adapter().put(raw,lease,body);}
  read(raw:string,lease:string){return this.#adapter().read(raw,lease);}
}
