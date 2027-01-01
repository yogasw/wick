import {test} from "node:test";
import assert from "node:assert/strict";
import {generateKeyPairSync,randomBytes,sign,verify,createHash} from "node:crypto";
import {createLegacyGatePasskeyPolicy} from "./legacy-gate-passkey-policy.ts";
import {consumeUnlockPolicyApproval} from "./owner-policy-stepup.ts";
import {unlockPolicyDigest} from "../kms/approvals.ts";
import {createLegacyOwnerPolicyStepUp} from "./owner-policy-legacy-stepup.ts";
import {baselineProposalDigest,canonicalBaselineProposal} from "./baseline-policy-contract.ts";
import {digest} from "../worker/src/auth.ts";
const origin="https://gate.example.test",team="https://fixture.cloudflareaccess.com",owner="fixture-owner",email="owner@example.test",workspace="lab";
const enc=(b:Buffer|string)=>Buffer.from(b).toString("base64url");
const proposal={policy:{workspace,sender:"s",receiver:"r",dataset:"db",keyId:"key",keyEpoch:1},enabled:true,expectedEpoch:0};
function fixture(){
 let now=1700000000000,counter=7,mutation=0,record:any=null,requests:any[]=[];
 const access=generateKeyPairSync("rsa",{modulusLength:2048}),passkey=generateKeyPairSync("ec",{namedCurve:"prime256v1"});
 const credentialId=enc("existing legacy credential");
 const common={WORKSPACE_ID:workspace,DASHBOARD_ORIGIN:origin,ACCESS_TEAM_URL:team,ACCESS_AUDIENCE:"app",ACCESS_OWNER_SUB:owner,LEGACY_GATE_OWNER_EMAIL:email};
 const options={now:()=>now,fetchKeys:async()=>[{...access.publicKey.export({format:"jwk"}),kid:"fixture"}]};
 // Source-contract double: the legacy DO retains the only credential and
 // counter, supports auth-options / auth-verify, consumes pending session and
 // verifies the real synthetic passkey signature. No export or registration.
 const legacyStore={idFromName(value){assert.equal(value,email);return "existing-id"},get(value){assert.equal(value,"existing-id");return {async fetch(req:Request){
   const path=new URL(req.url).pathname,input=await req.json();requests.push({path,session:input.session});
   assert.equal(new URL(req.url).origin,"https://internal.invalid");assert.equal(req.method,"POST");assert.equal(input.email,email);assert.match(input.session,/^[0-9a-f]{64}$/);
   if(path==="/auth-options"){
     const challenge=enc(randomBytes(32));record={session:input.session,challenge,expires:now+90000};
     return Response.json({options:{challenge,rpId:"gate.example.test",allowCredentials:[{id:credentialId,type:"public-key",transports:["internal"]}],userVerification:"required",timeout:90000}});
   }
   assert.equal(path,"/auth-verify");
   if(record?.session!==input.session||record.expires<=now)return Response.json({error:"denied"},{status:409});
   const expected=record.challenge;record=null;const {response,id,type}=input.data;
   if(id!==credentialId||input.data.rawId!==id||type!=="public-key")return Response.json({error:"denied"},{status:403});
   const raw=Buffer.from(response.clientDataJSON,"base64url"),client=JSON.parse(raw.toString()),auth=Buffer.from(response.authenticatorData,"base64url");
   const signed=Buffer.concat([auth,createHash("sha256").update(raw).digest()]);
   if(client.challenge!==expected||client.origin!==origin||client.type!=="webauthn.get"||auth[32]!==5||
      auth.readUInt32BE(33)<=counter||!auth.subarray(0,32).equals(createHash("sha256").update("gate.example.test").digest())||
      !verify("sha256",signed,passkey.publicKey,Buffer.from(response.signature,"base64url")))return Response.json({error:"denied"},{status:403});
   counter=auth.readUInt32BE(33);return Response.json({verified:true});
 }}}};
 const legacy=createLegacyGatePasskeyPolicy({...common,LEGACY_GATE_PASSKEY_POLICY_ENABLED:"true",PASSKEY_STORE:legacyStore as any},options);
 const records=new Map();const store:any={get:k=>records.get(k),put(k,v){records.set(k,v)},remove(k){records.delete(k)},list(){return []},atomic(fn){return fn(store)}};
 const env:any={...common,OWNER_POLICY_STEPUP_ENABLED:"true",OWNER_POLICY_PASSKEY_MODE:"legacy-gate",LEGACY_GATE_PASSKEY_POLICY:legacy,CHUNK_OWNER_POLICY:{async mutate(p){mutation++;return {epoch:p.expectedEpoch+1}}}};
 const adapter=createLegacyOwnerPolicyStepUp(store,env,options);
 function proof(over={}){
   const header=enc(JSON.stringify({alg:"RS256",kid:"fixture"})),payload=enc(JSON.stringify({iss:team,sub:owner,email,type:"app",aud:["app"],iat:Math.floor(now/1000),exp:Math.floor(now/1000)+120,...over}));
   const first=header+"."+payload;return {jwt:first+"."+enc(sign("RSA-SHA256",Buffer.from(first),access.privateKey)),origin};
 }
 function assertion(challenge,count){
  const client=Buffer.from(JSON.stringify({type:"webauthn.get",origin,challenge,crossOrigin:false})),auth=Buffer.alloc(37);
  createHash("sha256").update("gate.example.test").digest().copy(auth);auth[32]=5;auth.writeUInt32BE(count,33);
  return {credentialId,userHandle:null,clientDataJSON:enc(client),authenticatorData:enc(auth),signature:enc(sign("sha256",Buffer.concat([auth,createHash("sha256").update(client).digest()]),passkey.privateKey))};
 }
 return {env,legacy,adapter,store,options,proof,assertion,requests,counter:()=>counter,mutation:()=>mutation,advance(ms){now+=ms}};
}
test("legacy Gate reuse preserves existing credential counter and binds exact proposal, nonce, Access JWT and owner email",async()=>{
 const f=fixture(),proof=f.proof();
 assert.equal(await f.adapter.begin("chunk",proposal,f.proof({email:"other@example.test"})),null);
 assert.equal(await f.adapter.begin("chunk",proposal,f.proof({sub:"other"})),null);
 assert.equal(f.requests.length,0);
 const options=await f.adapter.begin("chunk",proposal,proof);
 assert.equal(options?.userVerification,"required");assert.equal(options?.timeout,45000);
 const signed=f.assertion(options!.challenge,8);
 assert.equal(await f.adapter.finish("chunk",{...proposal,enabled:false},proof,signed),null);
 assert.equal(await f.adapter.finish("chunk",proposal,f.proof({jti:"new-token"}),signed),null);
 assert.equal(f.requests.length,1);
 const result=await Promise.all([f.adapter.finish("chunk",proposal,proof,signed),f.adapter.finish("chunk",proposal,proof,signed)]);
 assert.deepEqual(result.filter(Boolean),[{epoch:1}]);assert.equal(f.mutation(),1);assert.equal(f.counter(),8);
 assert.equal(f.requests[0].session,f.requests[1].session);
 assert.equal(await f.adapter.finish("chunk",proposal,proof,signed),null);
 const next=await f.adapter.begin("chunk",proposal,proof);assert.notEqual(f.requests[0].session,f.requests.at(-1).session);
 assert.equal(await f.adapter.finish("chunk",proposal,proof,f.assertion(next!.challenge,8)),null);
 assert.equal(f.counter(),8);assert.equal(f.mutation(),1);
});
test("legacy private service refuses wrong nonce, scope and caller proof; no registration/status or raw counter access",async()=>{
 const f=fixture(),proof=f.proof(),intent=enc(randomBytes(32)),nonce=enc(randomBytes(32));
 const options=await f.legacy.begin(intent,nonce,proof);
 assert.equal(await f.legacy.finish(intent,enc(randomBytes(32)),proof,f.assertion(options!.challenge,8)),false);
 assert.equal(await f.legacy.finish(enc(randomBytes(32)),nonce,proof,f.assertion(options!.challenge,8)),false);
 assert.equal(await f.legacy.finish(intent,nonce,f.proof({email:"wrong@example.test"}),f.assertion(options!.challenge,8)),false);
 assert.equal(await f.legacy.finish(intent,nonce,proof,f.assertion(options!.challenge,8)),true);
 assert.equal(f.counter(),8);assert.ok(f.requests.every(r=>["/auth-options","/auth-verify"].includes(r.path)));
 assert.equal(await f.legacy.finish(intent,nonce,proof,f.assertion(options!.challenge,9)),false);
 f.env.OWNER_PASSKEY_PIN="untrusted pin";assert.equal(await f.adapter.begin("chunk",proposal,proof),null);
});

function setupFixture(f){
 const sec=Math.floor(f.options.now()/1000),node="node",graph="a".repeat(64),recovery="b".repeat(64),hash="d".repeat(64),ownerFP=enc(Buffer.alloc(32,1)),receipt=enc(Buffer.alloc(32,2));
 const trust={format:"wick-control-plane-baseline-trust-v1",workspace,node_id:node,owner_fingerprint:ownerFP,graph_id:graph,receipt_fingerprint:receipt,receipt_public_path:"/state/receipt.der",recovery_fingerprint:recovery,recovery_private_path:"/local/recovery.key",issued_at:sec-1,expires_at:sec+1000,request_interval_millis:4000,custody_mode:"same-node-local",local_loss_accepted:true};
 const policy={format:"wick-control-plane-local-baseline-policy-v1",workspace,node_id:node,revision:"first",issued_at:sec-1,expires_at:sec+900,allow_backup:true,allow_restore:true,capture:{Source:"/source/wick.sqlite",Scratch:"/scratch/backup",SpoolPath:"/spool/backup.bin",Scope:{Workspace:workspace,Sender:node,Receiver:node,SnapshotID:"first",Dataset:"all",KeyID:"key",PlainBytes:0},Generation:1,KeyEpoch:1,GraphID:graph,PolicyEpoch:1,ExpectedSchema:"c".repeat(64),MaxPlainBytes:8<<20,SpoolQuotaBytes:10<<20,ScratchQuotaBytes:16<<20},wrapped_key_ref:"key",recovery_fingerprint:recovery,receipt_fingerprint:receipt,transport_endpoint:"https://device.example.test/v1/chunks",restore_cipher_dir:"/restore/bytes",recovery_target:"/recovery/target",graph_id:graph,remote_policy_epoch:1,envelope_sha256:hash,source_device:1,source_inode:2,custody_mode:"same-node-local",local_loss_accepted:true};
 return {setup:{trust,policy},node,hash,sec};
}
test("one owner passkey records exact setup, restores status after refresh and delivers only exact signed pair",async()=>{
 const f=fixture(),proof=f.proof(),{setup,node,hash,sec}=setupFixture(f),{trust,policy}=setup;
 let envelope=0,chunk=0,signs=0;
 f.env.KEY_ENVELOPE_OWNER_POLICY={async mutate(p:any){envelope++;assert.equal(p.scope.envelopeSHA256,hash);return {revision:1}}};
 f.env.CHUNK_OWNER_POLICY={async mutate(p:any){chunk++;assert.equal(p.policy.sender,node);return {epoch:1}}};
 const signed={trust:JSON.stringify({trust,signature:"AA=="}),policy:JSON.stringify({policy,signature:"AA=="}),owner_public_der:"AA=="};
 f.env.BASELINE_POLICY_SIGNER={async sign(p:any,proof:any,nonce:string){signs++;assert.equal(f.adapter.consumeBaselineApproval(nonce,await baselineProposalDigest(canonicalBaselineProposal(p,workspace,sec)),await digest(proof.jwt)),true);return signed;}};
 assert.deepEqual(await f.adapter.status("setup",setup,proof),{envelopeApproved:false,scopeApproved:false,signed:null,blocked:false,approval:"none"});
 const options=await f.adapter.begin("setup",setup,proof);assert.ok(options);
 const result=await f.adapter.finish("setup",setup,proof,f.assertion(options!.challenge,8));
 assert.deepEqual(result,{envelopeApproved:true,scopeApproved:true,signed,blocked:false,approval:"active"});
 const after=createLegacyOwnerPolicyStepUp(f.store,f.env,f.options);
 assert.deepEqual(await after.status("setup",setup,proof),result);
 assert.equal(await after.begin("setup",setup,proof),null);
 assert.deepEqual(await after.resume("setup",setup,proof),result);
 assert.deepEqual(after.readSignedSetup(workspace,node,hash),{envelopeSHA256:hash,workspace,actor_node:node,...signed});
 assert.equal(after.readSignedSetup(workspace,"wrong",hash),null);assert.equal(after.readSignedSetup(workspace,node,"e".repeat(64)),null);
 assert.equal(await after.status("setup",{...setup,policy:{...policy,envelope_sha256:"e".repeat(64)}},proof),null);
 assert.equal(envelope,1);assert.equal(chunk,1);assert.equal(signs,1);assert.equal(f.counter(),8);
});

