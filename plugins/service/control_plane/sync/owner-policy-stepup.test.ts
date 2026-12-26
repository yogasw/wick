import {test} from "node:test";
import assert from "node:assert/strict";
import {generateKeyPairSync,sign,createHash} from "node:crypto";
import {DatabaseSync} from "node:sqlite";
import {createOwnerPolicyStepUp,consumeUnlockPolicyApproval} from "./owner-policy-stepup.ts";
import {manualUnlockDigest,unlockPolicyDigest,registrationDigest} from "../kms/approvals.ts";
import {ownerPolicyStepUpHTTP} from "../worker/src/owner-policy-stepup-http.ts";
const origin="https://gate.example.test",team="https://team.cloudflareaccess.com",owner="owner-fixture",workspace="lab";
const encode=(b:Buffer|string)=>Buffer.from(b).toString("base64url");
const chunk={policy:{workspace,sender:"a",receiver:"b",dataset:"db",keyId:"key",keyEpoch:1},enabled:true,expectedEpoch:0};
const envelope={scope:{purpose:"snapshot",workspace,dataset:"db",sender:"a",receiver:"b",keyId:"key",keyEpoch:1,recoveryFingerprint:"a".repeat(64),envelopeSHA256:"b".repeat(64)},enabled:true,expectedRevision:0};
function fixture(){
 const db=new DatabaseSync(":memory:");db.exec("CREATE TABLE records(k TEXT PRIMARY KEY,v TEXT)");
 const store:any={atomic(fn){db.exec("BEGIN IMMEDIATE");try{const value=fn(store);db.exec("COMMIT");return value;}catch(e){db.exec("ROLLBACK");throw e;}},
 get(k){const r=db.prepare("SELECT v FROM records WHERE k=?").get(k);return r?JSON.parse(r.v):undefined;},
 put(k,v){db.prepare("INSERT INTO records VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v").run(k,JSON.stringify(v));},
 remove(k){db.prepare("DELETE FROM records WHERE k=?").run(k)},list(){return []}};
 const access=generateKeyPairSync("rsa",{modulusLength:2048});
 const passkey=generateKeyPairSync("ec",{namedCurve:"prime256v1"});
 const other=generateKeyPairSync("ec",{namedCurve:"prime256v1"});
 const credentialId=encode("owner passkey fixture"),userHandle=encode("owner fixture");
 let clock=1700000000000,mutations=0,failManager=false;
 const publicJwk=passkey.publicKey.export({format:"jwk"});
 const env:any={OWNER_POLICY_STEPUP_ENABLED:"true",OWNER_POLICY_PASSKEY_MODE:"pinned-independent",OWNER_PASSKEY_PIN:JSON.stringify({credentialId,userHandle,publicJwk,signCount:0}),WORKSPACE_ID:workspace,DASHBOARD_ORIGIN:origin,ACCESS_OWNER_SUB:owner,ACCESS_TEAM_URL:team,ACCESS_AUDIENCE:"fixture-aud",
 CHUNK_OWNER_POLICY:{async mutate(p){mutations++;return failManager?null:{epoch:p.expectedEpoch+1}}},
 KEY_ENVELOPE_OWNER_POLICY:{async mutate(p){mutations++;return failManager?null:{revision:p.expectedRevision+1}}}};
 const options={now:()=>clock,fetchKeys:async()=>[{...access.publicKey.export({format:"jwk"}),kid:"fixture"}]};
 let service=createOwnerPolicyStepUp(store,env,options);
 function proof(over={}){
  const header=encode(JSON.stringify({alg:"RS256",kid:"fixture"}));
  const claims=encode(JSON.stringify({iss:team,sub:owner,email:"owner@example.test",type:"app",aud:["fixture-aud"],iat:Math.floor(clock/1000),exp:Math.floor(clock/1000)+900,...over}));
  const token=header+"."+claims;
  return {jwt:token+"."+encode(sign("RSA-SHA256",Buffer.from(token),access.privateKey)),origin};
 }
 function assertion(challenge,count=0,opts:any={}){
  const client=Buffer.from(opts.client??JSON.stringify({type:"webauthn.get",challenge,origin,crossOrigin:false,...opts.clientOverrides}));
  const auth=Buffer.alloc(37);createHash("sha256").update(opts.rpId??"gate.example.test").digest().copy(auth);auth[32]=opts.flags??5;auth.writeUInt32BE(count,33);
  const signed=Buffer.concat([auth,createHash("sha256").update(client).digest()]);
  return {credentialId:opts.credentialId??credentialId,userHandle:opts.userHandle===undefined?userHandle:opts.userHandle,clientDataJSON:encode(client),authenticatorData:encode(auth),
   signature:encode(sign("sha256",signed,opts.wrongKey?other.privateKey:passkey.privateKey))};
 }
 return {env,store,proof,assertion,service:()=>service,restart(){service=createOwnerPolicyStepUp(store,env,options);},advance(ms){clock+=ms},clock:()=>clock,mutations:()=>mutations,fail(){failManager=true},close(){db.close();}};
}
test("fresh Access, exact challenge, actual WebAuthn ES256 signature, durable one-use proof and CAS result",async()=>{
 const f=fixture(),proof=f.proof();
 assert.equal(await f.service().begin("chunk",chunk,{...proof,origin:"https://bad.example.test"}),null);
 assert.equal(await f.service().begin("chunk",chunk,f.proof({sub:"another-owner"})),null);
 assert.equal(await f.service().begin("chunk",chunk,f.proof({iat:Math.floor(f.clock()/1000)-60})),null);
 const challenge=await f.service().begin("chunk",chunk,proof);
 assert.equal(challenge?.userVerification,"required");assert.equal(challenge?.rpId,"gate.example.test");
 const assertion=f.assertion(challenge!.challenge,1);
 assert.equal(await f.service().finish("chunk",{...chunk,enabled:false},proof,assertion),null);
 assert.equal(await f.service().finish("envelope",envelope,proof,assertion),null);
 assert.equal(f.mutations(),0);
 f.restart();
 const results=await Promise.all([f.service().finish("chunk",chunk,proof,assertion),f.service().finish("chunk",chunk,proof,assertion)]);
 assert.deepEqual(results.filter(Boolean),[{epoch:1}]);assert.equal(f.mutations(),1);
 f.restart();assert.equal(await f.service().finish("chunk",chunk,proof,assertion),null);
 const next=await f.service().begin("envelope",envelope,proof);
 assert.equal(await f.service().finish("envelope",envelope,proof,f.assertion(next!.challenge,1)),null);
 assert.deepEqual(await f.service().finish("envelope",envelope,proof,f.assertion(next!.challenge,2)),{revision:1});
 assert.equal(f.mutations(),2);f.close();
});
test("rejects wrong scope, credential, RP, origin, duplicate JSON, missing UV, cross-origin, wrong key and expiry",async()=>{
 const f=fixture(),proof=f.proof(),challenge=(await f.service().begin("chunk",chunk,proof))!.challenge;
 const failures=[
   {wrongKey:true},{credentialId:encode("foreign")},{userHandle:encode("different")},{rpId:"wrong.example.test"},
   {flags:1},{flags:0x45},{flags:0x15},{clientOverrides:{crossOrigin:true}},
   {clientOverrides:{origin:"https://bad.example.test"}},{clientOverrides:{type:"webauthn.create"}},{clientOverrides:{challenge:encode("wrong")}},
   {client:`{"type":"webauthn.get","challenge":"${challenge}","origin":"${origin}","crossOrigin":false,"origin":"${origin}"}`},
   {clientOverrides:{topOrigin:origin}}
 ];
 for(const option of failures)assert.equal(await f.service().finish("chunk",chunk,proof,f.assertion(challenge,0,option)),null,JSON.stringify(option));
 assert.equal(f.mutations(),0);
 f.advance(45000);
 assert.equal(await f.service().finish("chunk",chunk,f.proof(),f.assertion(challenge)),null);
 const newChallenge=(await f.service().begin("chunk",chunk,f.proof()))!.challenge;
 assert.equal(await f.service().finish("chunk",chunk,f.proof(),f.assertion(challenge)),null);
 // Zero counter is allowed for synced passkeys with valid BE/BS flags.
 assert.deepEqual(await f.service().finish("chunk",chunk,f.proof(),f.assertion(newChallenge,0,{flags:0x1d,userHandle:null})),{epoch:1});
 f.close();
});
test("unconfigured pin, untrusted credential replacement, expired freshness and ambiguous manager failure fail closed",async()=>{
 const f=fixture(),proof=f.proof();
 f.env.OWNER_POLICY_STEPUP_ENABLED="false";assert.equal(await f.service().begin("chunk",chunk,proof),null);
 f.env.OWNER_POLICY_STEPUP_ENABLED="true";const pin=f.env.OWNER_PASSKEY_PIN;
 f.env.OWNER_PASSKEY_PIN=JSON.stringify({...JSON.parse(pin),publicJwk:{...JSON.parse(pin).publicJwk,d:"secret"}});assert.equal(await f.service().begin("chunk",chunk,proof),null);
 f.env.OWNER_PASSKEY_PIN=pin;
 const challenge=(await f.service().begin("chunk",chunk,proof))!.challenge;
 f.fail();const assertion=f.assertion(challenge,1);
 assert.equal(await f.service().finish("chunk",chunk,proof,assertion),null);assert.equal(f.mutations(),1);
 assert.equal(await f.service().finish("chunk",chunk,proof,assertion),null);assert.equal(f.mutations(),1);
 const next=(await f.service().begin("chunk",chunk,proof))!.challenge;
 f.advance(60000);assert.equal(await f.service().finish("chunk",chunk,proof,f.assertion(next,2)),null);assert.equal(f.mutations(),1);f.close();
});
test("optional Gate helper declines unrelated paths and fails closed without real fresh owner authorization",async()=>{
 let called=0;
 const env:any={DASHBOARD_ORIGIN:origin,GATE_OWNER_POLICY_STEPUP_ENABLED:"true",OWNER_POLICY_STEPUP:{async begin(){called++;return {};}}};
 assert.equal(await ownerPolicyStepUpHTTP(new Request(origin+"/v1/nodes"),env),null);
 for(const url of [origin+"/v1/owner/policy/challenge?x=1","https://machine.example.test/v1/owner/policy/challenge"])assert.equal((await ownerPolicyStepUpHTTP(new Request(url,{method:"POST"}),env))?.status,404);
 assert.equal((await ownerPolicyStepUpHTTP(new Request(origin+"/v1/owner/policy/challenge",{method:"POST",headers:{origin,"content-type":"application/json"},body:"{}"}),env))?.status,403);
 assert.equal(called,0);
});

