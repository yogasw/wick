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
 const d:PhysicalAuthorityDeps={store,approveRoot:async(c,p)=>p==="owner-fixture"&&c.rootReceiptSHA256===chain.rootReceiptSHA256,authorize:async(c)=>active&&c.keyId===chain.keyId&&c.graphId===chain.graphId,authenticate:async(actor,intent,p)=>actor==="kilo"&&p===intent,storeAndVerify:async(object,body)=>{const old=objects.get(object);if(old&&sha(old)!==sha(body))throw Error("immutable");if(!old){objects.set(object,body.slice());created++;}if(lose){lose=false;throw Error("lost ack");}if(revokeInside)api.revoke(chain);const v=objects.get(object)!;return {object,cipherBytes:v.length,cipherSHA256:wrong?"c".repeat(64):sha(v),verified:true}},sign:async(body)=>{signed++;return Buffer.from(await crypto.subtle.sign({name:"ECDSA",hash:"SHA-256"},keys.privateKey,new TextEncoder().encode("wick/physical-delta-receipt/v1\0"+body))).toString("base64url")},verifySignature:async(body,sig)=>crypto.subtle.verify({name:"ECDSA",hash:"SHA-256"},keys.publicKey,Buffer.from(sig,"base64url"),new TextEncoder().encode("wick/physical-delta-receipt/v1\0"+body))};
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
