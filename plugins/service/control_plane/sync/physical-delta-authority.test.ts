import test from "node:test";
import assert from "node:assert/strict";
import {createHash} from "node:crypto";
import {DatabaseSync} from "node:sqlite";
import {createPhysicalAuthority} from "./physical-delta-authority.ts";
import type {PhysicalAuthorityDeps,PhysicalChain} from "./physical-delta-authority.ts";
const sha=(v:string|Uint8Array)=>createHash("sha256").update(v).digest("hex");
const chain:PhysicalChain={workspace:"lab",sender:"kilo",receiver:"kilo",dataset:"sqlite-db",keyId:"distinct-delta-key",keyEpoch:1,graphId:"a".repeat(64),rootReceiptSHA256:"b".repeat(64),policyEpoch:1};
const raw=(generation:number,previousReceiptSHA256:string,body:Uint8Array,override={})=>JSON.stringify({...chain,generation,previousReceiptSHA256,cipherBytes:body.length,cipherSHA256:sha(body),...override});
const proof=(action:string,m:string)=>JSON.stringify({action,workspace:"lab",actor_node:"kilo",manifestSHA256:sha(m)});
async function fixture(){
 const db=new DatabaseSync(":memory:");db.exec("CREATE TABLE state(k TEXT PRIMARY KEY,v TEXT)");
 const store:any={atomic(fn:any){db.exec("BEGIN IMMEDIATE");try{const r=fn(store);db.exec("COMMIT");return r;}catch(e){db.exec("ROLLBACK");throw e;}},get(k:string){const r=db.prepare("SELECT v FROM state WHERE k=?").get(k) as any;return r?JSON.parse(r.v):undefined;},put(k:string,v:any){db.prepare("INSERT OR REPLACE INTO state VALUES(?,?)").run(k,JSON.stringify(v));},remove(k:string){db.prepare("DELETE FROM state WHERE k=?").run(k);},list(){throw Error("not used")}};
 const keys=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},true,["sign","verify"]);
 const objects=new Map<string,Uint8Array>();let active=true,wrong=false,lose=false,revokeInside=false,created=0,signed=0;
 const d:PhysicalAuthorityDeps={store,approveRoot:async(c,p)=>p==="owner-fixture"&&
     c.rootReceiptSHA256===chain.rootReceiptSHA256,authorize:async(c)=>active&&c.keyId===chain.keyId&&
     c.graphId===chain.graphId,authenticate:async(actor,intent,p)=>actor==="kilo"&&p===intent,storeAndVerify:
     async(object,body)=>{const old=objects.get(object);
       if(old&&sha(old)!==sha(body))throw Error("immutable");
       if(!old){objects.set(object,body.slice());
         created++;
         }if(lose){lose=false;
         throw Error("lost ack");
         }if(revokeInside)api.revoke(chain);
       const v=objects.get(object)!;
       return {object,cipherBytes:v.length,cipherSHA256:wrong?"c".repeat(64):sha(v),verified:true}},readAndVerify:
     async(object)=>{const bytes=objects.get(object);
       if(!bytes)throw Error("missing");
       return bytes.slice();
       },sign:async(body)=>{signed++;
       return Buffer.from(await crypto.subtle.sign({name:"ECDSA",hash:"SHA-256"},keys.privateKey,
       new TextEncoder().encode("wick/physical-delta-receipt/v1\0"+body))).toString("base64url")},verifySignature:
     async(body,sig)=>crypto.subtle.verify({name:"ECDSA",hash:"SHA-256"},keys.publicKey,Buffer.from(sig,"base64url"),
     new TextEncoder().encode("wick/physical-delta-receipt/v1\0"+body))};
 let api=createPhysicalAuthority(d);
 return {db,d,objects,api,restart(){api=createPhysicalAuthority(d);return api;},setActive(v:boolean){active=v},setWrong(v:boolean){wrong=v},lose(){lose=true},revokeInside(){revokeInside=true},counts(){return {created,signed}}};
}
test("signed durable receipt chain; lost storage ACK, restart, replay and next generation",async()=>{
 const f=await fixture(),a=new Uint8Array([1,2,3]),b=new Uint8Array([4,5]);let api=f.api;
 const m=raw(2,chain.rootReceiptSHA256,a);
 await assert.rejects(api.publish(m,a,proof("publish",m)));
 await assert.rejects(api.initialize(chain,"bogus"));await api.initialize(chain,"owner-fixture");await assert.rejects(api.initialize(chain,"owner-fixture"));
 assert.equal(await api.getReceipt(m,proof("receipt",m)),null);
 f.lose();await assert.rejects(api.publish(m,a,proof("publish",m)));assert.equal(f.objects.size,1);
 api=f.restart();const alt=raw(2,chain.rootReceiptSHA256,b);await assert.rejects(api.publish(alt,b,proof("publish",alt)));
 assert.equal(await api.getReceipt(m,proof("receipt",m)),null);
 const r=await api.publish(m,a,proof("publish",m));assert.equal(await f.d.verifySignature(r.body,r.signature),true);
 assert.deepEqual(await api.getReceipt(m,proof("receipt",m)),r);assert.deepEqual(await api.publish(m,a,proof("publish",m)),r);
 assert.deepEqual(f.counts(),{created:1,signed:1});
 const next=raw(3,sha(JSON.stringify(r)),b);const v=await api.publish(next,b,proof("publish",next));assert.equal(await f.d.verifySignature(v.body,v.signature),true);assert.equal(f.objects.size,2);
 await assert.rejects(api.publish(raw(4,chain.rootReceiptSHA256,b),b,proof("publish",raw(4,chain.rootReceiptSHA256,b))));f.db.close();
});
test("reject wrong proof, bytes, graph, previous receipt, evidence, revocation and stale retry",async()=>{
 const f=await fixture(),api=f.api,b=new Uint8Array([1,3]);await api.initialize(chain,"owner-fixture");const m=raw(2,chain.rootReceiptSHA256,b);
 await assert.rejects(api.publish(m,b,"wrong"));await assert.rejects(api.publish(m,new Uint8Array([2,3]),proof("publish",m)));
 for(const bad of [raw(2,"e".repeat(64),b),raw(3,chain.rootReceiptSHA256,b),raw(2,chain.rootReceiptSHA256,b,{graphId:"f".repeat(64)}),raw(2,chain.rootReceiptSHA256,b,{keyId:"snapshot-key"})])await assert.rejects(api.publish(bad,b,proof("publish",bad)));
 assert.equal(f.objects.size,0);f.setWrong(true);await assert.rejects(api.publish(m,b,proof("publish",m)));assert.equal(f.counts().signed,0);
 f.setWrong(false);f.setActive(false);await assert.rejects(api.publish(m,b,proof("publish",m)));f.setActive(true);
 f.revokeInside();await assert.rejects(api.publish(m,b,proof("publish",m)));await assert.rejects(api.getReceipt(m,proof("receipt",m)));assert.equal(f.counts().signed,0);f.db.close();
});