test("transient initial policy failure preserves the passkey and expired approval renews only the same unfinished proposal",async()=>{
 const f=fixture(),{setup}=setupFixture(f);
 let envelope=0,chunk=0;
 f.env.KEY_ENVELOPE_OWNER_POLICY={async mutate(){envelope++;return envelope===1?null:{revision:1};}};
 f.env.CHUNK_OWNER_POLICY={async mutate(){chunk++;return null;}};
 // Signer is not eligible before the retained envelope commits.
 f.env.BASELINE_POLICY_SIGNER={async sign(){return null;}};
 const proof=f.proof(),options=await f.adapter.begin("setup",setup,proof);
 assert.ok(options);
 const result=await f.adapter.finish("setup",setup,proof,f.assertion(options!.challenge,8));
 assert.deepEqual(result,{envelopeApproved:false,scopeApproved:false,signed:null,blocked:false,approval:"active"});
 assert.equal(await f.adapter.begin("setup",setup,proof),null);
 assert.deepEqual(await f.adapter.resume("setup",setup,proof),{envelopeApproved:true,scopeApproved:false,signed:null,blocked:false,approval:"active"});
 f.advance(8*60000+1000);
 const renewedProof=f.proof(),restarted=createLegacyOwnerPolicyStepUp(f.store,f.env,f.options);
 const expired={envelopeApproved:true,scopeApproved:false,signed:null,blocked:false,approval:"expired"};
 assert.deepEqual(await restarted.status("setup",setup,renewedProof),expired);
 assert.deepEqual(await restarted.resume("setup",setup,renewedProof),expired);
 assert.equal(await restarted.begin("setup",{...setup,policy:{...setup.policy,envelope_sha256:"e".repeat(64)}},renewedProof),null);
 const next=await restarted.begin("setup",setup,renewedProof);
 assert.ok(next);
 assert.deepEqual(await restarted.finish("setup",setup,renewedProof,f.assertion(next!.challenge,9)),{...expired,approval:"active"});
 assert.equal(envelope,2);
 assert.equal(chunk,2);
 assert.equal(f.counter(),9);
});

for(const relaxed of [false,true])test("mapping passkey approval signs/registers exact pending scope, separate nonce; passkey Join mode="+relaxed,async()=>{
 const {createLogicalMappingRegistry,canonicalMappingProposal,mappingProposalDigest}=await import('./logical-mapping-registry.ts');
 const {signMappingApproval}=await import('./logical-mapping-owner-signer.ts');
 const f=fixture(),proof=f.proof(relaxed?{iat:Math.floor(f.options.now()/1000)-120}:{}),graph='a'.repeat(64),node='node';
 if(relaxed)f.env.JOIN_PASSKEY_REQUIRED='true';
 const keys=()=>generateKeyPairSync('ec',{namedCurve:'prime256v1'});
 const ownerKey=keys(),receipt=keys(),remote=keys(),grant=keys();
 const fp=(k:any)=>createHash('sha256').update(k.publicKey.export({format:'der',type:'spki'})).digest('hex');
 const pin=await crypto.subtle.importKey('jwk',ownerKey.publicKey.export({format:'jwk'}),{name:'ECDSA',namedCurve:'P-256'},false,['verify']);
 const records=new Map(),store:any={get:k=>records.get(k),put(k,v){records.set(k,v)},remove(k){records.delete(k)},list(prefix,limit=65){return [...records].filter(([k])=>k.startsWith(prefix)).slice(0,limit)},atomic(fn){return fn(store)}};
 let live=true;
 const registry=createLogicalMappingRegistry({store,workspace,graph,receiptFingerprint:fp(receipt),remoteFingerprint:fp(remote),ownerPin:pin,ownerFingerprint:fp(ownerKey),requireCandidate:true,live:async(w,n)=>live&&w===workspace&&n===node,now:f.options.now});
 const p=canonicalMappingProposal({approval:{workspace,graph,node,recoveryFingerprint:createHash('sha256').update(Buffer.alloc(1216,7)).digest('hex'),epoch:1,policySHA256:'c'.repeat(64),grantFingerprint:fp(grant),receiptFingerprint:fp(receipt),remoteFingerprint:fp(remote),recordKeys:[{dataset:'connector',id:'stable'}]},grantPublicDER:enc(grant.publicKey.export({format:'der',type:'spki'})),recoveryPublic:enc(Buffer.alloc(1216,7))},workspace);
 const signerEnv={...f.env,LOGICAL_MAPPING_OWNER_SIGNER_ENABLED:'true',LOGICAL_SYNC_GRAPH_ID:graph,LOGICAL_OWNER_POLICY_SIGNING_JWK:JSON.stringify(ownerKey.privateKey.export({format:'jwk'})),LOGICAL_RECEIPT_PUBLIC_JWK:JSON.stringify(receipt.publicKey.export({format:'jwk'})),LOGICAL_REMOTE_APPLY_PUBLIC_JWK:JSON.stringify(remote.publicKey.export({format:'jwk'})),LOGICAL_MAPPING_MANAGER:{register:(a:any)=>registry.register(a)},SYNC_NODE_IDENTITY:{isProofRegisteredAndNotRevoked:async(w,n)=>live&&w===workspace&&n===node},LOGICAL_MAPPING_AUTHORIZATION:{consume:(n:string,pd:string,jd:string)=>f.adapter.consumeMappingApproval(n,pd,jd)}};
 await registry.propose(workspace,node,p);
 assert.equal((await registry.candidates(workspace)).length,1);
 assert.equal(await signMappingApproval(p,proof,enc(randomBytes(32)),signerEnv,f.options),null);
 await assert.rejects(registry.approved(workspace,node,p.approval.policySHA256));
 let usedNonce='';
 f.env.LOGICAL_MAPPING_OWNER_SIGNER={async sign(raw:any,pf:any,nonce:string){usedNonce=nonce;assert.equal(f.adapter.consumeBaselineApproval(nonce,await mappingProposalDigest(p),await digest(pf.jwt)),false);return signMappingApproval(raw,pf,nonce,signerEnv,f.options);}};
 if(relaxed){
  assert.equal(await f.adapter.begin('chunk',proposal,proof),null);
  assert.equal(await f.legacy.begin(enc(randomBytes(32)),enc(randomBytes(32)),proof),null);
  const {ownerPolicyStepUpHTTP}=await import('../worker/src/owner-policy-stepup-http.ts');
  const env={...f.env,GATE_OWNER_POLICY_STEPUP_ENABLED:"true",GATE_JOIN_PASSKEY_REQUIRED:"true",GATE_LOGICAL_MAPPING_SETUP_ENABLED:"true",LOGICAL_MAPPING_CANDIDATES:{candidates:()=>registry.candidates(workspace)},OWNER_POLICY_STEPUP:{begin:()=>({challenge:enc(Buffer.alloc(32,9)),rpId:"gate.example.test",allowCredentials:[{type:"public-key",id:"YQ"}],userVerification:"required",timeout:45000})}};
  const req=(kind:string,body:any,jwt=proof.jwt)=>new Request(origin+"/v1/owner/policy/challenge",{method:"POST",headers:{origin,"content-type":"application/json","cf-access-jwt-assertion":jwt},body:JSON.stringify({kind,proposal:body})});
  assert.equal((await ownerPolicyStepUpHTTP(req("logical-mapping",p),env,f.options))?.status,200);
  assert.equal((await ownerPolicyStepUpHTTP(req("chunk",proposal),env,f.options))?.status,403);
  assert.equal((await ownerPolicyStepUpHTTP(req("logical-mapping",p,f.proof({exp:Math.floor(f.options.now()/1000)-1}).jwt),env,f.options))?.status,403);
  assert.equal((await ownerPolicyStepUpHTTP(req("logical-mapping",{...p,approval:{...p.approval,policySHA256:"d".repeat(64)}}),env,f.options))?.status,403);
 }
 const opts=await f.adapter.begin('logical-mapping',p,proof);assert.ok(opts);
 const assertion=f.assertion(opts.challenge,8);
 assert.equal(await f.adapter.finish('logical-mapping',{...p,approval:{...p.approval,policySHA256:'d'.repeat(64)}},proof,assertion),null);
 const approval=await f.adapter.finish('logical-mapping',p,proof,assertion) as any;
 assert.equal(approval.approval.policySHA256,p.approval.policySHA256);assert.match(approval.signature,/^[A-Za-z0-9_-]{86}$/);
 assert.equal(f.counter(),8);assert.deepEqual(await registry.approved(workspace,node,p.approval.policySHA256),approval);
 assert.equal((await registry.candidates(workspace)).length,0);
 assert.equal(await signMappingApproval(p,proof,usedNonce,signerEnv,f.options),null);
 assert.equal(await f.adapter.finish('logical-mapping',p,proof,assertion),null);
 await assert.rejects(registry.approved(workspace,'wrong',p.approval.policySHA256));
 await assert.rejects(registry.approved(workspace,node,'f'.repeat(64)));
 live=false;await assert.rejects(registry.approved(workspace,node,p.approval.policySHA256));
});

