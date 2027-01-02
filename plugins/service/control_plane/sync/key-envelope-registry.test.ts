import assert from "node:assert/strict";
import test from "node:test";
import {createHash} from "node:crypto";
import {DatabaseSync} from "node:sqlite";
import {createKeyEnvelopeRegistry,KEY_ENVELOPE_LIMIT} from "./key-envelope-registry.ts";
const sha=(b:Uint8Array)=>createHash("sha256").update(b).digest("hex");
test("exact opaque envelope policy, recipient proof, separate purpose and single-device restore",async()=>{
 const db=new DatabaseSync(":memory:");db.exec("CREATE TABLE state(k TEXT PRIMARY KEY,v TEXT)");
 const store:any={atomic(fn){db.exec("BEGIN IMMEDIATE");try{const result=fn(store);db.exec("COMMIT");return result;}catch(e){db.exec("ROLLBACK");throw e;}},
 get(k){const r=db.prepare("SELECT v FROM state WHERE k=?").get(k);return r?JSON.parse(r.v):undefined;},
 put(k,v){db.prepare("INSERT INTO state VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v").run(k,JSON.stringify(v));}};
 // Random synthetic opaque bytes, deliberately not a real key or envelope.
 const bytes=crypto.getRandomValues(new Uint8Array(1300));
 const scope={purpose:"snapshot" as const,workspace:"lab",dataset:"db",sender:"kilo",receiver:"kilo",keyId:"key",keyEpoch:1,recoveryFingerprint:"a".repeat(64),envelopeSHA256:sha(bytes)};
 const proof=(action:string,s=scope,actor="kilo")=>JSON.stringify({action,workspace:s.workspace,actor_node:actor,purpose:s.purpose,dataset:s.dataset,sender:s.sender,receiver:s.receiver,keyId:s.keyId,keyEpoch:s.keyEpoch,recoveryFingerprint:s.recoveryFingerprint,envelopeSHA256:s.envelopeSHA256});
 let active=true,liveCalls=0;
 const workspacePin="9".repeat(64);
 const reg=createKeyEnvelopeRegistry({store,workspaceRecoveryFingerprint:workspacePin,authenticate:async(w,a,intent,credential)=>w==="lab"&&a==="kilo"&&intent===credential,live:async(_w,n)=>{liveCalls++;return active&&n==="kilo"}});
 await assert.rejects(reg.publish(scope,bytes,proof("store_key_envelope")));
 assert.deepEqual(reg.setPolicy(scope,true,0),{revision:1});
 assert.equal(await reg.committed(scope),false);
 const {recoveryFingerprint,envelopeSHA256,...query}=scope;
 assert.equal(await reg.resolveCommitted(query),null);
 assert.equal(await reg.read(scope,proof("read_key_envelope")),null);
 await assert.rejects(reg.publish(scope,new Uint8Array(32),proof("store_key_envelope")));
 await assert.rejects(reg.publish(scope,new Uint8Array(KEY_ENVELOPE_LIMIT+1),proof("store_key_envelope")));
 await assert.rejects(reg.publish(scope,bytes,proof("read_key_envelope")));
 await assert.rejects(reg.publish({...scope,recoveryFingerprint:"b".repeat(64)},bytes,proof("store_key_envelope")));
 await assert.rejects(reg.publish(scope,new Uint8Array(bytes.length),proof("store_key_envelope")));
 assert.equal((await reg.publish(scope,bytes,proof("store_key_envelope"))).created,true);
 assert.equal((await reg.publish(scope,bytes,proof("store_key_envelope"))).created,false);
 liveCalls=0;
 assert.equal(await reg.committed(scope),true);
 assert.equal(liveCalls,1); // Same enrolled actor, not two Registry RPCs.
 assert.deepEqual(await reg.resolveCommitted(query),scope);
 assert.equal(liveCalls,2);
 assert.deepEqual(await reg.read(scope,proof("read_key_envelope")),bytes);
 // Workspace custody is a distinct opaque recipient, never a registered node.
 const custodyBytes=crypto.getRandomValues(new Uint8Array(1300));
 const custody={...scope,purpose:"workspace-recovery" as const,receiver:"workspace-recovery",recoveryFingerprint:workspacePin,envelopeSHA256:sha(custodyBytes)};
 const custodyProof=JSON.stringify({action:"store_key_envelope",workspace:custody.workspace,actor_node:custody.sender,purpose:custody.purpose,dataset:custody.dataset,sender:custody.sender,receiver:custody.receiver,keyId:custody.keyId,keyEpoch:custody.keyEpoch,recoveryFingerprint:custody.recoveryFingerprint,envelopeSHA256:custody.envelopeSHA256});
 await assert.rejects(reg.publish(custody,custodyBytes,custodyProof)); // node cannot approve itself
 assert.throws(()=>reg.setPolicy({...custody,recoveryFingerprint:"7".repeat(64)},true,0));
 assert.throws(()=>reg.setPolicy({...custody,keyEpoch:2},true,0));
 assert.throws(()=>reg.setPolicy({...custody,envelopeSHA256:scope.envelopeSHA256},true,0));
 assert.deepEqual(reg.setPolicy(custody,true,0),{revision:1});
 assert.equal((await reg.publish(custody,custodyBytes,custodyProof)).created,true);
 assert.equal((await reg.publish(custody,custodyBytes,custodyProof)).created,false);
 assert.equal(await reg.committed(custody),true);
 await assert.rejects(reg.read(custody,custodyProof)); // not machine-readable
 assert.throws(()=>reg.setPolicy({...scope,receiver:"workspace-recovery"},true,0));

 await assert.rejects(reg.read(scope,proof("store_key_envelope")));
 await assert.rejects(reg.read(scope,proof("read_key_envelope",scope,"other")));
 assert.throws(()=>reg.setPolicy({...scope,envelopeSHA256:"b".repeat(64)},true,1));
 assert.throws(()=>reg.setPolicy({...scope,recoveryFingerprint:"b".repeat(64)},true,1));
 const deltaBytes=crypto.getRandomValues(new Uint8Array(1300));
 const delta={...scope,purpose:"delta" as const,envelopeSHA256:sha(deltaBytes)};
 assert.throws(()=>reg.setPolicy({...scope,purpose:"delta"},true,0));
 await assert.rejects(reg.read(delta,proof("read_key_envelope",delta as any)));
 assert.deepEqual(reg.setPolicy(delta,true,0),{revision:1});
 assert.equal(await reg.committed(delta),false);
 // Both purposes require distinct opaque digest and intent.
 assert.equal((await reg.publish(delta,deltaBytes,proof("store_key_envelope",delta as any))).created,true);
 assert.equal(await reg.committed(delta),true);
 active=false;await assert.rejects(reg.read(scope,proof("read_key_envelope")));await assert.rejects(reg.committed(scope));active=true;
 assert.deepEqual(reg.setPolicy(scope,false,1),{revision:2});
 await assert.rejects(reg.committed(custody)); // originating epoch revoked
 assert.deepEqual(reg.setPolicy(custody,false,1),{revision:2});
 assert.throws(()=>reg.setPolicy(scope,true,2));
 await assert.rejects(reg.read(scope,proof("read_key_envelope")));
 await assert.rejects(reg.resolveCommitted(query));
 const next={...scope,keyEpoch:2,recoveryFingerprint:"c".repeat(64),envelopeSHA256:"d".repeat(64)};
 assert.throws(()=>reg.setPolicy({...scope,keyEpoch:2},true,2));
 assert.deepEqual(reg.setPolicy(next,true,2),{revision:3});
 assert.equal(await reg.committed(next),false);
 assert.throws(()=>reg.setPolicy(scope,true,3));
 assert.equal(await reg.committed(delta),true);
 db.close();
});