// These helpers model index rows only; switching the active slot below is a
// synthetic fixture, not an authority API or a production root transition.
const legacyIndex=(c:PhysicalChain,g:number)=>"physical:generation:"+JSON.stringify([c.workspace,c.dataset,c.sender,c.receiver,g]);
const currentIndex=(c:PhysicalChain,g:number)=>"physical:generation:v2:"+JSON.stringify([c,g]);
const receiptKey=(id:string)=>"physical:receipt:"+id;
const activeSlot=(c:PhysicalChain)=>"physical:chain:"+JSON.stringify([c.workspace,c.dataset,c.sender,c.receiver]);
const nextProof=(c:PhysicalChain,g:number)=>proof("physical_delta_next",JSON.stringify({chain:c,generation:g}));
const statusProof=(c:PhysicalChain)=>proof("physical_delta_status",JSON.stringify(c));

test("legacy current-chain reads and replay survive without index migration",async()=>{
 const f=await fixture();
 try{
  await f.api.initialize(chain,"owner-fixture");
  const body=new Uint8Array([7,8]),m=raw(2,chain.rootReceiptSHA256,body),id=sha(m);
  const receipt=await f.api.publish(m,body,proof("publish",m));
  assert.equal(f.d.store.get(currentIndex(chain,2)),id);
  // Previous authority builds read the tuple-only index directly. New writes
  // remain compatible before rotation, and a prior build's legacy-only write
  // is still readable by this version without a migration.
  assert.equal(f.d.store.get(legacyIndex(chain,2)),id);
  const legacyResult=f.d.store.get<any>(receiptKey(f.d.store.get<string>(legacyIndex(chain,2))!));
  assert.deepEqual({manifest:JSON.stringify(legacyResult.manifest),receipt:legacyResult.receipt},{manifest:m,receipt});
  f.d.store.remove(currentIndex(chain,2));
  const before=f.db.prepare("SELECT k,v FROM state ORDER BY k").all();
  const api=f.restart();
  assert.deepEqual(await api.status(chain,statusProof(chain)),{generation:2,receiptSHA256:sha(JSON.stringify(receipt))});
  assert.deepEqual(await api.next(chain,2,nextProof(chain,2)),{manifest:m,receipt});
  assert.deepEqual(await api.download(m,proof("physical_delta_read",m)),body);
  assert.deepEqual(await api.getReceipt(m,proof("receipt",m)),receipt);
  assert.deepEqual(await api.publish(m,body,proof("publish",m)),receipt);
  assert.deepEqual(f.db.prepare("SELECT k,v FROM state ORDER BY k").all(),before);
  const newer=raw(3,sha(JSON.stringify(receipt)),body);
  await api.publish(newer,body,proof("publish",newer));
  assert.equal(f.d.store.get(legacyIndex(chain,2)),id);
  assert.equal(f.d.store.get(currentIndex(chain,3)),sha(newer));
  assert.equal(f.d.store.get(legacyIndex(chain,3)),sha(newer));
 }finally{f.db.close();}
});