test("Join passkey authorizes an exact invitation once even with valid older Access session",async()=>{
 const f=fixture(),{createJoinPasskeyApproval}=await import('./join-passkey-approval.ts');
 f.env.JOIN_PASSKEY_REQUIRED='true';f.env.JOIN_GRAPH_ID='a'.repeat(64);
 const approval=createJoinPasskeyApproval(f.store,f.env,f.options);
 const proof=f.proof({iat:Math.floor(f.options.now()/1000)-120});
 const i={workspace:'lab',sourceNode:'kilo',dataset:'all',strategy:'logical-merge',graphId:f.env.JOIN_GRAPH_ID,ticketHash:enc(randomBytes(32)),expiresAt:f.options.now()+300000};
 assert.equal(await f.legacy.begin(enc(randomBytes(32)),enc(randomBytes(32)),proof),null);
 const c=await approval.begin(i,'New Wick',proof);assert.ok(c);assert.equal(c.options.userVerification,'required');
 const assertion=f.assertion(c.options.challenge,8),full={...proof,joinPasskey:{label:'New Wick',nonce:c.nonce,assertion}};
 assert.equal(await approval.consumeSigner(i,full),false);
 assert.equal(await approval.consume({...i,ticketHash:enc(randomBytes(32))},full),false);
 assert.equal(await approval.consume({...i,sourceNode:'other'},full),false);
 assert.equal(await approval.consume(i,{...full,joinPasskey:{...full.joinPasskey,label:'Other Wick'}}),false);
 assert.equal(await approval.consume(i,{...full,jwt:f.proof({jti:'different'}).jwt}),false);
 const got=await Promise.all([approval.consume(i,full),approval.consume(i,full)]);
 assert.equal(got.filter(Boolean).length,1);assert.equal(f.counter(),8);
 assert.equal(await approval.consume(i,full),false);
 assert.equal(await approval.consumeSigner({...i,sourceNode:'another'},full),false);
 assert.equal(await approval.consumeSigner(i,full),true);
 assert.equal(await approval.consumeSigner(i,full),false);
 assert.equal(f.requests.filter(r=>r.path==='/auth-verify').length,1);
});
test("Join passkey denies expired challenge, revoked Access identity and flag-off flow",async()=>{
 const f=fixture(),{createJoinPasskeyApproval}=await import('./join-passkey-approval.ts');
 f.env.JOIN_GRAPH_ID='a'.repeat(64);
 const approval=createJoinPasskeyApproval(f.store,f.env,f.options),proof=f.proof({iat:Math.floor(f.options.now()/1000)-120});
 const i={workspace:'lab',sourceNode:'kilo',dataset:'all',strategy:'logical-merge',graphId:f.env.JOIN_GRAPH_ID,ticketHash:enc(randomBytes(32)),expiresAt:f.options.now()+300000};
 assert.equal(await approval.begin(i,'Fresh Wick',proof),null);
 f.env.JOIN_PASSKEY_REQUIRED='true';
 assert.equal(await approval.begin(i,'Fresh Wick',f.proof({email:'intruder@example.test'})),null);
 const c=await approval.begin(i,'Fresh Wick',proof);assert.ok(c);
 f.advance(61000);
 const full={...proof,joinPasskey:{label:'Fresh Wick',nonce:c.nonce,assertion:f.assertion(c.options.challenge,8)}};
 assert.equal(await approval.consume(i,full),false);
 assert.equal(f.counter(),7);
});

test("Join challenge reports bounded failure reasons and never issues a ticket on denial",async()=>{
 const f=fixture(),{createJoinPasskeyApproval}=await import('./join-passkey-approval.ts');
 f.env.JOIN_PASSKEY_REQUIRED='true';f.env.JOIN_GRAPH_ID='a'.repeat(64);
 const a=createJoinPasskeyApproval(f.store,f.env,f.options),p=f.proof();
 const i={workspace:'lab',sourceNode:'kilo',dataset:'all',strategy:'logical-merge',graphId:f.env.JOIN_GRAPH_ID,ticketHash:enc(randomBytes(32)),expiresAt:f.options.now()+301000};
 assert.deepEqual(await a.beginDetailed({...i,graphId:'b'.repeat(64)},'Fresh Wick',p),{error:'join_passkey_intent'});
 assert.deepEqual(await a.beginDetailed(i,'Fresh Wick',f.proof({email:'intruder@example.test'})),{error:'join_passkey_access'});
 for(const code of ['join_passkey_busy','join_passkey_not_enrolled']){
  f.env.LEGACY_GATE_PASSKEY_POLICY={...f.legacy,beginJoin:async()=>({error:code})};
  assert.deepEqual(await a.beginDetailed(i,'Fresh Wick',p),{error:code});
 }
 f.env.LEGACY_GATE_PASSKEY_POLICY={...f.legacy,beginJoin:async()=>({error:'untrusted internal error'})};
 assert.deepEqual(await a.beginDetailed(i,'Fresh Wick',p),{error:'join_passkey_legacy_unavailable'});
 f.env.LEGACY_GATE_PASSKEY_POLICY=f.legacy;
 assert.ok((await a.beginDetailed(i,'Fresh Wick',p))?.options);
});

test("Resume passkey binds old signed decision and exact recipient, not an invitation or generic approval",async()=>{
 const f=fixture(),{createJoinPasskeyApproval}=await import('./join-passkey-approval.ts');
 f.env.JOIN_PASSKEY_REQUIRED='true';f.env.JOIN_GRAPH_ID='a'.repeat(64);
 const a=createJoinPasskeyApproval(f.store,f.env,f.options),p=f.proof({iat:Math.floor(f.options.now()/1000)-120});
 const i={kind:'resume-join',workspace:'lab',sourceNode:'kilo',recipientNode:'light',graphId:f.env.JOIN_GRAPH_ID,ticketHash:enc(randomBytes(32)),decisionSignature:enc(randomBytes(64)),recipientFingerprint:enc(randomBytes(32)),recoveryFingerprint:'b'.repeat(64),receiptDigest:'c'.repeat(64),expiresAt:f.options.now()+300000};
 assert.equal(await a.begin(i,'Fresh Wick',p),null);
 const c=await a.begin(i,'Resume Join',p);assert.ok(c);
 const proof={...p,joinPasskey:{label:'Resume Join',nonce:c.nonce,assertion:f.assertion(c.options.challenge,8)}};
 assert.equal(await a.consume({...i,recipientNode:'different'},proof),false);
 assert.equal(await a.consume({...i,receiptDigest:'d'.repeat(64)},proof),false);
 assert.equal(await a.consumeSigner(i,proof),false);
 assert.equal(await a.consume(i,proof),true);
 assert.equal(await a.consumeSigner({...i,recoveryFingerprint:'d'.repeat(64)},proof),false);
 assert.equal(await a.consumeSigner(i,proof),true);
 assert.equal(await a.consumeSigner(i,proof),false);
});

test('R2 restore passkey authorizes exact existing backup and recipient once, not generic Join',async()=>{
 const f=fixture(),{createJoinPasskeyApproval}=await import('./join-passkey-approval.ts');
 f.env.JOIN_PASSKEY_REQUIRED='true';f.env.JOIN_GRAPH_ID='a'.repeat(64);
 const a=createJoinPasskeyApproval(f.store,f.env,f.options),p=f.proof({iat:Math.floor(f.options.now()/1000)-120});
 const i={kind:'r2-existing-baseline',workspace:'lab',sourceNode:'kilo',recipientNode:'light',graphId:f.env.JOIN_GRAPH_ID,ticketHash:enc(randomBytes(32)),sourceRecoveryFingerprint:'b'.repeat(64),recipientFingerprint:enc(randomBytes(32)),recipientRecoveryFingerprint:'c'.repeat(64),dataset:'all',manifestDigest:'d'.repeat(64),receiptDigest:'e'.repeat(64),generation:1,keyEpoch:1,policyEpoch:1,expiresAt:f.options.now()+4*60*60_000};
 assert.equal(await a.begin(i,'Restore from R2',p),null);
 f.env.JOIN_R2_RESTORE_ENABLED='true';
 assert.equal(await a.begin(i,'Resume Join',p),null);
 const c=await a.begin(i,'Restore from R2',p);assert.ok(c);
 const proof={...p,joinPasskey:{label:'Restore from R2',nonce:c.nonce,assertion:f.assertion(c.options.challenge,8)}};
 assert.equal(await a.consume({...i,recipientNode:'other'},proof),false);
 assert.equal(await a.consume({...i,manifestDigest:'f'.repeat(64)},proof),false);
 assert.equal(await a.consumeSigner(i,proof),false);
 assert.equal(await a.consume(i,proof),true);
 assert.equal(await a.consume(i,proof),false);
 assert.equal(await a.consumeSigner(i,proof),false);
});

test("legacy owner passkey authorizes exact KMS policy once without changing original passkey counter path",async()=>{
 const f=fixture(),proof=f.proof({iat:Math.floor(f.options.now()/1000)-120}),p={workspace,node:"paired",scope:"core",recipient:"a".repeat(64),bundle:"b".repeat(64),generation:3,keyId:"c".repeat(64),keyEpoch:2,mode:"auto",expiresAt:f.options.now()+5000,expectedRevision:0};
 let called=0;
 f.env.KMS_UNLOCK_POLICY={async mutate(proposal,subject,nonce){called++;assert.equal(subject,owner);assert.deepEqual(proposal,p);
  const pd=await unlockPolicyDigest(proposal,workspace);
  assert.equal(consumeUnlockPolicyApproval(f.store,nonce,pd,owner,f.options.now()),true);
  assert.equal(consumeUnlockPolicyApproval(f.store,nonce,pd,owner,f.options.now()),false);
  return {revision:1};}};
 assert.equal(await f.adapter.begin("kms-unlock",p,proof),null);
 f.env.KMS_UNLOCK_POLICY_ENABLED="true";
 const options=await f.adapter.begin("kms-unlock",p,proof);assert.ok(options);
 assert.equal(await f.adapter.finish("kms-unlock",{...p,recipient:"c".repeat(64)},proof,f.assertion(options.challenge,8)),null);
 assert.deepEqual(await f.adapter.finish("kms-unlock",p,proof,f.assertion(options.challenge,8)),{revision:1});
 assert.equal(await f.adapter.finish("kms-unlock",p,proof,f.assertion(options.challenge,9)),null);
 assert.equal(called,1);assert.equal(f.counter(),8);
});