test("signed private rebaseline stage preserves historical envelope readers and requires exact candidate evidence",async()=>{
 const {rebaselineAudience,rebaselineDomain,rebaselineProposalSHA256,verifyRebaselineApproval}=await import("./rebaseline-approval.ts");
 const {physicalSignatureText}=await import("./physical-delta-policy.ts");
 const db=new DatabaseSync(":memory:");
   db.exec("CREATE TABLE state(k TEXT PRIMARY KEY,v TEXT)");
 const store:any={atomic(fn){db.exec("BEGIN IMMEDIATE");
       try{const result=fn(store);
         db.exec("COMMIT");
         return result;
         }catch(e){db.exec("ROLLBACK");
         throw e;
         }},
  get(k){const r=db.prepare("SELECT v FROM state WHERE k=?").get(k);
      return r?JSON.parse(r.v):undefined;
      },
  put(k,v){db.prepare("INSERT INTO state VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v").run(k,JSON.stringify(v));
      }};
 const key=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},false,["sign","verify"]);
 const H=(n:string)=>n.repeat(64),opaque=()=>crypto.getRandomValues(new Uint8Array(1300));
 const oldBytes=opaque(),oldCustodyBytes=opaque(),oldDeltaBytes=opaque(),newBytes=opaque(),newCustodyBytes=opaque(),newDeltaBytes=opaque();
 const workspace="lab",node="kilo",dataset="all",oldKey="original",rkms=H("a"),localPin=H("b"),graph=H("c"),root=H("d");
 const op=H("e"),sec=1700000000;
 const p={version:1,signerAudience:rebaselineAudience,operationId:op,workspace,sourceNode:node,dataset,sender:node,
     receiver:node,graphId:graph,
  prior:{baselineManifestSHA256:H("1"),baselineRootReceiptSHA256:root,baselineCurrentReceiptSHA256:H("2"),
      baselinePolicySHA256:H("3"),baselineKeyId:oldKey,baselineKeyEpoch:1,baselinePolicyEpoch:1,physicalPolicySHA256:H("4"),
   physicalChain:{workspace,sender:node,receiver:node,dataset:"sqlite-db",keyId:"old-delta",keyEpoch:2,graphId:
       graph,rootReceiptSHA256:root,policyEpoch:2},headGeneration:2,headReceiptSHA256:H("5")},
  target:{snapshotId:"rb-"+op,keyId:"rb-data-"+op,keyEpoch:3,policyEpoch:3,generation:1,envelopeSHA256:
      sha(newBytes),sourceRecoveryFingerprint:localPin,workspaceEnvelopeSHA256:sha(newCustodyBytes),
   deltaKeyId:"rb-delta-"+op,deltaKeyEpoch:3,deltaEnvelopeSHA256:sha(newDeltaBytes),deltaLocalWrappedSHA256:H("a"),
     maxChangedBytes:1024,maxCipherBytes:2048,requestIntervalMillis:60000,
   maxPlainBytes:1024,maxSpoolQuotaBytes:2048,maxScratchQuotaBytes:2048},validator:{nodeId:"recipient",
       proofFingerprint:"A".repeat(43),recoveryFingerprint:H("f"),mode:"detached-r2-restore-v1"},
     workspaceRecoveryFingerprint:rkms,sourcePinSHA256:H("6"),schemaSHA256:H("7"),issuedAt:sec,expiresAt:sec+600} as const;
 const witness={proposalSHA256:await rebaselineProposalSHA256(p),intentDigest:Buffer.alloc(32,
     4).toString("base64url"),challengeDigest:H("8"),nonceDigest:H("9")};
 const signed={proposal:p,witness,signature:physicalSignatureText(new Uint8Array(await crypto.subtle.sign({name:
       "ECDSA",hash:"SHA-256"},key.privateKey,new TextEncoder().encode(rebaselineDomain+JSON.stringify({proposal:p,witness})))))};
 let active=true,current=true,clock=sec,verifyCalls=0,onVerify:undefined|(()=>void);
 const verifyCurrent=async(raw:unknown)=>{
   const a=await verifyRebaselineApproval(raw,workspace,key.publicKey,clock);
   if(!current||a.witness.proposalSHA256!==witness.proposalSHA256)throw Error("candidate_changed");
   verifyCalls++;
     onVerify?.();
     return a;
 };
 const base={store,workspaceRecoveryFingerprint:rkms,now:()=>clock*1000,
  authenticate:async(w:string,a:string,intent:string,credential:unknown)=>w===workspace&&a===node&&intent===credential,
  live:async(w:string,n:string)=>w===workspace&&n===node&&active};
 const reg=createKeyEnvelopeRegistry({...base,verifyCurrentRebaselineApproval:verifyCurrent});
 const old={purpose:"snapshot" as const,workspace,dataset,sender:node,receiver:node,keyId:oldKey,keyEpoch:1,
     recoveryFingerprint:localPin,envelopeSHA256:sha(oldBytes)};
 const oldCustody={...old,purpose:"workspace-recovery" as const,receiver:"workspace-recovery",recoveryFingerprint:
     rkms,envelopeSHA256:sha(oldCustodyBytes)};
 const oldDelta={...old,purpose:"delta" as const,dataset:"sqlite-db",keyId:"old-delta",keyEpoch:2,envelopeSHA256:sha(oldDeltaBytes)};
 const proof=(action:string,s:any)=>JSON.stringify({action,workspace:s.workspace,actor_node:s.sender,purpose:
     s.purpose,dataset:s.dataset,sender:s.sender,receiver:s.receiver,keyId:s.keyId,keyEpoch:s.keyEpoch,
     recoveryFingerprint:s.recoveryFingerprint,envelopeSHA256:s.envelopeSHA256});
 const stagedProof=(s:any)=>JSON.stringify({action:"store_rebaseline_key_envelope",workspace:s.workspace,
     actor_node:s.sender,operationId:op,proposalSHA256:witness.proposalSHA256,purpose:s.purpose,dataset:s.dataset,
     sender:s.sender,receiver:s.receiver,keyId:s.keyId,keyEpoch:s.keyEpoch,recoveryFingerprint:s.recoveryFingerprint,
     envelopeSHA256:s.envelopeSHA256});
 const query=({recoveryFingerprint,envelopeSHA256,...q}:any)=>q;
 const local={...old,keyId:p.target.keyId,keyEpoch:3,envelopeSHA256:sha(newBytes)};
 const custody={...oldCustody,keyId:p.target.keyId,keyEpoch:3,envelopeSHA256:sha(newCustodyBytes)};
 const delta={...oldDelta,keyId:p.target.deltaKeyId,keyEpoch:3,envelopeSHA256:sha(newDeltaBytes)};
 // No caller-controlled lineage, unsigned/tampered approval, or legacy fallback.
 await assert.rejects(createKeyEnvelopeRegistry(base).stageRebaseline(signed));
 await assert.rejects(reg.stageRebaseline(signed)); // old source not committed
 reg.setPolicy(old,true,0);
   await reg.publish(old,oldBytes,proof("store_key_envelope",old));
 reg.setPolicy(oldCustody,true,0);
   await reg.publish(oldCustody,oldCustodyBytes,proof("store_key_envelope",oldCustody));
 await assert.rejects(reg.stageRebaseline(signed)); // old physical delta policy also required
 reg.setPolicy(oldDelta,true,0);
   await reg.publish(oldDelta,oldDeltaBytes,proof("store_key_envelope",oldDelta));
 await assert.rejects(reg.stageRebaseline({...signed,signature:(signed.signature[0]==="A"?"B":"A")+signed.signature.slice(1)}));
 await assert.rejects(reg.stageRebaseline({...signed,proposal:{...p,operationId:H("f")}}));
 current=false;
   await assert.rejects(reg.stageRebaseline(signed));
   current=true;
 const stage=await reg.stageRebaseline(signed);
 assert.equal(stage.created,true);
   assert.deepEqual(stage.local,local);
   assert.deepEqual(stage.custody,custody);
   assert.deepEqual(stage.delta,delta);
 assert.equal((await reg.stageRebaseline(signed)).created,false);
 assert.equal(reg.rebaselineStageFence(signed),false);
 // Historical tuple/read remains available while isolated stage exists.
 assert.deepEqual(await reg.resolveCommitted(query(old)),old);
 assert.deepEqual(await reg.read(old,proof("read_key_envelope",old)),oldBytes);
 assert.deepEqual(await reg.readWorkspaceCustody(oldCustody),oldCustodyBytes);
 await assert.rejects(reg.resolveCommitted(query(local)));
 await assert.rejects(reg.publish(local,newBytes,proof("store_key_envelope",local)));
 await assert.rejects(reg.read(local,proof("read_key_envelope",local)));
 await assert.rejects(reg.readWorkspaceCustody(custody));
 assert.equal(await reg.resolveRebaselineCommitted(signed,query(local)),null);
 await assert.rejects(reg.publishRebaseline(signed,custody,newCustodyBytes,stagedProof(custody)));
 await assert.rejects(reg.publishRebaseline(signed,local,newBytes,proof("store_key_envelope",local)));
 await assert.rejects(reg.publishRebaseline(signed,local,new Uint8Array(newBytes.length),stagedProof(local)));
 await assert.rejects(reg.publishRebaseline(signed,{...local,recoveryFingerprint:H("f")},newBytes,stagedProof(local)));
 await assert.rejects(reg.publishRebaseline(signed,{...local,lineage:"caller"},newBytes,stagedProof(local)));
 assert.equal((await reg.publishRebaseline(signed,local,newBytes,stagedProof(local))).created,true);
 assert.equal((await reg.publishRebaseline(signed,local,newBytes,stagedProof(local))).created,false);
 assert.deepEqual(await reg.resolveRebaselineCommitted(signed,query(local)),local);
 assert.equal((await reg.publishRebaseline(signed,custody,newCustodyBytes,stagedProof(custody))).created,true);
 assert.deepEqual(await reg.resolveRebaselineCommitted(signed,query(custody)),custody);
 assert.equal(await reg.rebaselineCommitted(signed,custody),true);
 assert.equal(reg.rebaselineStageFence(signed),false); // delta not yet committed
 await assert.rejects(reg.publish(delta,newDeltaBytes,proof("store_key_envelope",delta)));
 await assert.rejects(reg.resolveCommitted(query(delta)));
 await assert.rejects(reg.publishRebaseline(signed,delta,new Uint8Array(newDeltaBytes.length),stagedProof(delta)));
 assert.equal((await reg.publishRebaseline(signed,delta,newDeltaBytes,stagedProof(delta))).created,true);
 assert.deepEqual(await reg.resolveRebaselineCommitted(signed,query(delta)),delta);
 const beforeFence=verifyCalls;
 assert.equal(reg.rebaselineStageFence(signed),true);
 assert.equal(reg.rebaselineStageFence({...signed,signature:signed.signature.slice(1)}),false);
 assert.equal(verifyCalls,beforeFence); // same-store only, not full remote approval
 assert.deepEqual(await reg.resolveCommitted(query(oldDelta)),oldDelta);
 assert.deepEqual(await reg.resolveCommitted(query(oldCustody)),oldCustody);
 await assert.rejects(reg.resolveCommitted(query(custody)));
 await assert.rejects(reg.resolveRebaselineCommitted(signed,query(old)));
 active=false;
   await assert.rejects(reg.publishRebaseline(signed,local,newBytes,stagedProof(local)));
   await assert.rejects(reg.rebaselineCommitted(signed,custody));
   active=true;
 current=false;
   await assert.rejects(reg.publishRebaseline(signed,local,newBytes,stagedProof(local)));
   await assert.rejects(reg.resolveRebaselineCommitted(signed,query(custody)));
   current=true;
 clock=sec+601;
   await assert.rejects(reg.rebaselineCommitted(signed,local));
   assert.equal(reg.rebaselineStageFence(signed),false);
   clock=sec;
 // Revocation while the final verifier awaits must be seen before commit.
 const beforeRevoke=verifyCalls;
 onVerify=()=>{if(verifyCalls===beforeRevoke+2)active=false;
     };
 await assert.rejects(reg.publishRebaseline(signed,local,newBytes,stagedProof(local)));
 active=true;
   onVerify=undefined;
 // Old policy changed during final independent current check; stage is fenced.
 const start=verifyCalls;
 onVerify=()=>{if(verifyCalls===start+2)reg.setPolicy(oldDelta,false,1);
     };
 await assert.rejects(reg.publishRebaseline(signed,local,newBytes,stagedProof(local)));
 onVerify=undefined;
 await assert.rejects(reg.rebaselineCommitted(signed,local));
 assert.equal(reg.rebaselineStageFence(signed),false);
 await assert.rejects(reg.stageRebaseline(signed));
 db.close();
});
test("workspace-delta: pinned to the source delta policy, readable only by an approved mirror",async()=>{
 const db=new DatabaseSync(":memory:");db.exec("CREATE TABLE state(k TEXT PRIMARY KEY,v TEXT)");
 const store:any={atomic(fn){db.exec("BEGIN IMMEDIATE");try{const r=fn(store);db.exec("COMMIT");return r;}catch(e){db.exec("ROLLBACK");throw e;}},
 get(k){const r=db.prepare("SELECT v FROM state WHERE k=?").get(k);return r?JSON.parse(r.v):undefined;},
 put(k,v){db.prepare("INSERT INTO state VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v").run(k,JSON.stringify(v));}};
 const pin="9".repeat(64),localBytes=crypto.getRandomValues(new Uint8Array(1300)),wsBytes=crypto.getRandomValues(new Uint8Array(1300));
 const delta={purpose:"delta" as const,workspace:"lab",dataset:"db",sender:"src",receiver:"src",keyId:"dk",keyEpoch:1,recoveryFingerprint:"a".repeat(64),envelopeSHA256:sha(localBytes)};
 const ws={...delta,purpose:"workspace-delta" as const,receiver:"workspace-recovery",recoveryFingerprint:pin,envelopeSHA256:sha(wsBytes)};
 const proof=(action:string,s:any,actor:string)=>JSON.stringify({action,workspace:s.workspace,actor_node:actor,purpose:s.purpose,dataset:s.dataset,sender:s.sender,receiver:s.receiver,keyId:s.keyId,keyEpoch:s.keyEpoch,recoveryFingerprint:s.recoveryFingerprint,envelopeSHA256:s.envelopeSHA256});
 let approved=true;
 const reg=createKeyEnvelopeRegistry({store,workspaceRecoveryFingerprint:pin,authenticate:async(_w,_a,intent,credential)=>intent===credential,
  live:async(_w,n)=>["src","mirror","other"].includes(n),sharedKeyMirror:async(_w,n)=>approved&&n==="mirror"});
 assert.throws(()=>reg.setPolicy(ws,true,0)); // no source delta policy yet
 reg.setPolicy(delta,true,0);
 assert.throws(()=>reg.setPolicy(ws,true,0)); // source delta envelope not stored yet
 await reg.publish(delta,localBytes,proof("store_key_envelope",delta,"src"));
 reg.setPolicy(ws,true,0);
 assert.throws(()=>reg.setPolicy({...ws,recoveryFingerprint:"b".repeat(64),envelopeSHA256:sha(new Uint8Array(1))},true,0));
 assert.equal((await reg.publish(ws,wsBytes,proof("store_key_envelope",ws,"src"))).created,true);
 await assert.rejects(reg.read(ws,proof("read_key_envelope",ws,"workspace-recovery")));
 assert.deepEqual(await reg.readMirror(ws,"mirror",proof("read_key_envelope",ws,"mirror")),wsBytes);
 await assert.rejects(reg.readMirror(ws,"other",proof("read_key_envelope",ws,"other")),/key_envelope_mirror_not_approved/);
 await assert.rejects(reg.readMirror(ws,"src",proof("read_key_envelope",ws,"src")),/key_envelope_mirror_scope/);
 await assert.rejects(reg.readMirror(delta,"mirror",proof("read_key_envelope",delta,"mirror")),/key_envelope_mirror_scope/);
 await assert.rejects(reg.readMirror(ws,"gone",proof("read_key_envelope",ws,"gone")),/key_envelope_mirror_not_live/);
 // Adopted at publish: a second epoch needs no setPolicy, a conflicting copy is refused.
 const l2=crypto.getRandomValues(new Uint8Array(1300)),w2=crypto.getRandomValues(new Uint8Array(1300));
 const d2={...delta,keyEpoch:2,envelopeSHA256:sha(l2)},ws2={...ws,keyEpoch:2,envelopeSHA256:sha(w2)};
 await assert.rejects(reg.publish(ws2,w2,proof("store_key_envelope",ws2,"src")),/key_envelope_workspace_delta_source_not_approved/);
 reg.setPolicy(d2,true,1);await reg.publish(d2,l2,proof("store_key_envelope",d2,"src"));
 assert.equal((await reg.publish(ws2,w2,proof("store_key_envelope",ws2,"src"))).created,true);
 const w3=crypto.getRandomValues(new Uint8Array(1300)),ws3={...ws2,envelopeSHA256:sha(w3)};
 await assert.rejects(reg.publish(ws3,w3,proof("store_key_envelope",ws3,"src")),/key_envelope_workspace_delta_conflict/);
 await assert.rejects(reg.publish(ws,wsBytes,proof("store_key_envelope",ws,"src")),/key_envelope_workspace_delta_source_not_approved/);
 assert.deepEqual(await reg.readMirror(ws2,"mirror",proof("read_key_envelope",ws2,"mirror")),w2);
 // Adopted-copy read: zero digest, exact key id/epoch/fingerprint only.
 const adopted={...ws2,envelopeSHA256:"0".repeat(64)};
 assert.deepEqual(await reg.readMirror(adopted,"mirror",proof("read_key_envelope",adopted,"mirror")),w2);
 const oldEpoch={...adopted,keyEpoch:1};
 assert.equal(await reg.readMirror(oldEpoch,"mirror",proof("read_key_envelope",oldEpoch,"mirror")),null);
 approved=false; // revoke stops future reads
 await assert.rejects(reg.readMirror(ws2,"mirror",proof("read_key_envelope",ws2,"mirror")),/key_envelope_mirror_not_approved/);
});