test("distinct roots have disjoint generation indexes and old immutable receipts survive",async()=>{
 const f=await fixture();
 try{
  await f.api.initialize(chain,"owner-fixture");
  const a=new Uint8Array([1]),oldRaw=raw(2,chain.rootReceiptSHA256,a),oldId=sha(oldRaw);
  await f.api.publish(oldRaw,a,proof("publish",oldRaw));
  const oldResult=f.d.store.get(receiptKey(oldId));
  f.d.store.put(legacyIndex(chain,2),oldId);
  f.d.store.remove(currentIndex(chain,2));
  const nextChain={...chain,rootReceiptSHA256:"f".repeat(64),policyEpoch:2};
  // No root switch is authorized by this increment. Seed a future state in a
  // test transaction to exercise storage-key coexistence only.
  await assert.rejects(f.api.initialize(nextChain,"owner-fixture"));
  f.d.store.put(activeSlot(chain),{chain:nextChain,generation:1,receiptSHA256:nextChain.rootReceiptSHA256,active:true});
  const b=new Uint8Array([2]),newRaw=raw(2,nextChain.rootReceiptSHA256,b,nextChain),newId=sha(newRaw);
  const receipt=await f.api.publish(newRaw,b,proof("publish",newRaw));
  assert.equal(f.d.store.get(legacyIndex(chain,2)),oldId);
  assert.equal(f.d.store.get(currentIndex(nextChain,2)),newId);
  assert.deepEqual(f.d.store.get(receiptKey(oldId)),oldResult);
  assert.deepEqual(await f.api.next(nextChain,2,nextProof(nextChain,2)),{manifest:newRaw,receipt});
  assert.deepEqual(await f.api.download(newRaw,proof("physical_delta_read",newRaw)),b);
  f.d.store.put(currentIndex(nextChain,2),oldId);
  await assert.rejects(f.api.next(nextChain,2,nextProof(nextChain,2)));
  f.d.store.remove(currentIndex(nextChain,2));
  await assert.rejects(f.api.next(nextChain,2,nextProof(nextChain,2)));
  f.d.store.put(currentIndex(nextChain,2),newId);
  await assert.rejects(f.api.next(chain,2,nextProof(chain,2)));
  await assert.rejects(f.api.download(oldRaw,proof("physical_delta_read",oldRaw)));
  f.api.revoke(nextChain);
  await assert.rejects(f.api.next(nextChain,2,nextProof(nextChain,2)));
 }finally{f.db.close();}
});

