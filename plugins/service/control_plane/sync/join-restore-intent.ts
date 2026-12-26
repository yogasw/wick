// Browser-safe shared exact restore intent contract. This validates shape
// and bounded scope, not authorization; private approval still verifies
// the signed owner proof and current source/recipient evidence.
const id=/^[A-Za-z0-9_-]{1,64}$/,hash=/^[a-f0-9]{64}$/,token=/^[A-Za-z0-9_-]{43}$/;
const text=(v:unknown,re:RegExp):v is string=>typeof v==='string'&&re.test(v);
const exact=(v:unknown,fields:string[])=>!!v&&typeof v==='object'&&!Array.isArray(v)&&Object.keys(v).length===fields.length&&fields.every(k=>Object.hasOwn(v,k));
// The owner-approved completion window is bounded but accommodates a slow
// 512 MiB restore. Each machine request still requires a new proof and
// the storage authority issues separate short-lived per-operation leases.
const maxRestoreWindow=4*60*60_000;
export type JoinRestoreIntent={
 kind:'r2-existing-baseline';workspace:string;graphId:string;ticketHash:string;sourceNode:string;recipientNode:string;
 sourceRecoveryFingerprint:string;recipientFingerprint:string;recipientRecoveryFingerprint:string;dataset:string;
 manifestDigest:string;receiptDigest:string;generation:number;keyEpoch:number;policyEpoch:number;expiresAt:number;
 workspaceRecoveryFingerprint?:string;workspaceRecoveryEnvelopeSHA256?:string;workspaceRecoveryKeyId?:string;
};
export function validJoinRestoreIntent(raw:unknown,workspace:string,graphId:string,now:number):raw is JoinRestoreIntent{
 const i=raw as JoinRestoreIntent;
 const custody=!!i&&typeof i==='object'&&Object.hasOwn(i,'workspaceRecoveryFingerprint');
 return exact(i,['kind','workspace','graphId','ticketHash','sourceNode','recipientNode','sourceRecoveryFingerprint','recipientFingerprint','recipientRecoveryFingerprint','dataset','manifestDigest','receiptDigest','generation','keyEpoch','policyEpoch','expiresAt',...(custody?['workspaceRecoveryFingerprint','workspaceRecoveryEnvelopeSHA256','workspaceRecoveryKeyId']:[])])&&
 (!custody||(text(i.workspaceRecoveryFingerprint,hash)&&text(i.workspaceRecoveryEnvelopeSHA256,hash)&&typeof i.workspaceRecoveryKeyId==='string'&&/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/.test(i.workspaceRecoveryKeyId)&&i.workspaceRecoveryFingerprint!==i.sourceRecoveryFingerprint&&i.workspaceRecoveryFingerprint!==i.recipientRecoveryFingerprint))&&
 i.kind==='r2-existing-baseline'&&i.workspace===workspace&&text(i.workspace,id)&&i.graphId===graphId&&text(i.graphId,hash)&&text(i.ticketHash,token)&&text(i.sourceNode,id)&&text(i.recipientNode,id)&&i.sourceNode!==i.recipientNode&&text(i.dataset,id)&&
 [i.sourceRecoveryFingerprint,i.recipientRecoveryFingerprint,i.manifestDigest,i.receiptDigest].every(x=>text(x,hash))&&i.sourceRecoveryFingerprint!==i.recipientRecoveryFingerprint&&text(i.recipientFingerprint,token)&&
 [i.generation,i.keyEpoch,i.policyEpoch].every(x=>Number.isSafeInteger(x)&&x>0)&&Number.isSafeInteger(i.expiresAt)&&i.expiresAt>now&&i.expiresAt<=now+maxRestoreWindow;
}
