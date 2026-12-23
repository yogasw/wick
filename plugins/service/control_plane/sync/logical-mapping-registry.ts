// Private owner-approved mapping authority. It stores only stable record IDs,
// a local policy commitment and the enrolled core signing public key. Local
// IDs, owner UUIDs, expected labels and config values never leave the device.
import type {Store} from '../worker/src/types.ts';
import type {LogicalJoinGrant} from './logical-policy.ts';
import type {DeliveryView} from './logical-sync.ts';
import {goJSON} from './logical-apply-permit.ts';
const enc=new TextEncoder(),hash=/^[a-f0-9]{64}$/u,id=/^[A-Za-z0-9._-]{1,128}$/u,deny=()=>Error('logical_mapping_denied');
const sha=async(b:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',b)),x=>x.toString(16).padStart(2,'0')).join('');
const eq=(a:unknown,b:unknown)=>goJSON(a)===goJSON(b);
type Key={dataset:string,id:string};
export type OwnerMappingApproval={workspace:string,graph:string,node:string,recoveryFingerprint:string,epoch:number,policySHA256:string,grantFingerprint:string,receiptFingerprint:string,remoteFingerprint:string,recordKeys:Key[]};
export type SignedMappingApproval={approval:OwnerMappingApproval,signature:string,grantPublicDER:string};
export type MappingClaims={workspace:string,graph:string,node:string,recipientFingerprint:string,epoch:number,key:Key,sourceNode:string,revisionId:string,receiptSHA256:string,mappingDigest:string,issuedAt:number,expiresAt:number};
export type MappingAttestation={claims:MappingClaims,signature:string};
export interface MappingRegistryDeps{
 store:Store;workspace:string;graph:string;receiptFingerprint:string;remoteFingerprint:string;
 ownerPin:CryptoKey;ownerFingerprint:string;
 live:(workspace:string,node:string)=>Promise<boolean>;
 now?:()=>number;
}
const record=(node:string)=>'mapping:approved:'+node,revoke=(node:string)=>'mapping:revoked:'+node;
const fields=(x:unknown,ks:string[])=>!!x&&typeof x==='object'&&!Array.isArray(x)&&Object.keys(x).length===ks.length&&ks.every(k=>Object.hasOwn(x,k));
const validKey=(k:Key)=>fields(k,['dataset','id'])&&id.test(k.id)&&(k.dataset==='connector'||k.dataset==='shared-setting'&&k.id==='config_groups_collapsed');
function decode(v:string,max:number){if(typeof v!=='string'||!(/^[A-Za-z0-9_-]+$/u.test(v))||v.length>Math.ceil(max*4/3))throw deny();const raw=Uint8Array.from(atob(v.replace(/-/g,'+').replace(/_/g,'/')),c=>c.charCodeAt(0));if(raw.length>max||btoa(String.fromCharCode(...raw)).replace(/\+/g,'-').replace(/\//g,'_').replace(/=+$/,'')!==v)throw deny();return raw;}
function normalizeApproval(a:OwnerMappingApproval):OwnerMappingApproval{
 if(!fields(a,['workspace','graph','node','recoveryFingerprint','epoch','policySHA256','grantFingerprint','receiptFingerprint','remoteFingerprint','recordKeys'])||![a.workspace,a.node].every(v=>typeof v==='string'&&id.test(v))||![a.graph,a.recoveryFingerprint,a.policySHA256,a.grantFingerprint,a.receiptFingerprint,a.remoteFingerprint].every(v=>typeof v==='string'&&hash.test(v))||!Number.isSafeInteger(a.epoch)||a.epoch<1||!Array.isArray(a.recordKeys)||!a.recordKeys.length||a.recordKeys.length>1024||!a.recordKeys.every(validKey)||new Set(a.recordKeys.map(k=>JSON.stringify([k.dataset,k.id]))).size!==a.recordKeys.length)throw deny();
 return {workspace:a.workspace,graph:a.graph,node:a.node,recoveryFingerprint:a.recoveryFingerprint,epoch:a.epoch,policySHA256:a.policySHA256,grantFingerprint:a.grantFingerprint,receiptFingerprint:a.receiptFingerprint,remoteFingerprint:a.remoteFingerprint,recordKeys:a.recordKeys.map(k=>({dataset:k.dataset,id:k.id}))};
}
function normalizeClaims(a:MappingClaims):MappingClaims{
 if(!fields(a,['workspace','graph','node','recipientFingerprint','epoch','key','sourceNode','revisionId','receiptSHA256','mappingDigest','issuedAt','expiresAt'])||![a.workspace,a.node,a.sourceNode].every(x=>typeof x==='string'&&id.test(x))||![a.graph,a.recipientFingerprint,a.revisionId,a.receiptSHA256,a.mappingDigest].every(x=>typeof x==='string'&&hash.test(x))||!validKey(a.key)||!Number.isSafeInteger(a.epoch)||a.epoch<1||!Number.isSafeInteger(a.issuedAt)||!Number.isSafeInteger(a.expiresAt))throw deny();
 return {workspace:a.workspace,graph:a.graph,node:a.node,recipientFingerprint:a.recipientFingerprint,epoch:a.epoch,key:{dataset:a.key.dataset,id:a.key.id},sourceNode:a.sourceNode,revisionId:a.revisionId,receiptSHA256:a.receiptSHA256,mappingDigest:a.mappingDigest,issuedAt:a.issuedAt,expiresAt:a.expiresAt};
}
async function verify(pin:CryptoKey,domain:string,v:unknown,s:string){const raw=decode(s,64);return raw.length===64&&await crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},pin,raw,enc.encode(domain+goJSON(v)));}
export function createLogicalMappingRegistry(d:MappingRegistryDeps){
 const now=d.now??Date.now;
 function active(tx:Store,n:string){return !tx.get(revoke(n));}
 function get(n:string){return d.store.get<SignedMappingApproval>(record(n));}
 async function register(raw:SignedMappingApproval){
  if(!fields(raw,['approval','signature','grantPublicDER']))throw deny();const a=normalizeApproval(raw.approval);
  if(a.workspace!==d.workspace||a.graph!==d.graph||a.receiptFingerprint!==d.receiptFingerprint||a.remoteFingerprint!==d.remoteFingerprint||new Set([a.grantFingerprint,a.receiptFingerprint,a.remoteFingerprint,d.ownerFingerprint]).size!==4||await d.live(d.workspace,a.node)!==true)throw deny();
  const bytes=decode(raw.grantPublicDER,4096);if(await sha(bytes)!==a.grantFingerprint)throw deny();
  await crypto.subtle.importKey('spki',bytes,{name:'ECDSA',namedCurve:'P-256'},false,['verify']);
  if(await verify(d.ownerPin,'wick/replica-owner-policy/v1\0',a,raw.signature)!==true)throw deny();
  const entry={approval:a,signature:raw.signature,grantPublicDER:raw.grantPublicDER};
  return d.store.atomic(tx=>{if(!active(tx,a.node))throw deny();const old=tx.get<SignedMappingApproval>(record(a.node));if(old&&!eq(old,entry))throw deny();if(!old)tx.put(record(a.node),entry);return {node:a.node,status:old?'already_registered':'registered'};});
 }
 async function authorizeMappings(g:LogicalJoinGrant){
  try{const a=get(g.decision.sourceNode),b=get(g.recipient.nodeId);if(!a||!b||g.decision.workspace!==d.workspace||g.decision.graphId!==d.graph||a.approval.recoveryFingerprint!==g.sourceRecoveryFingerprint||b.approval.recoveryFingerprint!==g.recipient.recoveryFingerprint||a.approval.epoch!==g.epoch||b.approval.epoch!==g.epoch)return false;
   const covers=(x:SignedMappingApproval)=>g.records.every(k=>x.approval.recordKeys.some(r=>eq(r,k)));
   if(!covers(a)||!covers(b)||await d.live(d.workspace,a.approval.node)!==true||await d.live(d.workspace,b.approval.node)!==true)return false;
   return d.store.atomic(tx=>active(tx,a.approval.node)&&active(tx,b.approval.node)&&eq(a,tx.get(record(a.approval.node)))&&eq(b,tx.get(record(b.approval.node))));
  }catch{return false;}
 }
 async function expectation(v:DeliveryView,raw?:MappingAttestation){
  try{if(!raw||!fields(raw,['claims','signature']))return null;const c=normalizeClaims(raw.claims),a=get(c.node);
   if(!a||c.workspace!==d.workspace||c.graph!==d.graph||v.graphId!==d.graph||c.node!==v.recipient.node||c.recipientFingerprint!==v.recipient.recoveryFingerprint||c.epoch!==v.recipient.grantEpoch||c.revisionId!==v.revisionId||c.sourceNode!==v.revision.actor||!eq(c.key,v.revision.key)||c.receiptSHA256!==await sha(enc.encode(goJSON({body:v.receipt.body,signature:v.receipt.signature})))||c.issuedAt<=0||c.issuedAt>now()||c.expiresAt<=now()||c.expiresAt-c.issuedAt>30_000||a.approval.recoveryFingerprint!==c.recipientFingerprint||a.approval.epoch!==c.epoch||!a.approval.recordKeys.some(k=>eq(k,c.key))||await d.live(d.workspace,c.node)!==true||await d.live(d.workspace,c.sourceNode)!==true)return null;
   const pin=await crypto.subtle.importKey('spki',decode(a.grantPublicDER,4096),{name:'ECDSA',namedCurve:'P-256'},false,['verify']);
   if(await verify(pin,'wick/replica-mapping-attestation/v1\0',c,raw.signature)!==true)return null;
   return d.store.atomic(tx=>active(tx,c.node)&&active(tx,c.sourceNode)&&eq(a,tx.get(record(c.node)))&&c.expiresAt>now()?c.mappingDigest:null);
  }catch{return null;}
 }
 function revokeNode(workspace:string,node:string){if(workspace!==d.workspace||!id.test(node))throw deny();d.store.atomic(tx=>tx.put(revoke(node),true));return {workspace,node,revoked:true};}
 return {register,authorizeMappings,expectation,revokeNode};
}
