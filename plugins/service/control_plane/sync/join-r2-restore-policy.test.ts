import test from 'node:test';
import assert from 'node:assert/strict';
import {DatabaseSync} from 'node:sqlite';
import {createJoinR2RestorePolicy} from './join-r2-restore-policy.ts';
import type {JoinRestoreIntent,JoinRestoreProof} from './join-r2-restore-policy.ts';
import type {DatabaseJoinDecision,JoinRecipient} from '../worker/src/database-join.ts';
const hash=(c:string)=>c.repeat(64),token=(c:string)=>c.repeat(43);
function fixture(){
 const db=new DatabaseSync(':memory:');db.exec('CREATE TABLE state(k TEXT PRIMARY KEY,v TEXT)');
 const store:any={atomic(fn:any){db.exec('BEGIN IMMEDIATE');
       try{const v=fn(store);
         db.exec('COMMIT');
         return v;
         }catch(e){db.exec('ROLLBACK');
         throw e;
         }},get(k:string){const r=db.prepare('SELECT v FROM state WHERE k=?').get(k) as any;
       return r?JSON.parse(r.v):undefined;
       },put(k:string,v:any){db.prepare('INSERT OR REPLACE INTO state VALUES(?,?)').run(k,JSON.stringify(v));
       },remove(k:string){db.prepare('DELETE FROM state WHERE k=?').run(k);
       },list(p:string,l:number){return db.prepare('SELECT k,v FROM state WHERE substr(k,1,?)=? LIMIT ?').all(p.length,p,
       l).map((v:any)=>[v.k,JSON.parse(v.v)])}};
 let now=1_798_080_000_000,owner=true,possession=true,live=true,current=true,committed=false,proof=true;
 const intent:JoinRestoreIntent={kind:'r2-existing-baseline',workspace:'lab',graphId:hash('a'),ticketHash:token('T'),sourceNode:'source',recipientNode:'recipient',sourceRecoveryFingerprint:hash('b'),recipientFingerprint:token('R'),recipientRecoveryFingerprint:hash('c'),dataset:'all',manifestDigest:hash('d'),receiptDigest:hash('e'),generation:1,keyEpoch:1,policyEpoch:1,expiresAt:now+30_000};
 const decision:DatabaseJoinDecision={workspace:intent.workspace,graphId:intent.graphId,ticketHash:intent.ticketHash,sourceNode:intent.sourceNode,dataset:intent.dataset,manifestDigest:intent.manifestDigest,receiptDigest:intent.receiptDigest,generation:1,keyEpoch:1,strategy:'logical-merge',expiresAt:now-1000,signature:'fixture'};
 const recipient:JoinRecipient={nodeId:intent.recipientNode,fingerprint:intent.recipientFingerprint,recoveryFingerprint:intent.recipientRecoveryFingerprint,recoveryPublic:'fixture'};
 const deps={store,workspace:intent.workspace,graphId:intent.graphId,now:()=>now,verifyOwner:async()=>owner,signPermit:async()=> 'A'.repeat(86),authenticatePoll:async()=>proof,verifiedPossession:async()=>possession,live:async()=>live,sourceEvidence:async()=>current?{workspace:intent.workspace,graphId:intent.graphId,sourceNode:intent.sourceNode,dataset:intent.dataset,generation:1,keyEpoch:1,policyEpoch:1,manifestDigest:intent.manifestDigest,receiptDigest:intent.receiptDigest,recoveryFingerprint:intent.sourceRecoveryFingerprint}:null,authenticate:async()=>proof,committedEnvelope:async()=>committed,committedChunk:async(_i:JoinRestoreIntent,index:number,d:string)=>index===0&&d===hash('f')};
 const api=createJoinR2RestorePolicy(deps);
 const base={ticketHash:intent.ticketHash,manifestDigest:intent.manifestDigest,recipientNode:intent.recipientNode};
 const publish:JoinRestoreProof={...base,actor:'source',action:'publish-envelope',schemaDigest:hash('9'),envelopeDigest:hash('1')};
 const read:JoinRestoreProof={...base,actor:'recipient',action:'read-chunk',index:0,chunkDigest:hash('f')};
 return {db,deps,api,intent,decision,recipient,publish,read,owner:(v:boolean)=>owner=v,possession:(v:boolean)=>possession=v,live:(v:boolean)=>live=v,current:(v:boolean)=>current=v,committed:(v:boolean)=>committed=v,proof:(v:boolean)=>proof=v,expire:()=>now=intent.expiresAt};
}
test('exact fresh owner decision and possession required; committed ciphertext only, original manifest unchanged',async()=>{
 const f=fixture();const approve=()=>f.api.approve(f.intent,f.decision,f.recipient,{});
 await assert.rejects(f.api.authorize(f.read,{}));f.owner(false);await assert.rejects(approve());f.owner(true);f.possession(false);await assert.rejects(approve());f.possession(true);
 assert.equal((await approve()).status,'approved');assert.equal((await approve()).status,'already-approved');
 await assert.rejects(f.api.authorize(f.read,{}));await f.api.authorize(f.publish,{});await assert.rejects(f.api.authorize(f.read,{}));f.committed(true);
 assert.equal((await f.api.authorize(f.read,{})).intent.manifestDigest,f.intent.manifestDigest);
 assert.equal((await createJoinR2RestorePolicy(f.deps).authorize(f.read,{})).envelopeDigest,hash('1'));f.db.close();
});
test('owner status reports only fingerprints and epoch from exact approved backup permit',async()=>{
 const f=fixture(),api=f.api;
 const recoveryIdentity={sourceRecoveryFingerprint:f.intent.sourceRecoveryFingerprint,recipientRecoveryFingerprint:f.intent.recipientRecoveryFingerprint,keyEpoch:f.intent.keyEpoch};
 assert.deepEqual(await api.ownerStatus(f.decision,f.recipient),{state:'not-started'});
 await api.approve(f.intent,f.decision,f.recipient,{});
 assert.deepEqual(await api.ownerStatus(f.decision,f.recipient),{state:'awaiting-envelope',recoveryIdentity});
 await api.authorize(f.publish,{});f.committed(true);
 assert.deepEqual(await api.ownerStatus(f.decision,f.recipient),{state:'envelope-ready',recoveryIdentity});
 await assert.rejects(api.ownerStatus(f.decision,{...f.recipient,recoveryFingerprint:hash('9')}));
 f.current(false);assert.deepEqual(await api.ownerStatus(f.decision,f.recipient),{state:'expired-or-revoked'});
 f.current(true);f.expire();const {expiresAt:_,...renewalScope}=f.intent;assert.deepEqual(await api.ownerStatus(f.decision,f.recipient),{state:'resume-required',renewalScope});
 f.db.close();
});
test('no-permit observation uses exact row absence and local revocation in the caller transaction',async()=>{
 const f=fixture(),api=f.api,store=f.deps.store;
 const observe=(decision=f.decision,recipient=f.recipient)=>store.atomic(tx=>api.ownerNoPermit(tx,decision,recipient));
 assert.equal(observe(),true);
 assert.equal(observe({...f.decision,workspace:'other'}),false);
 assert.equal(observe({...f.decision,graphId:hash('9')}),false);
 assert.equal(observe({...f.decision,ticketHash:'invalid'}),false);
 assert.equal(observe(f.decision,{...f.recipient,nodeId:f.decision.sourceNode}),false);
 // Stored null is corruption, not absence.
 store.put('join-restore:permit:'+f.decision.ticketHash,null);
 assert.equal(observe(),false);
 await assert.rejects(api.ownerStatus(f.decision,f.recipient));
 f.db.prepare('DELETE FROM state WHERE k=?').run('join-restore:permit:'+f.decision.ticketHash);
 await api.approve(f.intent,f.decision,f.recipient,{});
 assert.equal(observe(),false);
 f.db.prepare('DELETE FROM state WHERE k=?').run('join-restore:permit:'+f.decision.ticketHash);
 api.revokeNode(f.intent.workspace,f.intent.recipientNode);
 assert.equal(observe(),false);
 await assert.rejects(api.ownerStatus(f.decision,f.recipient));
 f.db.close();
 const source=fixture();
 source.api.revokeNode(source.intent.workspace,source.intent.sourceNode);
 assert.equal(source.deps.store.atomic(tx=>source.api.ownerNoPermit(tx,source.decision,source.recipient)),false);
 source.db.close();
});
test('existing expired owner status keeps exact renewal scope with bounded independent reads',async()=>{
 const f=fixture();
 await f.api.approve(f.intent,f.decision,f.recipient,{});
 f.expire();
 let liveReads=0,sourceReads=0,possessionReads=0;
 const delay=()=>new Promise<void>(resolve=>setTimeout(resolve,700));
 const slow=createJoinR2RestorePolicy({...f.deps,workspaceRecoveryEnabled:true,
  live:async(...args)=>{liveReads++;await delay();return f.deps.live(...args)},
  sourceEvidence:async(...args)=>{sourceReads++;await delay();return f.deps.sourceEvidence(...args)},
  verifiedPossession:async(...args)=>{possessionReads++;await delay();return f.deps.verifiedPossession(...args)},
 });
 const observe=()=>f.deps.store.atomic(tx=>slow.ownerRowObservation(tx,f.decision,f.recipient));
 assert.equal(observe(),'recorded-expired');
 const started=performance.now();
 const {expiresAt:_,...renewalScope}=f.intent;
 const candidate=(recipient=f.recipient)=>f.deps.store.atomic(tx=>slow.ownerRenewalCandidate(tx,f.decision,recipient));
 assert.deepEqual(candidate(),renewalScope);
 assert.equal(candidate({...f.recipient,recoveryFingerprint:'9'.repeat(64)}),undefined);
 assert.equal(liveReads+sourceReads+possessionReads,0);
 assert.deepEqual(await slow.ownerStatus(f.decision,f.recipient),{state:'resume-required',renewalScope});
 // Old serial 6+ live reads, two source reads and possession would exceed
 // the four-second owner budget with this synthetic 700ms RPC latency.
 assert.ok(performance.now()-started<4000,'status exceeded owner read budget');
 assert.equal(liveReads,4);
 assert.equal(sourceReads,1);
 assert.equal(possessionReads,1);
 f.current(false);
 assert.deepEqual(await slow.ownerStatus(f.decision,f.recipient),{state:'expired-or-revoked'});
 f.db.close();
});
test('owner status fails closed if row or revocation changes during concurrent observations',async()=>{
 const f=fixture();
 await f.api.approve(f.intent,f.decision,f.recipient,{});
 const observe=(api=f.api)=>f.deps.store.atomic(tx=>api.ownerRowObservation(tx,f.decision,f.recipient));
 assert.equal(observe(),'recorded-unexpired');
 const rotated=createJoinR2RestorePolicy({...f.deps,sourceEvidence:async(...args)=>{
  const key='join-restore:permit:'+f.decision.ticketHash,row=f.deps.store.get(key);
  f.deps.store.put(key,{...row,intent:{...row.intent,expiresAt:row.intent.expiresAt+100}});
  return f.deps.sourceEvidence(...args);
 }});
 assert.deepEqual(await rotated.ownerStatus(f.decision,f.recipient),{state:'expired-or-revoked'});
 const revoked=createJoinR2RestorePolicy({...f.deps,sourceEvidence:async(...args)=>{
  f.api.revokeNode(f.intent.workspace,f.intent.recipientNode);
  return f.deps.sourceEvidence(...args);
 }});
 assert.deepEqual(await revoked.ownerStatus(f.decision,f.recipient),{state:'expired-or-revoked'});
 assert.equal(observe(),'revoked');
 assert.equal(f.deps.store.atomic(tx=>revoked.ownerRenewalCandidate(tx,f.decision,f.recipient)),undefined);
 f.db.close();
});
test('historical preview status never elevates optional source failure into a fresh grant',async()=>{
 const f=fixture();
 await f.api.approve(f.intent,f.decision,f.recipient,{});
 const rowKey='join-restore:permit:'+f.decision.ticketHash,row=f.deps.store.get(rowKey);
 // Fixture represents the already accepted historical preview row.
 f.deps.store.put(rowKey,{...row,preview:{manifestDigest:f.intent.manifestDigest,receiptDigest:f.intent.receiptDigest,
   schemaDigest:hash('9'),connectorCount:2,customDefinitionCount:1,verifiedAt:f.deps.now()},previewSignature:'A'.repeat(86)});
 f.expire();
 let sourceReads=0,possessionReads=0;
 const api=createJoinR2RestorePolicy({...f.deps,workspaceRecoveryEnabled:true,
   sourceEvidence:async()=>{sourceReads++;throw Error('optional source unavailable')},
   verifiedPossession:async()=>{possessionReads++;return false}
 });
 assert.equal(f.deps.store.atomic(tx=>api.ownerRowObservation(tx,f.decision,f.recipient)),'recorded-preview');
 assert.equal(f.deps.store.atomic(tx=>api.ownerRenewalCandidate(tx,f.decision,f.recipient)),undefined);
 const status=await api.ownerStatus(f.decision,f.recipient);
 assert.equal(status.state,'snapshot-validated');
 assert.equal(status.preview?.connectorCount,2);
 assert.equal(sourceReads,1);
 assert.equal(possessionReads,0);
 assert.equal(Object.hasOwn(status,'renewalScope'),false);
 let previewLiveReads=0;
 const withoutCustody=createJoinR2RestorePolicy({...f.deps,workspaceRecoveryEnabled:false,
   live:async(...args)=>{previewLiveReads++;return f.deps.live(...args)}
 });
 assert.equal((await withoutCustody.ownerStatus(f.decision,f.recipient)).state,'snapshot-validated');
 assert.equal(previewLiveReads,2);
 f.live(false);
 assert.deepEqual(await api.ownerStatus(f.decision,f.recipient),{state:'expired-or-revoked'});
 f.db.close();
});
test('no retarget, different snapshot, replacement envelope or out-of-manifest chunk',async()=>{
 const f=fixture();await f.api.approve(f.intent,f.decision,f.recipient,{});
 await assert.rejects(f.api.approve({...f.intent,expiresAt:f.intent.expiresAt+1},f.decision,f.recipient,{}));
 await assert.rejects(f.api.authorize({...f.publish,actor:'recipient'},{}));await f.api.authorize(f.publish,{});f.committed(true);
 for(const change of [{actor:'source'},{recipientNode:'other'},{manifestDigest:hash('9')},{index:1},{chunkDigest:hash('9')},{index:-1}]){
  await assert.rejects(f.api.authorize({...f.read,...change},{}));
 }
 await assert.rejects(f.api.authorize({...f.publish,envelopeDigest:hash('2')},{}));f.db.close();
});
test('expired, revoked, wrong proof or changed source evidence fail closed',async()=>{
 const f=fixture();await f.api.approve(f.intent,f.decision,f.recipient,{});await f.api.authorize(f.publish,{});f.committed(true);
 f.proof(false);await assert.rejects(f.api.authorize(f.read,{}));f.proof(true);
 f.current(false);await assert.rejects(f.api.authorize(f.read,{}));f.current(true);
 f.possession(false);await assert.rejects(f.api.authorize(f.read,{}));f.possession(true);
 f.live(false);await assert.rejects(f.api.authorize(f.read,{}));f.live(true);
 f.api.revokeNode(f.intent.workspace,f.intent.recipientNode);await assert.rejects(f.api.authorize(f.read,{}));f.expire();await assert.rejects(f.api.authorize(f.read,{}));f.db.close();
});

