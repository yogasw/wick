import {test} from "node:test"
import assert from "node:assert/strict"
import {createPrivateDatabaseJoinAuthority} from "./database-join-authority.ts"
import type {Store} from "../worker/src/types.ts"
import {encode,token} from "../worker/src/auth.ts"
import {parseRecoveryPublic} from "../worker/src/database-join.ts"

async function fixture(){
  const map=new Map()
  const store={atomic:fn=>fn(store),get:k=>map.get(k),put:(k,v)=>map.set(k,v),
    remove:k=>map.delete(k),list:(prefix,limit=1000)=>[...map].filter(([k])=>k.startsWith(prefix)).slice(0,limit)} as Store
  const keys=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},true,["sign","verify"])
  let now=100_000,owner=true,live=true,recipientLive=true,merge=true
  const intent={workspace:"workspace",sourceNode:"source",dataset:"database",strategy:"logical-merge" as const,
    graphId:"a".repeat(64),ticketHash:token(),expiresAt:now+300_000}
  const publicKey=await parseRecoveryPublic(encode(crypto.getRandomValues(new Uint8Array(1216))))
  assert.ok(publicKey)
  const recipient={nodeId:"receiver",fingerprint:token(),...publicKey}
  const deps={store,graphId:intent.graphId,signingKey:keys.privateKey,verificationKey:keys.publicKey,now:()=>now,
    strategyReady:async()=>merge,verifyOwner:async()=>owner,verifiedSource:async()=>live ?
      {manifestDigest:"b".repeat(64),receiptDigest:"c".repeat(64),generation:1,keyEpoch:1}:null,
    verifyRecipient:async()=>recipientLive,authenticateChallenge:async(_w,_a,i,c)=>i===c}
  const authority=createPrivateDatabaseJoinAuthority(deps)
  return {authority,intent,recipient,proof:{jwt:"fixture",origin:"fixture"},deps,
    setOwner:v=>owner=v,setLive:v=>live=v,setRecipient:v=>recipientLive=v,setMerge:v=>merge=v,expire:()=>now+=300_001}
}
test("idle authenticated source discovery does not read source evidence or recipient custody",async()=>{
  const f=await fixture(),a=f.intent.sourceNode,w=f.intent.workspace;
  let sourceReads=0,recipientReads=0,proofs=0;
  const idle=createPrivateDatabaseJoinAuthority({...f.deps,
    verifiedSource:async()=>{sourceReads++;return null;},
    verifyRecipient:async()=>{recipientReads++;return false;},
    authenticateChallenge:async(_w,_a,intent,credential)=>{proofs++;return intent===credential;}});
  const proof=JSON.stringify({action:"join_challenge_source",workspace:w,actor_node:a,reference:"next"});
  for(let i=0;i<6;i++)assert.equal(await idle.challengeSource(w,a,proof),null);
  assert.equal(proofs,6);
  assert.equal(sourceReads,0);
  assert.equal(recipientReads,0);
  await assert.rejects(idle.challengeSource(w,a,"invalid-proof"));
  assert.equal(sourceReads,0);
  assert.equal(recipientReads,0);
});
test("private join authority binds strategy and exact receipt with durable single recipient queue",async()=>{
  const f=await fixture()
  const d=await f.authority.issue(f.intent,f.proof)
  await assert.rejects(f.authority.queueJoin({...d,strategy:"empty-bootstrap"},f.recipient),/not_authorized/)
  await assert.rejects(f.authority.queueJoin({...d,receiptDigest:"d".repeat(64)},f.recipient),/not_authorized/)
  const recreated=createPrivateDatabaseJoinAuthority(f.deps)
  const result=await recreated.queueJoin(d,f.recipient)
  assert.deepEqual(result,await recreated.queueJoin(d,f.recipient))
  await assert.rejects(recreated.queueJoin(d,{...f.recipient,nodeId:"other"}),/not_authorized/)
  f.expire()
  // Only the exact previously queued decision can reconcile an ambiguous ACK.
  assert.deepEqual(result,await recreated.queueJoin(d,f.recipient))
  f.setLive(false)
  await assert.rejects(recreated.queueJoin(d,f.recipient),/not_authorized/)
})
test("private join rejects unsupported strategy, unapproved owner/custody, revoked recipient and expired new claims",async()=>{
  const f=await fixture()
  f.setOwner(false)
  await assert.rejects(f.authority.issue(f.intent,f.proof),/not_authorized/)
  f.setOwner(true)
  f.setMerge(false)
  await assert.rejects(f.authority.issue(f.intent,f.proof),/not_authorized/)
  f.setMerge(true)
  f.setLive(false)
  await assert.rejects(f.authority.issue(f.intent,f.proof),/not_authorized/)
  f.setLive(true)
  const d=await f.authority.issue(f.intent,f.proof)
  f.setRecipient(false)
  await assert.rejects(f.authority.queueJoin(d,f.recipient),/not_authorized/)
  f.setRecipient(true)
  await assert.rejects(f.authority.queueJoin(d,{...f.recipient,recoveryFingerprint:"d".repeat(64)}),/not_authorized/)
  f.expire()
  await assert.rejects(f.authority.queueJoin(d,f.recipient),/not_authorized/)
})

