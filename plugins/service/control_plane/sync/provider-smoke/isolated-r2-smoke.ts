// TEST ONLY. No HTTP handler, no generic grant authority, no live data or
// production binding. Scheduled invocation runs the actual immutable adapter
// against only a fresh, exact synthetic graph. The success marker is itself
// an immutable opaque fixture, written only after all assertions pass.
import {createLogicalStorage} from '../logical-storage.ts';
import type {LogicalBucket} from '../logical-storage.ts';
import type {Blob} from '../logical-sync.ts';
export const SMOKE_WORKER='wick-cp-logical-lab-r2-smoke';
export const SMOKE_BUCKET='wick-controlplane-immutable-staging';
export type SmokeConfig={graph:string,revision:string,markerRevision:string,notBefore:number,expiresAt:number,content:string,envelope:string,collision:string,marker:string};
const hex=/^[0-9a-f]{64}$/u;
const eq=(a:unknown,b:unknown)=>JSON.stringify(a)===JSON.stringify(b);
const fail=()=>Error('isolated_logical_r2_smoke_failed');
const sha=async(b:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',b)),x=>x.toString(16).padStart(2,'0')).join('');
function decode(s:string,min:number,max:number){
 if(typeof s!=='string'||s.length>Math.ceil(max/3)*4||!/^[A-Za-z0-9_-]+$/u.test(s))throw fail();
 const b=Uint8Array.from(atob(s.replaceAll('-','+').replaceAll('_','/')),c=>c.charCodeAt(0));if(b.length<min||b.length>max)throw fail();return b;
}
function valid(c:SmokeConfig,now:number){
 return !!c&&Object.keys(c).length===9&&[c.graph,c.revision,c.markerRevision].every(x=>typeof x==='string'&&hex.test(x)&&new Set(x).size>=8)&&c.revision!==c.markerRevision&&Number.isSafeInteger(c.notBefore)&&Number.isSafeInteger(c.expiresAt)&&c.expiresAt>c.notBefore&&c.expiresAt-c.notBefore<=45*60_000&&now>=c.notBefore&&now<c.expiresAt;
}
export async function runIsolatedR2Smoke(bucket:LogicalBucket,c:SmokeConfig,clock=Date.now){
 if(!valid(c,clock())||!bucket)throw fail();
 const content=decode(c.content,64,32768),envelope=decode(c.envelope,32,4096),collision=decode(c.collision,64,32768),marker=decode(c.marker,32,256);
 if(content.length!==collision.length||await sha(content)===await sha(collision))throw fail();
 const base='logical/v1/'+c.graph+'/'+c.revision+'/',markerPath='logical/v1/'+c.graph+'/'+c.markerRevision+'/content';
 const describe=async(kind:Blob['kind'],object:string,data:Uint8Array):Promise<Blob>=>({kind,object,bytes:data.length,sha256:await sha(data)});
 const a=await describe('content',base+'content',content),b=await describe('envelope',base+'recipient/lab-recipient',envelope),bad=await describe('content',a.object,collision),success=await describe('content',markerPath,marker);
 const allowed=[a,b,bad,success],paths=new Set([a.object,b.object,success.object]);
 let calls=0,leaseChecks=0;
 // Defense-in-depth: an independently fenced synthetic wrapper, even if a
 // regression in the adapter attempts a request outside this exact run.
 const fenced:LogicalBucket={
  async put(k,body,opts){if(!valid(c,clock())||!paths.has(k)||!allowed.some(x=>x.object===k&&x.bytes===body.length&&x.sha256===opts.sha256)||opts.onlyIf.get('If-None-Match')!=='*')throw fail();calls++;return bucket.put(k,body,opts);},
  async get(k){if(!valid(c,clock())||!paths.has(k))throw fail();calls++;return bucket.get(k);}
 };
 let active:{blob:Blob,op:'publish'|'read',revision:string,token:string}|null=null;
 const storage=createLogicalStorage(fenced,async(token,blob,op,revision)=>{
  leaseChecks++;return valid(c,clock())&&!!active&&active.token===token&&eq(active.blob,blob)&&active.op===op&&active.revision===revision;
 },c.graph);
 const grant=(blob:Blob,op:'publish'|'read')=>{
  if(!allowed.some(x=>eq(x,blob)))throw fail();const token=crypto.randomUUID();active={blob,op,revision:blob.object===markerPath?c.markerRevision:c.revision,token};return token;
 };
 const put=async(blob:Blob,data:Uint8Array)=>{const p=await storage.put(blob,grant(blob,'publish'),data);if(!eq(p,{...blob,verified:true}))throw fail();};
 const read=async(blob:Blob,data:Uint8Array)=>{const r=await storage.read(blob,grant(blob,'read'));if(await sha(r)!==await sha(data))throw fail();};
 const denied=async(fn:()=>Promise<unknown>,noIO:boolean)=>{const before=calls;let rejected=false;try{await fn()}catch{rejected=true;}if(!rejected||(noIO&&calls!==before))throw fail();};
 // A completed prior invocation is still independently verified. No new
 // object write on subsequent cron runs; at most three objects per graph.
 const previous=await fenced.get(success.object);
 if(previous){await read(success,marker);await read(a,content);await read(b,envelope);return {passed:true,repeated:true,objects:3};}
 await put(a,content);await put(b,envelope);await read(a,content);await read(b,envelope);
 // Lost acknowledgement/retry on the exact same object remains idempotent.
 await put(a,content);await put(b,envelope);
 // Deliberate immutable collision on this test-only path. If provider
 // overwrites instead of rejecting, subsequent original read fails.
 await denied(()=>storage.put(bad,grant(bad,'publish'),collision),false);
 await read(a,content);
 await denied(()=>storage.put(a,grant(a,'publish'),collision),true);
 await denied(()=>storage.read(a,'wrong-lease'),true);
 const expired=grant(a,'read');active=null;await denied(()=>storage.read(a,expired),true);
 const foreign={...a,object:'logical/v1/'+('f'.repeat(64))+'/'+c.revision+'/content'};
 const before=leaseChecks;await denied(()=>storage.read(foreign,grant(a,'read')),true);if(leaseChecks!==before)throw fail();
 // Only write this known marker after every assertion; its metadata can be
 // checked via private R2 list API, without returning any object contents.
 await put(success,marker);
 return {passed:true,repeated:false,objects:3};
}
interface Env{LOGICAL_IMMUTABLE:R2Bucket;SMOKE_CONFIG:string}
export default {
 async scheduled(_event:ScheduledController,env:Env){
  // No network outside R2, no real credentials. A stale or misconfigured
  // cron is inert; operator removes only this isolated trigger afterwards.
  let c:SmokeConfig;try{c=JSON.parse(env.SMOKE_CONFIG)}catch{return;}
  if(!valid(c,Date.now()))return;
  try{const result=await runIsolatedR2Smoke(env.LOGICAL_IMMUTABLE,c);console.log('logical-r2-provider-smoke',result);}
  catch{console.error('logical-r2-provider-smoke-failed');throw fail();}
 }
};
