import {test} from "node:test";
import assert from "node:assert/strict";
import {generateKeyPairSync,sign,verify,createHash,createPublicKey} from "node:crypto";
import {canonicalBaselineProposal,baselineProposalDigest} from "./baseline-policy-contract.ts";
import {signBaselinePolicy} from "./baseline-policy-signer.ts";
import {digest} from "../worker/src/auth.ts";
const encode=(b:Buffer|string)=>Buffer.from(b).toString("base64url");
const clock=1700000000000,now=()=>clock,sec=clock/1000,origin="https://gate.example.test",team="https://team.cloudflareaccess.com",workspace="lab",node="node",owner="owner-fixture",graph="a".repeat(64),recovery="b".repeat(64),receipt=encode(Buffer.alloc(32,3));
function fixture(){
 const access=generateKeyPairSync("rsa",{modulusLength:2048});const key=generateKeyPairSync("ec",{namedCurve:"prime256v1"});
 const jwk=key.privateKey.export({format:"jwk"}),priv={kty:jwk.kty,crv:jwk.crv,x:jwk.x,y:jwk.y,d:jwk.d};
 const ownerFP=createHash("sha256").update(JSON.stringify({crv:jwk.crv,kty:jwk.kty,x:jwk.x,y:jwk.y})).digest("base64url");
 const trust={format:"wick-control-plane-baseline-trust-v1",workspace,node_id:node,owner_fingerprint:ownerFP,graph_id:graph,receipt_fingerprint:receipt,receipt_public_path:"/state/receipt.der",recovery_fingerprint:recovery,recovery_private_path:"/offline/recovery.key",issued_at:sec-1,expires_at:sec+1000,request_interval_millis:4000};
 const policy={format:"wick-control-plane-local-baseline-policy-v1",workspace,node_id:node,revision:"first",issued_at:sec-1,expires_at:sec+900,allow_backup:true,allow_restore:true,capture:{Source:"/source/wick.sqlite",Scratch:"/scratch/backup",SpoolPath:"/spool/backup.bin",Scope:{Workspace:workspace,Sender:node,Receiver:node,SnapshotID:"first",Dataset:"all",KeyID:"key",PlainBytes:0},Generation:1,KeyEpoch:1,GraphID:graph,PolicyEpoch:1,ExpectedSchema:"c".repeat(64),MaxPlainBytes:8<<20,SpoolQuotaBytes:10<<20,ScratchQuotaBytes:16<<20},wrapped_key_ref:"key-ref",recovery_fingerprint:recovery,receipt_fingerprint:receipt,transport_endpoint:"https://device.example.test/v1/chunks",restore_cipher_dir:"/restore/bytes",recovery_target:"/recovery/target",graph_id:graph,remote_policy_epoch:1,envelope_sha256:"d".repeat(64),source_device:1,source_inode:2};
 const proposal={trust,policy},nonce=encode(Buffer.alloc(32,1));
 const header=encode(JSON.stringify({alg:"RS256",kid:"fixture"})),claims=encode(JSON.stringify({iss:team,sub:owner,email:"owner@example.test",type:"app",aud:["fixture"],iat:sec,exp:sec+900})),payload=header+"."+claims,proof={jwt:payload+"."+encode(sign("RSA-SHA256",Buffer.from(payload),access.privateKey)),origin};
 let used=false,eligible=true,checks=0,changeAfterConsume=false;
 const pin={node_id:node,graph_id:graph,receipt_fingerprint:receipt,recovery_fingerprint:recovery,receipt_public_path:trust.receipt_public_path,recovery_private_path:trust.recovery_private_path,transport_endpoint:policy.transport_endpoint,source_device:1,source_inode:2,source_uid:0,source:policy.capture.Source,scratch:policy.capture.Scratch,spool_path:policy.capture.SpoolPath,expected_schema:policy.capture.ExpectedSchema,key_id:"key",wrapped_key_ref:"key-ref",restore_cipher_dir:policy.restore_cipher_dir,recovery_target:policy.recovery_target,max_plain_bytes:8<<20,max_spool_quota_bytes:10<<20,max_scratch_quota_bytes:16<<20};
 const env:any={BASELINE_POLICY_SIGNER_ENABLED:"true",SYNC_AUTHORITY_STATUS_MODE:"production",SYNC_AUTHORITY_GRAPH_ID:graph,BASELINE_POLICY_SIGNING_PRIVATE_JWK:JSON.stringify(priv),BASELINE_POLICY_DEVICE_PIN:JSON.stringify(pin),BASELINE_POLICY_OWNER_FINGERPRINT:ownerFP,BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT:encode(Buffer.alloc(32,2)),WORKSPACE_ID:workspace,DASHBOARD_ORIGIN:origin,ACCESS_OWNER_SUB:owner,ACCESS_TEAM_URL:team,ACCESS_AUDIENCE:"fixture",BASELINE_POLICY_ELIGIBILITY:{async eligible(probe:any){checks++;return eligible&&probe.policyEpoch===1&&probe.mode==="backup"&&probe.graphId===graph&&probe.actor_node===node}},BASELINE_POLICY_AUTHORIZATION:{async consume(n:string,pd:string,jd:string){if(used||n!==nonce||pd!==await baselineProposalDigest(canonicalBaselineProposal(proposal,workspace,sec))||jd!==await digest(proof.jwt))return false;used=true;if(changeAfterConsume)eligible=false;return true}}};
 const options={now,fetchKeys:async()=>[{...access.publicKey.export({format:"jwk"}),kid:"fixture"}]};
 return {proposal,nonce,proof,env,options,used:()=>used,checks:()=>checks,changeAfter(){changeAfterConsume=true}};
}
test("dedicated signer exact canonical DER policy, one-use owner proof, scope and graph",async()=>{
 const f=fixture();
 const bad=structuredClone(f.proposal);bad.policy.capture.PolicyEpoch=2;
 assert.equal(await signBaselinePolicy(bad,f.proof,f.nonce,f.env,f.options),null);
 assert.equal(await signBaselinePolicy(f.proposal,f.proof,encode(Buffer.alloc(32,9)),f.env,f.options),null);
 assert.equal(f.used(),false);
 const result=await signBaselinePolicy(f.proposal,f.proof,f.nonce,f.env,f.options);assert.ok(result);assert.ok(f.used());assert.ok(f.checks()>=2);
 const trust=JSON.parse(result!.trust),policy=JSON.parse(result!.policy);
 assert.equal(JSON.stringify(trust.trust),JSON.stringify(f.proposal.trust));assert.equal(JSON.stringify(policy.policy),JSON.stringify(f.proposal.policy));
 const pub=createPublicKey({key:Buffer.from(result!.owner_public_der,"base64"),format:"der",type:"spki"});
 assert.ok(verify("sha256",Buffer.from("wick/control-plane/baseline-trust/v1\0"+JSON.stringify(trust.trust)),pub,Buffer.from(trust.signature,"base64")));
 assert.ok(verify("sha256",Buffer.from("wick/control-plane-local-baseline-policy/v1\0"+JSON.stringify(policy.policy)),pub,Buffer.from(policy.signature,"base64")));
 assert.equal(verify("sha256",Buffer.from("wrong-purpose\0"+JSON.stringify(policy.policy)),pub,Buffer.from(policy.signature,"base64")),false);
 assert.equal(await signBaselinePolicy(f.proposal,f.proof,f.nonce,f.env,f.options),null);
});
test("revocation race consumes approval but signs nothing",async()=>{
 const f=fixture();f.changeAfter();
 assert.equal(await signBaselinePolicy(f.proposal,f.proof,f.nonce,f.env,f.options),null);
 assert.equal(f.used(),true);
 assert.equal(await signBaselinePolicy(f.proposal,f.proof,f.nonce,f.env,f.options),null);
});
test("same-node local recovery requires exact explicit loss acceptance in both signed docs and independent device pin",async()=>{
 const f=fixture();
 Object.assign(f.proposal.trust,{custody_mode:"same-node-local",local_loss_accepted:true});
 Object.assign(f.proposal.policy,{custody_mode:"same-node-local",local_loss_accepted:true});
 assert.equal(await signBaselinePolicy(f.proposal,f.proof,f.nonce,f.env,f.options),null);
 assert.equal(f.used(),false);
 const invalid=structuredClone(f.proposal);Object.assign(invalid.policy,{local_loss_accepted:false});
 assert.throws(()=>canonicalBaselineProposal(invalid,workspace,sec));
 const pin=JSON.parse(f.env.BASELINE_POLICY_DEVICE_PIN);
 Object.assign(pin,{custody_mode:"same-node-local",local_loss_accepted:true});
 f.env.BASELINE_POLICY_DEVICE_PIN=JSON.stringify(pin);
 const signed=await signBaselinePolicy(f.proposal,f.proof,f.nonce,f.env,f.options);
 assert.ok(signed);
 assert.equal(JSON.parse(signed!.trust).trust.local_loss_accepted,true);
 assert.equal(JSON.parse(signed!.policy).policy.custody_mode,"same-node-local");
});
test("setup can take longer than ten minutes but signed proposal expiry and one-hour review window remain enforced",async()=>{
 const f=fixture();
 f.proposal.trust.issued_at=sec-15*60;f.proposal.policy.issued_at=sec-15*60;
 assert.ok(canonicalBaselineProposal(f.proposal,workspace,sec));
 const expired=structuredClone(f.proposal);expired.policy.expires_at=sec;
 assert.throws(()=>canonicalBaselineProposal(expired,workspace,sec));
 const stale=structuredClone(f.proposal);stale.trust.issued_at=sec-3601;stale.policy.issued_at=sec-3601;
 assert.throws(()=>canonicalBaselineProposal(stale,workspace,sec));
 assert.ok(await signBaselinePolicy(f.proposal,f.proof,f.nonce,f.env,f.options));
});