test("initial workspace envelope uses only the exact fresh passkey witness on a valid older Access session",async()=>{
  const {consumeWorkspaceRecoveryDepositWitness,workspaceRecoveryDepositDigest}=await import("./workspace-recovery-deposit.ts");
  const {ownerPolicyStepUpHTTP}=await import("../worker/src/owner-policy-stepup-http.ts");
  const f=fixture(),proof=f.proof({iat:Math.floor(f.options.now()/1000)-120});
  const deposit={scope:{purpose:"workspace-recovery",workspace,dataset:"db",sender:"s",receiver:"workspace-recovery",keyId:"key",keyEpoch:1,recoveryFingerprint:"a".repeat(64),envelopeSHA256:"b".repeat(64)},enabled:true,expectedRevision:0};
  const ordinary={...deposit,scope:{...deposit.scope,purpose:"snapshot",receiver:"s"}};
  let calls=0, status="original-not-mirrored";
  f.env.KEY_ENVELOPE_OWNER_POLICY={async mutate(){throw Error("ordinary policy must not use old Access")}};
  f.env.WORKSPACE_RECOVERY_DEPOSIT_ENABLED="true";
  f.env.WORKSPACE_RECOVERY_DEPOSIT_APPROVAL={async mutate(raw:any,subject:string,nonce:string){
    assert.deepEqual(raw,deposit);
    const pd=await workspaceRecoveryDepositDigest(raw,workspace);
    assert.equal(consumeWorkspaceRecoveryDepositWitness(f.store,nonce,pd,"other",f.options.now()),false);
    assert.equal(consumeWorkspaceRecoveryDepositWitness(f.store,nonce,"wrong",subject,f.options.now()),false);
    assert.equal(consumeWorkspaceRecoveryDepositWitness(f.store,nonce,pd,subject,f.options.now()),true);
    assert.equal(consumeWorkspaceRecoveryDepositWitness(f.store,nonce,pd,subject,f.options.now()),false);
    calls++;status="approved";return {revision:1};
  }};
  const env={...f.env,GATE_OWNER_POLICY_STEPUP_ENABLED:"true",GATE_WORKSPACE_RECOVERY_DEPOSIT_ENABLED:"true",
    GATE_WORKSPACE_RECOVERY_DEPOSIT_PROPOSALS:JSON.stringify([deposit]),
    OWNER_POLICY_STEPUP:{begin:f.adapter.begin,finish:f.adapter.finish,async workspaceRecoveryDepositStatus(raw:any){assert.deepEqual(raw,deposit);return status;}}};
  const req=(path:string,body:any,p=proof)=>new Request(origin+path,{method:body?"POST":"GET",
    headers:{origin,"content-type":"application/json","cf-access-jwt-assertion":p.jwt},...(body?{body:JSON.stringify(body)}:{})});
  const read=await ownerPolicyStepUpHTTP(req("/v1/owner/policy/workspace-recovery?node=s",null),env,f.options);
  assert.deepEqual(await read!.json(),{proposal:deposit,status:"original-not-mirrored"});
  const other=await ownerPolicyStepUpHTTP(req("/v1/owner/policy/workspace-recovery?node=other",null),env,f.options);
  assert.deepEqual(await other!.json(),{proposal:null,status:"not-configured"});
  assert.equal((await ownerPolicyStepUpHTTP(req("/v1/owner/policy/workspace-recovery?node=s",null,f.proof({sub:"wrong"})),env,f.options))!.status,403);
  const submit=(p:any)=>req("/v1/owner/policy/challenge",{kind:"envelope",proposal:p});
  for(const wrong of [ordinary,{...deposit,scope:{...deposit.scope,sender:"other"}},
    {...deposit,scope:{...deposit.scope,keyEpoch:2}},{...deposit,scope:{...deposit.scope,envelopeSHA256:"c".repeat(64)}},
    {...deposit,scope:{...deposit.scope,workspace:"other"}},{...deposit,expectedRevision:1},{...deposit,enabled:false}])
    assert.equal((await ownerPolicyStepUpHTTP(submit(wrong),env,f.options))!.status,403);
  assert.equal((await ownerPolicyStepUpHTTP(submit(deposit),env,f.options))!.status,409);
  status="ready";
  const issued=await ownerPolicyStepUpHTTP(submit(deposit),env,f.options);
  assert.equal(issued!.status,200);
  const options=await issued!.json() as {challenge:string};
  const assertion=f.assertion(options.challenge,8);
  const commit=(p:any)=>req("/v1/owner/policy/commit",{kind:"envelope",proposal:p,assertion});
  assert.equal((await ownerPolicyStepUpHTTP(commit({...deposit,scope:{...deposit.scope,envelopeSHA256:"d".repeat(64)}}),env,f.options))!.status,403);
  assert.deepEqual(await (await ownerPolicyStepUpHTTP(commit(deposit),env,f.options))!.json(),{revision:1});
  assert.equal((await ownerPolicyStepUpHTTP(commit(deposit),env,f.options))!.status,409);
  assert.equal((await ownerPolicyStepUpHTTP(submit(deposit),env,f.options))!.status,409);
  assert.equal(calls,1);
  assert.equal(await f.adapter.begin("envelope",ordinary,proof),null);
  const expired=f.proof({exp:Math.floor(f.options.now()/1000)-1});
  assert.equal(await f.adapter.begin("envelope",deposit,expired),null);
});

async function physicalFixture(f){
 const {canonicalPhysicalOwnerProposal,physicalProposalDigest}=await import('./physical-owner-contract.ts');
 const {setup,node,sec}=setupFixture(f),{trust,policy:source}=setup;
 const signature=Buffer.from([0x30,6,2,1,1,2,1,1]).toString('base64');
 const remote={chain:{workspace,sender:node,receiver:node,dataset:'sqlite-db',keyId:'delta',keyEpoch:1,graphId:source.graph_id,rootReceiptSHA256:'c'.repeat(64),policyEpoch:1},baselineManifestSHA256:'d'.repeat(64),baselineKeyId:'key',baselineKeyEpoch:1,baselinePolicyEpoch:1,recoveryFingerprint:source.recovery_fingerprint,baselineEnvelopeSHA256:source.envelope_sha256,deltaEnvelopeSHA256:'e'.repeat(64),maxCipherBytes:1<<20,issuedAt:sec,expiresAt:sec+3600};
 const p=canonicalPhysicalOwnerProposal({trust,trust_signature:signature,source_signature:signature,policy:{format:'wick-control-plane-physical-provisioning-v1',remote,source,receipt_public_path:trust.receipt_public_path,local_wrapped_sha256:'f'.repeat(64),journal_dir:'/state/physical-chain',max_changed_bytes:4096,request_interval_millis:4000}},workspace,sec);
 return {p,node,sec,physicalProposalDigest};
}

test('physical owner proposal is device-bound, once-approved and resumed from durable result',async()=>{
 const f=fixture(),{p,node,physicalProposalDigest}=await physicalFixture(f),proof=f.proof();
 const pd=await physicalProposalDigest(p);
 const result={workspace,actor_node:node,proposalSHA256:pd,provisioning:'fixture signed package'};
 f.env.PHYSICAL_DELTA_OWNER_ENABLED='true';
 f.env.BASELINE_POLICY_SIGNER={async signPhysical(_p:any,pr:any,nonce:string){
  assert.equal(f.adapter.consumePhysicalApproval(nonce,pd,await digest(pr.jwt)),true);
  assert.equal(f.adapter.consumePhysicalApproval(nonce,pd,await digest(pr.jwt)),false);
  assert.equal(f.adapter.retainPhysicalResult(nonce,result),true);
  return null;
 },async resumePhysical(){assert.deepEqual(f.adapter.readPhysicalPrepared(pd),result);assert.equal(f.adapter.completePhysical(pd,result),true);return result;}};
 assert.equal(await f.adapter.begin('physical',p,proof),null);
 assert.equal(await f.adapter.proposePhysical(workspace,'other',pd,p),null);
 assert.deepEqual(await f.adapter.proposePhysical(workspace,node,pd,p),{status:'awaiting-owner',proposalSHA256:pd});
 const options=await f.adapter.begin('physical',p,proof);assert.ok(options);
 assert.equal(await f.adapter.finish('physical',p,proof,f.assertion(options!.challenge,8)),null);
 assert.equal(f.counter(),8);assert.equal(f.adapter.readSignedPhysical(workspace,node,pd),null);
 assert.equal((await f.adapter.physicalCandidate(node,proof))?.status,'prepared');
 assert.equal(await f.adapter.begin('physical',p,proof),null);
 assert.deepEqual(await f.adapter.resume('physical',p,proof),result);
 assert.deepEqual(f.adapter.readSignedPhysical(workspace,node,pd),result);
 assert.equal(f.adapter.readSignedPhysical(workspace,'other',pd),null);
 assert.equal((await f.adapter.physicalCandidate(node,proof))?.status,'approved');
 f.advance(16*60_000);
 assert.equal((await f.adapter.physicalCandidate(node,f.proof()))?.status,'approved');
 f.advance(45*60_000);
 const now=Math.floor(f.options.now()/1000),replacement=structuredClone(p);
 replacement.policy.remote.issuedAt=now;
 replacement.policy.remote.expiresAt=now+3600;
 assert.equal(await f.adapter.proposePhysical(workspace,node,await physicalProposalDigest(replacement),replacement),null);
 assert.equal(f.counter(),8);
});

test('expired unfinished physical proposal renews only the same scope with fresh owner approval',async()=>{
 const f=fixture(),{p,node,physicalProposalDigest}=await physicalFixture(f),proof=f.proof();
 const pd=await physicalProposalDigest(p);
 let approvals=0,oldNonce='';
 f.env.PHYSICAL_DELTA_OWNER_ENABLED='true';
 f.env.BASELINE_POLICY_SIGNER={async signPhysical(q:any,pr:any,nonce:string){
  approvals++;
  if(approvals===1)oldNonce=nonce;
  const current=await physicalProposalDigest(q);
  assert.equal(f.adapter.consumePhysicalApproval(nonce,current,await digest(pr.jwt)),true);
  return null;
 },async resumePhysical(){return null;}};
 assert.ok(await f.adapter.proposePhysical(workspace,node,pd,p));
 const original=await f.adapter.begin('physical',p,proof);
 assert.ok(original);
 await f.adapter.finish('physical',p,proof,f.assertion(original!.challenge,8));
 assert.equal(approvals,1);

 f.advance(3600_000);
 const renewed=structuredClone(p),now=Math.floor(f.options.now()/1000),fresh=f.proof();
 renewed.policy.remote.issuedAt=now;
 renewed.policy.remote.expiresAt=now+3600;
 const next=await physicalProposalDigest(renewed);
 const changed=structuredClone(renewed);
 changed.policy.remote.baselineManifestSHA256='9'.repeat(64);
 assert.equal(await f.adapter.proposePhysical(workspace,node,await physicalProposalDigest(changed),changed),null);
 assert.equal(await f.adapter.proposePhysical(workspace,'other',next,renewed),null);
 assert.deepEqual(await f.adapter.proposePhysical(workspace,node,next,renewed),{status:'awaiting-owner',proposalSHA256:next});
 assert.equal((await f.adapter.physicalCandidate(node,fresh))?.status,'awaiting-owner');
 assert.equal(await f.adapter.begin('physical',renewed,proof),null);
 assert.equal(f.adapter.consumePhysicalApproval(oldNonce,next,await digest(fresh.jwt)),false);
 assert.equal(f.adapter.readSignedPhysical(workspace,node,next),null);
 assert.equal(approvals,1);

 const options=await f.adapter.begin('physical',renewed,fresh);
 assert.ok(options);
 await f.adapter.finish('physical',renewed,fresh,f.assertion(options!.challenge,9));
 assert.equal(await f.adapter.finish('physical',renewed,fresh,f.assertion(original!.challenge,10)),null);
 assert.equal(approvals,2);
 assert.equal(f.counter(),9);
});