test("KMS policy mutation is separately gated and exact owner passkey step-up",async()=>{
 const f=fixture(),proof=f.proof(),p={workspace,node:"paired",scope:"core",recipient:"a".repeat(64),bundle:"b".repeat(64),generation:3,keyId:"c".repeat(64),keyEpoch:2,mode:"auto",expiresAt:f.clock()+5000,expectedRevision:0};
 let called=0;
 f.env.KMS_UNLOCK_POLICY={async mutate(proposal,subject,nonce){called++;assert.equal(subject,owner);assert.deepEqual(proposal,p);
  const pd=await unlockPolicyDigest(proposal,workspace);
  assert.equal(consumeUnlockPolicyApproval(f.store,nonce,pd,"other",f.clock()),false);
  assert.equal(consumeUnlockPolicyApproval(f.store,nonce,"f".repeat(64),owner,f.clock()),false);
  assert.equal(consumeUnlockPolicyApproval(f.store,nonce,pd,owner,f.clock()),true);
  assert.equal(consumeUnlockPolicyApproval(f.store,nonce,pd,owner,f.clock()),false);
  return {revision:1};}};
 assert.equal(await f.service().begin("kms-unlock",p,proof),null);
 f.env.KMS_UNLOCK_POLICY_ENABLED="true";
 assert.equal(await f.service().begin("kms-unlock",{...p,scope:"sync"},proof),null);
 const options=await f.service().begin("kms-unlock",p,proof);assert.ok(options);
 assert.equal(await f.service().finish("kms-unlock",{...p,keyEpoch:3},proof,f.assertion(options.challenge,1)),null);
 assert.equal(await f.service().finish("kms-unlock",p,f.proof({sub:"other"}),f.assertion(options.challenge,1)),null);
 assert.deepEqual(await f.service().finish("kms-unlock",p,proof,f.assertion(options.challenge,1)),{revision:1});
 assert.equal(await f.service().finish("kms-unlock",p,proof,f.assertion(options.challenge,1)),null);
 assert.equal(called,1);f.close();
});