test("source Join trust delegates only fixed public pins and exact committed baseline to existing owner",async()=>{
 const {signSourceJoinTrust}=await import('./baseline-policy-signer.ts');
 const f=fixture(),make=()=>generateKeyPairSync('ec',{namedCurve:'prime256v1'}),join=make(),map=make(),rs=make(),remote=make();
 const der=(k:any)=>encode(k.publicKey.export({type:'spki',format:'der'}));
 const pins={joinPublicDER:der(join),ownerPublicDER:der(map),receiptPublicDER:der(rs),remotePublicDER:der(remote)};
 const d={workspace,sourceNode:node,dataset:'all',strategy:'logical-merge' as const,manifestDigest:'e'.repeat(64),receiptDigest:'f'.repeat(64),generation:1,keyEpoch:1,graphId:graph,ticketHash:encode(Buffer.alloc(32,9)),expiresAt:clock+300000,signature:''};
 d.signature=encode(sign('sha256',Buffer.from(JSON.stringify(['wick-database-join-v1',d.workspace,d.sourceNode,d.dataset,d.strategy,d.graphId,d.ticketHash,d.expiresAt,d.manifestDigest,d.receiptDigest,d.generation,d.keyEpoch])),{key:join.privateKey,dsaEncoding:'ieee-p1363'}));
 let live=true;
 f.env.BASELINE_JOIN_TRUST_SIGNER_ENABLED='true';f.env.JOIN_SOURCE_BOOTSTRAP_PINS=JSON.stringify(pins);f.env.JOIN_SOURCE_BASELINE_EVIDENCE={evidence:async()=>live?{workspace,sourceNode:node,dataset:'all',graphId:graph,manifestDigest:d.manifestDigest,receiptDigest:d.receiptDigest,generation:1,keyEpoch:1,recoveryFingerprint:recovery,policyEpoch:1}:null};
 const result=await signSourceJoinTrust(d,f.proof,f.env,f.options);assert.ok(result);
 assert.deepEqual(result.claims.pins,pins);assert.equal(result.claims.origin,'https://device.example.test');
 assert.equal(result.claims.sourceRecoveryFingerprint,recovery);assert.equal(result.claims.expiresAt,d.expiresAt+300000);
 const ownerKey=createPublicKey({key:JSON.parse(f.env.BASELINE_POLICY_SIGNING_PRIVATE_JWK),format:'jwk'});
 assert.ok(verify('sha256',Buffer.from('wick/control-plane/source-join-trust/v1\0'+JSON.stringify(result.claims)),ownerKey,Buffer.from(result.signature,'base64')));
 assert.equal(f.used(),false); // this is public trust only, not backup/policy approval
 f.env.JOIN_PASSKEY_REQUIRED='true';
 assert.equal(await signSourceJoinTrust(d,f.proof,f.env,f.options),null);
 let signerApproval=0;
 const stepup={...f.proof,joinPasskey:{label:'Fresh Wick',nonce:encode(Buffer.alloc(32,7)),assertion:{fixture:true}}};
 f.env.JOIN_INVITATION_AUTHORIZATION={async consumeSigner(intent,proof){assert.equal(intent.ticketHash,d.ticketHash);assert.deepEqual(proof,stepup);return ++signerApproval===1}};
 assert.equal(await signSourceJoinTrust(d,f.proof,f.env,f.options),null);
 assert.ok(await signSourceJoinTrust(d,stepup,f.env,f.options));
 assert.equal(await signSourceJoinTrust(d,stepup,f.env,f.options),null);
 assert.equal(signerApproval,2);

 // The original invitation expired, but the exact already enrolled recipient
 // can receive a separate owner-approved recovery delegation.
 const {resumeJoinIntent,parseRecoveryPublic}=await import('../worker/src/database-join.ts');
 const old={...d,expiresAt:clock-1000,signature:''};
 old.signature=encode(sign('sha256',Buffer.from(JSON.stringify(['wick-database-join-v1',old.workspace,old.sourceNode,old.dataset,old.strategy,old.graphId,old.ticketHash,old.expiresAt,old.manifestDigest,old.receiptDigest,old.generation,old.keyEpoch])),{key:join.privateKey,dsaEncoding:'ieee-p1363'}));
 const publicKey=await parseRecoveryPublic(encode(Buffer.alloc(1216,8)));assert.ok(publicKey);
 const recipient={nodeId:'light',fingerprint:encode(Buffer.alloc(32,5)),...publicKey};
 const intent=resumeJoinIntent(old,recipient,clock+300000),rp={...stepup,joinPasskey:{...stepup.joinPasskey,label:'Resume Join'}};
 let resumeApproval=0,recipientLive=true;
 f.env.JOIN_RECIPIENT_IDENTITY={verifyRecipient:async(a,b)=>recipientLive&&a.signature===old.signature&&JSON.stringify(b)===JSON.stringify(recipient)};
 f.env.JOIN_INVITATION_AUTHORIZATION={consumeSigner:async(a,b)=>JSON.stringify(a)===JSON.stringify(intent)&&JSON.stringify(b)===JSON.stringify(rp)&&++resumeApproval===1};
 assert.equal(await signSourceJoinTrust(old,rp,f.env,f.options),null);
 assert.equal(await signSourceJoinTrust(old,rp,f.env,{...f.options,resume:{intent:{...intent,recipientNode:'other'},recipient}}),null);
 recipientLive=false;assert.equal(await signSourceJoinTrust(old,rp,f.env,{...f.options,resume:{intent,recipient}}),null);recipientLive=true;
 const resumed=await signSourceJoinTrust(old,rp,f.env,{...f.options,resume:{intent,recipient}});assert.ok(resumed);
 assert.deepEqual(resumed.claims.decision,old);assert.equal(resumed.claims.resume?.recipientNode,recipient.nodeId);
 assert.equal(resumed.claims.expiresAt-resumed.claims.issuedAt,24*60*60_000); // join-policy JOIN_STEP_TTL_MS
 assert.ok(verify('sha256',Buffer.from('wick/control-plane/source-join-resume-trust/v1\0'+JSON.stringify(resumed.claims)),ownerKey,Buffer.from(resumed.signature,'base64')));
 assert.equal(await signSourceJoinTrust(old,rp,f.env,{...f.options,resume:{intent,recipient}}),null);
 if(process.env.WICK_RESUME_SOURCE_VECTOR){const {writeFileSync}=await import('node:fs');writeFileSync(process.env.WICK_RESUME_SOURCE_VECTOR,JSON.stringify({ownerDER:ownerKey.export({type:'spki',format:'der'}).toString('base64'),delegation:resumed}));}
 delete f.env.JOIN_PASSKEY_REQUIRED;

 assert.equal(await signSourceJoinTrust({...d,receiptDigest:'0'.repeat(64)},f.proof,f.env,f.options),null);
 assert.equal(await signSourceJoinTrust(d,{...f.proof,origin:'https://other.example.test'},f.env,f.options),null);
 live=false;assert.equal(await signSourceJoinTrust(d,f.proof,f.env,f.options),null);
 live=true;f.env.JOIN_SOURCE_BOOTSTRAP_PINS=JSON.stringify({...pins,joinPublicDER:der(remote)});
 assert.equal(await signSourceJoinTrust(d,f.proof,f.env,f.options),null);
 f.env.JOIN_SOURCE_BOOTSTRAP_PINS=JSON.stringify(pins);
 const next={...d,manifestDigest:"6".repeat(64),receiptDigest:"7".repeat(64),keyEpoch:2,ticketHash:
     encode(Buffer.alloc(32,10)),signature:""};
 next.signature=encode(sign("sha256",Buffer.from(JSON.stringify(["wick-database-join-v1",next.workspace,
   next.sourceNode,next.dataset,next.strategy,next.graphId,next.ticketHash,next.expiresAt,next.manifestDigest,
   next.receiptDigest,next.generation,next.keyEpoch])),{key:join.privateKey,dsaEncoding:"ieee-p1363"}));
 const currentActive={workspace,sourceNode:node,dataset:"all",graphId:graph,manifestDigest:next.manifestDigest,
     receiptDigest:next.receiptDigest,generation:1,keyEpoch:2,recoveryFingerprint:recovery,policyEpoch:2,
     workspaceRecoveryFingerprint:"8".repeat(64),workspaceRecoveryEnvelopeSHA256:"9".repeat(64),workspaceRecoveryKeyId:
     "rb-data-"+"1".repeat(64)};
 f.env.JOIN_SOURCE_BASELINE_EVIDENCE={evidence:async()=>currentActive};
   f.env.REBASELINE_OWNER_APPROVAL_ENABLED="true";
 assert.equal(await signSourceJoinTrust(next,f.proof,f.env,f.options),null);
 const activePin={workspace,sourceNode:node,graphId:graph,manifestDigest:next.manifestDigest,receiptDigest:
     next.receiptDigest,keyId:currentActive.workspaceRecoveryKeyId,keyEpoch:2,policyEpoch:2,recoveryFingerprint:
     recovery,schemaDigest:"2".repeat(64),workspaceRecoveryFingerprint:currentActive.workspaceRecoveryFingerprint,
     workspaceRecoveryEnvelopeSHA256:currentActive.workspaceRecoveryEnvelopeSHA256};
 let exactPin:any={...activePin,receiptDigest:"f".repeat(64)};
 f.env.OWNER_POLICY_STEPUP_STATE={getByName:w=>({activeRebaselineJoinPin:async i=>{assert.equal(w,workspace);
         assert.equal(i.workspaceRecoveryKeyId,currentActive.workspaceRecoveryKeyId);
         return exactPin;
         }})};
 assert.equal(await signSourceJoinTrust(next,f.proof,f.env,f.options),null);
 exactPin=activePin;
   assert.ok(await signSourceJoinTrust(next,f.proof,f.env,f.options));
 assert.equal(await signSourceJoinTrust(d,f.proof,f.env,f.options),null);
 const {newJoinSuccessorIntent}=await import('../worker/src/join-successor.ts');
 const successorIntent=newJoinSuccessorIntent(old,recipient,currentActive,next.ticketHash,next.expiresAt,
   clock+4*60*60_000),sp={...f.proof,joinPasskey:{label:'Review current backup restore',nonce:encode(Buffer.alloc(32,
       11)),assertion:{fixture:true}}};
 f.env.JOIN_PASSKEY_REQUIRED='true';
   let consumed=0;
 f.env.JOIN_RECIPIENT_IDENTITY={verifyRecipient:async(d,r)=>JSON.stringify(d)===JSON.stringify(old)&&
     JSON.stringify(r)===JSON.stringify(recipient)};
 f.env.JOIN_INVITATION_AUTHORIZATION={consumeSigner:async(i,p)=>
     JSON.stringify(i)===JSON.stringify(successorIntent)&&JSON.stringify(p)===JSON.stringify(sp)&&++consumed===1};
 const successor={intent:successorIntent,old,recipient};
 assert.equal(await signSourceJoinTrust(next,sp,f.env,{...f.options,successor:{...successor,intent:{
         ...successorIntent,receiptDigest:'0'.repeat(64)}}}),null);
 assert.equal(await signSourceJoinTrust(next,sp,f.env,{...f.options,successor:{...successor,recipient:{
         ...recipient,nodeId:'other'}}}),null);
 const currentTrust=await signSourceJoinTrust(next,sp,f.env,{...f.options,successor});
   assert.ok(currentTrust);
   assert.equal(consumed,1);
   assert.deepEqual(currentTrust.claims.resume,{recipientNode:recipient.nodeId,recipientFingerprint:
     recipient.fingerprint,recoveryFingerprint:recipient.recoveryFingerprint});
 assert.ok(verify('sha256',
   Buffer.from('wick/control-plane/source-join-resume-trust/v1\0'+JSON.stringify(currentTrust.claims)),ownerKey,
   Buffer.from(currentTrust.signature,'base64')));
 assert.equal(await signSourceJoinTrust(next,sp,f.env,{...f.options,successor}),null);


});

