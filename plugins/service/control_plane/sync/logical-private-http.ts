// Bounded proof-v1 machine HTTP adapter. Coordinator performs actual auth;
// this module has no credentials, R2 keys, policy configuration or public routes.
import {unbase64,json,readBoundedBody,requireEmptyBody} from './private-device-http.ts';
import type {createLogicalSync} from './logical-sync.ts';
export type LogicalDeliveryRPC=Pick<ReturnType<typeof createLogicalSync>,'publish'|'pull'|'download'>;
const hash=/^[a-f0-9]{64}$/u,id=/^[A-Za-z0-9._-]{1,128}$/u;
const deny=()=>Error('logical_http_denied');
const enc=new TextEncoder();
const sha=async(b:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',b)),x=>x.toString(16).padStart(2,'0')).join('');
function b64(b:Uint8Array){return btoa(String.fromCharCode(...b)).replace(/\+/g,'-').replace(/\//g,'_').replace(/=+$/,'');}
function decode(s:unknown,max:number){if(typeof s!=='string'||s.length>Math.ceil(max*4/3)||!/^[A-Za-z0-9_-]*$/u.test(s))throw deny();const b=Uint8Array.from(atob(s.replace(/-/g,'+').replace(/_/g,'/')),c=>c.charCodeAt(0));if(b.length>max||b64(b)!==s)throw deny();return b;}
export function privateLogicalHTTP(endpoint:string,coordinator:LogicalDeliveryRPC,workspace:string){
 const base=new URL(endpoint);if(base.protocol!=='https:'||base.username||base.password||base.search||base.hash||base.pathname!=='/v1/logical-sync'||!id.test(workspace))throw deny();
 return async(req:Request)=>{
  try {
   const op=req.url.startsWith(base.href+'/')?req.url.slice(base.href.length+1):'';
   if(!['publish','pull','download'].includes(op)||req.method!=='POST'||req.url!==base.href+'/'+op)return json({error:'not_found'},404);
   const raw=unbase64(req.headers.get('Wick-Logical-Intent')??'',2048),cred=JSON.parse(unbase64(req.headers.get('Wick-Logical-Credential')??'',4096)),i=JSON.parse(raw);
   if(!i||raw!==JSON.stringify({action:'logical_'+op,workspace,actor_node:i.actor_node,reference:i.reference})||!id.test(i.actor_node)||typeof i.reference!=='string'||!cred||typeof cred!=='object'||Object.keys(cred).length!==4||!['nodeId','token','sequence','proof'].every(k=>Object.hasOwn(cred,k))||cred.nodeId!==i.actor_node||typeof cred.token!=='string'||!Number.isSafeInteger(cred.sequence)||cred.sequence<1||typeof cred.proof!=='string'||cred.proof.length!==86)throw deny();
   if(op==='publish'){
    if(!hash.test(i.reference)||req.headers.get('content-type')!=='application/json')throw deny();const p=JSON.parse(new TextDecoder('utf-8',{fatal:true}).decode(await readBoundedBody(req,256<<10)));
    if(!p||Object.keys(p).length!==3||typeof p.manifest!=='string'||enc.encode(p.manifest).length>32768||await sha(enc.encode(p.manifest))!==i.reference||!Array.isArray(p.envelopes)||p.envelopes.length>32)throw deny();
    const result=await coordinator.publish(p.manifest,decode(p.content,32768),p.envelopes.map((x:unknown)=>decode(x,4096)),cred);
    return json({receipts:result.map(x=>({node:x.recipient.node,cursor:x.cursor,receipt:x.receipt}))});
   }
   const match=op==='download'?/^(0|[1-9][0-9]{0,3}):apply(?::([a-f0-9]{64}))?$/u.exec(i.reference):null;
   const wantPermit=!!match,exact=match?match[1]:i.reference;
   if(!/^(0|[1-9][0-9]{0,3})$/u.test(exact)||Number(exact)>4096)throw deny();
   let attestationRaw:string|undefined;
   if(match?.[2]){if(req.headers.get('content-type')!=='application/json')throw deny();const raw=await readBoundedBody(req,8192);if(await sha(raw)!==match[2])throw deny();attestationRaw=new TextDecoder('utf-8',{fatal:true}).decode(raw);JSON.parse(attestationRaw);}else await requireEmptyBody(req);
   const cursor=Number(exact);
   if(op==='pull'){const v=await coordinator.pull(i.actor_node,cursor,cred);return json({delivery:v});}
   if(cursor===0)throw deny();const v=await coordinator.download(i.actor_node,cursor,cred,wantPermit,attestationRaw);return json({content:b64(v.content),envelope:b64(v.envelope),...('remotePermit' in v&&v.remotePermit?{remotePermit:v.remotePermit}:{})});
  }catch{return json({error:'logical_operation_unavailable'},403);}
 };
}