test("Manual KMS release consumes only the exact owner passkey witness", async () => {
  const f = fixture();
  const proof = f.proof();
  const proposal = {
    workspace, node: "paired", id: "request-1", generation: 3, scope: "core",
    bundle: "b".repeat(64), recipient: "a".repeat(64), session: "d".repeat(64),
    keyId: "c".repeat(64), keyEpoch: 2, decision: "approved",
  };
  let calls = 0;
  try {
    f.env.KMS_MANUAL_DECISION = {
      async mutate(exact, subject, nonce) {
        calls++;
        assert.equal(subject, owner);
        assert.deepEqual(exact, proposal);
        const digest = await manualUnlockDigest(exact, workspace);
        assert.equal(consumeUnlockPolicyApproval(f.store, nonce,
          await manualUnlockDigest({...exact, recipient: "e".repeat(64)}, workspace), owner, f.clock()), false);
        assert.equal(consumeUnlockPolicyApproval(f.store, nonce, digest, owner, f.clock()), true);
        assert.equal(consumeUnlockPolicyApproval(f.store, nonce, digest, owner, f.clock()), false);
        return {approved: true};
      },
    };
    assert.equal(await f.service().begin("kms-manual", proposal, proof), null);
    f.env.KMS_UNLOCK_POLICY_ENABLED = "true";
    const options = await f.service().begin("kms-manual", proposal, proof);
    assert.ok(options);
    const assertion = f.assertion(options.challenge, 1);
    assert.equal(await f.service().finish("kms-manual",
      {...proposal, session: "e".repeat(64)}, proof, assertion), null);
    assert.deepEqual(await f.service().finish("kms-manual", proposal, proof, assertion), {approved: true});
    assert.equal(await f.service().finish("kms-manual", proposal, proof, assertion), null);
    assert.equal(calls, 1);
  } finally {
    f.close();
  }
});