test("physical owner signing verifies historic source signatures and one-use exact delta scope",async()=>{
 const {signPhysicalPolicy,resumePhysicalPolicy}=await import('./baseline-policy-signer.ts');
 const {canonicalPhysicalOwnerProposal,physicalProposalDigest,physicalLocalDomain}=await import('./physical-owner-contract.ts');
 const {physicalPolicyDomain}=await import('./physical-delta-policy.ts');
 const f=fixture();
 Object.assign(f.proposal.trust,{custody_mode:"same-node-local",local_loss_accepted:true});
 Object.assign(f.proposal.policy,{custody_mode:"same-node-local",local_loss_accepted:true});
 const pin=JSON.parse(f.env.BASELINE_POLICY_DEVICE_PIN);Object.assign(pin,{custody_mode:"same-node-local",local_loss_accepted:true});f.env.BASELINE_POLICY_DEVICE_PIN=JSON.stringify(pin);
 const historical=await signBaselinePolicy(f.proposal,f.proof,f.nonce,f.env,f.options);assert.ok(historical);
 const t=JSON.parse(historical.trust),s=JSON.parse(historical.policy);
 const remote={chain:{workspace,sender:node,receiver:node,dataset:"sqlite-db",keyId:"delta-key",keyEpoch:1,graphId:graph,rootReceiptSHA256:"c".repeat(64),policyEpoch:1},baselineManifestSHA256:"d".repeat(64),baselineKeyId:s.policy.capture.Scope.KeyID,baselineKeyEpoch:s.policy.capture.KeyEpoch,baselinePolicyEpoch:s.policy.remote_policy_epoch,recoveryFingerprint:s.policy.recovery_fingerprint,baselineEnvelopeSHA256:s.policy.envelope_sha256,deltaEnvelopeSHA256:"e".repeat(64),maxCipherBytes:1024*1024,issuedAt:sec,expiresAt:sec+300};
 const p={trust:t.trust,trust_signature:t.signature,source_signature:s.signature,policy:{format:"wick-control-plane-physical-provisioning-v1",remote,source:s.policy,receipt_public_path:t.trust.receipt_public_path,local_wrapped_sha256:"f".repeat(64),journal_dir:"/fixture/state/physical-chain",max_changed_bytes:4096,request_interval_millis:4000}};
 const authorized=canonicalPhysicalOwnerProposal(p,workspace,sec),pd=await physicalProposalDigest(authorized);
 let used=false,eligible=true,scope:any=null,installed:any=null,calls=0,prepared:any=null,completed=false,installReady=false;
 f.env.PHYSICAL_DELTA_OWNER_ENABLED="true";
 f.env.BASELINE_POLICY_AUTHORIZATION.consumePhysical=async(n:string,d:string,j:string)=>{if(used||n!==f.nonce||d!==pd||j!==await digest(f.proof.jwt))return false;used=true;return true;};
 f.env.BASELINE_POLICY_AUTHORIZATION.retainPhysical=async(n:string,r:any)=>{if(n!==f.nonce||r.proposalSHA256!==pd||!used||prepared)return false;prepared=r;return true};
 f.env.BASELINE_POLICY_AUTHORIZATION.readPhysicalPrepared=async(d:string)=>d===pd?prepared:null;
 f.env.BASELINE_POLICY_AUTHORIZATION.completePhysical=async(d:string,r:any)=>{if(d!==pd||JSON.stringify(r)!==JSON.stringify(prepared))return false;completed=true;return true};
 f.env.CHUNK_PROGRESS={getByName:()=>({eligiblePhysicalPolicy:async(q:any)=>eligible&&JSON.stringify(q)===JSON.stringify(remote),installPhysicalPolicy:async(q:any,sig:string)=>{installed={q,sig};return !!scope&&installReady}})};
 f.env.KEY_ENVELOPE_REGISTRY={getByName:()=>({initialApproved:async(q:any)=>JSON.stringify(q)===JSON.stringify(scope),setPolicy:async(q:any,enabled:boolean,revision:number)=>{assert.equal(enabled,true);assert.equal(revision,0);scope=q;calls++;}})};
 const altered=structuredClone(p);altered.policy.source.capture.ExpectedSchema="9".repeat(64);
 assert.equal(await signPhysicalPolicy(altered,f.proof,f.nonce,f.env,f.options),null);assert.equal(used,false);
 const bad=structuredClone(p);bad.policy.remote.chain.receiver="other";
 assert.equal(await signPhysicalPolicy(bad,f.proof,f.nonce,f.env,f.options),null);assert.equal(used,false);
 eligible=false;assert.equal(await signPhysicalPolicy(p,f.proof,f.nonce,f.env,f.options),null);eligible=true;
 assert.equal(used,false);
 assert.equal(await signPhysicalPolicy(p,f.proof,f.nonce,f.env,f.options),null);assert.ok(prepared);assert.equal(completed,false);assert.equal(used,true);
 const firstSignature=installed.sig;
 installReady=true;
 const result=await resumePhysicalPolicy(p,f.proof,f.env,f.options);assert.ok(result);assert.equal(result.proposalSHA256,pd);assert.equal(completed,true);assert.equal(calls,1);assert.equal(installed.sig,firstSignature);
 assert.deepEqual(await resumePhysicalPolicy(p,f.proof,f.env,f.options),result);

 assert.deepEqual(scope,{purpose:"delta",workspace,dataset:"sqlite-db",sender:node,receiver:node,keyId:"delta-key",keyEpoch:1,recoveryFingerprint:remote.recoveryFingerprint,envelopeSHA256:remote.deltaEnvelopeSHA256});
 const packageBody=JSON.parse(result.provisioning),key=createPublicKey({key:Buffer.from(packageBody.owner_public_der,"base64"),format:"der",type:"spki"});
 assert.equal(verify("sha256",Buffer.from(physicalLocalDomain+JSON.stringify(packageBody.policy)),key,Buffer.from(packageBody.signature,"base64")),true);
 assert.equal(verify("sha256",Buffer.from(physicalPolicyDomain+JSON.stringify(installed.q)),{key,dsaEncoding:"ieee-p1363"},Buffer.from(installed.sig,"base64url")),true);
 assert.equal(await signPhysicalPolicy(p,f.proof,f.nonce,f.env,f.options),null);assert.equal(calls,1);
});
