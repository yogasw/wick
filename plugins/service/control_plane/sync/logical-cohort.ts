import type {CatalogPair} from './logical-mapping-registry.ts';
import type {DatabaseJoinDecision,JoinRecipient} from '../worker/src/database-join.ts';
import type {LogicalJoinGrant,LogicalRecordKey} from './logical-policy.ts';
import {goJSON} from './logical-apply-permit.ts';
const enc=new TextEncoder(),deny=()=>Error('logical_cohort_unavailable'),eq=(a:unknown,b:unknown)=>goJSON(a)===goJSON(b);
export type CohortMember={node:string,recoveryFingerprint:string,grantEpoch:number,recoveryPublic:string,policySHA256:string};
export type CohortPlan={grant:LogicalJoinGrant,members:CohortMember[]};
export type CohortClaims={workspace:string,graph:string,node:string,epoch:number,records:LogicalRecordKey[],members:CohortMember[],issuedAt:number,expiresAt:number};
export type SignedCohort={claims:CohortClaims,signature:string};
export interface CohortDeps{
 workspace:string;graph:string;
 readyLogical:(workspace:string,node:string)=>Promise<CatalogPair>;
 joinPlan:(decision:DatabaseJoinDecision,recipient:JoinRecipient)=>Promise<CohortPlan>;
 grantJoin:(grant:LogicalJoinGrant)=>Promise<{status:string,epoch:number}>;
 sign:(body:string)=>Promise<string>;
 verify:(body:string,signature:string)=>Promise<boolean>;
 now?:()=>number;
}
const digest=/^[a-f0-9]{64}$/u,id=/^[A-Za-z0-9._-]{1,128}$/u;
export const cohortDomain='wick/logical-cohort/v1\0';
export function createCohortIssuer(d:CohortDeps){
 const now=d.now??Date.now;
 async function issue(workspace:string,node:string):Promise<SignedCohort>{
  if(workspace!==d.workspace||!id.test(node)||!digest.test(d.graph))throw deny();
  const pair=await d.readyLogical(workspace,node),plan=await d.joinPlan(pair.decision,pair.recipient),g=plan.grant;
  if(g.decision.workspace!==workspace||g.decision.graphId!==d.graph||g.decision.strategy!=='logical-merge'||
    !eq(g.decision,pair.decision)||!eq(g.recipient,pair.recipient)||g.epoch!==(pair.successor?.epoch??1)||
    pair.successor&&!digest.test(pair.successor.previewSHA256)||!Array.isArray(g.records)||!g.records.length||
    g.records.length>1024||!Array.isArray(plan.members)||plan.members.length!==2||!plan.members.some(m=>
    m.node===node)||plan.members[0].node>=plan.members[1].node)throw deny();
  for(const m of plan.members){if(!id.test(m.node)||!digest.test(m.recoveryFingerprint)||m.grantEpoch!==g.epoch||!digest.test(m.policySHA256)||typeof m.recoveryPublic!=='string'||m.recoveryPublic.length!==1622)throw deny();}
  const grant=await d.grantJoin(g);if(!['granted','already_granted'].includes(grant.status)||grant.epoch!==g.epoch)throw deny();
  // A signed short-lived cohort is not a lasting permission to publish. Every
  // actual delivery still checks private policy and live revocation.
  const issuedAt=now();if(!Number.isSafeInteger(issuedAt)||issuedAt<=0)throw deny();
  const claims:CohortClaims={workspace,graph:d.graph,node,epoch:g.epoch,records:g.records,members:plan.members,issuedAt,expiresAt:issuedAt+120_000};
  const body=goJSON(claims),signature=await d.sign(body);if(!/^[A-Za-z0-9_-]{86}$/u.test(signature)||await d.verify(body,signature)!==true)throw deny();
  if(!eq(pair,await d.readyLogical(workspace,node))||!eq(plan,await d.joinPlan(pair.decision,pair.recipient))||now()>=claims.expiresAt)throw deny();
  return {claims,signature};
 }
 return {issue};
}
