import type { JoinRestoreRowObservation } from './join-restore-observation.ts';
// Private, purpose-bound authorization for reading an existing immutable R2
// baseline for an already paired recipient. No public routes, storage grants,
// production bindings, plaintext or private recovery key in this module.
// The caller must consume an authenticated proof-v1 operation at machine
// ingress and retain the exact owner authorization; ordinary pairing and a
// logical-merge decision do not themselves authorize physical restore.
import type {DatabaseJoinDecision,JoinRecipient} from '../worker/src/database-join.ts';
import type {JoinSourceEvidence} from './logical-policy.ts';
import type {Store} from '../worker/src/types.ts';
import {bytes,encode} from '../worker/src/auth.ts';
import {KEY_ENVELOPE_LIMIT,KEY_ENVELOPE_MIN} from './key-envelope-registry.ts';
const id=/^[A-Za-z0-9_-]{1,64}$/,hash=/^[a-f0-9]{64}$/,token=/^[A-Za-z0-9_-]{43}$/;
const text=(v:unknown,re:RegExp):v is string=>typeof v==='string'&&re.test(v);
const exact=(v:unknown,fields:string[])=>!!v&&typeof v==='object'&&!Array.isArray(v)&&Object.keys(v).length===fields.length&&fields.every(k=>Object.hasOwn(v,k));
const deny=()=>Error('join_restore_not_authorized');
const same=(a:unknown,b:unknown)=>JSON.stringify(a)===JSON.stringify(b);
const prefix='join-restore:permit:';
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
type Row={intent:JoinRestoreIntent;decision:DatabaseJoinDecision;recipient:JoinRecipient;signature:string;envelopeDigest?:string;schemaDigest?:string;preview?:JoinRestorePreview;previewSignature?:string};
export type SignedJoinRestorePermit={intent:JoinRestoreIntent;signature:string;recipientPublic:string;envelopeDigest?:string;envelopeCommitted:boolean;schemaDigest?:string;artifactSignature?:string;preview?:JoinRestorePreview;previewSignature?:string};
export type JoinRecoveryIdentity={sourceRecoveryFingerprint:string;recipientRecoveryFingerprint:string;keyEpoch:number;workspaceRecoveryFingerprint?:string};
export type JoinRestoreRenewalScope=Omit<JoinRestoreIntent,'expiresAt'>;
export type JoinRestoreAccess={intent:JoinRestoreIntent;envelopeDigest:string};
export const joinRestoreSigningInput=(i:JoinRestoreIntent)=>JSON.stringify(['wick-join-r2-restore-v1',i.workspace,i.graphId,i.ticketHash,i.sourceNode,i.recipientNode,i.sourceRecoveryFingerprint,i.recipientFingerprint,i.recipientRecoveryFingerprint,i.dataset,i.manifestDigest,i.receiptDigest,i.generation,i.keyEpoch,i.policyEpoch,i.expiresAt,...(i.workspaceRecoveryFingerprint?['workspace-recovery',i.workspaceRecoveryFingerprint,i.workspaceRecoveryEnvelopeSHA256,i.workspaceRecoveryKeyId]:[])]);
export const joinRestoreArtifactInput=(i:JoinRestoreIntent,ed:string,sd:string)=>JSON.stringify(['wick-join-r2-artifact-v1',i.workspace,i.graphId,i.ticketHash,i.manifestDigest,i.receiptDigest,i.recipientNode,i.recipientRecoveryFingerprint,ed,sd]);
export const joinRestorePreviewInput=(i:JoinRestoreIntent,v:JoinRestorePreview)=>JSON.stringify(['wick-join-r2-preview-v1',i.workspace,i.graphId,i.ticketHash,i.sourceNode,i.recipientNode,i.manifestDigest,i.receiptDigest,v.schemaDigest,v.connectorCount,v.customDefinitionCount,v.verifiedAt]);
export type JoinRestoreAction='publish-envelope'|'read-envelope'|'read-manifest'|'read-chunk'|'report-preview';
export type JoinRestorePreview={manifestDigest:string;receiptDigest:string;schemaDigest:string;connectorCount:number;customDefinitionCount:number;verifiedAt:number};
export type JoinRestoreProof={actor:string;action:JoinRestoreAction;ticketHash:string;manifestDigest:string;recipientNode:string;envelopeDigest?:string;schemaDigest?:string;index?:number;chunkDigest?:string;previewDigest?:string};
type Deps={
 store:Store;workspace:string;graphId:string;now:()=>number;workspaceRecoveryEnabled?:boolean;
 // Authenticate a fresh purpose-bound owner passkey over the exact intent.
 verifyOwner:(intent:Readonly<JoinRestoreIntent>,proof:unknown)=>Promise<boolean>;
 signPermit:(body:string)=>Promise<string>;
 authenticatePoll:(workspace:string,actor:string,credential:unknown,ticketHash?:string)=>Promise<boolean>;
 // Resolve the exact immutable historical signed source receipt and its
 // currently authorized graph, policy and source recovery custody.
 sourceEvidence:(workspace:string,source:string,dataset:string,graph:string)=>Promise<JoinSourceEvidence|null>;
 // Both identities are already paired; confirm the recipient still owns
 // the approved recovery key and proof-signing key, and the join decision.
 verifiedPossession:(decision:DatabaseJoinDecision,recipient:JoinRecipient)=>Promise<boolean>;
 live:(workspace:string,node:string)=>Promise<boolean>;
 // Independent machine ingress proof verification, including counter,
 // exact action, recipient, manifest, envelope/index/digest and actor.
 authenticate:(proof:Readonly<JoinRestoreProof>,credential:unknown)=>Promise<boolean>;
 // Storage must confirm the exact encrypted envelope was durably committed
 // for this recipient; merely reserving its digest is not sufficient.
 committedEnvelope?:(intent:Readonly<JoinRestoreIntent>,digest:string)=>Promise<boolean>;
 // Read-only check of the original immutable manifest's index and digest.
 committedChunk:(intent:Readonly<JoinRestoreIntent>,index:number,digest:string)=>Promise<boolean>;
 // Private custodian returns only the newly encrypted recipient envelope.
 // Called on recipient's fresh authenticated poll of an exact approved,
 // persisted permit, never on an arbitrary source-supplied request.
 rewrapWorkspace?:(intent:Readonly<JoinRestoreIntent>,permitSignature:string,recipientPublic:string)=>Promise<{body:Uint8Array;schemaDigest:string}>;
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
function valid(i:JoinRestoreIntent,d:Deps,now:number){return validJoinRestoreIntent(i,d.workspace,d.graphId,now);}
// Independent private custody recipient checks the exact signed permit,
// never an untrusted caller actor or bare approved boolean.
export async function verifyWorkspaceRestoreSignature(i:unknown,signature:unknown,workspace:string,graph:string,jwkRaw:unknown,now=Date.now()):Promise<boolean>{
 try{
  if(!validJoinRestoreIntent(i,workspace,graph,now)||!i.workspaceRecoveryFingerprint||typeof signature!=="string"||!/^[A-Za-z0-9_-]{86}$/.test(signature)||typeof jwkRaw!=="string")return false;
  const raw=bytes(signature);if(raw.length!==64||encode(raw)!==signature)return false;
  const {kty,crv,x,y}=JSON.parse(jwkRaw);if(kty!=="EC"||crv!=="P-256"||!x||!y)return false;
  const key=await crypto.subtle.importKey("jwk",{kty,crv,x,y},{name:"ECDSA",namedCurve:"P-256"},false,["verify"]);
  return await crypto.subtle.verify({name:"ECDSA",hash:"SHA-256"},key,raw,new TextEncoder().encode(joinRestoreSigningInput(i)));
 }catch{return false;}
}

export function matchesSource(i:JoinRestoreIntent,s:JoinSourceEvidence|null){
 return !!s&&s.workspace===i.workspace&&s.sourceNode===i.sourceNode&&s.dataset===i.dataset&&s.graphId===i.graphId&&s.manifestDigest===i.manifestDigest&&s.receiptDigest===i.receiptDigest&&s.generation===i.generation&&s.keyEpoch===i.keyEpoch&&s.recoveryFingerprint===i.sourceRecoveryFingerprint&&s.policyEpoch===i.policyEpoch&&(!i.workspaceRecoveryFingerprint||(s.workspaceRecoveryFingerprint===i.workspaceRecoveryFingerprint&&s.workspaceRecoveryEnvelopeSHA256===i.workspaceRecoveryEnvelopeSHA256&&s.workspaceRecoveryKeyId===i.workspaceRecoveryKeyId));
}
function matchesJoin(i:JoinRestoreIntent,d:DatabaseJoinDecision,r:JoinRecipient){
 return !!d&&!!r&&d.workspace===i.workspace&&d.graphId===i.graphId&&d.ticketHash===i.ticketHash&&d.sourceNode===i.sourceNode&&d.dataset===i.dataset&&d.manifestDigest===i.manifestDigest&&d.receiptDigest===i.receiptDigest&&d.generation===i.generation&&d.keyEpoch===i.keyEpoch&&r.nodeId===i.recipientNode&&r.fingerprint===i.recipientFingerprint&&r.recoveryFingerprint===i.recipientRecoveryFingerprint;
}
const key=(t:string)=>prefix+t;
const revoked=(node:string)=>'join-restore:revoked:'+node;
const opaqueKey=(ticketHash:string)=>'join-restore:opaque-envelope:'+ticketHash;
type OpaqueEnvelope={intent:JoinRestoreIntent;digest:string;schemaDigest:string;artifactSignature:string;encoded:string;length:number};
const opaqueDigest=async(bytes:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',Uint8Array.from(bytes))),x=>x.toString(16).padStart(2,'0')).join('');
function decodeOpaque(row:OpaqueEnvelope){
 if(!row||!Number.isSafeInteger(row.length)||row.length<KEY_ENVELOPE_MIN||row.length>KEY_ENVELOPE_LIMIT||typeof row.encoded!=='string'||row.encoded.length>Math.ceil(KEY_ENVELOPE_LIMIT/3)*4)throw deny();
 const bytes=Uint8Array.from(atob(row.encoded),c=>c.charCodeAt(0));
 if(bytes.length!==row.length||btoa(String.fromCharCode(...bytes))!==row.encoded)throw deny();
 return bytes;
}
export function createJoinR2RestorePolicy(d:Deps){
 async function committedEnvelope(i:JoinRestoreIntent,digest:string){
  if(d.committedEnvelope)return d.committedEnvelope(i,digest);
  const row=d.store.get<OpaqueEnvelope>(opaqueKey(i.ticketHash));
  return !!row&&same(row.intent,i)&&row.digest===digest&&await opaqueDigest(decodeOpaque(row))===digest;
 }
 async function check(i:JoinRestoreIntent){
  return valid(i,d,d.now())&&await d.live(i.workspace,i.sourceNode)===true&&await d.live(i.workspace,i.recipientNode)===true&&matchesSource(i,await d.sourceEvidence(i.workspace,i.sourceNode,i.dataset,i.graphId));
 }
 function alive(tx:Store,i:JoinRestoreIntent){return !tx.get(revoked(i.sourceNode))&&!tx.get(revoked(i.recipientNode))&&valid(i,d,d.now());}
 async function approve(raw:JoinRestoreIntent,decision:DatabaseJoinDecision,recipient:JoinRecipient,ownerProof:unknown){
  const i=Object.freeze(structuredClone(raw)),j=structuredClone(decision),r=structuredClone(recipient);
  if(!valid(i,d,d.now())||(i.workspaceRecoveryFingerprint&&!d.rewrapWorkspace)||!matchesJoin(i,j,r)||await d.verifiedPossession(j,r)!==true||await d.verifyOwner(i,ownerProof)!==true||!await check(i))throw deny();
  const signature=await d.signPermit(joinRestoreSigningInput(i));
  if(typeof signature!=='string'||! /^[A-Za-z0-9_-]{86}$/.test(signature)||!await check(i))throw deny();
  return d.store.atomic(tx=>{
   if(!alive(tx,i))throw deny();
   const old=tx.get<Row>(key(i.ticketHash));
   // One exact permit per ticket; renewal/retarget cannot mutate a prior
   // authorization. A separate reviewed renewal contract is required.
   if(old&&(!same(old.decision,j)||!same(old.recipient,r)))throw deny();
   if(old&&!same(old.intent,i)){
    // Fresh exact passkey may renew only the unfinished expired restore,
    // preserving original manifest, recipient and envelope identity.
    if(old.preview||old.intent.expiresAt>d.now()||!same({...old.intent,expiresAt:i.expiresAt},i))throw deny();
    const opaque=tx.get<OpaqueEnvelope>(opaqueKey(i.ticketHash));
    if(opaque){if(!same(opaque.intent,old.intent)||opaque.digest!==old.envelopeDigest||opaque.schemaDigest!==old.schemaDigest)throw deny();tx.put(opaqueKey(i.ticketHash),{...opaque,intent:i});}
    tx.put(key(i.ticketHash),{...old,intent:i,signature});
    return {status:'approved'} as const;
   }
   if(!old){if(tx.list<Row>(prefix,201).length>=200)throw deny();tx.put(key(i.ticketHash),{intent:i,decision:j,recipient:r,signature} satisfies Row);}
   return {status:old?'already-approved':'approved'} as const;
  });
 }
 // A machine may discover only its own exact active signed permit. This
 // call returns public recipient recovery key material, never an envelope
 // or a storage lease. A settled pairing token may have expired.
 async function poll(actor:string,credential:unknown,ticketHash?:string):Promise<SignedJoinRestorePermit|null>{
  if(!text(actor,id)||(ticketHash!==undefined&&!text(ticketHash,token))||await d.live(d.workspace,actor)!==true||await d.authenticatePoll(d.workspace,actor,credential,ticketHash)!==true)throw deny();
  let rows:Row[];
  if(ticketHash===undefined){
   const listed=d.store.list<Row>(prefix,201);
   if(listed.length>200)throw deny();
   rows=listed.map(([,row])=>row);
  }else{
   const row=d.store.get<Row>(key(ticketHash));
   rows=row?.intent.ticketHash===ticketHash?[row]:[];
  }
  const ours=rows.filter(row=>row.intent.sourceNode===actor||row.intent.recipientNode===actor);
  const active:Row[]=[];
  for(const row of ours){
   if(await d.verifiedPossession(row.decision,row.recipient)!==true)continue;
   // A completed, signed preview is historical acknowledgement, not a
   // renewed storage-read permit. A disconnected device can recover this
   // exact marker after expiry without another owner action or pairing.
   const completed=!!row.preview&&!!row.previewSignature&&row.preview.verifiedAt>0&&
    row.preview.verifiedAt<=d.now()&&row.preview.verifiedAt<row.intent.expiresAt;
   if(completed){
    if(await d.live(row.intent.workspace,row.intent.sourceNode)!==true||await d.live(row.intent.workspace,row.intent.recipientNode)!==true)continue;
   }else if(!await check(row.intent))continue;
   if(d.store.atomic(tx=>(completed?!tx.get(revoked(row.intent.sourceNode))&&!tx.get(revoked(row.intent.recipientNode)):alive(tx,row.intent))&&same(row,tx.get(key(row.intent.ticketHash)))))active.push(row);
  }
  if(active.length>1)throw deny();
  if(!active.length)return null;
  let row=active[0];
  if(!row.preview&&row.intent.workspaceRecoveryFingerprint&&actor===row.intent.recipientNode&&!row.envelopeDigest){
   // Recipient has authenticated a fresh proof-v1 poll and possession.
   // The existing owner approval is exact; the source is not contacted.
   row=await commitWorkspaceArtifact(row);
  }
  // Preview acknowledgement describes historical verified state. Its
  // signed artifact metadata is retained even if the object is no longer
  // currently readable. Only unfinished permits require a live commit check.
  const envelopeCommitted=!!row.envelopeDigest&&(row.preview!==undefined||await committedEnvelope(row.intent,row.envelopeDigest)===true);
  const artifact=envelopeCommitted?d.store.get<OpaqueEnvelope>(opaqueKey(row.intent.ticketHash)):undefined;
  if(artifact&&(!same(artifact.intent,row.intent)||artifact.digest!==row.envelopeDigest||artifact.schemaDigest!==row.schemaDigest))throw deny();
  if(envelopeCommitted&&!d.committedEnvelope&&(!artifact||!text(artifact.schemaDigest,hash)||! /^[A-Za-z0-9_-]{86}$/.test(artifact.artifactSignature)))throw deny();
  // Storage checks can yield; recheck the exact completed row and live
  // registration before serving even historical acknowledgement metadata.
  if(row.preview&&(await d.live(row.intent.workspace,row.intent.sourceNode)!==true||
    await d.live(row.intent.workspace,row.intent.recipientNode)!==true||
    !d.store.atomic(tx=>!tx.get(revoked(row.intent.sourceNode))&&!tx.get(revoked(row.intent.recipientNode))&&same(row,tx.get(key(row.intent.ticketHash))))))throw deny();
  return {intent:row.intent,signature:row.signature,recipientPublic:row.recipient.recoveryPublic,...(row.envelopeDigest?{envelopeDigest:row.envelopeDigest}:{}),envelopeCommitted,...(artifact?{schemaDigest:artifact.schemaDigest,artifactSignature:artifact.artifactSignature}:{}),...(row.preview&&row.previewSignature?{preview:row.preview,previewSignature:row.previewSignature}:{})};
 }
 async function commitWorkspaceArtifact(row:Row):Promise<Row>{
  const i=row.intent;
  if(!i.workspaceRecoveryFingerprint||!d.rewrapWorkspace||d.committedEnvelope||!await check(i)||await d.verifiedPossession(row.decision,row.recipient)!==true)throw deny();
  const result=await d.rewrapWorkspace(i,row.signature,row.recipient.recoveryPublic);
  if(!(result?.body instanceof Uint8Array)||result.body.length<KEY_ENVELOPE_MIN||result.body.length>KEY_ENVELOPE_LIMIT||!text(result.schemaDigest,hash))throw deny();
  const bytes=Uint8Array.from(result.body),digest=await opaqueDigest(bytes);
  const artifactSignature=await d.signPermit(joinRestoreArtifactInput(i,digest,result.schemaDigest));
  if(! /^[A-Za-z0-9_-]{86}$/.test(artifactSignature)||!await check(i)||await d.verifiedPossession(row.decision,row.recipient)!==true)throw deny();
  return d.store.atomic(tx=>{
   const current=tx.get<Row>(key(i.ticketHash));
   if(!current||!same(current.intent,i)||!same(current.decision,row.decision)||!same(current.recipient,row.recipient)||!alive(tx,i))throw deny();
   if(current.envelopeDigest){
    const prior=tx.get<OpaqueEnvelope>(opaqueKey(i.ticketHash));
    if(!prior||!same(prior.intent,i)||prior.digest!==current.envelopeDigest||prior.schemaDigest!==current.schemaDigest)throw deny();
    return current; // concurrent exact retry returns the first immutable artifact
   }
   const value:OpaqueEnvelope={intent:i,digest,schemaDigest:result.schemaDigest,artifactSignature,encoded:btoa(String.fromCharCode(...bytes)),length:bytes.length};
   const next={...current,envelopeDigest:digest,schemaDigest:result.schemaDigest};
   tx.put(opaqueKey(i.ticketHash),value);tx.put(key(i.ticketHash),next);
   return next;
  });
 }
 // Live revalidation for an already issued private storage lease. Never
 // consumes a machine proof or authorizes a new lease by itself.
 async function revalidate(access:JoinRestoreAccess):Promise<boolean>{
  try{
   const i=structuredClone(access.intent),ed=access.envelopeDigest;
   if(!text(ed,hash)||!await check(i))return false;
   const row=d.store.get<Row>(key(i.ticketHash));
   if(!row||!same(row.intent,i)||row.envelopeDigest!==ed||await d.verifiedPossession(row.decision,row.recipient)!==true||await committedEnvelope(i,ed)!==true)return false;
   return d.store.atomic(tx=>{const current=tx.get<Row>(key(i.ticketHash));return alive(tx,i)&&same(current,row);});
  }catch{return false;}
 }
 async function authorize(raw:JoinRestoreProof,credential:unknown){
  const p=Object.freeze(structuredClone(raw));
  if(!p||!text(p.ticketHash,token)||!text(p.manifestDigest,hash)||!text(p.actor,id)||!text(p.recipientNode,id))throw deny();
  const base=['actor','action','ticketHash','manifestDigest','recipientNode'];
  if(p.action==='publish-envelope'||p.action==='read-envelope'){
   if(!exact(p,[...base,'envelopeDigest',...(p.action==='publish-envelope'?['schemaDigest']:[])])||!text(p.envelopeDigest,hash)||p.action==='publish-envelope'&&!text(p.schemaDigest,hash))throw deny();
  }else if(p.action==='report-preview'){
   if(!exact(p,[...base,'previewDigest'])||!text(p.previewDigest,hash))throw deny();
  }else if(p.action==='read-chunk'){
   if(!exact(p,[...base,'index','chunkDigest'])||!Number.isSafeInteger(p.index)||(p.index as number)<0||(p.index as number)>=512||!text(p.chunkDigest,hash))throw deny();
  }else if(p.action!=='read-manifest'||!exact(p,base))throw deny();
  const row=d.store.get<Row>(key(p.ticketHash));if(!row)throw deny();
  const i=row.intent;
  if(i.workspaceRecoveryFingerprint&&p.action==='publish-envelope')throw deny();
  if(i.manifestDigest!==p.manifestDigest||i.recipientNode!==p.recipientNode||p.actor!==(p.action==='publish-envelope'?i.sourceNode:i.recipientNode)||!await check(i)||await d.verifiedPossession(row.decision,row.recipient)!==true||await d.authenticate(p,credential)!==true)throw deny();
  if(p.action!=='publish-envelope'){
   if(!row.envelopeDigest||await committedEnvelope(i,row.envelopeDigest)!==true)throw deny();
   if(p.action==='read-chunk'&&await d.committedChunk(i,p.index!,p.chunkDigest!)!==true)throw deny();
  }
  return d.store.atomic(tx=>{
   const current=tx.get<Row>(key(p.ticketHash));
   if(!current||!same(current.intent,i)||!same(current.decision,row.decision)||!same(current.recipient,row.recipient)||!alive(tx,i))throw deny();
   if(p.action==='publish-envelope'){
    // Exact encrypted envelope digest only. Storage verifies the bytes,
    // binds this digest to the approved recipient, and commits privately.
    if(current.envelopeDigest&&(current.envelopeDigest!==p.envelopeDigest||current.schemaDigest!==p.schemaDigest))throw deny();
    if(!current.envelopeDigest)tx.put(key(p.ticketHash),{...current,envelopeDigest:p.envelopeDigest,schemaDigest:p.schemaDigest});
   }else{
    if(!current.envelopeDigest||current.envelopeDigest!==row.envelopeDigest||(p.action==='read-envelope'&&current.envelopeDigest!==p.envelopeDigest))throw deny();
   }
   // Caller must independently recheck scope at storage I/O; this
   // assertion alone is not a transferable storage lease.
   return {intent:structuredClone(i),envelopeDigest:p.action==='publish-envelope'?p.envelopeDigest:current.envelopeDigest};
  });
 }
 // Existing private security DO stores only the bounded HPKE ciphertext.
 // The source must durably retain exact bytes for retry; replacing the
 // envelope digest is impossible with the same authorization.
 async function publishEnvelope(proof:JoinRestoreProof,body:Uint8Array,credential:unknown){
  if(d.committedEnvelope||proof.action!=='publish-envelope'||!(body instanceof Uint8Array)||body.length<KEY_ENVELOPE_MIN||body.length>KEY_ENVELOPE_LIMIT)throw deny();
  const bytes=Uint8Array.from(body),digest=await opaqueDigest(bytes);
  if(digest!==proof.envelopeDigest)throw deny();
  const {intent}=await authorize(proof,credential),encoded=btoa(String.fromCharCode(...bytes));
  const row=d.store.get<Row>(key(intent.ticketHash));
  if(!row||row.schemaDigest!==proof.schemaDigest||!await check(intent)||await d.verifiedPossession(row.decision,row.recipient)!==true)throw deny();
  const artifactSignature=await d.signPermit(joinRestoreArtifactInput(intent,digest,proof.schemaDigest!));
  if(! /^[A-Za-z0-9_-]{86}$/.test(artifactSignature)||!await check(intent))throw deny();
  return d.store.atomic(tx=>{
   const current=tx.get<Row>(key(intent.ticketHash));
   if(!same(current,row)||!current||!alive(tx,intent)||current.envelopeDigest!==digest)throw deny();
   const prior=tx.get<OpaqueEnvelope>(opaqueKey(intent.ticketHash)),value={intent,digest,schemaDigest:proof.schemaDigest!,artifactSignature,encoded,length:bytes.length};
   if(prior&&(!same(prior.intent,intent)||prior.digest!==digest||prior.schemaDigest!==proof.schemaDigest||prior.encoded!==encoded||prior.length!==bytes.length))throw deny();
   if(!prior)tx.put(opaqueKey(intent.ticketHash),value);
   return {digest,stored:true,created:!prior};
  });
 }
 async function readEnvelope(proof:JoinRestoreProof,credential:unknown){
  if(d.committedEnvelope||proof.action!=='read-envelope')throw deny();
  const access=await authorize(proof,credential);
  const row=d.store.get<OpaqueEnvelope>(opaqueKey(access.intent.ticketHash));
  if(!row||!same(row.intent,access.intent)||row.digest!==access.envelopeDigest)throw deny();
  const bytes=decodeOpaque(row);
  if(await opaqueDigest(bytes)!==row.digest||!await revalidate({intent:access.intent,envelopeDigest:row.digest}))throw deny();
  return bytes;
 }
 // Observe only the exact permit row in the existing verified claim
 // transaction. A recorded row is not proof of a usable grant. No raw
 // receipt, key, scope, signature or provider detail leaves this observation.
 function ownerRowObservation(tx:Store,decision:DatabaseJoinDecision,recipient:JoinRecipient):JoinRestoreRowObservation{
  if(decision.workspace!==d.workspace||decision.graphId!==d.graphId||
    !text(decision.sourceNode,id)||!text(recipient.nodeId,id)||
    decision.sourceNode===recipient.nodeId||!text(decision.ticketHash,token))return 'invalid';
  if(tx.get(revoked(decision.sourceNode))!==undefined||tx.get(revoked(recipient.nodeId))!==undefined)return 'revoked';
  const row=tx.get<Row>(key(decision.ticketHash));
  if(row===undefined)return 'absent';
  if(!row?.intent||!matchesJoin(row.intent,decision,recipient)||!same(row.decision,decision)||
    !same(row.recipient,recipient)||!Number.isSafeInteger(row.intent.expiresAt)||row.intent.expiresAt<=0)return 'invalid';
  if(row.preview)return 'recorded-preview';
  return row.intent.expiresAt<=d.now()?'recorded-expired':'recorded-unexpired';
 }
 // An expired row is only a renewal candidate, not a valid permit.
 // This synchronous read shares the verified-claim transaction. The Gate
 // must independently match the current source evidence before display.
 function ownerRenewalCandidate(tx:Store,decision:DatabaseJoinDecision,recipient:JoinRecipient):JoinRestoreRenewalScope|undefined{
  if(ownerRowObservation(tx,decision,recipient)!=='recorded-expired')return undefined;
  const row=tx.get<Row>(key(decision.ticketHash));
  if(!row||row.preview)return undefined;
  const {expiresAt:_,...scope}=row.intent;
  return scope;
 }
 function ownerNoPermit(tx:Store,decision:DatabaseJoinDecision,recipient:JoinRecipient){
  return ownerRowObservation(tx,decision,recipient)==='absent';
 }
 async function liveOwnerPair(i:JoinRestoreIntent){
  const [source,recipient]=await Promise.all([d.live(i.workspace,i.sourceNode),d.live(i.workspace,i.recipientNode)]);
  return source===true&&recipient===true;
 }
 function currentOwnerRow(row:Row){
  const i=row.intent;
  return d.store.atomic(tx=>tx.get(revoked(i.sourceNode))===undefined&&
    tx.get(revoked(i.recipientNode))===undefined&&same(row,tx.get(key(i.ticketHash))));
 }
 // Owner-only aggregate status for this already paired exact Join. This
 // read does not authorize a restore; approval still revalidates separately.
 async function ownerStatus(decision:DatabaseJoinDecision,recipient:JoinRecipient){
  const row=d.store.get<Row>(key(decision.ticketHash));
  if(row===undefined){
   if(!ownerNoPermit(d.store,decision,recipient))throw deny();
   return {state:'not-started'};
  }
  if(!row?.intent||!matchesJoin(row.intent,decision,recipient)||!same(row.decision,decision)||
      !same(row.recipient,recipient)||!Number.isSafeInteger(row.intent.expiresAt)||row.intent.expiresAt<=0)throw deny();
  const i=row.intent;
  if(!currentOwnerRow(row)||!await liveOwnerPair(i))return {state:'expired-or-revoked'};
  // Completed preview is historical signed evidence, not renewed storage
  // access. Its optional workspace custody check may be unavailable.
  const sourceEvidence=()=>d.sourceEvidence(i.workspace,i.sourceNode,i.dataset,i.graphId);
  let source:JoinSourceEvidence|null=null;
  if(row.preview){
   if(d.workspaceRecoveryEnabled)try{source=await sourceEvidence();}catch{/* optional custody remains unknown */}
  }else{
   // Incomplete permits need exact source and independent current possession.
   // Those checks are read-only and independent; reuse source evidence for
   // workspace identity rather than making the same private call repeatedly.
   const [evidence,possessed]=await Promise.all([sourceEvidence(),d.verifiedPossession(decision,recipient)]);
   if(!matchesSource(i,evidence)||possessed!==true)return {state:'expired-or-revoked'};
   source=evidence;
  }
  const recoveryIdentity:JoinRecoveryIdentity={
    sourceRecoveryFingerprint:i.sourceRecoveryFingerprint,
    recipientRecoveryFingerprint:i.recipientRecoveryFingerprint,
    keyEpoch:i.keyEpoch,
  };
  if(d.workspaceRecoveryEnabled&&source&&matchesSource(i,source)&&text(source.workspaceRecoveryFingerprint,hash)&&
      source.workspaceRecoveryFingerprint!==i.sourceRecoveryFingerprint&&
      source.workspaceRecoveryFingerprint!==i.recipientRecoveryFingerprint){
    recoveryIdentity.workspaceRecoveryFingerprint=source.workspaceRecoveryFingerprint;
  }
  let envelopeReady=false;
  if(!row.preview&&i.expiresAt>d.now()){
   if(!valid(i,d,d.now()))return {state:'expired-or-revoked'};
   if(row.envelopeDigest)envelopeReady=await committedEnvelope(i,row.envelopeDigest);
  }
  // After every awaited observation, recheck both independently live nodes
  // and the exact stored row and local revocation fence. Never promote a
  // changed row or a stale permit into an owner action.
  // A preview with disabled optional custody made no further asynchronous
  // observation after the initial pair check. Avoid redoing that same read.
  if((!row.preview||d.workspaceRecoveryEnabled)&&!await liveOwnerPair(i)||!currentOwnerRow(row)){
    return {state:'expired-or-revoked'};
  }
  if(row.preview)return {state:'snapshot-validated',recoveryIdentity,preview:{connectorCount:row.preview.connectorCount,customDefinitionCount:row.preview.customDefinitionCount,verifiedAt:row.preview.verifiedAt}};
  if(i.expiresAt<=d.now()){
   const {expiresAt:_,...renewalScope}=i;
   return {state:'resume-required',renewalScope};
  }
  if(!valid(i,d,d.now()))return {state:'expired-or-revoked'};
  if(envelopeReady)return {state:'envelope-ready',recoveryIdentity};
  return {state:'awaiting-envelope',recoveryIdentity};
 }
 async function reportPreview(proof:JoinRestoreProof,preview:JoinRestorePreview,credential:unknown){
  if(proof.action!=='report-preview'||!exact(preview,['manifestDigest','receiptDigest','schemaDigest','connectorCount','customDefinitionCount','verifiedAt'])||![preview.manifestDigest,preview.receiptDigest,preview.schemaDigest].every(x=>text(x,hash))||![preview.connectorCount,preview.customDefinitionCount].every(x=>Number.isSafeInteger(x)&&x>=0&&x<=100000)||!Number.isSafeInteger(preview.verifiedAt)||preview.verifiedAt<=0||preview.verifiedAt>d.now())throw deny();
  const normalized={manifestDigest:preview.manifestDigest,receiptDigest:preview.receiptDigest,schemaDigest:preview.schemaDigest,connectorCount:preview.connectorCount,customDefinitionCount:preview.customDefinitionCount,verifiedAt:preview.verifiedAt};
  if(await opaqueDigest(new TextEncoder().encode(JSON.stringify(normalized)))!==proof.previewDigest)throw deny();
  const access=await authorize(proof,credential),i=access.intent;
  if(!access.envelopeDigest||preview.manifestDigest!==i.manifestDigest||preview.receiptDigest!==i.receiptDigest||!await revalidate({intent:i,envelopeDigest:access.envelopeDigest}))throw deny();
  const previewSignature=await d.signPermit(joinRestorePreviewInput(i,normalized));
  if(! /^[A-Za-z0-9_-]{86}$/.test(previewSignature)||!await revalidate({intent:i,envelopeDigest:access.envelopeDigest}))throw deny();
  return d.store.atomic(tx=>{
   const row=tx.get<Row>(key(i.ticketHash));
   if(!row||!same(row.intent,i)||!alive(tx,i)||row.schemaDigest!==preview.schemaDigest||row.envelopeDigest!==access.envelopeDigest)throw deny();
   if(row.preview&&!same(row.preview,normalized))throw deny();
   if(!row.preview)tx.put(key(i.ticketHash),{...row,preview:normalized,previewSignature});
   return {status:'accepted'};
  });
 }
 function revokeNode(workspace:string,node:string){
  if(workspace!==d.workspace||!text(node,id))throw deny();
  d.store.atomic(tx=>tx.put(revoked(node),true));
 }
 return {approve,poll,authorize,revalidate,publishEnvelope,readEnvelope,ownerStatus,ownerNoPermit,ownerRowObservation,ownerRenewalCandidate,reportPreview,revokeNode};
}