test('expiry invalidates even an otherwise live and committed exact restore',async()=>{
 const f=fixture();await f.api.approve(f.intent,f.decision,f.recipient,{});await f.api.authorize(f.publish,{});f.committed(true);
 f.expire();await assert.rejects(f.api.authorize(f.read,{}));f.db.close();
});
test('private opaque recipient envelope storage verifies ciphertext and exact retry',async()=>{
 const f=fixture(),api=createJoinR2RestorePolicy({...f.deps,committedEnvelope:undefined});
 await api.approve(f.intent,f.decision,f.recipient,{});
 const bytes=crypto.getRandomValues(new Uint8Array(2048));
 const digest=Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',bytes)),x=>x.toString(16).padStart(2,'0')).join('');
 const publish={...f.publish,envelopeDigest:digest};
 const {schemaDigest:_,...withoutSchema}=publish;const get:JoinRestoreProof={...withoutSchema,actor:'recipient',action:'read-envelope'};
 await assert.rejects(api.readEnvelope(get,{}));await assert.rejects(api.publishEnvelope(publish,bytes.slice(0,2),{}));
 await assert.rejects(api.publishEnvelope({...publish,actor:'recipient'},bytes,{}));
 assert.equal((await api.publishEnvelope(publish,bytes,{})).created,true);
 assert.equal((await api.publishEnvelope(publish,bytes,{})).created,false);
 assert.deepEqual(await api.readEnvelope(get,{}),bytes);
 assert.equal(await api.revalidate({intent:f.intent,envelopeDigest:digest}),true);
 api.revokeNode(f.intent.workspace,f.intent.recipientNode);
 assert.equal(await api.revalidate({intent:f.intent,envelopeDigest:digest}),false);
 await assert.rejects(api.readEnvelope(get,{}));f.db.close();
});
test('only paired source and recipient discover a signed permit; no ciphertext or keys returned',async()=>{
 const f=fixture(),pair=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);
 const encode=(bytes:Uint8Array)=>Buffer.from(bytes).toString('base64url');
 const signed=async(body:string)=>encode(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},pair.privateKey,new TextEncoder().encode(body))));
 const api=createJoinR2RestorePolicy({...f.deps,signPermit:signed});
 assert.equal(await api.poll('outsider',{}),null);
 await api.approve(f.intent,f.decision,f.recipient,{});
 const offer=await api.poll('source',{});assert.ok(offer);assert.deepEqual(offer,await api.poll('recipient',{}));assert.equal(await api.poll('outsider',{}),null);
 const {joinRestoreSigningInput}=await import('./join-r2-restore-policy.ts');
 assert.equal(await crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},pair.publicKey,Buffer.from(offer.signature,'base64url'),new TextEncoder().encode(joinRestoreSigningInput(f.intent))),true);
 f.proof(false);await assert.rejects(api.poll('source',{}));f.proof(true);
 api.revokeNode(f.intent.workspace,f.intent.recipientNode);assert.equal(await api.poll('source',{}),null);f.db.close();
});

