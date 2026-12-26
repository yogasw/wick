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
 let active=true;
 const workspacePin="9".repeat(64);
 const reg=createKeyEnvelopeRegistry({store,workspaceRecoveryFingerprint:workspacePin,authenticate:async(w,a,intent,credential)=>w==="lab"&&a==="kilo"&&intent===credential,live:async(_w,n)=>active&&n==="kilo"});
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
 assert.equal(await reg.committed(scope),true);
 assert.deepEqual(await reg.resolveCommitted(query),scope);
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