test('exact per-device owner GET route reaches all three handlers without broad query access',async()=>{
  const {ownerPolicyStepUpHTTP,ownerPolicyRoute}=await import('../worker/src/owner-policy-stepup-http.ts');
  const f=fixture(),proof=f.proof(),calls:string[]=[];
  const deposit={scope:{purpose:'workspace-recovery',workspace,dataset:'db',sender:'node',receiver:'workspace-recovery',keyId:'key',keyEpoch:1,recoveryFingerprint:'a'.repeat(64),envelopeSHA256:'b'.repeat(64)},enabled:true,expectedRevision:0};
  const env={...f.env,GATE_OWNER_POLICY_STEPUP_ENABLED:'true',GATE_KMS_REGISTRATION_ENABLED:'true',GATE_WORKSPACE_RECOVERY_DEPOSIT_ENABLED:'true',GATE_WORKSPACE_RECOVERY_DEPOSIT_PROPOSALS:JSON.stringify([deposit]),GATE_PHYSICAL_DELTA_OWNER_ENABLED:'true',
    OWNER_POLICY_STEPUP:{begin:f.adapter.begin,finish:f.adapter.finish,
      async registrationCandidate(node:unknown){calls.push('registration:'+node);return {candidate:null,registration:null};},
      async workspaceRecoveryDepositStatus(){calls.push('recovery');return 'ready';},
      async physicalCandidate(node:unknown){calls.push('physical:'+node);return {proposal:null,status:'not-configured'};}
    }};
  const route=(path:string,p=proof,method='GET',site=origin)=>new Request(site+path,{method,headers:{'cf-access-jwt-assertion':p.jwt}});
  // Exact production wrapper predicate and authenticated handler in series.
  async function outer(request:Request){return ownerPolicyRoute(request,env.DASHBOARD_ORIGIN)?await ownerPolicyStepUpHTTP(request,env,f.options):new Response(null,{status:404});}
  for(const suffix of ['kms-registration','workspace-recovery','physical']){
    const path='/v1/owner/policy/'+suffix;
    const valid=await outer(route(path+'?node=node'));
    assert.equal(valid?.status,200,suffix);
    assert.equal(valid?.headers.get('cache-control'),'private, no-store');
    assert.equal((await outer(route(path+'?node=node',f.proof({sub:'wrong'}))))?.status,403);
    for(const tail of ['', '?', '?node=', '?node=%6eode', '?node=node&node=other','?node=node&other=x','?node=node%2Fother','?node='+('x'.repeat(65)),'?node=node#fragment']){
      const req=route(path+tail);assert.equal(ownerPolicyRoute(req,origin),false,req.url);
      assert.equal((await ownerPolicyStepUpHTTP(req,env,f.options))?.status,404,req.url);
    }
    assert.equal((await outer(route(path+'?node=node',proof,'POST')))?.status,404);
    assert.equal((await outer(route(path+'?node=node',proof,'GET','https://device.example.test')))?.status,404);
  }
  assert.deepEqual(calls,['registration:node','recovery','physical:node']);
  assert.equal(ownerPolicyRoute(route('/v1/owner/policy/setup'),origin),true);
  assert.equal(ownerPolicyRoute(route('/v1/owner/policy/mappings?node=node'),origin),false);
  assert.equal(ownerPolicyRoute(route('/v1/owner/policy/challenge',proof,'POST'),origin),true);
  assert.equal(ownerPolicyRoute(route('/v1/owner/policy/challenge?node=node',proof,'POST'),origin),false);
  assert.equal(ownerPolicyRoute(route('/v1/nodes'),origin),false);
});

async function rebaselineFixture(f:ReturnType<typeof fixture>,targetSchema?:string){
 const {
  createRebaselineOwnerStepUp, rebaselineAudience, rebaselineProposalSHA256,
  rebaselineSourcePinSHA256, signRebaselineApproval,verifyRebaselineApproval,
 }=await import("./rebaseline-approval.ts");
 const key=generateKeyPairSync("ec",{namedCurve:"prime256v1"});
 const j=key.privateKey.export({format:"jwk"}),priv={kty:j.kty,crv:j.crv,x:j.x,y:j.y,d:j.d};
 const pub=await crypto.subtle.importKey("jwk",{crv:j.crv,kty:j.kty,x:j.x,y:j.y},
   {name:"ECDSA",namedCurve:"P-256"},false,["verify"]);
 const node="node",graph="a".repeat(64),schema="b".repeat(64),rkms="c".repeat(64),local="d".repeat(64);
 const op="e".repeat(64),rootReceipt="f".repeat(64),sec=Math.floor(f.options.now()/1000);
 const pin={node_id:node,graph_id:graph,expected_schema:schema,recovery_fingerprint:local,
   max_plain_bytes:256<<20,max_spool_quota_bytes:288<<20,max_scratch_quota_bytes:320<<20,
   source:"/source/wick.sqlite",source_device:1,source_inode:2};
 const p={
  version:1,signerAudience:rebaselineAudience,operationId:op,workspace,sourceNode:node,
  dataset:"all",sender:node,receiver:node,graphId:graph,
  prior:{
   baselineManifestSHA256:"0".repeat(64),baselineRootReceiptSHA256:rootReceipt,
   baselineCurrentReceiptSHA256:"1".repeat(64),baselinePolicySHA256:"2".repeat(64),
   baselineKeyId:"old-snapshot",baselineKeyEpoch:3,baselinePolicyEpoch:4,
   physicalPolicySHA256:"3".repeat(64),
   physicalChain:{workspace,sender:node,receiver:node,dataset:"sqlite-db",keyId:"old-delta",
     keyEpoch:4,graphId:graph,rootReceiptSHA256:rootReceipt,policyEpoch:5},
   headGeneration:3,headReceiptSHA256:"4".repeat(64),
  },
  target:{snapshotId:"rb-"+op,keyId:"rb-data-"+op,keyEpoch:5,policyEpoch:6,generation:1,
   envelopeSHA256:"5".repeat(64),sourceRecoveryFingerprint:local,workspaceEnvelopeSHA256:"6".repeat(64),
   deltaKeyId:"rb-delta-"+op,deltaKeyEpoch:5,deltaEnvelopeSHA256:"9".repeat(64),deltaLocalWrappedSHA256:
     "a".repeat(64),maxChangedBytes:4<<20,maxCipherBytes:8<<20,requestIntervalMillis:4000,
   maxPlainBytes:256<<20,maxSpoolQuotaBytes:288<<20,maxScratchQuotaBytes:320<<20},
  validator:{nodeId:"validator",proofFingerprint:enc(Buffer.alloc(32,8)),recoveryFingerprint:"0".repeat(64),mode:"detached-r2-restore-v1"},
  workspaceRecoveryFingerprint:rkms,sourcePinSHA256:await rebaselineSourcePinSHA256(pin),
  schemaSHA256:targetSchema??schema,issuedAt:sec-1,expiresAt:sec+600,
 } as const;
 const proposalSHA256=await rebaselineProposalSHA256(p as any);
 const env={...f.env,REBASELINE_OWNER_APPROVAL_ENABLED:"true",
   REBASELINE_TARGET_SCHEMA_SHA256:targetSchema,SYNC_AUTHORITY_STATUS_MODE:"production",
   SYNC_AUTHORITY_GRAPH_ID:graph,BASELINE_POLICY_SIGNER_ENABLED:"true",
   BASELINE_POLICY_SIGNING_PRIVATE_JWK:JSON.stringify(priv),BASELINE_POLICY_DEVICE_PIN:JSON.stringify(pin),
   BASELINE_POLICY_OWNER_FINGERPRINT:await digest(JSON.stringify({crv:j.crv,kty:j.kty,x:j.x,y:j.y})),
   BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT:enc(Buffer.alloc(32,7))};
 const evidence={
  prior:structuredClone(p.prior),active:true,candidateProposalSHA256:proposalSHA256,
  validator:{nodeId:"validator",proofFingerprint:enc(Buffer.alloc(32,8)),recoveryFingerprint:"0".repeat(64),mode:"detached-r2-restore-v1"},
  workspaceRecoveryFingerprint:rkms,sourcePinSHA256:p.sourcePinSHA256,schemaSHA256:p.schemaSHA256,
  maxPlainBytes:256<<20,maxSpoolQuotaBytes:288<<20,maxScratchQuotaBytes:320<<20,maxChangedBytes:4<<20,
    maxCipherBytes:8<<20,requestIntervalMillis:4000,
 };
 const current=async(w:string,n:string,g:string)=>w===workspace&&n===node&&g===graph?structuredClone(evidence) as any:null;
 let last:{p:any;
     proof:any;
     nonce:string;
     witness:any}|undefined;
 let staleAfterConsume=false;
 const consume=async(...args:Parameters<typeof stepup.consume>)=>{
  const allowed=await stepup.consume(...args);
  if(allowed&&staleAfterConsume)evidence.prior.headReceiptSHA256="7".repeat(64);
  return allowed;
 };
 const stepup=createRebaselineOwnerStepUp(f.store,env,f.legacy,current,
  async(p,proof,nonce,witness)=>{
   last={p,proof,nonce,witness};
   return signRebaselineApproval(p,proof,nonce,witness,env,current,consume,f.options);
  },(raw,workspace,now)=>verifyRebaselineApproval(raw,workspace,pub,now),f.options);
 return {p,pub,env,evidence,stepup,current,consume,last:()=>last,staleAfterConsume(){staleAfterConsume=true}};
}