test('expired unfinished restore poll authenticates but skips the independent source graph',async()=>{
 const f=fixture(),api=f.api;
 await api.approve(f.intent,f.decision,f.recipient,{});
 let possessionReads=0,sourceReads=0,proofs=0;
 const bounded=createJoinR2RestorePolicy({...f.deps,
  verifiedPossession:async()=>{possessionReads++;return true;},
  sourceEvidence:async()=>{sourceReads++;return f.deps.sourceEvidence();},
  authenticatePoll:async()=>{proofs++;return f.deps.authenticatePoll();}});
 assert.ok(await bounded.poll('recipient',{},f.intent.ticketHash));
 assert.ok(possessionReads>0&&sourceReads>0);
 f.expire();possessionReads=0;sourceReads=0;proofs=0;
 for(let i=0;i<6;i++)assert.equal(await bounded.poll('recipient',{},f.intent.ticketHash),null);
 assert.equal(proofs,6);assert.equal(possessionReads,0);assert.equal(sourceReads,0);
 f.proof(false);await assert.rejects(bounded.poll('recipient',{},f.intent.ticketHash));
 assert.equal(possessionReads,0);assert.equal(sourceReads,0);
 f.db.close();
});
test('device-reported exact verified snapshot inventory is durable and signed, not a data-match claim',async()=>{
 const f=fixture(),api=createJoinR2RestorePolicy({...f.deps,committedEnvelope:undefined});
 await api.approve(f.intent,f.decision,f.recipient,{});
 const bytes=crypto.getRandomValues(new Uint8Array(2048));
 const hashBytes=async(b:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',b)),x=>x.toString(16).padStart(2,'0')).join('');
 const publish={...f.publish,envelopeDigest:await hashBytes(bytes)};
 await api.publishEnvelope(publish,bytes,{});
 const v={manifestDigest:f.intent.manifestDigest,receiptDigest:f.intent.receiptDigest,schemaDigest:publish.schemaDigest!,connectorCount:24,customDefinitionCount:1,verifiedAt:f.deps.now()};
 const proof:JoinRestoreProof={...f.read,action:'report-preview',previewDigest:await hashBytes(new TextEncoder().encode(JSON.stringify(v)))};
 delete proof.index;delete proof.chunkDigest;
 await assert.rejects(api.reportPreview(proof,{...v,connectorCount:25},{}));
 assert.deepEqual(await api.reportPreview(proof,v,{}),{status:'accepted'});
 assert.deepEqual(await api.reportPreview(proof,v,{}),{status:'accepted'});
 const status=await api.ownerStatus(f.decision,f.recipient);assert.equal(status.state,'snapshot-validated');assert.deepEqual(status.preview,{connectorCount:24,customDefinitionCount:1,verifiedAt:v.verifiedAt});assert.deepEqual(status.recoveryIdentity,{sourceRecoveryFingerprint:f.intent.sourceRecoveryFingerprint,recipientRecoveryFingerprint:f.intent.recipientRecoveryFingerprint,keyEpoch:f.intent.keyEpoch});
 const poll=await api.poll('source',{});assert.deepEqual(poll?.preview,v);assert.equal(poll?.previewSignature?.length,86);
 assert.equal(Object.hasOwn(status,'match'),false);
 // Both devices may lose the final response or reconnect after expiry.
 // Re-deliver the same historical signed proof without opening storage.
 f.expire();
 assert.equal((await api.ownerStatus(f.decision,f.recipient)).state,'snapshot-validated');
 // Ciphertext availability is not a requirement for replay of already
 // signed historical proof; no read of this damaged opaque body is allowed.
 const opaqueKey='join-restore:opaque-envelope:'+f.intent.ticketHash;
 const opaque=f.deps.store.get(opaqueKey);
 f.deps.store.put(opaqueKey,{...opaque,encoded:'unavailable'});
 assert.deepEqual((await api.poll('source',{},f.intent.ticketHash))?.preview,v);
 assert.deepEqual((await api.poll('recipient',{}))?.preview,v);
 assert.equal(await api.poll('outsider',{}),null);
 await assert.rejects(api.authorize(f.read,{}));
 f.proof(false);await assert.rejects(api.poll('source',{}));f.proof(true);
 api.revokeNode(f.intent.workspace,f.intent.recipientNode);
 assert.equal(await api.poll('source',{}),null);
 f.db.close();
});

test('expired unfinished restore can renew only its exact prior scope and envelope',async()=>{
 const f=fixture(),api=createJoinR2RestorePolicy({...f.deps,committedEnvelope:undefined});
 await api.approve(f.intent,f.decision,f.recipient,{});
 const bytes=crypto.getRandomValues(new Uint8Array(2048));
 const digest=Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',bytes)),x=>x.toString(16).padStart(2,'0')).join('');
 const publish={...f.publish,envelopeDigest:digest};
 await api.publishEnvelope(publish,bytes,{});
 f.expire();assert.equal((await api.ownerStatus(f.decision,f.recipient)).state,'resume-required');
 const renewal={...f.intent,expiresAt:f.deps.now()+30000};
 await assert.rejects(api.approve({...renewal,manifestDigest:'f'.repeat(64)},f.decision,f.recipient,{}));
 const custody={workspaceRecoveryFingerprint:hash('7'),workspaceRecoveryEnvelopeSHA256:hash('8'),workspaceRecoveryKeyId:'snapshot-key'};
 const enabled=createJoinR2RestorePolicy({...f.deps,committedEnvelope:undefined,workspaceRecoveryEnabled:true,
  sourceEvidence:async()=>{const e=await f.deps.sourceEvidence();return e&&{...e,...custody};},
  rewrapWorkspace:async()=>{throw Error('unapproved workspace release');}});
 const {expiresAt:_,...renewalScope}=f.intent;
 assert.deepEqual(await enabled.ownerStatus(f.decision,f.recipient),{state:'resume-required',renewalScope});
 await assert.rejects(enabled.approve({...renewal,...custody},f.decision,f.recipient,{}));
 f.possession(false);assert.deepEqual(await enabled.ownerStatus(f.decision,f.recipient),{state:'expired-or-revoked'});f.possession(true);
 f.current(false);assert.deepEqual(await enabled.ownerStatus(f.decision,f.recipient),{state:'expired-or-revoked'});f.current(true);

 assert.equal((await api.approve(renewal,f.decision,f.recipient,{})).status,'approved');
 const poll=await api.poll('recipient',{});assert.equal(poll?.envelopeDigest,digest);assert.equal(poll?.envelopeCommitted,true);
 f.db.close();
});

test('workspace release consumes no source machine proof; exact owner permit and fresh recipient proof, immutable retry and revocation',async()=>{
 const f=fixture(),i={...f.intent,workspaceRecoveryFingerprint:hash('7'),workspaceRecoveryEnvelopeSHA256:hash('8'),workspaceRecoveryKeyId:'snapshot-key'};
 const pair=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);
 const jwk=JSON.stringify(await crypto.subtle.exportKey('jwk',pair.publicKey));
 const signed=async(body:string)=>Buffer.from(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},pair.privateKey,new TextEncoder().encode(body))).toString('base64url');
 const {verifyWorkspaceRestoreSignature,joinRestoreSigningInput}=await import('./join-r2-restore-policy.ts');
 let invocations=0,matching=true,revokeDuring=false;
 const resultBytes=crypto.getRandomValues(new Uint8Array(1400));
 const api=createJoinR2RestorePolicy({...f.deps,committedEnvelope:undefined,workspaceRecoveryEnabled:true,signPermit:signed,
  sourceEvidence:async()=>{const e=await f.deps.sourceEvidence();return e&&{...e,workspaceRecoveryFingerprint:i.workspaceRecoveryFingerprint,workspaceRecoveryEnvelopeSHA256:matching?i.workspaceRecoveryEnvelopeSHA256:hash('9'),workspaceRecoveryKeyId:i.workspaceRecoveryKeyId};},
  rewrapWorkspace:async(intent,sig,pub)=>{invocations++;assert.deepEqual(intent,i);assert.equal(pub,f.recipient.recoveryPublic);assert.equal(await verifyWorkspaceRestoreSignature(intent,sig,i.workspace,i.graphId,jwk,f.deps.now()),true);
   assert.equal(await verifyWorkspaceRestoreSignature({...intent,workspaceRecoveryEnvelopeSHA256:hash('0')},sig,i.workspace,i.graphId,jwk,f.deps.now()),false);
   if(revokeDuring)api.revokeNode(i.workspace,i.recipientNode);
   return {body:resultBytes,schemaDigest:hash('6')};
  }});
 f.owner(false);await assert.rejects(api.approve(i,f.decision,f.recipient,{}));f.owner(true);
 matching=false;await assert.rejects(api.approve(i,f.decision,f.recipient,{}));matching=true;
 assert.equal((await api.approve(i,f.decision,f.recipient,{})).status,'approved');
 // Source remains registered but never polls while the recipient restores.
 await assert.rejects(api.authorize(f.publish,{}));
 f.proof(false);await assert.rejects(api.poll('recipient',{}));f.proof(true);
 assert.equal(await api.poll('outsider',{}),null);assert.equal(invocations,0);
 const r=await api.poll('recipient',{});assert.ok(r?.envelopeCommitted);assert.equal(r?.schemaDigest,hash('6'));assert.equal(invocations,1);
 assert.equal(await verifyWorkspaceRestoreSignature(i,r.signature,i.workspace,i.graphId,jwk,f.deps.now()),true);
 assert.equal(await verifyWorkspaceRestoreSignature(i,await signed(joinRestoreSigningInput(f.intent)),i.workspace,i.graphId,jwk,f.deps.now()),false);
 assert.deepEqual(await api.poll('recipient',{}),r);assert.equal(invocations,1);
 const {index,chunkDigest,...base}=f.read;assert.deepEqual(await api.readEnvelope({...base,action:'read-envelope',envelopeDigest:r!.envelopeDigest!},{}),resultBytes);
 matching=false;assert.equal(await api.poll('recipient',{}),null);matching=true;
 const preview={manifestDigest:i.manifestDigest,receiptDigest:i.receiptDigest,schemaDigest:hash('6'),connectorCount:24,customDefinitionCount:1,verifiedAt:f.deps.now()};
 const previewDigest=Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',new TextEncoder().encode(JSON.stringify(preview)))),x=>x.toString(16).padStart(2,'0')).join('');
 assert.deepEqual(await api.reportPreview({...base,action:'report-preview',previewDigest},preview,{}),{status:'accepted'});
 // Source reconnects only after expiry: durable historical marker, not a
 // renewed workspace key release or access to ciphertext.
 f.expire();
 assert.deepEqual((await api.poll('source',{}))?.preview,preview);
 assert.deepEqual((await api.poll('recipient',{}))?.preview,preview);
 assert.equal(invocations,1);
 await assert.rejects(api.readEnvelope({...base,action:'read-envelope',envelopeDigest:r!.envelopeDigest!},{}));
 api.revokeNode(i.workspace,i.recipientNode);assert.equal(await api.poll('recipient',{}),null);
 f.db.close();
});

