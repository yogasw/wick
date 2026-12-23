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
});
