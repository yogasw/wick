// Private policy authority for explicitly reviewed stable record mappings
// between an already authorized pair of enrolled devices. It is not a public
// grant issuer and does not infer identities or authorize arbitrary SQL.
import type {Store} from '../worker/src/types.ts';
import type {DatabaseJoinDecision,JoinRecipient} from '../worker/src/database-join.ts';
import type {LogicalPublication,Recipient} from './logical-sync.ts';
const id=/^[A-Za-z0-9._-]{1,128}$/u,hash=/^[a-f0-9]{64}$/u,deny=()=>Error('logical_policy_denied');
const maxRules=4096;
export type LogicalRecordKey={dataset:'connector'|'connector-account'|'connector-setting'|'connector-definition'|'shared-setting',id:string};
export type JoinSourceEvidence={workspace:string,sourceNode:string,dataset:string,graphId:string,manifestDigest:string,receiptDigest:string,generation:number,keyEpoch:number,recoveryFingerprint:string,policyEpoch:number,workspaceRecoveryFingerprint?:string;workspaceRecoveryEnvelopeSHA256?:string;workspaceRecoveryKeyId?:string};
// Validate the complete private evidence envelope, not merely the decision
// scalars. Optional workspace custody is all-or-none; never infer a grant.
export function exactJoinSourceEvidence(raw:unknown,scope:Pick<DatabaseJoinDecision,'workspace'|'sourceNode'|'dataset'|'graphId'|'manifestDigest'|'receiptDigest'|'generation'|'keyEpoch'>):raw is JoinSourceEvidence{
 if(!raw||typeof raw!=='object'||Array.isArray(raw))return false;
 const e=raw as JoinSourceEvidence;
 const base=['workspace','sourceNode','dataset','graphId','manifestDigest','receiptDigest','generation','keyEpoch','recoveryFingerprint','policyEpoch'];
 const custody=['workspaceRecoveryFingerprint','workspaceRecoveryEnvelopeSHA256','workspaceRecoveryKeyId'];
 const hasCustody=custody.some(k=>Object.hasOwn(e,k));
 const keys=hasCustody?[...base,...custody]:base;
 return Object.keys(e).length===keys.length&&keys.every(k=>Object.hasOwn(e,k))&&
  (['workspace','sourceNode','dataset','graphId','manifestDigest','receiptDigest','generation','keyEpoch'] as const).every(k=>e[k]===scope[k])&&
  [e.graphId,e.manifestDigest,e.receiptDigest,e.recoveryFingerprint].every(x=>typeof x==='string'&&hash.test(x))&&
  [e.generation,e.keyEpoch,e.policyEpoch].every(x=>Number.isSafeInteger(x)&&x>0)&&
  (!hasCustody||(typeof e.workspaceRecoveryFingerprint==='string'&&hash.test(e.workspaceRecoveryFingerprint)&&
    e.workspaceRecoveryFingerprint!==e.recoveryFingerprint&&typeof e.workspaceRecoveryEnvelopeSHA256==='string'&&
    hash.test(e.workspaceRecoveryEnvelopeSHA256)&&typeof e.workspaceRecoveryKeyId==='string'&&
    /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/.test(e.workspaceRecoveryKeyId)));
}
export type LogicalJoinGrant={decision:DatabaseJoinDecision,recipient:JoinRecipient,sourceRecoveryFingerprint:string,epoch:number,records:LogicalRecordKey[]};
export interface LogicalPolicyDeps{
 store:Store;workspace:string;graphId:string;
 verifiedPossession:(decision:DatabaseJoinDecision,recipient:JoinRecipient)=>Promise<boolean>;
 sourceEvidence:(workspace:string,node:string,dataset:string,graph:string)=>Promise<JoinSourceEvidence|null>;
 // Verify the original owner-approved record scope and trusted local stable
 // ID/owner/provider mappings. Never infer mappings from names or local IDs.
 authorizeMappings:(grant:LogicalJoinGrant)=>Promise<boolean>;
 // Epoch 2 only for the configured, independently verified successor pair.
 successorScope?:(grant:LogicalJoinGrant)=>boolean;
 // Consult enrolled proof-v1 registry on every grant and data authorization.
 live:(workspace:string,node:string)=>Promise<boolean>;
}
type Rule={ticketHash:string,epoch:number,actor:string,recipient:string,recoveryFingerprint:string,key:LogicalRecordKey};
const eq=(a:unknown,b:unknown)=>JSON.stringify(a)===JSON.stringify(b);
const grantKey=(ticket:string)=>'logical-policy:grant:'+ticket;
const nodeGrant=(node:string)=>'logical-policy:node-grant:'+node;
const ruleKey=(actor:string,recipient:string,k:LogicalRecordKey)=>'logical-policy:rule:'+JSON.stringify([actor,recipient,k.dataset,k.id]);
const revokeKey=(node:string)=>'logical-policy:revoked:'+node;
function canonKey(k:LogicalRecordKey){if(!k||!['connector','connector-account','connector-setting','connector-definition','shared-setting'].includes(k.dataset)||!id.test(k.id)||Object.keys(k).length!==2)throw deny();return {dataset:k.dataset,id:k.id};}
function normalize(g:LogicalJoinGrant,d:LogicalPolicyDeps):LogicalJoinGrant{
 if(!g||Object.keys(g).length!==5||!g.decision||!g.recipient||g.decision.workspace!==d.workspace||
   g.decision.graphId!==d.graphId||g.decision.strategy!=='logical-merge'||!id.test(g.decision.sourceNode)||
   !id.test(g.recipient.nodeId)||g.decision.sourceNode===g.recipient.nodeId||!hash.test(g.sourceRecoveryFingerprint)||
   !hash.test(g.recipient.recoveryFingerprint)||(g.epoch!==1&&(g.epoch!==2||d.successorScope?.(g)!==true))||
   !Array.isArray(g.records)||!g.records.length||g.records.length>maxRules/4)throw deny();
 const records=g.records.map(canonKey).sort((a,b)=>a.dataset===b.dataset?a.id<b.id?-1:a.id>b.id?1:0:a.dataset<b.dataset?-1:1);if(records.some((k,i)=>i>0&&eq(k,records[i-1])))throw deny();return {...g,records};
}
export function createLogicalPolicy(d:LogicalPolicyDeps){
 function active(tx:Store,a:string,b:string){return !tx.get(revokeKey(a))&&!tx.get(revokeKey(b));}
 async function grantJoin(raw:LogicalJoinGrant){const g=normalize(raw,d),decision=g.decision,recipient=g.recipient,source=decision.sourceNode,target=recipient.nodeId;
  // Owner token alone is never a data grant. Exact retained committed backup
  // and independent recipient hybrid key proof precede mapping authorization.
  if(await d.verifiedPossession(decision,recipient)!==true||await d.authorizeMappings(g)!==true||await d.live(d.workspace,source)!==true||await d.live(d.workspace,target)!==true)throw deny();
  const e=await d.sourceEvidence(d.workspace,source,decision.dataset,d.graphId);if(!e||e.workspace!==d.workspace||e.graphId!==d.graphId||e.sourceNode!==source||e.dataset!==decision.dataset||e.manifestDigest!==decision.manifestDigest||e.receiptDigest!==decision.receiptDigest||e.generation!==decision.generation||e.keyEpoch!==decision.keyEpoch||e.recoveryFingerprint!==g.sourceRecoveryFingerprint)throw deny();
  return d.store.atomic(tx=>{if(!active(tx,source,target))throw deny();const prior=tx.get<LogicalJoinGrant>(grantKey(decision.ticketHash));
   // Upgrade-safe one-cohort fence: legacy grants may predate the node index.
   const old=tx.list<LogicalJoinGrant>('logical-policy:grant:',maxRules+1);if(old.length>maxRules)throw deny();
   for(const n of [source,target]){const other=tx.get<string>(nodeGrant(n));if(other&&other!==decision.ticketHash||old.some(([,x])=>x.decision.ticketHash!==decision.ticketHash&&(x.decision.sourceNode===n||x.recipient.nodeId===n)))throw deny();}
   if(prior){if(!eq(prior,g))throw deny();tx.put(nodeGrant(source),decision.ticketHash);tx.put(nodeGrant(target),decision.ticketHash);return {status:'already_granted',epoch:g.epoch};}
   const rules:Rule[]=[];for(const key of g.records)for(const actor of [source,target])for(const dst of [source,target])rules.push({ticketHash:decision.ticketHash,epoch:g.epoch,actor,recipient:dst,recoveryFingerprint:dst===source?g.sourceRecoveryFingerprint:recipient.recoveryFingerprint,key});
   if((tx.get<number>('logical-policy:count')??0)+rules.length>maxRules||rules.some(r=>tx.get(ruleKey(r.actor,r.recipient,r.key))))throw deny();
   for(const rule of rules)tx.put(ruleKey(rule.actor,rule.recipient,rule.key),rule);tx.put(grantKey(decision.ticketHash),g);tx.put(nodeGrant(source),decision.ticketHash);tx.put(nodeGrant(target),decision.ticketHash);tx.put('logical-policy:count',(tx.get<number>('logical-policy:count')??0)+rules.length);return {status:'granted',epoch:g.epoch};
  });
 }
 async function authorize(p:LogicalPublication,r:Recipient,operation:'publish'|'read'){
  try{
   if(!['publish','read'].includes(operation)||p.graphId!==d.graphId||p.revision.workspace!==d.workspace||!id.test(p.revision.actor)||!id.test(r.node)||!hash.test(r.recoveryFingerprint))return false;const key=canonKey(p.revision.key as LogicalRecordKey),actor=p.revision.actor,k=ruleKey(actor,r.node,key),rule=d.store.get<Rule>(k);if(!rule||rule.actor!==actor||rule.recipient!==r.node||rule.recoveryFingerprint!==r.recoveryFingerprint||rule.epoch!==p.revision.epoch||r.grantEpoch!==rule.epoch)return false;
   const grant=d.store.get<LogicalJoinGrant>(grantKey(rule.ticketHash));if(!grant)return false;
   // All members of the approved pair must see the same causal history.
   // A malicious enrolled writer may not hide a competing head by omitting
   // the other recipient, or change a recipient fingerprint/epoch.
   const members=[{node:grant.decision.sourceNode,recoveryFingerprint:grant.sourceRecoveryFingerprint,grantEpoch:grant.epoch},{node:grant.recipient.nodeId,recoveryFingerprint:grant.recipient.recoveryFingerprint,grantEpoch:grant.epoch}];
   if(!Array.isArray(p.recipients)||p.recipients.length!==members.length||!members.some(m=>m.node===actor)||!p.recipients.some(x=>eq(x,r)))return false;
   for(const m of members){const target=p.recipients.find(x=>x.node===m.node);if(!target||target.recoveryFingerprint!==m.recoveryFingerprint||target.grantEpoch!==m.grantEpoch||await d.live(d.workspace,m.node)!==true)return false;}
   return d.store.atomic(tx=>members.every(m=>active(tx,actor,m.node))&&eq(rule,tx.get(k))&&eq(grant,tx.get(grantKey(rule.ticketHash))));
  }catch{return false;}
 }
 function revokeNode(workspace:string,node:string){if(workspace!==d.workspace||!id.test(node))throw deny();d.store.atomic(tx=>tx.put(revokeKey(node),true));return {workspace,node,revoked:true};}
 return {grantJoin,authorize,revokeNode};
}
