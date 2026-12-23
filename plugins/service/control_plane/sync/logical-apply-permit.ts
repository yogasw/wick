// Exact local-apply authorization. Only a private reviewed issuer may access
// the authoritative coordinator and independently approved local mapping.
// No caller-provided label, principal, revision, grant epoch, or causal flag.
import type {DeliveryView} from './logical-sync.ts';
import type {MappingAttestation} from './logical-mapping-registry.ts';
const id=/^[A-Za-z0-9._-]{1,128}$/u,hash=/^[a-f0-9]{64}$/u;
const deny=()=>Error('logical_apply_permit_unavailable');
const enc=new TextEncoder();
const sha=async(v:string)=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',enc.encode(v))),x=>x.toString(16).padStart(2,'0')).join('');
// Exact Go encoding/json escaping for signed permit structs.
export const goJSON=(x:unknown)=>JSON.stringify(x).replace(/[<>&\u2028\u2029]/gu,c=>'\\u'+c.charCodeAt(0).toString(16).padStart(4,'0'));
const eq=(a:unknown,b:unknown)=>goJSON(a)===goJSON(b);
// Only the opaque commitment to private local CAS/mapping state traverses
// the authority graph. A node-local grant separately binds the actual UUID,
// owner, labels and expected state; never disclose these to the provider.
export type ApplyPermit={action:'apply',workspace:string,graph:string,node:string,recipientFingerprint:string,epoch:number,key:{dataset:string,id:string},sourceNode:string,revisionId:string,receiptSHA256:string,mappingDigest:string,issuedAt:number,expiresAt:number};
export type SignedApplyPermit={permit:ApplyPermit,signature:string};
export interface ApplyPermitDeps{
 workspace:string;graph:string;
 currentApply:(workspace:string,node:string,cursor:number)=>Promise<DeliveryView|null>;
 // Independently approved commitment to exact private local CAS state.
 // No plaintext labels, IDs or expected values may cross this boundary.
 expectation:(delivery:DeliveryView,attestation?:MappingAttestation)=>Promise<string|null>;
 sign:(canonical:string)=>Promise<string>;
 verify:(canonical:string,signature:string)=>Promise<boolean>;
 now?:()=>number;
}
function validateExpected(e:string|null):string{
 if(typeof e!=='string'||!hash.test(e))throw deny();return e;
}
export function createApplyPermitIssuer(d:ApplyPermitDeps){
 const now=d.now??Date.now;
 async function issue(workspace:string,node:string,cursor:number,attestation?:MappingAttestation):Promise<SignedApplyPermit>{
  if(workspace!==d.workspace||!id.test(workspace)||!id.test(node)||!hash.test(d.graph)||!Number.isSafeInteger(cursor)||cursor<1||cursor>4096)throw deny();
  const view=await d.currentApply(workspace,node,cursor);
  if(!view||view.cursor!==cursor||view.graphId!==d.graph||view.revision.workspace!==workspace||view.recipient.node!==node||view.revision.deleted||!hash.test(view.revisionId)||!id.test(view.revision.actor)||!hash.test(view.recipient.recoveryFingerprint)||view.recipient.grantEpoch!==view.revision.epoch||!Number.isSafeInteger(view.recipient.grantEpoch)||view.recipient.grantEpoch<1||!id.test(view.revision.key.id))throw deny();
  if(view.revision.key.dataset!=='connector'&&(view.revision.key.dataset!=='shared-setting'||view.revision.key.id!=='config_groups_collapsed'))throw deny();
  const e=validateExpected(await d.expectation(view,attestation));
  const issuedAt=now();if(!Number.isSafeInteger(issuedAt)||issuedAt<=0)throw deny();
  const p:ApplyPermit={action:'apply',workspace,graph:d.graph,node,recipientFingerprint:view.recipient.recoveryFingerprint,epoch:view.recipient.grantEpoch,key:{dataset:view.revision.key.dataset,id:view.revision.key.id},sourceNode:view.revision.actor,revisionId:view.revisionId,receiptSHA256:await sha(goJSON({body:view.receipt.body,signature:view.receipt.signature})),mappingDigest:e,issuedAt,expiresAt:issuedAt+30_000};
  // goJSON must follow Go RemoteApplyPermit field ordering.
  const canonical=goJSON(p),sig=await d.sign(canonical);
  if(typeof sig!=='string'||!(/^[A-Za-z0-9_-]{86}$/u.test(sig))||await d.verify(canonical,sig)!==true)throw deny();
  // Async signer and mapping checks may race with revocation/new heads.
  // Never hand the signed token out unless both independently resolve again.
  if(!eq(e,validateExpected(await d.expectation(view,attestation)))||!eq(view,await d.currentApply(workspace,node,cursor))||now()>=p.expiresAt)throw deny();
  return {permit:p,signature:sig};
 }
 return {issue};
}