test("KMS registration requires a fresh, exact owner passkey approval",async()=>{
  const f=fixture(),proof=f.proof();
  const proposal={workspace,node:"paired",recipient:"a".repeat(64),keyId:"b".repeat(64),
    keyEpoch:1,expectedGeneration:0,bundles:{core:"c".repeat(64)}};
  let calls=0;
  try{
    f.env.KMS_UNLOCK_POLICY_ENABLED="true";
    f.env.KMS_REGISTRATION={async mutate(p,subject,nonce){
      calls++;
      assert.deepEqual(p,proposal);
      assert.equal(subject,owner);
      const pd=await registrationDigest(p,workspace);
      assert.equal(consumeUnlockPolicyApproval(f.store,nonce,pd,owner,f.clock()),true);
      assert.equal(consumeUnlockPolicyApproval(f.store,nonce,pd,owner,f.clock()),false);
      return {generation:1};
    }};
    assert.equal(await f.service().begin("kms-register",proposal,proof),null);
    f.env.KMS_REGISTRATION_ENABLED="true";
    const opt=await f.service().begin("kms-register",proposal,proof);
    assert.ok(opt);
    const assertion=f.assertion(opt.challenge,1);
    assert.equal(await f.service().finish("kms-register",{...proposal,bundles:{core:"d".repeat(64)}},proof,assertion),null);
    assert.deepEqual(await f.service().finish("kms-register",proposal,proof,assertion),{generation:1});
    assert.equal(await f.service().finish("kms-register",proposal,proof,assertion),null);
    assert.equal(calls,1);
  }finally{f.close();}
});

test("pinned passkey initial workspace deposit keeps ordinary envelope freshness and exact one-use digest",async()=>{
  const {consumeWorkspaceRecoveryDepositWitness,workspaceRecoveryDepositDigest}=await import("./workspace-recovery-deposit.ts");
  const f=fixture(),proof=f.proof({iat:Math.floor(f.clock()/1000)-120});
  const p={...envelope,scope:{...envelope.scope,purpose:"workspace-recovery",receiver:"workspace-recovery"}};
  let calls=0;
  f.env.WORKSPACE_RECOVERY_DEPOSIT_ENABLED="true";
  f.env.WORKSPACE_RECOVERY_DEPOSIT_APPROVAL={async mutate(raw:any,subject:string,nonce:string){
    assert.deepEqual(raw,p);
    const pd=await workspaceRecoveryDepositDigest(raw,workspace);
    assert.equal(consumeWorkspaceRecoveryDepositWitness(f.store,nonce,pd,subject,f.clock()),true);
    assert.equal(consumeWorkspaceRecoveryDepositWitness(f.store,nonce,pd,subject,f.clock()),false);
    calls++;return {revision:1};
  }};
  assert.equal(await f.service().begin("envelope",envelope,proof),null);
  const options=await f.service().begin("envelope",p,proof);assert.ok(options);
  const signed=f.assertion(options!.challenge,1);
  assert.equal(await f.service().finish("envelope",{...p,scope:{...p.scope,keyEpoch:2}},proof,signed),null);
  assert.equal(await f.service().finish("envelope",p,f.proof({sub:"other"}),signed),null);
  assert.deepEqual(await f.service().finish("envelope",p,proof,signed),{revision:1});
  assert.equal(await f.service().finish("envelope",p,proof,signed),null);
  assert.equal(calls,1);f.close();
});