test("malformed, dangling, wrong-scope and conflicting generation indexes fail closed",async()=>{
 const f=await fixture(),other=await fixture();
 try{
  await f.api.initialize(chain,"owner-fixture");
  await other.api.initialize(chain,"owner-fixture");
  const a=new Uint8Array([3]),b=new Uint8Array([4]),m=raw(2,chain.rootReceiptSHA256,a),id=sha(m);
  const r=await f.api.publish(m,a,proof("publish",m));
  const alternate=raw(2,chain.rootReceiptSHA256,b),altId=sha(alternate);
  await other.api.publish(alternate,b,proof("publish",alternate));
  const altResult=other.d.store.get(receiptKey(altId));
  f.d.store.put(receiptKey(altId),altResult);
  const v2=currentIndex(chain,2),legacy=legacyIndex(chain,2);
  const read=()=>f.api.next(chain,2,nextProof(chain,2));
  f.d.store.put(legacy,id);
  assert.deepEqual(await read(),{manifest:m,receipt:r});
  for(const invalid of [null,7,"not-a-hash","e".repeat(64),altId]){
   f.d.store.put(legacy,invalid);
   await assert.rejects(read());
  }
  f.d.store.remove(legacy);
  f.d.store.put(v2,"e".repeat(64));
  await assert.rejects(read());
  f.d.store.put(v2,id);
  const saved=f.d.store.get<any>(receiptKey(id));
  const wrongTuple={...saved,manifest:{...saved.manifest,receiver:"other"}};
  f.d.store.put(receiptKey(id),wrongTuple);
    await assert.rejects(read());
  const wrongGeneration={...saved,manifest:{...saved.manifest,generation:3}};
  f.d.store.put(receiptKey(id),wrongGeneration);
    await assert.rejects(read());
  f.d.store.put(receiptKey(id),{...saved,receipt:{...saved.receipt,body:"mismatch"}});
  await assert.rejects(read());
  f.d.store.put(receiptKey(id),saved);
  // Reject an existing same-root index even at an inconsistent prior head,
  // before storage/signing can be invoked; never overwrite the immutable row.
  f.d.store.put(activeSlot(chain),{chain,generation:1,receiptSHA256:chain.rootReceiptSHA256,active:true});
  const before=f.counts();
  const fresh=new Uint8Array([5]),freshRaw=raw(2,chain.rootReceiptSHA256,fresh);
  await assert.rejects(f.api.publish(freshRaw,fresh,proof("publish",freshRaw)));
  assert.deepEqual(f.counts(),before);
  assert.equal(f.d.store.get(v2),id);
 }finally{f.db.close();
     other.db.close();}
});


test("a legacy or concurrently committed generation index cannot be overwritten",async()=>{
 const f=await fixture(),other=await fixture();
 try{
  await f.api.initialize(chain,"owner-fixture");
  await other.api.initialize(chain,"owner-fixture");
  const oldBody=new Uint8Array([5]),oldRaw=raw(2,chain.rootReceiptSHA256,oldBody),oldId=sha(oldRaw);
  await other.api.publish(oldRaw,oldBody,proof("publish",oldRaw));
  f.d.store.put(receiptKey(oldId),other.d.store.get(receiptKey(oldId)));
  const body=new Uint8Array([9]),m=raw(2,chain.rootReceiptSHA256,body),id=sha(m);
  f.d.store.put(legacyIndex(chain,2),oldId);
  await assert.rejects(f.api.publish(m,body,proof("publish",m)));
  assert.deepEqual(f.counts(),{created:0,signed:0});
  assert.equal(f.d.store.get(legacyIndex(chain,2)),oldId);
  f.d.store.remove(legacyIndex(chain,2));
  const store=f.d.storeAndVerify;
  f.d.storeAndVerify=async(...args)=>{
   const evidence=await store(...args);
   // Model a conflicting durable index appearing after reserve and before
   // final CAS; the incoming receipt/head must never replace that index.
   f.d.store.put(currentIndex(chain,2),oldId);
   return evidence;
  };
  await assert.rejects(f.api.publish(m,body,proof("publish",m)));
  assert.equal(f.d.store.get(currentIndex(chain,2)),oldId);
  assert.equal(f.d.store.get(receiptKey(id)),undefined);
  const head=f.d.store.get<any>(activeSlot(chain));
  assert.equal(head.generation,1);
    assert.equal(head.receiptSHA256,chain.rootReceiptSHA256);
 }finally{f.db.close();
     other.db.close();}
});
