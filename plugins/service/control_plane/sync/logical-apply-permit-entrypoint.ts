// Bind only from the reviewed private provisioner. No default fetch, no
// public route, no generic sign RPC. P-256 remote apply key is distinct from
// the delivery receipt key. Mapping authority and causal evidence are private.
import {WorkerEntrypoint} from 'cloudflare:workers';
import {createApplyPermitIssuer} from './logical-apply-permit.ts';
import type {MappingAttestation} from './logical-mapping-registry.ts';
import type {ApplyPermitDeps} from './logical-apply-permit.ts';
const enc=new TextEncoder(),prefix='wick/remote-replica-apply/v1\0';
interface Env{
 WORKSPACE_ID:string; LOGICAL_SYNC_MODE?:string; LOGICAL_SYNC_GRAPH_ID?:string;
 LOGICAL_APPLY_EVIDENCE?:{currentApply:ApplyPermitDeps['currentApply']};
 LOGICAL_LOCAL_MAPPING?:{expectation:ApplyPermitDeps['expectation']};
 LOGICAL_REMOTE_APPLY_SIGNING_JWK?:string;
 LOGICAL_RECEIPT_PUBLIC_JWK?:string;
}
export class LogicalRemoteApplyPermitIssuer extends WorkerEntrypoint<Env>{
 async issue(workspace:string,node:string,cursor:number,attestation?:MappingAttestation){
  const e=this.env,g=e.LOGICAL_SYNC_GRAPH_ID;
  if(e.LOGICAL_SYNC_MODE!=='reviewed'||!g||!e.LOGICAL_APPLY_EVIDENCE||!e.LOGICAL_LOCAL_MAPPING||!e.LOGICAL_REMOTE_APPLY_SIGNING_JWK||!e.LOGICAL_RECEIPT_PUBLIC_JWK)throw Error('logical_apply_permit_unconfigured');
  const grant=JSON.parse(e.LOGICAL_REMOTE_APPLY_SIGNING_JWK) as JsonWebKey;
  const receipt=JSON.parse(e.LOGICAL_RECEIPT_PUBLIC_JWK) as JsonWebKey;
  if(grant.kty!=='EC'||grant.crv!=='P-256'||!grant.d||!grant.x||!grant.y||receipt.kty!=='EC'||receipt.crv!=='P-256'||receipt.d||!receipt.x||!receipt.y||(grant.x===receipt.x&&grant.y===receipt.y))throw Error('logical_apply_permit_unconfigured');
  const signer=await crypto.subtle.importKey('jwk',grant,{name:'ECDSA',namedCurve:'P-256'},false,['sign']);
  const verifier=await crypto.subtle.importKey('jwk',{kty:grant.kty,crv:grant.crv,x:grant.x,y:grant.y},{name:'ECDSA',namedCurve:'P-256'},false,['verify']);
  return createApplyPermitIssuer({workspace:e.WORKSPACE_ID,graph:g,currentApply:(...a)=>e.LOGICAL_APPLY_EVIDENCE!.currentApply(...a),expectation:(d,a)=>e.LOGICAL_LOCAL_MAPPING!.expectation(d,a),
   sign:async p=>{const raw=new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},signer,enc.encode(prefix+p)));if(raw.length!==64)throw Error('logical_apply_permit_refused');return btoa(String.fromCharCode(...raw)).replace(/\+/g,'-').replace(/\//g,'_').replace(/=+$/,'');},
   verify:async(p,s)=>{const raw=Uint8Array.from(atob(s.replace(/-/g,'+').replace(/_/g,'/')+'=='),x=>x.charCodeAt(0));return raw.length===64&&await crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},verifier,raw,enc.encode(prefix+p));}
  }).issue(workspace,node,cursor,attestation);
 }
}
