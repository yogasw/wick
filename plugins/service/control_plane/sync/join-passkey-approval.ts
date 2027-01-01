import {isJoinAutoApproveWindow,joinAutoApproveUntil,joinAutoResumeDecision,type JoinAutoApproveGrant} from "./join-policy.ts";
import {joinStepExpiryOK,JOIN_CLOCK_SKEW_MS} from "./join-policy.ts";
// Purpose-specific, one-use owner WebAuthn approval for an exact logical
// invitation. The prior Access session remains authenticated; only Join
// freshness is replaced by a verified passkey, never by an unbound flag.
import {digest,token,isToken,fetchAccessKeys} from '../worker/src/auth.ts';
import type {FetchKeys} from '../worker/src/auth.ts';
import {validJoinSuccessorIntent,successorPasskeyFields} from "../worker/src/join-successor.ts";
import type {JoinSuccessorIntent} from "../worker/src/join-successor.ts";
import {validResumeJoinIntent,isJoinAutoProof} from "../worker/src/database-join.ts";
import {validJoinRestoreIntent} from "./join-r2-restore-policy.ts";
import type {JoinRestoreIntent} from "./join-r2-restore-policy.ts";
import type {JoinIssueIntent,JoinResumeIntent,JoinOwnerProof} from '../worker/src/database-join.ts';
import type {Store} from '../worker/src/types.ts';
import {verifyLegacyGateOwner,legacyClientOptions} from './legacy-gate-passkey-policy.ts';
import type {LegacyGateOwnerEnv} from './legacy-gate-passkey-policy.ts';
export interface JoinPasskeyEnv extends LegacyGateOwnerEnv {
 REBASELINE_OWNER_APPROVAL_ENABLED?:string;
   JOIN_PASSKEY_REQUIRED?:string;
   JOIN_GRAPH_ID?:string;
   JOIN_R2_RESTORE_ENABLED?:string;
   OWNER_POLICY_STEPUP_ENABLED?:string;
   OWNER_POLICY_PASSKEY_MODE?:string;
 LEGACY_GATE_PASSKEY_POLICY?:{beginJoin?(intent:string,nonce:string,proof:unknown):Promise<unknown>;finishJoin?(intent:string,nonce:string,proof:unknown,assertion:unknown):Promise<boolean>};
}
const exact=(v:unknown,keys:string[])=>!!v&&typeof v==='object'&&!Array.isArray(v)&&Object.keys(v).length===keys.length&&keys.every(k=>Object.hasOwn(v,k));
const id=/^[A-Za-z0-9_-]{1,64}$/u,graph=/^[a-f0-9]{64}$/u;
const autoPrefix='owner-policy:join-auto-approved:',grantKey=(t:string)=>'owner-policy:join-auto-grant:'+t,deniedKey=(t:string)=>'owner-policy:join-auto-denied:'+t;
const prefix='owner-policy:join-passkey:',challengeTTL=60_000,commitTTL=60_000,limit=24;
type Row={intent:string,jwtDigest:string,actor:string,expiresAt:number,state:'pending'|'approved'};
// Gate issues exactly 300s; tolerate only 2s of edge clock skew.
function validated(i:unknown,env:JoinPasskeyEnv,now:number):i is JoinIssueIntent|JoinResumeIntent|JoinRestoreIntent|JoinSuccessorIntent{
 if(env.REBASELINE_OWNER_APPROVAL_ENABLED==='true'&&validJoinSuccessorIntent(i,env.WORKSPACE_ID??'',env.JOIN_GRAPH_ID??'',now))return true;
 if(env.JOIN_R2_RESTORE_ENABLED==='true'&&validJoinRestoreIntent(i,env.WORKSPACE_ID??'',env.JOIN_GRAPH_ID??'',now))return true;
 if(validResumeJoinIntent(i,env.WORKSPACE_ID??"",env.JOIN_GRAPH_ID??"",now))return true;
 if(!exact(i,['workspace','sourceNode','dataset','strategy','graphId','ticketHash','expiresAt']))return false;
 const v=i as JoinIssueIntent;
 return v.workspace===env.WORKSPACE_ID&&id.test(v.workspace)&&id.test(v.sourceNode)&&v.dataset==='all'&&v.strategy==='logical-merge'&&v.graphId===env.JOIN_GRAPH_ID&&graph.test(v.graphId)&&isToken(v.ticketHash)&&Number.isSafeInteger(v.expiresAt)&&joinStepExpiryOK(v.expiresAt,now-JOIN_CLOCK_SKEW_MS)&&v.expiresAt>now;
}
const labelOK=(v:unknown):v is string=>typeof v==='string'&&v.length>0&&v.length<=80&&v.trim()===v&&!/[\u0000-\u001f\u007f]/u.test(v);
export function createJoinPasskeyApproval(store:Store,env:JoinPasskeyEnv,{now=Date.now,fetchKeys=fetchAccessKeys}:{now?:()=>number,fetchKeys?:FetchKeys}={}){
 const enabled=()=>env.JOIN_PASSKEY_REQUIRED==='true'&&env.OWNER_POLICY_STEPUP_ENABLED==='true'&&env.OWNER_POLICY_PASSKEY_MODE==='legacy-gate'&&typeof env.LEGACY_GATE_PASSKEY_POLICY?.beginJoin==='function'&&typeof env.LEGACY_GATE_PASSKEY_POLICY?.finishJoin==='function';
 const restore=(i:JoinIssueIntent|JoinResumeIntent|JoinRestoreIntent|JoinSuccessorIntent):i is JoinRestoreIntent=>
   "kind" in i&&i.kind==="r2-existing-baseline";
 const successor = (
   i: JoinIssueIntent | JoinResumeIntent | JoinRestoreIntent | JoinSuccessorIntent,
 ): i is JoinSuccessorIntent => 'kind' in i && i.kind === 'successor-join'
 const purposeLabel = (
   i: JoinIssueIntent | JoinResumeIntent | JoinRestoreIntent | JoinSuccessorIntent,
   label: string,
 ) =>
   !('kind' in i) ||
   label ===
     (successor(i)
       ? 'Review current backup restore'
       : restore(i)
         ? 'Restore from R2'
         : 'Resume Join')
 const intentDigest = (
   i: JoinIssueIntent | JoinResumeIntent | JoinRestoreIntent | JoinSuccessorIntent,
   label: string,
 ) =>
   successor(i)
     ? digest(JSON.stringify(['wick:join-successor-passkey:v1', successorPasskeyFields(i), label]))
     : restore(i)
       ? digest(
           JSON.stringify([
             'wick:join-r2-restore-passkey:v1',
             i.workspace,
             i.graphId,
             i.ticketHash,
             i.sourceNode,
             i.recipientNode,
             i.sourceRecoveryFingerprint,
             i.recipientFingerprint,
             i.recipientRecoveryFingerprint,
             i.dataset,
             i.manifestDigest,
             i.receiptDigest,
             i.generation,
             i.keyEpoch,
             i.policyEpoch,
             i.expiresAt,
             label,
           ]),
         )
       : 'kind' in i
         ? digest(
             JSON.stringify([
               'wick:join-resume-passkey:v1',
               i.workspace,
               i.sourceNode,
               i.recipientNode,
               i.graphId,
               i.ticketHash,
               i.decisionSignature,
               i.recipientFingerprint,
               i.recoveryFingerprint,
               i.receiptDigest,
               i.expiresAt,
               label,
             ]),
           )
         : digest(
             JSON.stringify([
               'wick:join-invitation-passkey:v1',
               i.workspace,
               i.sourceNode,
               i.dataset,
               i.strategy,
               i.graphId,
               i.ticketHash,
               i.expiresAt,
               label,
             ]),
           )
 async function owner(raw:unknown){return verifyLegacyGateOwner(env,raw,{now,fetchKeys,readOnly:true})}
 const key=(n:string)=>prefix+n;
 async function begin(raw:unknown,label:unknown,proof:unknown,detailed=false){
  let stage="join_passkey_configuration",pendingNonce:string|undefined;
  const fail=(error:string)=>detailed?{error}:null;
  try{
   if(!enabled())return fail(stage);
   stage="join_passkey_intent";
   if(!labelOK(label)||!validated(raw,env,now())||!purposeLabel(raw,label))return fail(stage);
   stage="join_passkey_access";
   const a=await owner(proof),intent=await intentDigest(raw,label),nonce=token(),expiresAt=Math.min(raw.expiresAt,now()+challengeTTL);
   stage="join_passkey_state";
   const accepted=store.atomic(tx=>{let n=0;for(const [k,r] of tx.list<Row>(prefix,limit+1)){if(r.expiresAt<=now())tx.remove(k);else n++}if(n>=limit)return false;tx.put(key(nonce),{intent,jwtDigest:a.jwtDigest,actor:a.actor,expiresAt,state:'pending'} satisfies Row);return true});
   if(!accepted)return fail("join_passkey_busy");
   pendingNonce=nonce;stage="join_passkey_legacy_unavailable";
   const options=await env.LEGACY_GATE_PASSKEY_POLICY!.beginJoin!(intent,nonce,a.proof);
   if(!options||typeof options==="object"&&Object.hasOwn(options,"error")){
    store.atomic(tx=>tx.remove(key(nonce)));
    const code=(options as {error?:unknown}|null)?.error;
    return fail(code==="join_passkey_not_enrolled"||code==="join_passkey_busy"?code:stage);
   }
   stage="join_passkey_options";
   return {nonce,options:legacyClientOptions(options,a.rpId)};
  }catch{if(pendingNonce)try{store.atomic(tx=>tx.remove(key(pendingNonce!)))}catch{}return fail(stage);}
 }
 async function shared(raw:unknown,proof:unknown){
  const windowed=!!proof&&typeof proof==='object'&&Object.hasOwn(proof,'autoApprove');
  if(!enabled()||!validated(raw,env,now())||!exact(proof,windowed?['jwt','origin','joinPasskey','autoApprove']:['jwt','origin','joinPasskey']))return null;
  if(windowed&&!isJoinAutoApproveWindow((proof as JoinOwnerProof).autoApprove))return null;
  const p=proof as JoinOwnerProof,pass=p.joinPasskey;
  if(!exact(pass,['label','nonce','assertion'])||!pass||!labelOK(pass.label)||!isToken(pass.nonce)||!purposeLabel(raw,pass.label))return null;
  const a=await owner({jwt:p.jwt,origin:p.origin});
  return {a,pass,intent:await intentDigest(raw,pass.label),raw};
 }
 async function consume(raw:unknown,proof:unknown){
  if(isJoinAutoProof(proof))return (await consumeAuto(raw)).ok;
  try{
   const s=await shared(raw,proof);if(!s)return false;
   // Reserve the one-use challenge before awaiting hardware verification.
   const pending=store.atomic(tx=>{const r=tx.get<Row>(key(s.pass.nonce));if(!r||r.state!=='pending'||r.expiresAt<=now()||r.actor!==s.a.actor||r.jwtDigest!==s.a.jwtDigest||r.intent!==s.intent)return false;tx.remove(key(s.pass.nonce));return true;});
   if(!pending||await env.LEGACY_GATE_PASSKEY_POLICY!.finishJoin!(s.intent,s.pass.nonce,s.a.proof,s.pass.assertion)!==true)return false;
   const current=await owner(s.a.proof);if(current.jwtDigest!==s.a.jwtDigest||!validated(s.raw,env,now()))return false;
   if(!restore(s.raw))store.atomic(tx=>tx.put(key(s.pass.nonce),{intent:s.intent,jwtDigest:s.a.jwtDigest,actor:s.a.actor,expiresAt:Math.min(s.raw.expiresAt,now()+commitTTL),state:'approved'} satisfies Row));
   // Owner chose an auto-approve window while approving this exact Join
   // with a verified passkey: record it once for later automatic resumes.
   const w=(proof as JoinOwnerProof).autoApprove;
   if(w&&!('kind' in s.raw)){const at=now(),t=(s.raw as JoinIssueIntent).ticketHash;store.atomic(tx=>tx.put(grantKey(t),{ticketHash:t,window:w,
     approvedAt:at,until:joinAutoApproveUntil(w,at),lastProgressAt:at,revokedAt:null,completedAt:null} satisfies JoinAutoApproveGrant));}
   return true;
  }catch{return false;}
 }
 // Machine-initiated resume: no owner JWT, only the recorded owner grant.
 // One-use: consume() reserves, consumeSigner() spends the same exact intent.
 async function autoIntentKey(raw:JoinResumeIntent){return autoPrefix+await digest(JSON.stringify(raw));}
 async function consumeAuto(raw:unknown):Promise<{ok:true}|{ok:false;reason:string}>{
  try{
   if(!enabled())return {ok:false,reason:'join_passkey_configuration'};
   if(!validResumeJoinIntent(raw,env.WORKSPACE_ID??'',env.JOIN_GRAPH_ID??'',now()))return {ok:false,reason:'join_auto_intent_invalid'};
   const i=raw as JoinResumeIntent,k=await autoIntentKey(i);
   return store.atomic(tx=>{
    const d=joinAutoResumeDecision(tx.get<JoinAutoApproveGrant>(grantKey(i.ticketHash)),i.ticketHash,now());
    if(!d.ok){tx.put(deniedKey(i.ticketHash),{reason:d.reason,at:now()});return d;}
    tx.put(k,{expiresAt:Math.min(i.expiresAt,now()+commitTTL)});return {ok:true as const};
   });
  }catch{return {ok:false,reason:'join_auto_unavailable'};}
 }
 async function consumeAutoSigner(raw:unknown){
  try{
   if(!enabled()||!validResumeJoinIntent(raw,env.WORKSPACE_ID??'',env.JOIN_GRAPH_ID??'',now()))return false;
   const i=raw as JoinResumeIntent,k=await autoIntentKey(i);
   return store.atomic(tx=>{const r=tx.get<{expiresAt:number}>(k);if(!r||r.expiresAt<=now())return false;
    if(!joinAutoResumeDecision(tx.get<JoinAutoApproveGrant>(grantKey(i.ticketHash)),i.ticketHash,now()).ok)return false;
    tx.remove(k);return true;});
  }catch{return false;}
 }
 /** Progress/complete/revoke update the grant; status feeds the Gate line. */
 function updateGrant(ticketHash:string,change:'progress'|'complete'|'revoke'){
  if(!isToken(ticketHash))return false;
  return store.atomic(tx=>{const g=tx.get<JoinAutoApproveGrant>(grantKey(ticketHash));if(!g)return false;
   const at=now();tx.put(grantKey(ticketHash),change==='progress'?{...g,lastProgressAt:at}:change==='complete'?{...g,completedAt:g.completedAt??at}:{...g,revokedAt:g.revokedAt??at});
   return true;});
 }
 function autoStatus(ticketHash:string){
  if(!isToken(ticketHash))return null;
  const g=store.get<JoinAutoApproveGrant>(grantKey(ticketHash)),denied=store.get<{reason:string;at:number}>(deniedKey(ticketHash));
  if(!g)return denied?{window:null,until:null,lastDenied:denied}:null;
  const d=joinAutoResumeDecision(g,ticketHash,now());
  return {window:g.window,until:g.until,lastProgressAt:g.lastProgressAt,active:d.ok,...(d.ok?{}:{reason:d.reason}),...(denied?{lastDenied:denied}:{})};
 }
 async function consumeSigner(raw:unknown,proof:unknown){
  if(isJoinAutoProof(proof))return consumeAutoSigner(raw);
  try{const s=await shared(raw,proof);if(!s||restore(s.raw))return false;return store.atomic(tx=>{const r=tx.get<Row>(key(s.pass.nonce));if(!r||r.state!=='approved'||r.expiresAt<=now()||r.actor!==s.a.actor||r.jwtDigest!==s.a.jwtDigest||r.intent!==s.intent)return false;tx.remove(key(s.pass.nonce));return true;});}catch{return false;}
 }
 return {begin: (raw:unknown,label:unknown,proof:unknown)=>begin(raw,label,proof,false) as Promise<{nonce:string;options:ReturnType<typeof legacyClientOptions>}|null>,beginDetailed:(raw:unknown,label:unknown,proof:unknown)=>begin(raw,label,proof,true),consume,consumeAuto,updateGrant,autoStatus,consumeSigner};
}
