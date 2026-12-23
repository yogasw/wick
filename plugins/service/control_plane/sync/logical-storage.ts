// Private R2 adapter. A short exact coordinator lease is required before and
// after each immutable put/read. This module has no list/delete/public access.
import type {Blob,StorageProof} from './logical-sync.ts';
type VerifyLease=(lease:string,blob:Blob,operation:'publish'|'read',revisionId:string)=>Promise<unknown>;
export interface LogicalBucket {
 put(key:string,body:Uint8Array,options:{onlyIf:Headers,sha256:string}):Promise<unknown>;
 get(key:string):Promise<{size:number,arrayBuffer():Promise<ArrayBuffer>}|null>;
}
const denied=()=>Error('logical_storage_not_authorized');
const sha=async(b:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',b)),x=>x.toString(16).padStart(2,'0')).join('');
function scope(blob:Blob,graph:string):string{
 if(!blob||!['content','envelope'].includes(blob.kind)||!Number.isSafeInteger(blob.bytes)||blob.bytes<1||blob.bytes>(blob.kind==='content'?32768:4096)||!/^[0-9a-f]{64}$/u.test(blob.sha256))throw denied();
 const m=/^logical\/v1\/([0-9a-f]{64})\/([0-9a-f]{64})\/(content|recipient\/[A-Za-z0-9._-]{1,128})$/u.exec(blob.object);
 if(!m||m[1]!==graph||((m[3]==='content')!==(blob.kind==='content')))throw denied();return m[2];
}
export function createLogicalStorage(bucket:LogicalBucket,verify:VerifyLease,graph:string){
 if(!/^[0-9a-f]{64}$/u.test(graph))throw denied();
 async function authorize(b:Blob,l:string,operation:'publish'|'read'){const revision=scope(b,graph);if(typeof l!=='string'||!l||await verify(l,b,operation,revision)!==true)throw denied();}
 async function exactRead(b:Blob){const object=await bucket.get(b.object);if(!object||object.size!==b.bytes)throw denied();const raw=new Uint8Array(await object.arrayBuffer());if(raw.length!==b.bytes||await sha(raw)!==b.sha256)throw denied();return raw;}
 async function put(b:Blob,l:string,input:Uint8Array):Promise<StorageProof>{await authorize(b,l,'publish');if(!(input instanceof Uint8Array)||input.length!==b.bytes)throw denied();const body=input.slice();if(await sha(body)!==b.sha256)throw denied();await authorize(b,l,'publish');await bucket.put(b.object,body,{onlyIf:new Headers({'If-None-Match':'*'}),sha256:b.sha256});await authorize(b,l,'publish');await exactRead(b);await authorize(b,l,'publish');return {...b,verified:true};}
 async function read(b:Blob,l:string){await authorize(b,l,'read');const data=await exactRead(b);await authorize(b,l,'read');return data;}
 return {put,read};
}
