import test from "node:test";
import assert from "node:assert/strict";
import {encode} from "../worker/src/auth.ts";
import {mutateKeyEnvelopePolicy} from "./key-envelope-owner-policy.ts";
test("opaque envelope owner policy pins exact digest and fingerprint; fresh owner proof and revision CAS",async()=>{
 const now=1765000000000,origin="https://dashboard.example",team="https://tenant.cloudflareaccess.com";
 const algo={name:"RSASSA-PKCS1-v1_5",modulusLength:2048,publicExponent:new Uint8Array([1,0,1]),hash:"SHA-256"};
 const key=await crypto.subtle.generateKey(algo,true,["sign","verify"]);
 const jwk={...await crypto.subtle.exportKey("jwk",key.publicKey),kid:"fixture"},enc=new TextEncoder();
 const options={now:()=>now,fetchKeys:async()=>[jwk]};
 async function proof(claims={}){
  const tok=[{alg:"RS256",kid:"fixture"},{iss:team,sub:"owner",aud:["dashboard"],email:"fixture@example.test",type:"app",exp:now/1000+180,iat:now/1000,...claims}].map(x=>encode(enc.encode(JSON.stringify(x)))).join(".");
  return {jwt:tok+"."+encode(new Uint8Array(await crypto.subtle.sign(algo,key.privateKey,enc.encode(tok)))),origin};
 }
 let revision=0,calls=0,live=true;
 const scope={purpose:"snapshot",workspace:"lab",dataset:"db",sender:"kilo",receiver:"kilo",keyId:"k",keyEpoch:1,recoveryFingerprint:"a".repeat(64),envelopeSHA256:"b".repeat(64)};
 const env={ACCESS_TEAM_URL:team,ACCESS_OWNER_SUB:"owner",ACCESS_AUDIENCE:"dashboard",DASHBOARD_ORIGIN:origin,WORKSPACE_ID:"lab",KEY_ENVELOPE_OWNER_POLICY_ENABLED:"true",
 KEY_ENVELOPE_POLICY_MANAGER:{async setPolicy(s,_enabled,expectedRevision){calls++;assert.deepEqual(s,scope);if(expectedRevision!==revision)throw Error("CAS");return {revision:++revision};}},
 SYNC_NODE_IDENTITY:{async isProofRegisteredAndNotRevoked(){return live;}}};
 const proposal={scope,enabled:true,expectedRevision:0},valid=await proof();
 assert.equal(await mutateKeyEnvelopePolicy(proposal,{...valid,origin:"https://wrong.example"},env,options),null);
 assert.equal(await mutateKeyEnvelopePolicy(proposal,await proof({sub:"other"}),env,options),null);
 assert.equal(await mutateKeyEnvelopePolicy(proposal,await proof({iat:now/1000-60}),env,options),null);
 assert.equal(await mutateKeyEnvelopePolicy({...proposal,scope:{...scope,recoveryFingerprint:"wrong"}},valid,env,options),null);
 assert.equal(await mutateKeyEnvelopePolicy(proposal,valid,{...env,KEY_ENVELOPE_OWNER_POLICY_ENABLED:"false"},options),null);
 live=false;assert.equal(await mutateKeyEnvelopePolicy(proposal,valid,env,options),null);live=true;assert.equal(calls,0);
 assert.deepEqual(await mutateKeyEnvelopePolicy(proposal,valid,env,options),{revision:1});
 assert.equal(await mutateKeyEnvelopePolicy(proposal,valid,env,options),null);
 live=false;assert.deepEqual(await mutateKeyEnvelopePolicy({...proposal,enabled:false,expectedRevision:1},valid,env,options),{revision:2});
 // Owner approval is exact and the configured workspace custodian is not
 // registered as a node. Only the actual server-pinned public fingerprint.
 const pub=crypto.getRandomValues(new Uint8Array(1216)),fingerprint=Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",pub)),n=>n.toString(16).padStart(2,"0")).join("");
 const custody={...scope,purpose:"workspace-recovery",receiver:"workspace-recovery",recoveryFingerprint:fingerprint,envelopeSHA256:"c".repeat(64)};
 let custodyCalls=0;
 const custodyEnv={...env,WORKSPACE_RECOVERY_DEPOSIT_ENABLED:"true",WORKSPACE_RECOVERY_PUBLIC:encode(pub),WORKSPACE_RECOVERY_FINGERPRINT:fingerprint,
 KEY_ENVELOPE_POLICY_MANAGER:{async setPolicy(s,_enabled,expectedRevision){custodyCalls++;assert.deepEqual(s,custody);return {revision:expectedRevision+1};}},
 SYNC_NODE_IDENTITY:{async isProofRegisteredAndNotRevoked(_w,n){assert.equal(n,"kilo");return true;}}};
 const cp={scope:custody,enabled:true,expectedRevision:0};
 assert.equal(await mutateKeyEnvelopePolicy(cp,valid,env,options),null);
 assert.equal(await mutateKeyEnvelopePolicy({...cp,scope:{...custody,recoveryFingerprint:"d".repeat(64)}},valid,custodyEnv,options),null);
 assert.equal(await mutateKeyEnvelopePolicy(cp,valid,{...custodyEnv,WORKSPACE_RECOVERY_PUBLIC:"invalid"},options),null);
 assert.equal(await mutateKeyEnvelopePolicy(cp,await proof({sub:"other"}),custodyEnv,options),null);
 assert.equal(custodyCalls,0);
 assert.deepEqual(await mutateKeyEnvelopePolicy(cp,valid,custodyEnv,options),{revision:1});
 assert.equal(custodyCalls,1);
});
