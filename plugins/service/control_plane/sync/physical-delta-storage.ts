// Private immutable R2 adapter; no bucket enumeration, delete, or raw grant.
import {parsePhysicalManifest,physicalCipherLimit} from './physical-delta-authority.ts';
import {physicalHex} from './physical-delta-policy.ts';
type Operation='publish'|'read';
type LeaseVerifier=(lease:string,manifest:string,operation:Operation)=>Promise<boolean>;
type Bucket={
  put(key:string,body:Uint8Array,options:{onlyIf:Headers,sha256:string}):Promise<unknown>;
  get(key:string):Promise<{size:number,arrayBuffer():Promise<ArrayBuffer>}|null>;
};
const deny=()=>Error('physical_delta_storage_denied');
export async function physicalObject(manifest:string){
  const m=parsePhysicalManifest(manifest);
  return 'physical-delta/v1/'+m.graphId+'/'+await physicalHex(manifest);
}
export function createPhysicalStorage(bucket:Bucket,graph:string,verifyLease:LeaseVerifier){
  if(!/^[a-f0-9]{64}$/u.test(graph))throw deny();
  async function check(raw:string,lease:string,operation:Operation){
    const m=parsePhysicalManifest(raw);
    if(m.graphId!==graph||m.cipherBytes>physicalCipherLimit||typeof lease!=='string'||!/^[a-f0-9-]{36}$/u.test(lease)||
      await verifyLease(lease,raw,operation)!==true)throw deny();
    return m;
  }
  async function exactRead(raw:string,lease:string,operation:Operation){
    const m=await check(raw,lease,operation),object=await physicalObject(raw);
    const r=await bucket.get(object);
    if(!r||r.size!==m.cipherBytes)throw deny();
    const bytes=new Uint8Array(await r.arrayBuffer());
    if(bytes.length!==m.cipherBytes||await physicalHex(bytes)!==m.cipherSHA256)throw deny();
    await check(raw,lease,operation);
    return bytes;
  }
  async function put(raw:string,lease:string,input:Uint8Array){
    const m=await check(raw,lease,'publish'),object=await physicalObject(raw);
    if(!(input instanceof Uint8Array)||input.length!==m.cipherBytes)throw deny();
    const body=Uint8Array.from(input);
    if(await physicalHex(body)!==m.cipherSHA256)throw deny();
    await check(raw,lease,'publish');
    await bucket.put(object,body,{onlyIf:new Headers({'If-None-Match':'*'}),sha256:m.cipherSHA256});
    await exactRead(raw,lease,'publish');
    return {object,cipherBytes:m.cipherBytes,cipherSHA256:m.cipherSHA256,verified:true as const};
  }
  return {put,read:(raw:string,lease:string)=>exactRead(raw,lease,'read')};
}
