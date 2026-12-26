import test from "node:test";
import assert from "node:assert/strict";
import {encode} from "../worker/src/auth.ts";
import {mutateChunkOwnerPolicy} from "./chunk-owner-policy.ts";
test("fresh independently verified owner proof, exact policy and CAS only",async()=>{
 const now=1765000000000,origin="https://dashboard.example",team="https://tenant.cloudflareaccess.com";
 const algo={name:"RSASSA-PKCS1-v1_5",modulusLength:2048,publicExponent:new Uint8Array([1,0,1]),hash:"SHA-256"};
 const key=await crypto.subtle.generateKey(algo,true,["sign","verify"]);
 const jwk={...await crypto.subtle.exportKey("jwk",key.publicKey),kid:"fixture"};
 const utf8=new TextEncoder();
 const options={now:()=>now,fetchKeys:async()=>[jwk]};
 async function proof(claims={}){
   const token=[{alg:"RS256",kid:"fixture"},{iss:team,sub:"owner",aud:["dashboard"],email:"fixture@example.test",type:"app",exp:now/1000+180,iat:now/1000,...claims}].map(x=>encode(utf8.encode(JSON.stringify(x)))).join(".");
   return {jwt:token+"."+encode(new Uint8Array(await crypto.subtle.sign(algo,key.privateKey,utf8.encode(token)))),origin};
 }
 let epoch=0,calls=0,live=true;
 const env={ACCESS_TEAM_URL:team,ACCESS_OWNER_SUB:"owner",ACCESS_AUDIENCE:"dashboard",DASHBOARD_ORIGIN:origin,WORKSPACE_ID:"lab",CHUNK_OWNER_POLICY_ENABLED:"true",
  CHUNK_POLICY_MANAGER:{async setRule(_p,_enabled,expected){calls++;if(expected!==epoch)throw Error("CAS");return ++epoch;}},
  SYNC_NODE_IDENTITY:{async isProofRegisteredAndNotRevoked(){return live;}}};
 const proposal={policy:{workspace:"lab",sender:"s",receiver:"r",dataset:"db",keyId:"k",keyEpoch:1},enabled:true,expectedEpoch:0};
 const valid=await proof();
 assert.equal(await mutateChunkOwnerPolicy(proposal,{...valid,origin:"https://wrong.example"},env,options),null);
 assert.equal(await mutateChunkOwnerPolicy(proposal,await proof({sub:"not-owner"}),env,options),null);
 assert.equal(await mutateChunkOwnerPolicy(proposal,await proof({iat:now/1000-60}),env,options),null);
 assert.equal(await mutateChunkOwnerPolicy({...proposal,policy:{...proposal.policy,workspace:"other"}},valid,env,options),null);
 assert.equal(await mutateChunkOwnerPolicy(proposal,valid,{...env,CHUNK_OWNER_POLICY_ENABLED:"false"},options),null);
 live=false;assert.equal(await mutateChunkOwnerPolicy(proposal,valid,env,options),null);live=true;
 assert.equal(calls,0);
 assert.deepEqual(await mutateChunkOwnerPolicy(proposal,valid,env,options),{epoch:1});
 assert.equal(await mutateChunkOwnerPolicy(proposal,valid,env,options),null);
 live=false;assert.deepEqual(await mutateChunkOwnerPolicy({...proposal,enabled:false,expectedEpoch:1},valid,env,options),{epoch:2});
});