test("private rebaseline approval reuses existing exact owner passkey, signs once and exposes no route",async()=>{
 const {verifyRebaselineApproval,rebaselineDomain,signRebaselineApproval,canonicalRebaselineProposal}=
  await import("./rebaseline-approval.ts");
 const f=fixture(),r=await rebaselineFixture(f),proof=f.proof();
 assert.notEqual(r.p.prior.baselineRootReceiptSHA256,r.p.prior.baselineCurrentReceiptSHA256);
 assert.equal(r.p.workspaceRecoveryFingerprint===r.p.target.sourceRecoveryFingerprint,false);
 // The original public handler remains closed to this increment.
 const {ownerPolicyStepUpHTTP}=await import("../worker/src/owner-policy-stepup-http.ts");
 const req=new Request(origin+"/v1/owner/policy/challenge",{method:"POST",headers:{
  origin,"content-type":"application/json","cf-access-jwt-assertion":proof.jwt},
  body:JSON.stringify({kind:"rebaseline",proposal:r.p})});
 const gateEnv={...f.env,GATE_OWNER_POLICY_STEPUP_ENABLED:"true",OWNER_POLICY_STEPUP:{begin:()=>{throw Error("must not reach");
         }}};
 assert.equal((await ownerPolicyStepUpHTTP(req,gateEnv,f.options))?.status,400);
 r.env.REBASELINE_OWNER_APPROVAL_ENABLED="false";
 assert.equal(await r.stepup.begin(r.p,proof),null);
 r.env.REBASELINE_OWNER_APPROVAL_ENABLED="true";
 assert.equal(await r.stepup.begin(r.p,f.proof({sub:"other"})),null);
 assert.throws(()=>canonicalRebaselineProposal({...r.p,target:{...r.p.target,keyId:"caller"}},workspace,Math.floor(f.options.now()/1000)));
 const opts=await r.stepup.begin(r.p,proof);
   assert.ok(opts);
 const assertion=f.assertion(opts.challenge,8);
 assert.equal(await r.stepup.finish({...r.p,prior:{...r.p.prior,baselineCurrentReceiptSHA256:"8".repeat(64)}},proof,assertion),null);
 assert.equal(await r.stepup.finish(r.p,f.proof({jti:"different-token"}),assertion),null);
 const result=await r.stepup.finish(r.p,proof,assertion);
   assert.ok(result);
 assert.equal(f.counter(),8);
 assert.deepEqual((await verifyRebaselineApproval(result,workspace,r.pub,Math.floor(f.options.now()/1000))).proposal,r.p);
 assert.equal(result.witness.challengeDigest,createHash("sha256").update(opts.challenge).digest("hex"));
 assert.equal(result.witness.nonceDigest,createHash("sha256").update(r.last()!.nonce).digest("hex"));
 assert.equal(await signRebaselineApproval(r.p,proof,r.last()!.nonce,r.last()!.witness,r.env,r.current,r.consume,f.options),null);
 assert.equal(await r.stepup.finish(r.p,proof,assertion),null);
 assert.equal(await r.stepup.begin(r.p,proof),null);
 // Response loss uses the exact retained approval; no new passkey counter
 // or signer invocation is required, even on a refreshed owner JWT.
 assert.deepEqual(await r.stepup.status(r.p,f.proof({jti:"refresh"})),{status:"signed",approval:result});
 assert.equal(f.counter(),8);
 const row=f.store.get("owner-policy:rebaseline-operation:"+r.p.operationId);
 assert.equal(row.phase,"signed");
   assert.equal(row.nonce,undefined);
   assert.equal(row.credentialId,undefined);
 assert.deepEqual(row.signed,result);
 await assert.rejects(verifyRebaselineApproval({...result,proposal:{...r.p,target:{...r.p.target,generation:2}}},
   workspace,r.pub,Math.floor(f.options.now()/1000)));
 await assert.rejects(verifyRebaselineApproval(result,workspace,r.pub,r.p.expiresAt));
 assert.ok(rebaselineDomain.startsWith("wick/control-plane-rebaseline"));
});

test("rebaseline prior receipt renewal, head advance, lost candidate, RKMS and bound changes deny without replacing old approval",async()=>{
 for(const changed of ["receipt","head","candidate","rkms","source","quota","revoked"] as const){
  const f=fixture(),r=await rebaselineFixture(f),proof=f.proof(),opts=await r.stepup.begin(r.p,proof);
  assert.ok(opts);
  if(changed==="receipt")r.evidence.prior.baselineCurrentReceiptSHA256="8".repeat(64);
  if(changed==="head")r.evidence.prior.headGeneration++;
  if(changed==="candidate")r.evidence.candidateProposalSHA256="8".repeat(64);
  if(changed==="rkms")r.evidence.workspaceRecoveryFingerprint="8".repeat(64);
  if(changed==="source")r.evidence.sourcePinSHA256="8".repeat(64);
  if(changed==="quota")r.evidence.maxScratchQuotaBytes--;
  if(changed==="revoked")r.evidence.active=false;
  assert.equal(await r.stepup.finish(r.p,proof,f.assertion(opts.challenge,8)),null,changed);
  assert.equal(f.counter(),7,changed);
  assert.equal(r.last(),undefined,changed);
 }
});

test("rebaseline one-use signer consumes approval and fails closed if old head advances while signing",async()=>{
 const {signRebaselineApproval}=await import("./rebaseline-approval.ts");
 const f=fixture(),r=await rebaselineFixture(f),proof=f.proof(),opts=await r.stepup.begin(r.p,proof);
 assert.ok(opts);
   r.staleAfterConsume();
 assert.equal(await r.stepup.finish(r.p,proof,f.assertion(opts.challenge,8)),null);
 assert.equal(f.counter(),8);
 const last=r.last();
   assert.ok(last);
 // Even if the independent authority returns the old evidence again, the
 // exact one-use witness cannot be consumed twice or sign a replacement.
 r.evidence.prior.headReceiptSHA256=r.p.prior.headReceiptSHA256;
 assert.deepEqual(await r.stepup.status(r.p,proof),{status:"consumed-outcome-unknown"});
 assert.equal(await signRebaselineApproval(r.p,proof,last.nonce,last.witness,r.env,r.current,r.consume,f.options),null);
 assert.equal(await r.stepup.begin(r.p,proof),null);
});

test("one exact rebaseline reference crosses existing owner policy route, no raw signed approval exposed",async()=>{
 const {createRebaselineOwnerBoundary}=await import("./rebaseline-owner-boundary.ts");
 const {parseRebaselineOverview}=await import("./rebaseline-owner-view.ts");
 const {rebaselineProposalSHA256}=await import("./rebaseline-approval.ts");
 const {ownerPolicyStepUpHTTP}=await import("../worker/src/owner-policy-stepup-http.ts");
 const f=fixture(),r=await rebaselineFixture(f),proof=f.proof();
 let ready=true;
 const boundary=createRebaselineOwnerBoundary({env:r.env,graph:r.p.graphId,sourceNode:r.p.sourceNode,ready:
     async()=>ready,review:async()=>r.p,stepup:r.stepup,now:f.options.now,fetchKeys:f.options.fetchKeys});
 const ref={operationId:r.p.operationId,sourceNode:r.p.sourceNode,proposalSHA256:await rebaselineProposalSHA256(r.p)};
 const wakeRequests:Request[]=[];
 const env={...f.env,GATE_OWNER_POLICY_STEPUP_ENABLED:"true",GATE_REBASELINE_OWNER_SETUP_ENABLED:"true",
     GATE_DEVICE_WAKE_ENABLED:'true',GATE_MACHINE_INGRESS_ENABLED:'true',NODE_REQUEST_AUTH:'proof-v1',
     REGISTRY:{idFromName:()=>'',get:()=>({fetch:async(req:Request)=>{wakeRequests.push(req);return Response.json({recorded:true})}})},
     OWNER_POLICY_STEPUP:{begin:()=>{throw Error("legacy must not reach");
         },finish:()=>{throw Error("legacy must not reach");
         },rebaselineBegin:boundary.begin,rebaselineFinish:boundary.finish,rebaselineStatus:boundary.status,rebaselineOverview:boundary.overview}};
 const call=async(kind:string,p:unknown=ref,assertion?:unknown)=>
   ownerPolicyStepUpHTTP(new Request(origin+"/v1/owner/policy/"+kind,{method:"POST",headers:{origin,"content-type":
       "application/json","cf-access-jwt-assertion":proof.jwt},body:JSON.stringify({kind:"rebaseline",proposal:p,
       ...(assertion?{assertion}:{})})}),env as any,f.options);
 const before=parseRebaselineOverview(await boundary.overview(proof),workspace,r.p.graphId,
   Math.floor(f.options.now()/1000));
   assert.equal(before.rows.length,2);
   assert.equal(before.rows[0].status,"awaiting-owner");
 ready=false;
   assert.deepEqual(await boundary.overview(proof),{version:1,workspaceId:workspace,graphId:r.p.graphId,
     ready:false,rows:[],blockedStage:"readiness-graph"});
   assert.equal(await boundary.begin(ref,proof),null);
   ready=true;
 assert.equal((await call("challenge",r.p))?.status,400);
   assert.equal((await call("challenge",{...ref,proposalSHA256:"f".repeat(64)}))?.status,403);
 env.GATE_REBASELINE_OWNER_SETUP_ENABLED="false";
   assert.equal((await call("challenge"))?.status,404);
   env.GATE_REBASELINE_OWNER_SETUP_ENABLED="true";
 const challenge=await call("challenge");
   assert.equal(challenge?.status,200);
   const options=await challenge!.json() as any;
   assert.equal(wakeRequests.length,0,'challenge and failed proofs never enqueue a wake');
 const assertion=f.assertion(options.challenge,8),commit=await call("commit",ref,assertion);
 assert.equal(commit?.status,200);
   assert.deepEqual(await commit!.json(),{status:"approved",operationId:ref.operationId,proposalSHA256:
     ref.proposalSHA256});
   assert.equal(f.counter(),8);
   assert.equal(wakeRequests.length,1);
   assert.deepEqual(await wakeRequests[0].json(),{workspace,node:ref.sourceNode,kind:'rebaseline',reference:ref.proposalSHA256});
 const resumed=await call("resume");
   assert.equal(resumed?.status,200);
   assert.deepEqual(await resumed!.json(),{status:"approved",operationId:ref.operationId,proposalSHA256:
     ref.proposalSHA256});
   assert.equal(f.counter(),8);
   assert.equal(wakeRequests.length,2); // Registry deduplicates the exact approved reference.
   assert.deepEqual(await wakeRequests[1].json(),{workspace,node:ref.sourceNode,kind:'rebaseline',reference:ref.proposalSHA256});
 const after=parseRebaselineOverview(await boundary.overview(proof),workspace,r.p.graphId,
   Math.floor(f.options.now()/1000));
   assert.equal(after.rows[0].status,"approved");
 assert.throws(()=>parseRebaselineOverview({...after,rows:[{...after.rows[0],signed:"no"},after.rows[1]]},
   workspace,r.p.graphId,Math.floor(f.options.now()/1000)));
});

test('successor restore passkey binds exact old claim, new current receipt and recipient once', async () => {
  const f = fixture(),
    { createJoinPasskeyApproval } = await import('./join-passkey-approval.ts')
  f.env.JOIN_PASSKEY_REQUIRED = 'true'
  f.env.REBASELINE_OWNER_APPROVAL_ENABLED = 'true'
  f.env.JOIN_GRAPH_ID = 'a'.repeat(64)
  const a = createJoinPasskeyApproval(f.store, f.env, f.options),
    p = f.proof({ iat: Math.floor(f.options.now() / 1000) - 120 }),
    H = (c: string) => c.repeat(64)
  const i = {
    kind: 'successor-join',
    workspace: 'lab',
    sourceNode: 'kilo',
    recipientNode: 'light',
    graphId: f.env.JOIN_GRAPH_ID,
    oldTicketHash: enc(randomBytes(32)),
    oldDecisionSignature: enc(randomBytes(64)),
    recipientFingerprint: enc(randomBytes(32)),
    recoveryFingerprint: H('b'),
    newTicketHash: enc(randomBytes(32)),
    manifestDigest: H('c'),
    receiptDigest: H('d'),
    generation: 1,
    keyEpoch: 3,
    policyEpoch: 3,
    sourceRecoveryFingerprint: H('e'),
    workspaceRecoveryFingerprint: H('f'),
    workspaceRecoveryEnvelopeSHA256: H('1'),
    workspaceRecoveryKeyId: 'rb-data-' + H('2'),
    expiresAt: f.options.now() + 300000,
    restoreExpiresAt: f.options.now() + 4 * 60 * 60_000,
  }
  assert.equal(await a.begin(i, 'Resume Join', p), null)
  const c = await a.begin(i, 'Review current backup restore', p)
  assert.ok(c)
  const proof = {
    ...p,
    joinPasskey: {
      label: 'Review current backup restore',
      nonce: c.nonce,
      assertion: f.assertion(c.options.challenge, 8),
    },
  }
  for (const changed of [
    { receiptDigest: H('0') },
    { recipientNode: 'other' },
    { newTicketHash: enc(randomBytes(32)) },
    { restoreExpiresAt: i.restoreExpiresAt - 1000 },
  ])
    assert.equal(await a.consume({ ...i, ...changed }, proof), false)
  assert.equal(await a.consumeSigner(i, proof), false)
  assert.equal(await a.consume(i, proof), true)
  assert.equal(await a.consumeSigner(i, proof), true)
  assert.equal(await a.consumeSigner(i, proof), false)
  f.env.REBASELINE_OWNER_APPROVAL_ENABLED = 'false'
  assert.equal(await a.begin(i, 'Review current backup restore', p), null)
})

