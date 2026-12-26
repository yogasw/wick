// Private, bounded X-Wing possession challenge for an exact already-enrolled
// join. The source custody device encrypts a fresh random challenge; the
// authority stores only opaque ciphertext and the hash of the expected
// response. Recipient proof-v1 binds the answer to the enrolled node.
import type {Store} from '../worker/src/types.ts';
import type {DatabaseJoinDecision,JoinRecipient} from '../worker/src/database-join.ts';
import {bytes,encode} from '../worker/src/auth.ts';
const id=/^[a-zA-Z0-9_-]{1,64}$/u,hash=/^[a-f0-9]{64}$/u;
const enc=new TextEncoder(),deny=()=>Error('join_recovery_proof_unavailable');
const maxRows=200,ttl=5*60_000,maxAge=30*60_000;
const sha=async(b:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',b)),x=>x.toString(16).padStart(2,'0')).join('');
const prefix='join-possession:';const revoked=(node:string)=>'join-possession-revoked:'+node;const rowKey=(ticket:string)=>prefix+ticket;
export type ChallengeScope={workspace:string,graphId:string,ticketHash:string,sourceNode:string,recipientNode:string,recoveryFingerprint:string,receiptDigest:string,challengeId:string,expiresAt:number};
export type ChallengeOffer={scope:ChallengeScope,ciphertext:string,responseSHA256:string};
export type ChallengeAnswer={scope:ChallengeScope,response:string};
export type SourceChallenge={scope:ChallengeScope,decision:DatabaseJoinDecision,recipientPublic:string};
export type RecipientChallenge={scope:ChallengeScope,decision:DatabaseJoinDecision,ciphertext:string};
type Row={scope:ChallengeScope,decision:DatabaseJoinDecision,recipient:JoinRecipient,startedAt:number,attempt:number,resumeUntil?:number,offer?:ChallengeOffer,verifiedAt?:number};
export type ChallengeAuth=(workspace:string,actor:string,intent:string,credential:unknown)=>Promise<boolean>;
export interface PossessionDeps{store:Store;now:()=>number;authenticate:ChallengeAuth;authorize:(decision:DatabaseJoinDecision,recipient:JoinRecipient)=>Promise<boolean>}
const eq=(a:unknown,b:unknown)=>JSON.stringify(a)===JSON.stringify(b);
function scopeFor(d:DatabaseJoinDecision,r:JoinRecipient,now:number,until=now+ttl):ChallengeScope{return {workspace:d.workspace,graphId:d.graphId,ticketHash:d.ticketHash,sourceNode:d.sourceNode,recipientNode:r.nodeId,recoveryFingerprint:r.recoveryFingerprint,receiptDigest:d.receiptDigest,challengeId:crypto.randomUUID(),expiresAt:Math.min(now+ttl,until)};}
function sameScope(a:ChallengeScope,b:ChallengeScope){return !!a&&eq(a,b);}
function validOffer(o:ChallengeOffer){try{return !!o&&typeof o.ciphertext==='string'&&o.ciphertext.length>=1400&&o.ciphertext.length<=4096&&encode(bytes(o.ciphertext))===o.ciphertext&&hash.test(o.responseSHA256);}catch{return false;}}
function validAnswer(a:ChallengeAnswer){try{return !!a&&typeof a.response==='string'&&a.response.length===43&&encode(bytes(a.response))===a.response&&bytes(a.response).length===32;}catch{return false;}}
function sameDecision(d:DatabaseJoinDecision,row:Row,r:JoinRecipient){return eq(d,row.decision)&&eq(r,row.recipient);}
export function createJoinPossession(d:PossessionDeps){
 // Called only inside the already authenticated join authority's atomic queue
 // transaction. The caller has independently verified the signed decision,
 // current source custody and exact enrolled recipient. No public create.
 // Resume retry is bounded by the original signed 30-minute delegation,
 // never by a new deadline minted by a heartbeat. Old rows created before
 // resumeUntil was persisted may adopt that same exact verified deadline.
 function register(tx:Store,decision:DatabaseJoinDecision,recipient:JoinRecipient,signedResumeUntil?:number):Row{
  const now=d.now(),k=rowKey(decision.ticketHash),prior=tx.get<Row>(k);if(tx.get(revoked(decision.sourceNode))||tx.get(revoked(recipient.nodeId)))throw deny();
  if(prior){
   if(!sameDecision(decision,prior,recipient))throw deny();
   if(prior.verifiedAt!==undefined)return prior;
   const until=prior.resumeUntil??(Number.isSafeInteger(signedResumeUntil)&&signedResumeUntil!>now&&signedResumeUntil!<=prior.startedAt+maxAge?signedResumeUntil:undefined);
   if(prior.resumeUntil!==undefined&&signedResumeUntil!==prior.resumeUntil)return prior;
   if(prior.scope.expiresAt>now||prior.startedAt+maxAge<=now||until!==undefined&&until<=now||prior.attempt>=(until===undefined?3:6)){
    if(until!==undefined&&prior.resumeUntil===undefined){const next={...prior,resumeUntil:until};tx.put(k,next);return next;}
    return prior;
   }
   const next={scope:scopeFor(decision,recipient,now,until),decision,recipient,startedAt:prior.startedAt,attempt:prior.attempt+1,...(until!==undefined?{resumeUntil:until}:{})};tx.put(k,next);return next;
  }
  if(tx.list(prefix,maxRows+1).length>=maxRows)throw deny();const row={scope:scopeFor(decision,recipient,now),decision,recipient,startedAt:now,attempt:1};tx.put(k,row);return row;
 }
 // Only the authority's exact, separately owner-approved Resume transaction
 // may reset the bounded challenge window. Never reset a verified proof.
 function resume(tx:Store,decision:DatabaseJoinDecision,recipient:JoinRecipient,resumeUntil:number):Row{
  const now=d.now(),k=rowKey(decision.ticketHash),prior=tx.get<Row>(k);
  if(!Number.isSafeInteger(resumeUntil)||resumeUntil<=now||resumeUntil>now+maxAge)throw deny();
  if(tx.get(revoked(decision.sourceNode))||tx.get(revoked(recipient.nodeId))||prior&&(!sameDecision(decision,prior,recipient)||prior.verifiedAt!==undefined)||!prior&&tx.list(prefix,maxRows+1).length>=maxRows)throw deny();
  const next={scope:scopeFor(decision,recipient,now,resumeUntil),decision,recipient,startedAt:now,attempt:1,resumeUntil};
  tx.put(k,next);return next;
 }
 function status(tx:Store,decision:DatabaseJoinDecision,recipient:JoinRecipient):"queued"|"challenged"|"expired"|null{
  if(tx.get(revoked(decision.sourceNode))||tx.get(revoked(recipient.nodeId)))throw deny();
  const row=tx.get<Row>(rowKey(decision.ticketHash));if(!row)return null;if(!sameDecision(decision,row,recipient))throw deny();return state(row);
 }
 async function proof(workspace:string,actor:string,action:string,reference:string,credential:unknown){const intent=JSON.stringify({action,workspace,actor_node:actor,reference});if(!id.test(workspace)||!id.test(actor)||await d.authenticate(workspace,actor,intent,credential)!==true)throw deny();}
 async function current(row:Row){if(d.store.get(revoked(row.scope.sourceNode))||d.store.get(revoked(row.scope.recipientNode))||await d.authorize(row.decision,row.recipient)!==true)throw deny();const current=d.store.get<Row>(rowKey(row.scope.ticketHash));if(!current||!eq(row,current))throw deny();return row;}
 function active(row:Row){return row.verifiedAt===undefined&&row.scope.expiresAt>d.now()&&row.startedAt+maxAge>d.now()&&(row.resumeUntil===undefined||row.resumeUntil>d.now());}
 async function poll(
   workspace: string,
   actor: string,
   side: 'source' | 'recipient',
   credential: unknown,
   reference = 'next',
 ) {
   if (reference !== 'next' && (side !== 'recipient' || !/^[A-Za-z0-9_-]{43}$/u.test(reference)))
     throw deny()
   await proof(workspace, actor, 'join_challenge_' + side, reference, credential)
   const exact = reference === 'next' ? null : d.store.get<Row>(rowKey(reference))
   for (const [, row] of reference === 'next'
     ? d.store.list<Row>(prefix, maxRows)
     : exact
       ? [[rowKey(reference), exact] as [string, Row]]
       : []) {
     if (
       row.scope.workspace !== workspace ||
       !active(row) ||
       (side === 'source'
         ? row.scope.sourceNode !== actor || row.offer !== undefined
         : row.scope.recipientNode !== actor || !row.offer)
     )
       continue
     await current(row)
     if (side === 'source')
       return {
         scope: row.scope,
         decision: row.decision,
         recipientPublic: row.recipient.recoveryPublic,
       } satisfies SourceChallenge
     return {
       scope: row.scope,
       decision: row.decision,
       ciphertext: row.offer!.ciphertext,
     } satisfies RecipientChallenge
   }
   return null
 }
 async function offer(workspace:string,actor:string,raw:string,credential:unknown){if(typeof raw!=='string'||raw.length>8192)throw deny();const o=JSON.parse(raw) as ChallengeOffer;if(!o?.scope||JSON.stringify({scope:o.scope,ciphertext:o.ciphertext,responseSHA256:o.responseSHA256})!==raw||!validOffer(o))throw deny();await proof(workspace,actor,'join_challenge_offer',await sha(enc.encode(raw)),credential);const row=d.store.get<Row>(rowKey(o.scope.ticketHash));if(!row||row.scope.workspace!==workspace||row.scope.sourceNode!==actor||!sameScope(row.scope,o.scope)||!active(row))throw deny();await current(row);return d.store.atomic(tx=>{const live=tx.get<Row>(rowKey(row.scope.ticketHash));if(!live||!sameScope(live.scope,o.scope)||!active(live))throw deny();if(live.offer){if(!eq(live.offer,o))throw deny();return true;}tx.put(rowKey(row.scope.ticketHash),{...live,offer:o});return true;});}
 async function answer(workspace:string,actor:string,raw:string,credential:unknown){if(typeof raw!=='string'||raw.length>4096)throw deny();const a=JSON.parse(raw) as ChallengeAnswer;if(!a?.scope||JSON.stringify({scope:a.scope,response:a.response})!==raw||!validAnswer(a))throw deny();await proof(workspace,actor,'join_challenge_answer',await sha(enc.encode(raw)),credential);const row=d.store.get<Row>(rowKey(a.scope.ticketHash));if(!row||row.scope.workspace!==workspace||row.scope.recipientNode!==actor||!sameScope(row.scope,a.scope)||!row.offer||(!active(row)&&row.verifiedAt===undefined))throw deny();await current(row);const responseHash=await sha(bytes(a.response));if(responseHash!==row.offer.responseSHA256)throw deny();return d.store.atomic(tx=>{const live=tx.get<Row>(rowKey(row.scope.ticketHash));if(!live||!eq(live,row))throw deny();if(live.verifiedAt!==undefined)return true;if(!active(live))throw deny();tx.put(rowKey(row.scope.ticketHash),{...live,verifiedAt:d.now()});return true;});}
 async function verified(decision:DatabaseJoinDecision,recipient:JoinRecipient){const row=d.store.get<Row>(rowKey(decision.ticketHash));if(!row||!sameDecision(decision,row,recipient)||row.verifiedAt===undefined)return false;await current(row);return true;}
 function revoke(node:string){if(!id.test(node))throw deny();d.store.atomic(tx=>{tx.put(revoked(node),true);for(const [k,row] of tx.list<Row>(prefix,maxRows+1)){if(row.scope.sourceNode===node||row.scope.recipientNode===node)tx.remove(k);}});}
 function state(row:Row):"queued"|"challenged"|"expired"{if(row.verifiedAt!==undefined)return "queued";if(row.startedAt+maxAge<=d.now()||row.resumeUntil!==undefined&&row.resumeUntil<=d.now()||(row.attempt>=(row.resumeUntil===undefined?3:6)&&row.scope.expiresAt<=d.now()))return "expired";return "challenged";}
 return {register,resume,status,poll,offer,answer,verified,revoke,state};
}
