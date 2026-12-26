import {activeRebaselineJoinScope,matchesActiveRebaselineJoinPin} from "./rebaseline-source-provisioning.ts";
import type {OwnerPolicyStepUpState} from "./owner-policy-stepup-entrypoint.ts";
// Private source-evidence adapter for logical join. This is not a data grant,
// key-custody service, or physical-restore authorization.
import {isToken,sameOriginMutation,verifyOwner} from '../worker/src/auth.ts';
import type {VerifyOwnerOptions} from '../worker/src/auth.ts';
import type {WorkerEnv} from '../worker/src/types.ts';
import type {JoinIssueIntent,JoinOwnerProof} from '../worker/src/database-join.ts';
import {exactJoinSourceEvidence,type JoinSourceEvidence} from './logical-policy.ts';

export interface JoinSourcePolicyEnv extends WorkerEnv {
 REBASELINE_OWNER_APPROVAL_ENABLED?:string;
 OWNER_POLICY_STEPUP_STATE?:DurableObjectNamespace<OwnerPolicyStepUpState>;

 JOIN_PASSKEY_REQUIRED?:string; JOIN_INVITATION_AUTHORIZATION?:{consume(i:unknown,p:unknown):Promise<boolean>};
 JOIN_SOURCE_POLICY_ENABLED?:string;
 JOIN_GRAPH_ID?:string;
 JOIN_SOURCE_BASELINE_EVIDENCE?:{evidence(workspace:string,node:string,dataset:string,graph:string):Promise<JoinSourceEvidence|null>};
 SYNC_NODE_IDENTITY?:{isProofRegisteredAndNotRevoked(workspace:string,node:string):Promise<boolean>};
}
const hash=/^[a-f0-9]{64}$/u,id=/^[A-Za-z0-9_-]{1,64}$/u;
const positive=(v:unknown):v is number=>Number.isSafeInteger(v)&&Number(v)>0;
const fields=(v:unknown,ks:string[])=>!!v&&typeof v==='object'&&!Array.isArray(v)&&Object.keys(v).length===ks.length&&ks.every(k=>Object.hasOwn(v,k));
export function createJoinSourcePolicy(env:JoinSourcePolicyEnv,options:VerifyOwnerOptions={}){
 const now=options.now??Date.now;
 const ready=()=>env.JOIN_SOURCE_POLICY_ENABLED==='true'&&id.test(env.WORKSPACE_ID??'')&&hash.test(env.JOIN_GRAPH_ID??'')&&!!env.JOIN_SOURCE_BASELINE_EVIDENCE&&!!env.SYNC_NODE_IDENTITY;
 const valid=(i:JoinIssueIntent)=>fields(i,['workspace','sourceNode','dataset','strategy','graphId','ticketHash','expiresAt'])&&i.workspace===env.WORKSPACE_ID&&i.graphId===env.JOIN_GRAPH_ID&&i.dataset==='all'&&id.test(i.sourceNode)&&i.strategy==='logical-merge'&&isToken(i.ticketHash)&&positive(i.expiresAt);
 async function strategyReady(strategy:JoinIssueIntent['strategy']){return !!ready()&&strategy==='logical-merge';}
 async function owner(i:JoinIssueIntent,proof:JoinOwnerProof){
  try{
   if(!ready()||!valid(i)||i.expiresAt<=now()||i.expiresAt>now()+300000||typeof proof?.jwt!=='string'||proof.jwt.length>16384||proof.origin!==env.DASHBOARD_ORIGIN)return false;
   if(env.JOIN_PASSKEY_REQUIRED==='true'){
    if(!fields(proof,['jwt','origin','joinPasskey'])||!env.JOIN_INVITATION_AUTHORIZATION)return false;
    return await env.JOIN_INVITATION_AUTHORIZATION.consume(i,proof)===true;
   }
   if(!fields(proof,['jwt','origin']))return false;
   const req=new Request(proof.origin,{headers:{'cf-access-jwt-assertion':proof.jwt,origin:proof.origin}});
   return sameOriginMutation(req,env)&&await verifyOwner(req,env,{...options,maxTokenAgeSeconds:60})===env.ACCESS_OWNER_SUB&&!!env.ACCESS_OWNER_SUB;
  }catch{return false;}
 }
 async function verifiedSource(i:JoinIssueIntent,expected?:{manifestDigest:string,receiptDigest:string,generation:number,keyEpoch:number}){
  try{
   // Accepted settled invitations can outlive the ticket's enrollment expiry;
   // exact existing decision evidence is still mandatory on every recheck.
   if(!ready()||!valid(i)||(!expected&&(i.expiresAt<=now()||i.expiresAt>now()+300000)))return null;
   const live=()=>env.SYNC_NODE_IDENTITY!.isProofRegisteredAndNotRevoked(i.workspace,i.sourceNode);
   if(await live()!==true)return null;
   const e=await env.JOIN_SOURCE_BASELINE_EVIDENCE!.evidence(i.workspace,i.sourceNode,i.dataset,i.graphId);
   if(!e||e.workspace!==i.workspace||e.sourceNode!==i.sourceNode||e.dataset!==i.dataset||e.graphId!==i.graphId||!hash.test(e.manifestDigest)||!hash.test(e.receiptDigest)||!hash.test(e.recoveryFingerprint)||!positive(e.generation)||!positive(e.keyEpoch)||!positive(e.policyEpoch))return null;
   if(e.workspaceRecoveryKeyId?.startsWith("rb-data-")){
    if(env.REBASELINE_OWNER_APPROVAL_ENABLED!=="true"||!env.OWNER_POLICY_STEPUP_STATE||
      !matchesActiveRebaselineJoinPin(e,
        await env.OWNER_POLICY_STEPUP_STATE.getByName(i.workspace).activeRebaselineJoinPin(activeRebaselineJoinScope(e))))return null;
   }
   const result={manifestDigest:e.manifestDigest,receiptDigest:e.receiptDigest,generation:e.generation,keyEpoch:e.keyEpoch};
   if(expected&&!Object.entries(result).every(([k,v])=>expected[k as keyof typeof result]===v)||await live()!==true)return null;
   // Existing verified-source rechecks already validated the same baseline
   // and both live source fences. Retain complete evidence for the private
   // owner status path; first-time signed decisions keep four scalars only.
   return expected?{...result,restoreEvidence:exactJoinSourceEvidence(e,{...i,...result})?e:null}:result;
  }catch{return null;}
 }
 return {strategyReady,verifyOwner:owner,verifiedSource};
}