test("schema transition signs only independently configured target while old pin stays unchanged", async()=>{
 const {configuredRebaselineSchema,verifyRebaselineApproval,rebaselineProposalSHA256}=
   await import("./rebaseline-approval.ts");
 const {createRebaselineOwnerBoundary}=await import("./rebaseline-owner-boundary.ts");
 const {parseRebaselineOverview}=await import("./rebaseline-owner-view.ts");
 const target="0".repeat(64),f=fixture(),r=await rebaselineFixture(f,target),proof=f.proof();
 const oldPin=r.env.BASELINE_POLICY_DEVICE_PIN,prior=JSON.parse(oldPin).expected_schema;
 assert.notEqual(prior,target);
 assert.equal(configuredRebaselineSchema(prior),prior);
 assert.equal(configuredRebaselineSchema(prior,target),target);
 for(const malformed of [""," "+target,target.toUpperCase().replaceAll("0","A"),null,5])
   assert.throws(()=>configuredRebaselineSchema(prior,malformed));
 const boundary=createRebaselineOwnerBoundary({env:r.env,graph:r.p.graphId,sourceNode:r.p.sourceNode,
   sourcePin:oldPin,ready:async()=>true,review:async()=>r.p,stepup:r.stepup,
   now:f.options.now,fetchKeys:f.options.fetchKeys});
 const summary=parseRebaselineOverview(await boundary.overview(proof),workspace,r.p.graphId,
   Math.floor(f.options.now()/1000));
 assert.deepEqual(summary.rows.map(x=>x.schemaTransition),[{prior,target},{prior,target}]);
 const ref={operationId:r.p.operationId,sourceNode:r.p.sourceNode,
   proposalSHA256:await rebaselineProposalSHA256(r.p)};
 const options=await boundary.begin(ref,proof);
 assert.ok(options);
 assert.deepEqual(await boundary.finish(ref,proof,f.assertion(options.challenge,8)),
   {status:"approved",operationId:ref.operationId,proposalSHA256:ref.proposalSHA256});
 const approval=(await r.stepup.status(r.p,proof))?.approval;
 assert.ok(approval);
 assert.equal((await verifyRebaselineApproval(approval,workspace,r.pub,
   Math.floor(f.options.now()/1000))).proposal.schemaSHA256,target);
 assert.equal(r.env.BASELINE_POLICY_DEVICE_PIN,oldPin);
});
for(const changed of ["", "f".repeat(64), undefined] as const)
 test("schema transition refuses changed or missing target configuration after owner challenge", async()=>{
  const f=fixture(),r=await rebaselineFixture(f,"0".repeat(64)),proof=f.proof();
  const options=await r.stepup.begin(r.p,proof);
  assert.ok(options);
  r.env.REBASELINE_TARGET_SCHEMA_SHA256=changed;
  assert.equal(await r.stepup.finish(r.p,proof,f.assertion(options.challenge,8)),null);
 });


test("rebaseline diagnostic is owner-authenticated, bounded, and not an approval action",async()=>{
 const {createRebaselineOwnerBoundary}=await import("./rebaseline-owner-boundary.ts");
 const {parseRebaselineOverview}=await import("./rebaseline-owner-view.ts");
 const f=fixture(),r=await rebaselineFixture(f),proof=f.proof();
 let checks=0,reads=0,readyStage:"readiness-envelope"|null="readiness-envelope";
 const boundary=createRebaselineOwnerBoundary({env:r.env,graph:r.p.graphId,sourceNode:r.p.sourceNode,
   ready:async()=>{throw Error("overview must not do duplicate readiness");},
   readinessStage:async()=>{checks++;return readyStage;},
   latestStage:()=>{reads++;return "workspace-replica";},
   review:async()=>null,stepup:r.stepup,now:f.options.now,fetchKeys:f.options.fetchKeys});
 assert.equal(await boundary.overview({jwt:"invalid",origin}),null);
 assert.equal(checks,0);assert.equal(reads,0);
 const a=parseRebaselineOverview(await boundary.overview(proof),workspace,r.p.graphId,Math.floor(f.options.now()/1000));
 assert.deepEqual(a,{version:1,workspaceId:workspace,graphId:r.p.graphId,ready:false,rows:[],
   blockedStage:"readiness-envelope",lastSourceStage:"workspace-replica"});
 assert.equal(checks,1);assert.equal(reads,1);
 assert.throws(()=>parseRebaselineOverview({...a,lastSourceStage:"raw private identifier"},
   workspace,r.p.graphId,Math.floor(f.options.now()/1000)));
 assert.throws(()=>parseRebaselineOverview({...a,lastSourceStage:"readiness-owner"},
   workspace,r.p.graphId,Math.floor(f.options.now()/1000)));
 assert.throws(()=>parseRebaselineOverview({...a,ready:true},
   workspace,r.p.graphId,Math.floor(f.options.now()/1000)));
 readyStage=null;
 const b=parseRebaselineOverview(await boundary.overview(proof),workspace,r.p.graphId,Math.floor(f.options.now()/1000));
 assert.deepEqual(b,{version:1,workspaceId:workspace,graphId:r.p.graphId,ready:true,rows:[],blockedStage:"workspace-replica"});
 assert.equal(checks,2);assert.equal(reads,2);
});

