// Existing proof-v1 machine ingress; accepts only public provisional
// commitments and reads exact already-approved policies. Never grants access.
import {unbase64,json,readBoundedBody,requireEmptyBody} from './private-device-http.ts';
import {canonicalMappingProposal,canonicalConnectorCatalog} from './logical-mapping-registry.ts';
const hash=/^[a-f0-9]{64}$/u,id=/^[A-Za-z0-9._-]{1,128}$/u,enc=new TextEncoder();
export interface MappingSetupRPC{propose(intent:unknown,credential:unknown,proposalRaw:string):Promise<unknown>;read(intent:unknown,credential:unknown):Promise<unknown>;cohort?(intent:unknown,credential:unknown):Promise<unknown>;catalog?(intent:unknown,credential:unknown,raw:string):Promise<unknown>;union?(intent:unknown,credential:unknown):Promise<unknown>;attestMatch?(intent:unknown,credential:unknown,raw:string):Promise<unknown>}
export function privateLogicalMappingSetupHTTP(endpoint:string,rpc:MappingSetupRPC,workspace:string){
 const base=new URL(endpoint);if(base.protocol!=='https:'||base.pathname!=='/v1/logical-sync'||base.username||base.password||base.search||base.hash||!id.test(workspace))throw Error('mapping_setup_unavailable');
 return async(req:Request)=>{
  try{
   const op=req.url===base.href+'/mapping_propose'?'mapping_propose':req.url===base.href+'/mapping_read'?'mapping_read':req.url===base.href+'/mapping_cohort'?'mapping_cohort':req.url===base.href+'/mapping_catalog'?'mapping_catalog':req.url===base.href+'/mapping_union'?'mapping_union':req.url===base.href+'/mapping_match'?'mapping_match':'';
   if(!op||req.method!=='POST')return json({error:'not_found'},404);
   const raw=unbase64(req.headers.get('Wick-Logical-Intent')??'',2048),cred=JSON.parse(unbase64(req.headers.get('Wick-Logical-Credential')??'',4096)),i=JSON.parse(raw);
   if(!i||raw!==JSON.stringify({action:'logical_'+op,workspace,actor_node:i.actor_node,reference:i.reference})||!id.test(i.actor_node)||!hash.test(i.reference)||!cred||Object.keys(cred).length!==4||!['nodeId','token','sequence','proof'].every(k=>Object.hasOwn(cred,k))||cred.nodeId!==i.actor_node||typeof cred.token!=='string'||!Number.isSafeInteger(cred.sequence)||cred.sequence<1||typeof cred.proof!=='string'||cred.proof.length!==86)throw Error('mapping_setup_denied');
   if(op==='mapping_propose'||op==='mapping_catalog'||op==='mapping_match'){
    if(req.headers.get('content-type')!=='application/json')throw Error('mapping_setup_denied');
    const bytes=await readBoundedBody(req,op==="mapping_match"?262144:op==="mapping_catalog"?131072:65536),text=new TextDecoder('utf-8',{fatal:true}).decode(bytes);
    const digest=Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',bytes)),x=>x.toString(16).padStart(2,'0')).join('');
    if(digest!==i.reference||enc.encode(text).length!==bytes.length)throw Error('mapping_setup_denied');
    if(op==="mapping_match"){if(!rpc.attestMatch)throw Error("match_unavailable");return json(await rpc.attestMatch(i,cred,text));}
    if(op==="mapping_catalog"){canonicalConnectorCatalog(JSON.parse(text),workspace);if(!rpc.catalog)throw Error("catalog_unavailable");return json(await rpc.catalog(i,cred,text));}
    canonicalMappingProposal(JSON.parse(text),workspace);
    return json(await rpc.propose(i,cred,text));
   }
   await requireEmptyBody(req);if(op==="mapping_union"){if(!rpc.union)throw Error("catalog_unavailable");return json(await rpc.union(i,cred));}if(op==="mapping_cohort"){if(!rpc.cohort)throw Error("cohort_unavailable");return json(await rpc.cohort(i,cred));}return json(await rpc.read(i,cred));
  }catch{return json({error:'mapping_setup_unavailable'},403);}
 }
}
