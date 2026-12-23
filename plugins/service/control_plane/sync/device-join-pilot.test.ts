import {test} from "node:test";
import assert from "node:assert/strict";
import {issueJoinAuthorization,claimJoinAuthorization} from "./device-join-pilot.ts";
import type {JoinAuthorization} from "./device-join-pilot.ts";
import type {Store} from "../worker/src/types.ts";

async function fixture(){
  const map=new Map<string,unknown>();
  const store={
    atomic: work=>work(store),
    get:key=>map.get(key),
    put:(key,value)=>map.set(key,value),
    remove:key=>map.delete(key),
    list:()=>[]
  } as Store;
  const keys=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},false,["sign","verify"]);
  let current=Date.now(), shareable=true, authorized=true;
  const claims:JoinAuthorization={
    purpose:"wick-device-join-v1",workspace:"workspace",dataset:"db",sender:"source",
    manifestDigest:"a".repeat(64),receiptDigest:"b".repeat(64),generation:3,keyEpoch:5,
    ticketDigest:"c".repeat(64),expiresAt:current+300_000
  };
  const recipient={workspace:"workspace",nodeId:"new-device",fingerprint:"d".repeat(42)+"A",recoveryFingerprint:"e".repeat(64)};
  const deps={store,now:()=>current,sourceShareable:async()=>shareable,
    recipientProof:async(c,r)=>authorized&&c.ticketDigest===claims.ticketDigest&&JSON.stringify(r)===JSON.stringify(recipient)};
  return {claims,recipient,deps,keys,share:(value:boolean)=>shareable=value, authorize:(value:boolean)=>authorized=value,advance:()=>current+=300_001};
}

test("signed scope authorizes a single exact enrolled recipient, not arbitrary restore",async()=>{
  const f=await fixture();
  const signed=await issueJoinAuthorization(f.deps,f.claims,f.keys.privateKey);
  const claim=await claimJoinAuthorization(f.deps,signed,f.recipient,f.keys.publicKey);
  assert.deepEqual(claim,{authorization:f.claims,recipient:f.recipient});
  await assert.rejects(claimJoinAuthorization(f.deps,signed,f.recipient,f.keys.publicKey),/not_authorized/);
  assert.equal(Object.hasOwn(claim,"recoveryKey"),false);
});
test("never issue for same-node-only custody or accept revoked source policy",async()=>{
  const f=await fixture();
  f.share(false);
  await assert.rejects(issueJoinAuthorization(f.deps,f.claims,f.keys.privateKey),/not_authorized/);
  f.share(true);
  const signed=await issueJoinAuthorization(f.deps,f.claims,f.keys.privateKey);
  f.share(false);
  await assert.rejects(claimJoinAuthorization(f.deps,signed,f.recipient,f.keys.publicKey),/not_authorized/);
});
test("tamper, wrong enrolled recipient, wrong proof, and expiry fail closed",async()=>{
  const f=await fixture();
  const signed=await issueJoinAuthorization(f.deps,f.claims,f.keys.privateKey);
  for(const claims of [{...signed.claims,generation:4},{...signed.claims,ticketDigest:"f".repeat(64)},{...signed.claims,receiptDigest:"f".repeat(64)}]){
    await assert.rejects(claimJoinAuthorization(f.deps,{...signed,claims},f.recipient,f.keys.publicKey),/not_authorized/);
  }
  for(const r of [{...f.recipient,nodeId:"other"},{...f.recipient,workspace:"other"},{...f.recipient,recoveryFingerprint:"f".repeat(64)},{...f.recipient,nodeId:"source"}]){
    await assert.rejects(claimJoinAuthorization(f.deps,signed,r,f.keys.publicKey),/not_authorized/);
  }
  f.authorize(false);
  await assert.rejects(claimJoinAuthorization(f.deps,signed,f.recipient,f.keys.publicKey),/not_authorized/);
  f.authorize(true);
  f.advance();
  await assert.rejects(claimJoinAuthorization(f.deps,signed,f.recipient,f.keys.publicKey),/not_authorized/);
});

test("concurrent redemption allows one recipient and rejects the rest",async()=>{
  const f=await fixture();
  const signed=await issueJoinAuthorization(f.deps,f.claims,f.keys.privateKey);
  const results=await Promise.allSettled(Array.from({length:8},()=>claimJoinAuthorization(f.deps,signed,f.recipient,f.keys.publicKey)));
  assert.equal(results.filter(r=>r.status==="fulfilled").length,1);
  assert.equal(results.filter(r=>r.status==="rejected").length,7);
});

test("wrong signing key and expired issuance are denied",async()=>{
  const f=await fixture(), wrong=await fixture();
  const signed=await issueJoinAuthorization(f.deps,f.claims,f.keys.privateKey);
  await assert.rejects(claimJoinAuthorization(f.deps,signed,f.recipient,wrong.keys.publicKey),/not_authorized/);
  f.advance();
  await assert.rejects(issueJoinAuthorization(f.deps,f.claims,f.keys.privateKey),/not_authorized/);
});