// Automatic rebaseline policy (REBASELINE_AUTO_APPROVE). Off = unchanged owner path.
async function autoFixture(opts:{sourceNode?:string}={}){
 const m=await import("./rebaseline-approval.ts");
 const f=fixture(),target="9".repeat(64),r=await rebaselineFixture(f,target);
 // Auto mode must not need the Worker env schema pin: the proposal carries it.
 delete (r.env as any).REBASELINE_TARGET_SCHEMA_SHA256;
 const env=r.env as typeof r.env&{REBASELINE_AUTO_APPROVE?:string;REBASELINE_SOURCE_NODE_ID?:string};
 if(opts.sourceNode)env.REBASELINE_SOURCE_NODE_ID=opts.sourceNode;
 const sign=(p:any,nonce:string,witness:any)=>m.signRebaselineAutoApproval(p,nonce,witness,env,r.current,r.consume,f.options);
 return {m,f,r,env,sign,key:"owner-policy:rebaseline-operation:"+r.p.operationId};
}
test("auto rebaseline off keeps the owner passkey path and denies automatic signing with a reason",async()=>{
 const {m,f,r,sign,key}=await autoFixture();
 assert.deepEqual(await r.stepup.autoApprove(r.p,sign),{status:"denied",reason:"auto_approval_disabled"});
 const w=await m.autoRebaselineWitness(r.p as any,"A".repeat(43));
 assert.deepEqual(await sign(r.p,"A".repeat(43),w),{denied:"auto_approval_disabled"});
 assert.equal(f.store.get(key),undefined);
 assert.equal(await r.stepup.readForSource(r.p,workspace,"node",await m.rebaselineProposalSHA256(r.p as any)),null);
 // Manual signer still requires the configured env target for a schema change.
 assert.equal(await m.signRebaselineApproval(r.p,f.proof(),"A".repeat(43),w,r.env,r.current,r.consume,f.options),null);
});
test("auto rebaseline signs a schema-changing proposal without passkey and records the auto-policy actor",async()=>{
 const {m,f,r,env,sign,key}=await autoFixture();
 env.REBASELINE_AUTO_APPROVE="true";
 const out=await r.stepup.autoApprove(r.p,sign);
 assert.equal(out.status,"signed");
 if(out.status!=="signed")return;
 const v=await m.verifyRebaselineApproval(out.approval,workspace,r.pub,Math.floor(f.options.now()/1000));
 assert.deepEqual(v.proposal,r.p);
 assert.equal(v.proposal.schemaSHA256,"9".repeat(64));
 assert.equal(await m.isAutoRebaselineWitness(v.proposal,v.witness),true);
 const row=f.store.get<any>(key);
 assert.equal(row.actor,m.rebaselineAutoActor);
 assert.equal(row.phase,"signed");
 assert.equal(row.nonce,undefined);
 // The source poll reads the retained approval; a repeat is idempotent.
 assert.deepEqual(await r.stepup.readForSource(r.p,workspace,"node",v.witness.proposalSHA256),v);
 assert.deepEqual(await r.stepup.autoApprove(r.p,sign),{status:"signed",approval:v});
 // A replayed consume for the same operation is refused.
 assert.deepEqual(await sign(r.p,"B".repeat(43),await m.autoRebaselineWitness(r.p as any,"B".repeat(43))),{denied:"auto_consume_denied"});
});
test("auto rebaseline deny paths return specific reasons and release the one-use row",async()=>{
 const {m,f,r,env,sign,key}=await autoFixture({sourceNode:"other-node"});
 env.REBASELINE_AUTO_APPROVE="true";
 assert.deepEqual(await r.stepup.autoApprove(r.p,sign),{status:"denied",reason:"signer:source_node_not_configured"});
 assert.equal(f.store.get(key),undefined);
 env.REBASELINE_SOURCE_NODE_ID="node";
 assert.deepEqual(await r.stepup.autoApprove({...r.p,graphId:"c".repeat(64)},sign),{status:"denied",reason:"proposal_invalid_or_expired"});
 assert.deepEqual(await r.stepup.autoApprove({...r.p,prior:{...r.p.prior,headReceiptSHA256:"8".repeat(64)}},sign),
   {status:"denied",reason:"candidate_not_current"});
 r.evidence.schemaSHA256="8".repeat(64);
 assert.deepEqual(await r.stepup.autoApprove(r.p,sign),{status:"denied",reason:"candidate_not_current"});
 r.evidence.schemaSHA256=r.p.schemaSHA256;
 // Witness must be the deterministic auto-policy witness.
 const w=await m.autoRebaselineWitness(r.p as any,"C".repeat(43));
 assert.deepEqual(await sign(r.p,"C".repeat(43),{...w,challengeDigest:"1".repeat(64)}),{denied:"auto_witness_mismatch"});
 // Size limits still match exactly as today.
 const big={...r.p,target:{...r.p.target,maxPlainBytes:(256<<20)+1}};
 assert.deepEqual(await sign(big,"C".repeat(43),await m.autoRebaselineWitness(big as any,"C".repeat(43))),{denied:"size_limit_exceeded"});
 // A live owner ceremony is never overridden by the automatic path.
 const opts=await r.stepup.begin(r.p,f.proof());
 assert.ok(opts);
 assert.deepEqual(await r.stepup.autoApprove(r.p,sign),{status:"denied",reason:"owner_ceremony_in_progress"});
});
test("expired never-signed auto-policy rows are abandonable; bounded retries stay bounded when auto is off",async()=>{
 const {m,f,r,env,key}=await autoFixture();
 env.REBASELINE_AUTO_APPROVE="true";
 const digest=await m.rebaselineProposalSHA256(r.p as any),sec=Math.floor(f.options.now()/1000);
 f.store.put(key,{proposalSHA256:digest,intentDigest:"A".repeat(43),actor:m.rebaselineAutoActor,jwtDigest:"1".repeat(64),
   expiresAt:(sec-5)*1000,phase:"consumed",witness:{}});
 assert.equal(m.canAbandonUnsignedRebaseline(f.store,r.p.operationId,digest,sec),true);
 f.store.put(key,{...f.store.get<any>(key),expiresAt:(sec+30)*1000});
 assert.equal(m.canAbandonUnsignedRebaseline(f.store,r.p.operationId,digest,sec),false);
 f.store.put(key,{...f.store.get<any>(key),expiresAt:(sec-5)*1000,actor:"owner"});
 assert.equal(m.canAbandonUnsignedRebaseline(f.store,r.p.operationId,digest,sec),false);
 const {reserveExpiredRebaselineAttempt}=await import("./rebaseline-candidate-authority.ts");
 const scope={workspace,sourceNode:"node",priorPhysicalProvisionSHA256:"3".repeat(64)};
 const bounded=new Map<string,unknown>(),kv={get:(k:string)=>bounded.get(k) as any,put:(k:string,v:unknown)=>void bounded.set(k,v)};
 for(let i=0;i<4;i++)assert.equal(reserveExpiredRebaselineAttempt(kv,scope),true);
 assert.equal(reserveExpiredRebaselineAttempt(kv,scope),false);
 for(let i=0;i<3;i++)assert.equal(reserveExpiredRebaselineAttempt(kv,scope,true),true);
 assert.equal([...bounded.values()][0],7);
});
test("native candidate accepts a source schema digest only in exact form",async()=>{
 const {canonicalNativePreparedEnvelopes}=await import("./rebaseline-candidate-authority.ts");
 assert.throws(()=>canonicalNativePreparedEnvelopes({preparation:{},localEnvelopeSHA256:"1".repeat(64),workspaceEnvelopeSHA256:"2".repeat(64),
   deltaEnvelopeSHA256:"3".repeat(64),deltaLocalWrappedSHA256:"4".repeat(64),targetSchemaSHA256:"xyz"},workspace,"a".repeat(64),1));
});
test("same-node validator: mode must match node relation; signer requires both opt-ins",async()=>{
 const sn=await import("./rebaseline-same-node.ts");
 assert.equal(sn.rebaselinePairAllowed({},"a","b"),true);
 assert.equal(sn.rebaselinePairAllowed({},"a","a"),false);
 assert.equal(sn.rebaselinePairAllowed({REBASELINE_AUTO_APPROVE:"true"},"a","a"),false);
 assert.equal(sn.rebaselinePairAllowed({REBASELINE_SAME_NODE_VALIDATION:"true"},"a","a"),false);
 assert.equal(sn.rebaselinePairAllowed({REBASELINE_AUTO_APPROVE:"true",REBASELINE_SAME_NODE_VALIDATION:"true"},"a","a"),true);
 const {m,f,r,env,key}=await autoFixture();
 const now=Math.floor(f.options.now()/1000);
 const same={...r.p,validator:{...r.p.validator,nodeId:"node",mode:sn.sameNodeValidatorMode}};
 // Old two-node rule: same node with the default mode is always refused.
 assert.throws(()=>m.canonicalRebaselineProposal({...r.p,validator:{...r.p.validator,nodeId:"node"}},workspace,now));
 assert.throws(()=>m.canonicalRebaselineProposal({...r.p,validator:{...r.p.validator,mode:sn.sameNodeValidatorMode}},workspace,now));
 assert.deepEqual(m.canonicalRebaselineProposal(same,workspace,now).validator.mode,sn.sameNodeValidatorMode);
 const digest=await m.rebaselineProposalSHA256(same as any);
 r.evidence.candidateProposalSHA256=digest;
 r.evidence.validator=structuredClone(same.validator) as any;
 const sign=(p:any,nonce:string,witness:any)=>m.signRebaselineAutoApproval(p,nonce,witness,env,r.current,r.consume,f.options);
 env.REBASELINE_AUTO_APPROVE="true";
 assert.deepEqual(await r.stepup.autoApprove(same,sign),{status:"denied",reason:"signer:same_node_validation_disabled"});
 assert.equal(f.store.get("owner-policy:rebaseline-operation:"+same.operationId),undefined);
 (env as any).REBASELINE_SAME_NODE_VALIDATION="true";
 const out=await r.stepup.autoApprove(same,sign);
 assert.equal(out.status,"signed");
 // The owner passkey signer never signs the same-node mode.
 assert.equal(await m.signRebaselineApproval(same,f.proof(),"D".repeat(43),await m.autoRebaselineWitness(same as any,"D".repeat(43)),r.env,r.current,r.consume,f.options),null);
 void key;
});

// Stage 2: Join auto-approve window and machine-initiated resume.
async function joinAutoFixture(window:unknown){
 const f=fixture(),{createJoinPasskeyApproval}=await import('./join-passkey-approval.ts');
 f.env.JOIN_PASSKEY_REQUIRED='true';f.env.JOIN_GRAPH_ID='a'.repeat(64);
 let t=f.options.now();const clock={...f.options,now:()=>t};
 const approval=createJoinPasskeyApproval(f.store,f.env,clock),proof=f.proof({iat:Math.floor(t/1000)-120});
 const ticketHash=enc(randomBytes(32));
 const issue={workspace:'lab',sourceNode:'kilo',dataset:'all',strategy:'logical-merge',graphId:f.env.JOIN_GRAPH_ID,ticketHash,expiresAt:t+300000};
 const c=await approval.begin(issue,'New Wick',proof);assert.ok(c);
 const full:any={...proof,joinPasskey:{label:'New Wick',nonce:c.nonce,assertion:f.assertion(c.options.challenge,8)},autoApprove:window};
 const approved=await approval.consume(issue,full);
 const resume=(at:number,ticket=ticketHash)=>({kind:'resume-join',workspace:'lab',sourceNode:'kilo',recipientNode:'light',graphId:f.env.JOIN_GRAPH_ID,ticketHash:ticket,
   decisionSignature:enc(randomBytes(64)),recipientFingerprint:enc(randomBytes(32)),recoveryFingerprint:'b'.repeat(64),receiptDigest:'c'.repeat(64),expiresAt:at+60_000});
 return {approval,approved,ticketHash,resume,tick:(ms:number)=>{t+=ms;},now:()=>t};
}
test("join auto-approve window lets the machine resume once per step without the owner",async()=>{
 const {approval,approved,ticketHash,resume,tick,now}=await joinAutoFixture('1h');
 assert.equal(approved,true);
 const r=resume(now());
 assert.equal(await approval.consume(r,{autoApprove:true}),true);
 assert.equal(await approval.consumeSigner(r,{autoApprove:true}),true);
 assert.equal(await approval.consumeSigner(r,{autoApprove:true}),false);
 // A different Join never rides on this grant.
 assert.equal(await approval.consume(resume(now(),enc(randomBytes(32))),{autoApprove:true}),false);
 // The 1h window ends: specific reason, owner must approve again.
 tick(61*60_000);
 assert.equal(await approval.consume(resume(now()),{autoApprove:true}),false);
 assert.equal(approval.autoStatus(ticketHash)?.reason,'join_auto_window_ended');
});
test("join auto-approve until-done lapses after 24h without progress and on revoke",async()=>{
 const {approval,ticketHash,resume,tick,now}=await joinAutoFixture('until-join-done');
 tick(23*60*60_000);
 assert.equal(approval.updateGrant(ticketHash,'progress'),true);
 tick(23*60*60_000);
 assert.equal((await approval.consumeAuto(resume(now()))).ok,true);
 tick(25*60*60_000);
 assert.deepEqual(await approval.consumeAuto(resume(now())),{ok:false,reason:'join_no_progress_24h'});
 approval.updateGrant(ticketHash,'progress');
 approval.updateGrant(ticketHash,'revoke');
 assert.deepEqual(await approval.consumeAuto(resume(now())),{ok:false,reason:'join_auto_revoked'});
 assert.equal(approval.autoStatus(ticketHash)?.lastDenied?.reason,'join_auto_revoked');
});
test("join without an auto-approve window keeps the passkey-only resume; bad window is refused",async()=>{
 const none=await joinAutoFixture(undefined);
 // exact proof keys: an explicit undefined window is not a valid window
 assert.equal(none.approved,false);
 const bad=await joinAutoFixture('forever');
 assert.equal(bad.approved,false);
 assert.deepEqual(await bad.approval.consumeAuto(bad.resume(bad.now())),{ok:false,reason:'join_auto_not_approved'});
 const pol=await import('./join-policy.ts');
 assert.equal(pol.joinAutoApproveUntil('24h',1000),1000+24*60*60_000);
 assert.equal(pol.joinAutoApproveUntil('until-join-done',1000),null);
 assert.equal(pol.joinStepExpiryOK(Date.now()+pol.JOIN_STEP_TTL_MS+1,Date.now()),false);
 assert.equal(pol.joinCeremonyExpiryOK(Date.now()+10*60_000,Date.now()),false);
});
test("an expired consumed auto-policy row (signer result lost) is re-armed and signed; an owner one stays fail-closed",async()=>{
 const {m,f,r,env,sign,key}=await autoFixture();
 env.REBASELINE_AUTO_APPROVE="true";
 const digest=await m.rebaselineProposalSHA256(r.p as any),t=f.options.now();
 const stuck={proposalSHA256:digest,intentDigest:"1".repeat(64),actor:m.rebaselineAutoActor,jwtDigest:"1".repeat(64),
   expiresAt:t-5000,phase:"consumed",challengeDigest:"2".repeat(64),witness:{}};
 f.store.put(key,{...stuck,expiresAt:t+30000});
 assert.deepEqual(await r.stepup.autoApprove(r.p,sign),{status:"denied",reason:"auto_approval_in_progress"});
 f.store.put(key,stuck);
 const out=await r.stepup.autoApprove(r.p,sign);
 assert.equal(out.status,"signed");
 assert.equal(f.store.get<any>(key).phase,"signed");
 f.store.put(key,{...stuck,actor:"owner"});
 assert.deepEqual(await r.stepup.autoApprove(r.p,sign),{status:"denied",reason:"auto_sign_outcome_unknown"});
});