test('recovery possession challenge is exact, restart-safe, proof-bound, verified before queued artifact',async()=>{
 const f=await fixture(),decision=await f.authority.issue(f.intent,f.proof);const queued=await f.authority.queueJoin(decision,f.recipient) as any;assert.equal(queued.status,'challenged');assert.equal(await f.authority.verifiedPossession(decision,f.recipient),false);
 const enc=new TextEncoder(),sha=async(b:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',b)),x=>x.toString(16).padStart(2,'0')).join('');const proof=(action:string,actor:string,reference:string)=>JSON.stringify({action,workspace:f.intent.workspace,actor_node:actor,reference});const source=decision.sourceNode,recipient=f.recipient.nodeId;
 assert.equal(await f.authority.challengeRecipient(decision.workspace,recipient,proof('join_challenge_recipient',recipient,'next')),null);
 const job=await f.authority.challengeSource(decision.workspace,source,proof('join_challenge_source',source,'next')) as any;assert.ok(job);assert.equal(job.recipientPublic,f.recipient.recoveryPublic);assert.equal(job.scope.recipientNode,recipient);
 const answerBytes=crypto.getRandomValues(new Uint8Array(32)),response=encode(answerBytes);const offer={scope:job.scope,ciphertext:encode(crypto.getRandomValues(new Uint8Array(1200))),responseSHA256:await sha(answerBytes)};const rawOffer=JSON.stringify(offer);
 await assert.rejects(f.authority.offerChallenge(decision.workspace,recipient,rawOffer,proof('join_challenge_offer',recipient,await sha(enc.encode(rawOffer)))));await assert.rejects(f.authority.offerChallenge(decision.workspace,source,rawOffer,'bad-proof'));
 assert.equal(await f.authority.offerChallenge(decision.workspace,source,rawOffer,proof('join_challenge_offer',source,await sha(enc.encode(rawOffer)))),true);
 let observations=0,observationResult:'absent'|'recorded-expired'='absent',failObservation=false;
 let candidateReads=0;
 const candidate={kind:'r2-existing-baseline',workspace:decision.workspace,graphId:decision.graphId,
   ticketHash:decision.ticketHash,sourceNode:decision.sourceNode,recipientNode:f.recipient.nodeId,
   sourceRecoveryFingerprint:'a'.repeat(64),recipientFingerprint:f.recipient.fingerprint,
   recipientRecoveryFingerprint:f.recipient.recoveryFingerprint,dataset:decision.dataset,
   manifestDigest:decision.manifestDigest,receiptDigest:decision.receiptDigest,generation:decision.generation,
   keyEpoch:decision.keyEpoch,policyEpoch:1} as const;
 const restoreEvidence={workspace:decision.workspace,sourceNode:decision.sourceNode,dataset:decision.dataset,
  graphId:decision.graphId,manifestDigest:decision.manifestDigest,receiptDigest:decision.receiptDigest,
  generation:decision.generation,keyEpoch:decision.keyEpoch,policyEpoch:1,recoveryFingerprint:'a'.repeat(64)};
 let evidenceObservation:unknown=restoreEvidence;
 const recreated=createPrivateDatabaseJoinAuthority({...f.deps,verifiedSource:async()=>{
   const source=await f.deps.verifiedSource();
   return source?{...source,restoreEvidence:evidenceObservation}:null;
 },observeRestoreRow:(tx,d,r)=>{
   observations++;
   assert.equal(tx,f.deps.store);
   assert.deepEqual(d,decision);
   assert.deepEqual(r,f.recipient);
   if(failObservation)throw Error('lookup failed');
   return observationResult;
 },observeRestoreRenewal:(tx,d,r)=>{
   candidateReads++;
   assert.equal(tx,f.deps.store);assert.deepEqual(d,decision);assert.deepEqual(r,f.recipient);
   return candidate;
 }});
 assert.equal((await recreated.resumeStatus(decision,f.recipient)).restoreNoPermit,undefined);
 assert.equal(observations,0);
 assert.equal((await recreated.resumeStatus(decision,f.recipient)).restoreSourceEvidence,undefined);
 assert.equal(await recreated.offerChallenge(decision.workspace,source,rawOffer,proof('join_challenge_offer',source,await sha(enc.encode(rawOffer)))),true);
 const wrongOffer=JSON.stringify({...offer,responseSHA256:'d'.repeat(64)});await assert.rejects(recreated.offerChallenge(decision.workspace,source,wrongOffer,proof('join_challenge_offer',source,await sha(enc.encode(wrongOffer)))));
 const delivery=await recreated.challengeRecipient(decision.workspace,recipient,proof('join_challenge_recipient',recipient,'next')) as any;assert.equal(delivery.ciphertext,offer.ciphertext);assert.equal(Object.hasOwn(delivery,'responseSHA256'),false);assert.equal(Object.hasOwn(delivery,'recipientPublic'),false);
 const wrong=JSON.stringify({scope:job.scope,response:encode(crypto.getRandomValues(new Uint8Array(32)))});await assert.rejects(recreated.answerChallenge(decision.workspace,recipient,wrong,proof('join_challenge_answer',recipient,await sha(enc.encode(wrong)))));
 const raw=JSON.stringify({scope:job.scope,response});await assert.rejects(recreated.answerChallenge(decision.workspace,source,raw,proof('join_challenge_answer',source,await sha(enc.encode(raw)))));assert.equal(await recreated.verifiedPossession(decision,f.recipient),false);
 assert.equal(await recreated.answerChallenge(decision.workspace,recipient,raw,proof('join_challenge_answer',recipient,await sha(enc.encode(raw)))),true);assert.equal(await recreated.answerChallenge(decision.workspace,recipient,raw,proof('join_challenge_answer',recipient,await sha(enc.encode(raw)))),true);assert.equal(await recreated.verifiedPossession(decision,f.recipient),true);assert.equal((await recreated.queueJoin(decision,f.recipient) as any).status,'queued');
 const absent=await recreated.resumeStatus(decision,f.recipient);
 assert.equal(absent.restoreNoPermit,true);
 assert.equal(absent.restoreRowObservation,'absent');
 assert.deepEqual(absent.restoreSourceEvidence,restoreEvidence);
 assert.equal(absent.restoreRenewalCandidate,undefined);
 assert.equal(candidateReads,0);
 assert.equal(observations,1);
 observationResult='recorded-expired';
 const expired=await recreated.resumeStatus(decision,f.recipient);
 assert.equal(expired.restoreNoPermit,undefined);
 assert.equal(expired.restoreRowObservation,'recorded-expired');
 assert.deepEqual(expired.restoreSourceEvidence,restoreEvidence);
 assert.deepEqual(expired.restoreRenewalCandidate,candidate);
 assert.equal(candidateReads,1);
 failObservation=true;
 const failed=await recreated.resumeStatus(decision,f.recipient);
 assert.equal(failed.restoreNoPermit,undefined);
 assert.equal(failed.restoreRowObservation,'invalid');
 assert.equal(failed.restoreRenewalCandidate,undefined);
 assert.equal(candidateReads,1);
 assert.equal(observations,3);
 assert.equal(failed.restoreSourceEvidence,undefined);
 failObservation=false;evidenceObservation={...restoreEvidence,graphId:'f'.repeat(64)};
 assert.equal((await recreated.resumeStatus(decision,f.recipient)).restoreSourceEvidence,null);
 await assert.rejects(recreated.resumeStatus({...decision,receiptDigest:'9'.repeat(64)},f.recipient));
 await assert.rejects(recreated.resumeStatus(decision,{...f.recipient,nodeId:'other'}));
 f.setLive(false);
 await assert.rejects(recreated.resumeStatus(decision,f.recipient));
 f.setLive(true);
 f.setRecipient(false);
 await assert.rejects(recreated.resumeStatus(decision,f.recipient));
 f.setRecipient(true);
 assert.equal(observations,4);

 recreated.revokePossession(source);assert.equal(await recreated.verifiedPossession(decision,f.recipient),false);await assert.rejects(recreated.queueJoin(decision,f.recipient));
});

test('baseline source delegation retained and delivered only to exact authenticated source',async()=>{
 const f=await fixture(),pins={joinPublicDER:'public-join',ownerPublicDER:'public-map',receiptPublicDER:'public-receipt',remotePublicDER:'public-remote'};
 const deps={...f.deps,signSourceTrust:async(decision:any)=>({claims:{decision,pins,sourceRecoveryFingerprint:'b'.repeat(64),origin:'https://device.example.test',issuedAt:f.deps.now(),expiresAt:decision.expiresAt+300000},signature:'synthetic-signed'})};
 const a=createPrivateDatabaseJoinAuthority(deps),d=await a.issue(f.intent,f.proof);
 assert.equal(a.sourceTrustFor(d).claims.decision.signature,d.signature);
 await a.queueJoin(d,f.recipient);
 const proof=JSON.stringify({action:'join_challenge_source',workspace:d.workspace,actor_node:d.sourceNode,reference:'next'});
 const challenge=await createPrivateDatabaseJoinAuthority(deps).challengeSource(d.workspace,d.sourceNode,proof);
 assert.ok(challenge?.sourceTrust);assert.deepEqual(challenge!.sourceTrust,a.sourceTrustFor(d));
 await assert.rejects(a.challengeSource(d.workspace,d.sourceNode,'wrong-proof'));
 assert.throws(()=>a.sourceTrustFor({...d,receiptDigest:'0'.repeat(64)}));
 const fail=await fixture(),blocked=createPrivateDatabaseJoinAuthority({...fail.deps,signSourceTrust:async()=>null});
 await assert.rejects(blocked.issue(fail.intent,fail.proof));
});

test('Resume restores an exact expired claimed Join without new enrollment or resetting valid possession',async()=>{
 const {resumeJoinIntent}=await import('../worker/src/database-join.ts');
 const f=await fixture(),pins={joinPublicDER:'j',ownerPublicDER:'o',receiptPublicDER:'r',remotePublicDER:'m'};
 let approved=false,signs=0;
 const deps={...f.deps,signSourceTrust:async(decision:any)=>({claims:{decision,pins,sourceRecoveryFingerprint:'b'.repeat(64),origin:'https://device.example.test',issuedAt:f.deps.now(),expiresAt:decision.expiresAt+300000},signature:'original'}),verifyResumeOwner:async()=>approved,signResumeSourceTrust:async(decision:any,recipient:any)=>{signs++;return {claims:{decision,pins,sourceRecoveryFingerprint:'b'.repeat(64),origin:'https://device.example.test',issuedAt:f.deps.now(),expiresAt:f.deps.now()+1800000,resume:{recipientNode:recipient.nodeId,recipientFingerprint:recipient.fingerprint,recoveryFingerprint:recipient.recoveryFingerprint}},signature:'resumed'}}};
 const a=createPrivateDatabaseJoinAuthority(deps),d=await a.issue(f.intent,f.proof);await a.queueJoin(d,f.recipient);
 const proof=(action:string,actor:string,reference:string)=>JSON.stringify({action,workspace:d.workspace,actor_node:actor,reference});
 const first=await a.challengeSource(d.workspace,d.sourceNode,proof('join_challenge_source',d.sourceNode,'next'));assert.ok(first);
 f.expire();f.expire();
 assert.equal((await a.resumeStatus(d,f.recipient)).resumeAvailable,true);
 const i=resumeJoinIntent(d,f.recipient,f.deps.now()+300000);
 await assert.rejects(a.resume(i,d,f.recipient,f.proof));assert.equal(signs,0);
 approved=true;
 await assert.rejects(a.resume({...i,recipientNode:'other'},d,f.recipient,f.proof));
 f.setRecipient(false);await assert.rejects(a.resume(i,d,f.recipient,f.proof));f.setRecipient(true);
 f.setLive(false);await assert.rejects(a.resume(i,d,f.recipient,f.proof));f.setLive(true);
 assert.equal((await a.resume(i,d,f.recipient,f.proof) as any).status,'challenged');
 assert.equal(signs,1);assert.equal((await a.resumeStatus(d,f.recipient)).resumeAvailable,false);
 const restored=createPrivateDatabaseJoinAuthority(deps),next=await restored.challengeSource(d.workspace,d.sourceNode,proof('join_challenge_source',d.sourceNode,'next'));assert.ok(next);
 assert.deepEqual(next.decision,d);assert.notEqual(next.scope.challengeId,first.scope.challengeId);assert.equal(next.scope.recipientNode,f.recipient.nodeId);assert.ok(next.sourceTrust?.claims.resume);
 await assert.rejects(restored.resume(i,d,f.recipient,f.proof)); // active renewed delegation
 const sha=async(b:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',b)),x=>x.toString(16).padStart(2,'0')).join('');
 const enc=new TextEncoder(),answer=crypto.getRandomValues(new Uint8Array(32));
 const offer=JSON.stringify({scope:next.scope,ciphertext:encode(crypto.getRandomValues(new Uint8Array(1200))),responseSHA256:await sha(answer)});
 const stale=JSON.stringify({scope:first.scope,ciphertext:encode(crypto.getRandomValues(new Uint8Array(1200))),responseSHA256:await sha(answer)});
 await assert.rejects(restored.offerChallenge(d.workspace,d.sourceNode,stale,proof('join_challenge_offer',d.sourceNode,await sha(enc.encode(stale)))));
 assert.equal(await restored.offerChallenge(d.workspace,d.sourceNode,offer,proof('join_challenge_offer',d.sourceNode,await sha(enc.encode(offer)))),true);
 const raw=JSON.stringify({scope:next.scope,response:encode(answer)});
 assert.equal(await restored.answerChallenge(d.workspace,f.recipient.nodeId,raw,proof('join_challenge_answer',f.recipient.nodeId,await sha(enc.encode(raw)))),true);
 assert.equal(await restored.verifiedPossession(d,f.recipient),true);
 f.expire();f.expire();f.expire();f.expire();f.expire();f.expire();f.expire();
 const another=resumeJoinIntent(d,f.recipient,f.deps.now()+300000);
 assert.equal((await restored.resumeStatus(d,f.recipient)).state,'awaiting-artifact');
 await assert.rejects(restored.resume(another,d,f.recipient,f.proof)); // verified proof remains
 restored.revokePossession(f.recipient.nodeId);await assert.rejects(restored.resume(another,d,f.recipient,f.proof));
});

test('already approved Resume retries within its original signed deadline, including prior persisted rows',async()=>{
 const {resumeJoinIntent}=await import('../worker/src/database-join.ts');
 const f=await fixture(),pins={joinPublicDER:'j',ownerPublicDER:'o',receiptPublicDER:'r',remotePublicDER:'m'};let approvals=0;
 const deps={...f.deps,signSourceTrust:async(decision:any)=>({claims:{decision,pins,sourceRecoveryFingerprint:'b'.repeat(64),origin:'https://device.example.test',issuedAt:f.deps.now(),expiresAt:decision.expiresAt+300000},signature:'original'}),verifyResumeOwner:async()=>++approvals===1,signResumeSourceTrust:async(decision:any,recipient:any)=>({claims:{decision,pins,sourceRecoveryFingerprint:'b'.repeat(64),origin:'https://device.example.test',issuedAt:f.deps.now(),expiresAt:f.deps.now()+1800000,resume:{recipientNode:recipient.nodeId,recipientFingerprint:recipient.fingerprint,recoveryFingerprint:recipient.recoveryFingerprint}},signature:'resumed'})};
 const a=createPrivateDatabaseJoinAuthority(deps),d=await a.issue(f.intent,f.proof);await a.queueJoin(d,f.recipient);
 f.expire();f.expire();const i=resumeJoinIntent(d,f.recipient,f.deps.now()+300000);
 await a.resume(i,d,f.recipient,f.proof);const until=a.sourceTrustFor(d).claims.expiresAt;
 // Simulate the earlier deployed version which spent three attempts before
 // the native source fix and did not persist the signed retry deadline.
 f.expire();f.expire();f.expire();
 const key='join-possession:'+d.ticketHash,old=f.deps.store.get<any>(key);
 const prior={...old,attempt:3,scope:{...old.scope,expiresAt:f.deps.now()-1}};delete prior.resumeUntil;f.deps.store.put(key,prior);
 const before=await a.resumeStatus(d,f.recipient);assert.equal(before.state,'awaiting-recovery-proof');assert.equal(before.resumeAvailable,false);
 assert.equal((await a.queueJoin(d,f.recipient) as any).status,'challenged');
 const fourth=f.deps.store.get<any>(key);assert.equal(fourth.attempt,4);assert.equal(fourth.resumeUntil,until);assert.notEqual(fourth.scope.challengeId,prior.scope.challengeId);
 assert.equal(approvals,1);assert.equal(a.sourceTrustFor(d).claims.expiresAt,until);
 f.expire();assert.equal((await a.queueJoin(d,f.recipient) as any).status,'challenged');
 f.expire();assert.equal((await a.queueJoin(d,f.recipient) as any).status,'challenged');
 assert.equal(f.deps.store.get<any>(key).scope.expiresAt,until);
 f.expire();assert.equal((await a.queueJoin(d,f.recipient) as any).status,'expired');assert.equal(f.deps.store.get<any>(key).attempt,6);
 assert.equal(approvals,1);assert.equal((await a.resumeStatus(d,f.recipient)).resumeAvailable,true);
});
