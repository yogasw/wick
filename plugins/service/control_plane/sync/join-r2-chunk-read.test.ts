import test from 'node:test';
import assert from 'node:assert/strict';
import {createHash} from 'node:crypto';
import {DatabaseSync} from 'node:sqlite';
import {createChunkProgress} from './chunk-progress.ts';
import {createJoinR2RestorePolicy} from './join-r2-restore-policy.ts';
import type {JoinRestoreIntent,JoinRestoreProof} from './join-r2-restore-policy.ts';
import {signChunkClaims} from './chunk-receipt-signer.ts';
import {STREAM_FORMAT} from './stream-multipart.ts';
import {CHUNK_BYTES} from './bounded-chunk.ts';
const sha=(s:string|Uint8Array)=>createHash('sha256').update(s).digest('hex');
test('new recipient reads original R2 ciphertext with fresh exact authorization and no repeated upload',async()=>{
 const db=new DatabaseSync(':memory:');db.exec('CREATE TABLE state(k TEXT PRIMARY KEY,v TEXT)');
 const store:any={atomic(fn:any){db.exec('BEGIN IMMEDIATE');try{const v=fn(store);db.exec('COMMIT');return v;}catch(e){db.exec('ROLLBACK');throw e;}},get(k:string){const r=db.prepare('SELECT v FROM state WHERE k=?').get(k) as any;return r?JSON.parse(r.v):undefined;},put(k:string,v:any){db.prepare('INSERT OR REPLACE INTO state VALUES(?,?)').run(k,JSON.stringify(v));},remove(k:string){db.prepare('DELETE FROM state WHERE k=?').run(k);},list(p:string,l:number){return db.prepare('SELECT k,v FROM state WHERE substr(k,1,?)=? LIMIT ?').all(p.length,p,l).map((v:any)=>[v.k,JSON.parse(v.v)])}};
 const graph='a'.repeat(64),recovery='b'.repeat(64),targetRecovery='c'.repeat(64),sourceEnvelope='d'.repeat(64),targetEnvelope='e'.repeat(64);
 const body=new Uint8Array(CHUNK_BYTES+1);body.fill(9);
 const chunks=[body.slice(0,CHUNK_BYTES),body.slice(CHUNK_BYTES)];
 const p={workspace:'lab',sender:'source',receiver:'source',dataset:'all',keyId:'key',keyEpoch:1};
 const manifest={format:STREAM_FORMAT,...p,snapshotId:'snap',generation:1,plainBytes:CHUNK_BYTES,cipherBytes:body.length,cipherSHA256:sha(body),chunkSHA256s:chunks.map(sha),graphId:graph,policyEpoch:1};
 const raw=JSON.stringify({format:manifest.format,workspace:p.workspace,sender:p.sender,receiver:p.receiver,dataset:p.dataset,snapshotId:manifest.snapshotId,keyId:p.keyId,keyEpoch:p.keyEpoch,generation:manifest.generation,plainBytes:manifest.plainBytes,cipherBytes:manifest.cipherBytes,cipherSHA256:manifest.cipherSHA256,chunkSHA256s:manifest.chunkSHA256s,graphId:graph,policyEpoch:1}),digest=sha(raw);
 const keys=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);
 let now=1_798_080_000_000,uploaded=0,targetLive=true,committed=false,revokeDuringRead=false;
 let authority:ReturnType<typeof createChunkProgress>,policy:ReturnType<typeof createJoinR2RestorePolicy>;
 const saved=new Set<number>();
 const live=async(_w:string,n:string)=>n==='source'||(targetLive&&n==='recipient');
 const seen=new Set<string>();
 authority=createChunkProgress({store,productionGraphId:graph,now:()=>now,authenticate:async(_w,node,i,cred)=>node==='source'&&cred===i,live,
  resolveEnvelope:async scope=>({...scope,recoveryFingerprint:recovery,envelopeSHA256:sourceEnvelope}),
  transfer:async(phase,e,lease)=>{await authority.authorizeLease(lease,e,phase);if(phase==='stage')uploaded++;if(phase==='verify')saved.add(e.index as number);return {scope:e,verified:phase==='verify'};},
  read:async(e,lease)=>{await authority.authorizeLease(lease,e,'read');assert.ok(saved.has(e.index as number));if(revokeDuringRead)targetLive=false;return chunks[e.index as number];},
  sign:async claims=>signChunkClaims(claims,keys.privateKey,Math.floor(now/1000)),
  joinRestore:{authorize:async(proof,cred)=>{const a=await policy.authorize(proof,cred);if(!a.envelopeDigest)throw Error('missing');return {intent:a.intent,envelopeDigest:a.envelopeDigest};},revalidate:a=>policy.revalidate(a)}
 });
 const oldProof=(action:string,index?:number)=>JSON.stringify({action,workspace:'lab',actor_node:'source',manifestSHA256:digest,...(index===undefined?{}:{index,chunkSHA256:manifest.chunkSHA256s[index]})});
 authority.setRule(p,true,0);await authority.begin(raw,digest,oldProof('begin'));
 for(const [i,c] of chunks.entries())await authority.ensure(digest,i,manifest.chunkSHA256s[i],oldProof('ensure',i),c);
 const receipt=await authority.commit(digest,oldProof('commit'));assert.equal(uploaded,2);
 const evidence=await authority.joinSourceEvidence('lab','source','all',graph);
 // Simulate the old signed receipt expiring before the new device joins.
 now+=901_000;
 await assert.rejects(authority.readChunk(digest,0,manifest.chunkSHA256s[0],oldProof('read_chunk',0)));
 const i:JoinRestoreIntent={kind:'r2-existing-baseline',workspace:'lab',graphId:graph,ticketHash:'T'.repeat(43),sourceNode:'source',recipientNode:'recipient',sourceRecoveryFingerprint:recovery,recipientFingerprint:'R'.repeat(43),recipientRecoveryFingerprint:targetRecovery,dataset:'all',manifestDigest:digest,receiptDigest:evidence.receiptDigest,generation:1,keyEpoch:1,policyEpoch:1,expiresAt:now+30_000};
 policy=createJoinR2RestorePolicy({store,workspace:'lab',graphId:graph,now:()=>now,live,
  sourceEvidence:(w,s,d,g)=>authority.joinSourceEvidence(w,s,d,g),verifiedPossession:async()=>true,verifyOwner:async(_,v)=>v==='reviewed',signPermit:async()=> 'A'.repeat(86),authenticatePoll:async()=>true,
  authenticate:async(q,cred)=>{if(typeof cred!=='string'||!cred.startsWith(JSON.stringify(q)+':')||seen.has(cred))return false;seen.add(cred);return true;},
  committedEnvelope:async(_,d)=>committed&&d===targetEnvelope,
  committedChunk:async(_,idx,d)=>manifest.chunkSHA256s[idx]===d
 });
 const decision={workspace:i.workspace,sourceNode:'source',dataset:i.dataset,strategy:'logical-merge' as const,graphId:graph,ticketHash:i.ticketHash,expiresAt:now-1,manifestDigest:digest,receiptDigest:i.receiptDigest,generation:1,keyEpoch:1,signature:'fixture'};
 const recipient={nodeId:'recipient',fingerprint:i.recipientFingerprint,recoveryFingerprint:targetRecovery,recoveryPublic:'fixture'};
 await policy.approve(i,decision,recipient,'reviewed');
 const base={ticketHash:i.ticketHash,manifestDigest:digest,recipientNode:'recipient'};
 const publish:JoinRestoreProof={...base,actor:'source',action:'publish-envelope',schemaDigest:'9'.repeat(64),envelopeDigest:targetEnvelope};
 const cred=(p:JoinRestoreProof,n:number)=>JSON.stringify(p)+':'+n;
 await policy.authorize(publish,cred(publish,1));committed=true;
 const getManifest:JoinRestoreProof={...base,actor:'recipient',action:'read-manifest'};
 const actual=await authority.readJoinManifest(getManifest,cred(getManifest,2));
 assert.deepEqual(actual.manifest,JSON.parse(raw));assert.deepEqual(actual.receipt,receipt);
 const first:JoinRestoreProof={...base,actor:'recipient',action:'read-chunk',index:0,chunkDigest:manifest.chunkSHA256s[0]};
 assert.deepEqual(await authority.readJoinChunk(first,cred(first,3)),chunks[0]);
 await assert.rejects(authority.readJoinChunk(first,cred(first,3)));
 const second:JoinRestoreProof={...first,index:1,chunkDigest:manifest.chunkSHA256s[1]};
 assert.deepEqual(await authority.readJoinChunk(second,cred(second,4)),chunks[1]);assert.equal(uploaded,2);
 revokeDuringRead=true;await assert.rejects(authority.readJoinChunk(first,cred(first,5)));assert.equal(uploaded,2);
 db.close();
});
