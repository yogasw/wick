import {WorkerEntrypoint} from 'cloudflare:workers';
import {createCohortIssuer,cohortDomain} from './logical-cohort.ts';
import type {CohortDeps} from './logical-cohort.ts';
interface Env{WORKSPACE_ID:string;LOGICAL_SYNC_MODE?:string;LOGICAL_SYNC_GRAPH_ID?:string;LOGICAL_COHORT_SIGNING_JWK?:string;LOGICAL_JOIN_EVIDENCE?:{readyLogical:CohortDeps['readyLogical']};LOGICAL_MAPPING_PLAN?:{joinPlan:CohortDeps['joinPlan']};LOGICAL_POLICY_MANAGER?:{grantJoin:CohortDeps['grantJoin']}}
export class LogicalCohortIssuer extends WorkerEntrypoint<Env>{
 async issue(workspace:string,node:string){
  const e=this.env,g=e.LOGICAL_SYNC_GRAPH_ID;if(e.LOGICAL_SYNC_MODE!=='reviewed'||!g||!e.LOGICAL_COHORT_SIGNING_JWK||!e.LOGICAL_JOIN_EVIDENCE||!e.LOGICAL_MAPPING_PLAN||!e.LOGICAL_POLICY_MANAGER)throw Error('cohort_unconfigured');
  const j=JSON.parse(e.LOGICAL_COHORT_SIGNING_JWK) as JsonWebKey;if(j.kty!=='EC'||j.crv!=='P-256'||!j.x||!j.y||!j.d)throw Error('cohort_unconfigured');
  const sign=await crypto.subtle.importKey('jwk',j,{name:'ECDSA',namedCurve:'P-256'},false,['sign']),pin=await crypto.subtle.importKey('jwk',{kty:j.kty,crv:j.crv,x:j.x,y:j.y},{name:'ECDSA',namedCurve:'P-256'},false,['verify']),enc=new TextEncoder();
  return createCohortIssuer({workspace:e.WORKSPACE_ID,graph:g,readyLogical:(...a)=>e.LOGICAL_JOIN_EVIDENCE!.readyLogical(...a),joinPlan:(...a)=>e.LOGICAL_MAPPING_PLAN!.joinPlan(...a),grantJoin:g=>e.LOGICAL_POLICY_MANAGER!.grantJoin(g),sign:async b=>{const r=new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},sign,enc.encode(cohortDomain+b)));return btoa(String.fromCharCode(...r)).replace(/\+/g,'-').replace(/\//g,'_').replace(/=+$/,'');},verify:async(b,s)=>crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},pin,Uint8Array.from(atob(s.replace(/-/g,'+').replace(/_/g,'/')+'=='),x=>x.charCodeAt(0)),enc.encode(cohortDomain+b))}).issue(workspace,node);
 }
}