test('workspace rewrap racing revocation cannot commit an artifact',async()=>{
 const f=fixture(),i={...f.intent,workspaceRecoveryFingerprint:hash('7'),workspaceRecoveryEnvelopeSHA256:hash('8'),workspaceRecoveryKeyId:'snapshot-key'};
 const api=createJoinR2RestorePolicy({...f.deps,committedEnvelope:undefined,
  sourceEvidence:async()=>{const e=await f.deps.sourceEvidence();return e&&{...e,workspaceRecoveryFingerprint:i.workspaceRecoveryFingerprint,workspaceRecoveryEnvelopeSHA256:i.workspaceRecoveryEnvelopeSHA256,workspaceRecoveryKeyId:i.workspaceRecoveryKeyId};},
  rewrapWorkspace:async()=>{api.revokeNode(i.workspace,i.recipientNode);return {body:new Uint8Array(1300),schemaDigest:hash('6')};}});
 await api.approve(i,f.decision,f.recipient,{});await assert.rejects(api.poll('recipient',{}));
 assert.equal(f.deps.store.list('join-restore:opaque-envelope:',10).length,0);f.db.close();
});

test('multiple historical and active joins require exact proof-bound ticket selection',async()=>{
 const f=fixture();
 let expected:string|undefined;
 const api=createJoinR2RestorePolicy({...f.deps,committedEnvelope:undefined,
  authenticatePoll:async(_w,_n,_c,ticket)=>ticket===expected});
 const digest=async(b:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',b)),x=>x.toString(16).padStart(2,'0')).join('');
 const first=f.intent;
 const second={...first,ticketHash:token('U'),recipientNode:'recipient2',recipientFingerprint:token('S'),recipientRecoveryFingerprint:hash('7')};
 const third={...first,ticketHash:token('V'),recipientNode:'recipient3',recipientFingerprint:token('W'),recipientRecoveryFingerprint:hash('8')};
 const approve=(i:JoinRestoreIntent)=>api.approve(i,{...f.decision,ticketHash:i.ticketHash},{...f.recipient,nodeId:i.recipientNode,fingerprint:i.recipientFingerprint,recoveryFingerprint:i.recipientRecoveryFingerprint},{});
 const complete=async(i:JoinRestoreIntent)=>{
  await approve(i);
  const body=crypto.getRandomValues(new Uint8Array(2048));
  const publish={...f.publish,ticketHash:i.ticketHash,recipientNode:i.recipientNode,envelopeDigest:await digest(body)};
  await api.publishEnvelope(publish,body,{});
  const preview={manifestDigest:i.manifestDigest,receiptDigest:i.receiptDigest,schemaDigest:publish.schemaDigest!,connectorCount:24,customDefinitionCount:1,verifiedAt:f.deps.now()};
  const proof:JoinRestoreProof={actor:i.recipientNode,action:'report-preview',ticketHash:i.ticketHash,manifestDigest:i.manifestDigest,recipientNode:i.recipientNode,previewDigest:await digest(new TextEncoder().encode(JSON.stringify(preview)))};
  await api.reportPreview(proof,preview,{});
  return preview;
 };
 const one=await complete(first),two=await complete(second);
 f.expire();
 const active={...third,expiresAt:f.deps.now()+30_000};await approve(active);
 // Legacy selector-less clients fail closed when ambiguous, but upgraded
 // clients sign the precise local trust ticket and can recover either.
 expected=undefined;await assert.rejects(api.poll('source',{}));
 expected=first.ticketHash;assert.deepEqual((await api.poll('source',{},first.ticketHash))?.preview,one);
 await assert.rejects(api.poll('source',{},second.ticketHash)); // altered selector without matching proof
 expected=second.ticketHash;assert.deepEqual((await api.poll('source',{},second.ticketHash))?.preview,two);
 const list=f.deps.store.list;
 f.deps.store.list=()=>{throw Error('ticket-bound poll must not scan historical permits');};
 expected=active.ticketHash;assert.equal((await api.poll('source',{},active.ticketHash))?.intent.ticketHash,active.ticketHash);
 f.deps.store.list=list;
 assert.equal(await api.poll('recipient',{},active.ticketHash),null);
 api.revokeNode(first.workspace,first.recipientNode);
 expected=first.ticketHash;assert.equal(await api.poll('source',{},first.ticketHash),null);
 f.db.close();
});

test('private restore poll accepts only canonical proof-bound ticket selector',async()=>{
 const {privateJoinR2HTTP}=await import('./join-r2-private-http.ts');
 const credential={nodeId:'source',token:token('B'),sequence:1,proof:'A'.repeat(86)};
 const common={action:'join_r2_poll',workspace:'lab',actor_node:'source'};
 const selected=token('T');
 let seen:string|undefined,calls=0;
 const api=privateJoinR2HTTP('https://device.example/v1/database-join/r2','lab',{
  async poll(actor,c,ticket){assert.equal(actor,'source');assert.deepEqual(c,credential);seen=ticket;calls++;return null},
  async publish(){throw Error('unexpected')},async read(){throw Error('unexpected')},async reportPreview(){throw Error('unexpected')}
 },{async readManifest(){throw Error('unexpected')},async readChunk(){throw Error('unexpected')}});
 const encoded=(x:unknown)=>Buffer.from(JSON.stringify(x)).toString('base64url');
 const call=(intent:unknown)=>api(new Request('https://device.example/v1/database-join/r2/poll',{
  method:'POST',headers:{'Wick-Join-Intent':encoded(intent),'Wick-Join-Credential':encoded(credential)}
 }));
 assert.equal((await call({...common,ticketHash:selected})).status,200);assert.equal(seen,selected);
 assert.equal((await call(common)).status,200);assert.equal(seen,undefined);
 assert.equal((await call({...common,ticketHash:'bad'})).status,403);
 assert.equal((await call({...common,ticketHash:selected,extra:true})).status,403);
 assert.equal(calls,2);
});


test('existing exact old pending Join can rewrap only from fresh recipient proof before/after archive settlement',async()=>{
 const {verifyWorkspaceRestoreSignature}=await import('./join-r2-restore-policy.ts');
 for(const phase of ['current','cas-pending','settled','expired-race','revoked-race','unapproved'] as const){
  const f=fixture(),i={...f.intent,workspaceRecoveryFingerprint:hash('7'),workspaceRecoveryEnvelopeSHA256:
      hash('8'),workspaceRecoveryKeyId:'snapshot-key'};
  const pair=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']),jwk=
    JSON.stringify(await crypto.subtle.exportKey('jwk',pair.publicKey));
  const source=await f.deps.sourceEvidence();
    assert.ok(source);
  const evidence={...source,workspaceRecoveryFingerprint:i.workspaceRecoveryFingerprint,
      workspaceRecoveryEnvelopeSHA256:i.workspaceRecoveryEnvelopeSHA256,workspaceRecoveryKeyId:i.workspaceRecoveryKeyId};
  let archive=false,rewraps=0,leaseSeen:string|undefined;
  const ciphertext=crypto.getRandomValues(new Uint8Array(1400));
  const sign=async(body:string)=>Buffer.from(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},
    pair.privateKey,new TextEncoder().encode(body))).toString('base64url');
  const api=createJoinR2RestorePolicy({...f.deps,committedEnvelope:undefined,workspaceRecoveryEnabled:true,signPermit:sign,
   sourceEvidence:async()=>archive?null:evidence,
   historicalSourceEvidence:async(intent,sig)=>archive&&JSON.stringify(intent)===JSON.stringify(i)&&
     await verifyWorkspaceRestoreSignature(intent,sig,i.workspace,i.graphId,jwk,f.deps.now())?evidence:null,
   rewrapWorkspace:async(intent,sig,pub,lease)=>{
    rewraps++;
      assert.deepEqual(intent,i);
      assert.equal(pub,f.recipient.recoveryPublic);
    assert.equal(await verifyWorkspaceRestoreSignature(intent,sig,i.workspace,i.graphId,jwk,f.deps.now()),true);
    if(!archive){assert.equal(lease,undefined);
        return {body:ciphertext,schemaDigest:hash('6')};}
    assert.ok(lease);
      leaseSeen=lease;
    assert.deepEqual(await api.historicalWorkspaceRewrap(intent,sig,pub,lease),evidence);
    assert.equal(await api.historicalWorkspaceRewrap(intent,sig,'wrong-recipient',lease),null);
    assert.equal(await api.historicalWorkspaceRewrap({...intent,receiptDigest:hash('0')},sig,pub,lease),null);
    assert.equal(await api.historicalWorkspaceRewrap(intent,'B'.repeat(86),pub,lease),null);
    assert.equal(await api.historicalWorkspaceRewrap(intent,sig,pub,'Z'.repeat(43)),null);
    if(phase==='expired-race')f.expire();
    if(phase==='revoked-race')api.revokeNode(i.workspace,i.recipientNode);
    if(phase==='expired-race'||phase==='revoked-race'){
     assert.equal(await api.historicalWorkspaceRewrap(intent,sig,pub,lease),null);
     throw Error('revoked or expired during provider response');
    }
    return {body:ciphertext,schemaDigest:hash('6')};
   }});
  if(phase==='unapproved')archive=true;
  if(phase==='unapproved'){
   await assert.rejects(api.approve(i,f.decision,f.recipient,{}));
   assert.equal(await api.poll('recipient',{}),null);
     assert.equal(rewraps,0);
     f.db.close();
     continue;
  }
  await api.approve(i,f.decision,f.recipient,{});
  archive=phase!=='current';
  const sourcePermit=await api.poll('source',{});
    assert.ok(sourcePermit);
    assert.equal(sourcePermit.envelopeCommitted,false);
    assert.equal(rewraps,0);
  assert.equal(await api.historicalWorkspaceRewrap(i,sourcePermit.signature,f.recipient.recoveryPublic,'A'.repeat(43)),null);
  f.proof(false);
    await assert.rejects(api.poll('recipient',{}));
    f.proof(true);
    assert.equal(rewraps,0);
  if(phase==='expired-race'||phase==='revoked-race'){
   await assert.rejects(api.poll('recipient',{}));
     assert.equal(rewraps,1);
   assert.equal(f.deps.store.list('join-restore:opaque-envelope:',10).length,0);
   assert.equal(f.deps.store.list('join-restore:historical-rewrap:',10).length,0);
   f.db.close();
     continue;
  }
  const permit=await api.poll('recipient',{});
    assert.ok(permit?.envelopeCommitted);
    assert.equal(rewraps,1);
  assert.deepEqual(await api.poll('recipient',{}),permit);
    assert.equal(rewraps,1);
  if(leaseSeen)assert.equal(await api.historicalWorkspaceRewrap(i,sourcePermit.signature,f.recipient.recoveryPublic,leaseSeen),null);
  assert.equal(f.deps.store.list('join-restore:historical-rewrap:',10).length,0);
  const {index,chunkDigest,...base}=f.read;
  assert.deepEqual(await api.readEnvelope({...base,action:'read-envelope',envelopeDigest:permit.envelopeDigest!},{}),ciphertext);
  if(archive){await assert.rejects(api.approve({...i,ticketHash:'Q'.repeat(43)},{...f.decision,ticketHash:'Q'.repeat(43)},f.recipient,{}));}
  f.db.close();
 }
});
