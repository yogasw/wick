import {joinStepExpiry,joinStepExpiryOK,JOIN_CEREMONY_MS} from "./join-policy.ts";
import {isJoinAutoProof} from "../worker/src/database-join.ts";
import {activeRebaselineJoinScope,matchesActiveRebaselineJoinPin} from "./rebaseline-source-provisioning.ts";
import type {OwnerPolicyStepUpState} from "./owner-policy-stepup-entrypoint.ts";
import {canonicalPhysicalOwnerProposal,physicalDER,physicalLocalDomain,physicalProposalDigest} from './physical-owner-contract.ts';
import {physicalPolicyDomain,physicalSignatureText} from './physical-delta-policy.ts';
import type {PhysicalDeltaPolicy} from './physical-delta-policy.ts';
import {verifyOwner,sameOriginMutation,fetchAccessKeys,digest,bytes,encode} from '../worker/src/auth.ts';
import type {WorkerEnv} from '../worker/src/types.ts';
import type {FetchKeys} from '../worker/src/auth.ts';
import {joinBootstrapToken} from '../worker/src/join-token.ts';
import type {SignedSourceJoinTrust} from '../worker/src/join-token.ts';
import {parseJoinDecision,validResumeJoinIntent,sameResumeJoinIntent} from '../worker/src/database-join.ts';
import type {DatabaseJoinDecision,JoinRecipient,JoinResumeIntent} from '../worker/src/database-join.ts';
import type {JoinSourceEvidence} from './logical-policy.ts';
import {canonicalBaselineProposal,baselineProposalDigest,baselineSourcePinMatches} from './baseline-policy-contract.ts';
export interface BaselineSignerEnv extends WorkerEnv {
 OWNER_POLICY_STEPUP_STATE?:DurableObjectNamespace<OwnerPolicyStepUpState>;
 REBASELINE_OWNER_APPROVAL_ENABLED?:string;
 REBASELINE_TARGET_SCHEMA_SHA256?:string;
 REBASELINE_AUTO_APPROVE?:string;
 REBASELINE_SOURCE_NODE_ID?:string;
   OWNER_POLICY_STEPUP_ENABLED?:string;
   OWNER_POLICY_PASSKEY_MODE?:string;
   OWNER_PASSKEY_PIN?:string;
 LEGACY_GATE_OWNER_EMAIL?:string;

 JOIN_RECIPIENT_IDENTITY?:{verifyRecipient(d:DatabaseJoinDecision,r:JoinRecipient):Promise<boolean>};
 JOIN_PASSKEY_REQUIRED?:string; JOIN_INVITATION_AUTHORIZATION?:{consumeSigner(i:unknown,p:unknown):Promise<boolean>};
 BASELINE_JOIN_TRUST_SIGNER_ENABLED?:string; JOIN_SOURCE_BOOTSTRAP_PINS?:string; JOIN_SOURCE_BASELINE_EVIDENCE?:{evidence(workspace:string,node:string,dataset:string,graph:string):Promise<JoinSourceEvidence|null>};
 BASELINE_POLICY_SIGNER_ENABLED?:string; BASELINE_POLICY_SIGNING_PRIVATE_JWK?:string;
 BASELINE_POLICY_OWNER_FINGERPRINT?:string; BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT?:string;
 SYNC_AUTHORITY_STATUS_MODE?:string; SYNC_AUTHORITY_GRAPH_ID?:string;
 BASELINE_POLICY_DEVICE_PIN?:string;
 BASELINE_POLICY_ELIGIBILITY?:{eligible(probe:unknown):Promise<boolean>};
 BASELINE_POLICY_AUTHORIZATION?:{consume(nonce:string,proposalDigest:string,jwtDigest:string):Promise<boolean>;
     rebaselineCurrent?(workspace:string,node:string,graph:string):Promise<string>;
     consumeRebaseline?(operationId:string,nonce:string,witness:import("./rebaseline-approval.ts").RebaselineWitness,
     jwtDigest:string):Promise<boolean>;
     consumePhysical?(nonce:string,proposalDigest:string,jwtDigest:string):Promise<boolean>;
     retainPhysical?(nonce:string,result:unknown):Promise<boolean>;
     readPhysicalPrepared?(pd:string):Promise<unknown>;
     completePhysical?(pd:string,result:unknown):Promise<boolean>};
 PHYSICAL_DELTA_OWNER_ENABLED?:string;
 CHUNK_PROGRESS?:{getByName(workspace:string):{eligiblePhysicalPolicy(p:PhysicalDeltaPolicy):Promise<boolean>;installPhysicalPolicy(p:PhysicalDeltaPolicy,signature:string):Promise<boolean>}};
 KEY_ENVELOPE_REGISTRY?:{getByName(workspace:string):{initialApproved(scope:unknown):Promise<boolean>;setPolicy(scope:unknown,enabled:boolean,expectedRevision:number):Promise<unknown>}};
}
const enc=new TextEncoder(),deny=()=>Error('baseline_policy_signer_denied');
const exact=(v:unknown,keys:string[])=>v!==null&&typeof v==='object'&&!Array.isArray(v)&&Object.keys(v).length===keys.length&&keys.every(k=>Object.hasOwn(v,k));
const canonical32=(s:unknown):s is string=>typeof s==='string'&&/^[A-Za-z0-9_-]{43}$/u.test(s)&&encode(bytes(s))===s&&bytes(s).length===32;
function base64(data:Uint8Array){return btoa(String.fromCharCode(...data));}
function derPart(b:Uint8Array){let i=0;while(i<b.length-1&&b[i]===0)i++;const m=b.subarray(i);return [2,m.length+((m[0]&128)?1:0),...((m[0]&128)?[0]:[]),...m];}
async function signed(key:CryptoKey,domain:string,obj:unknown){const raw=new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},key,enc.encode(domain+JSON.stringify(obj))));if(raw.length!==64)throw deny();const r=derPart(raw.subarray(0,32)),s=derPart(raw.subarray(32));return base64(Uint8Array.from([0x30,r.length+s.length,...r,...s]));}
export async function signBaselinePolicy(proposal:unknown,proof:unknown,nonce:unknown,env:BaselineSignerEnv,{now=Date.now,fetchKeys=fetchAccessKeys}:{now?:()=>number,fetchKeys?:FetchKeys}={}){
 try{
 if(env.BASELINE_POLICY_SIGNER_ENABLED!=='true'||env.SYNC_AUTHORITY_STATUS_MODE!=='production'||!env.WORKSPACE_ID||!env.BASELINE_POLICY_SIGNING_PRIVATE_JWK||!env.BASELINE_POLICY_DEVICE_PIN||!env.BASELINE_POLICY_ELIGIBILITY||!env.BASELINE_POLICY_AUTHORIZATION||!canonical32(nonce)||!exact(proof,['jwt','origin']))return null;
 const {jwt,origin}=proof as {jwt:string,origin:string};if(typeof jwt!=='string'||jwt.length>16384||typeof origin!=='string'||origin!==env.DASHBOARD_ORIGIN)return null;
 const req=new Request(origin,{headers:{'cf-access-jwt-assertion':jwt,origin}});const access=async()=>sameOriginMutation(req,env)&&await verifyOwner(req,env,{now,fetchKeys,maxTokenAgeSeconds:60})===env.ACCESS_OWNER_SUB;
 if(!await access())return null;
 const canonical=canonicalBaselineProposal(proposal,env.WORKSPACE_ID,Math.floor(now()/1000));const {trust:t,policy:p}=canonical;const c=p.capture,s=c.Scope;
 const pin=JSON.parse(env.BASELINE_POLICY_DEVICE_PIN);
 if(!baselineSourcePinMatches(canonical,pin)||p.graph_id!==env.SYNC_AUTHORITY_GRAPH_ID)return null;
 const jwk=JSON.parse(env.BASELINE_POLICY_SIGNING_PRIVATE_JWK);if(!exact(jwk,['kty','crv','x','y','d'])||jwk.kty!=='EC'||jwk.crv!=='P-256'||![jwk.x,jwk.y,jwk.d].every(canonical32))return null;
 const publicJwk={crv:'P-256',kty:'EC',x:jwk.x,y:jwk.y};const ownerFingerprint=await digest(JSON.stringify(publicJwk));
 if(!canonical32(t.receipt_fingerprint)||!canonical32(t.owner_fingerprint)||ownerFingerprint!==env.BASELINE_POLICY_OWNER_FINGERPRINT||t.owner_fingerprint!==ownerFingerprint||t.receipt_fingerprint===ownerFingerprint||!canonical32(env.BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT)||env.BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT===ownerFingerprint)return null;
 const key=await crypto.subtle.importKey('jwk',jwk,{name:'ECDSA',namedCurve:'P-256'},false,['sign']);const pub=await crypto.subtle.importKey('jwk',publicJwk,{name:'ECDSA',namedCurve:'P-256'},true,['verify']);
 // An approved backup+detached-restore policy can sign against the first
 // authorized generation before commit. Restore still requires committed
 // exact head and a current recipient proof at runtime. Restore-only
 // policy must prove an existing committed head at signing.
 const mode=p.allow_backup?'backup':'restore';
 const probe={action:'verify_policy',workspace:p.workspace,actor_node:p.node_id,dataset:'all',sender:p.node_id,receiver:p.node_id,keyId:s.KeyID,keyEpoch:c.KeyEpoch,generation:c.Generation,recoveryFingerprint:p.recovery_fingerprint,envelopeSHA256:p.envelope_sha256,mode,graphId:p.graph_id,policyEpoch:p.remote_policy_epoch};
 if(await env.BASELINE_POLICY_ELIGIBILITY.eligible(probe)!==true)return null;
 if(!await access())return null;canonicalBaselineProposal(canonical,env.WORKSPACE_ID,Math.floor(now()/1000));
 if(await env.BASELINE_POLICY_AUTHORIZATION.consume(nonce,await baselineProposalDigest(canonical),await digest(jwt))!==true)return null;
 if(!await access())return null;canonicalBaselineProposal(canonical,env.WORKSPACE_ID,Math.floor(now()/1000));
 // Check eligibility again after one-time consumption before signing.
 if(await env.BASELINE_POLICY_ELIGIBILITY.eligible(probe)!==true)return null;
 const trust=JSON.stringify({trust:t,signature:await signed(key,'wick/control-plane/baseline-trust/v1\0',t)});const policy=JSON.stringify({policy:p,signature:await signed(key,'wick/control-plane-local-baseline-policy/v1\0',p)});
 const der=await crypto.subtle.exportKey('spki',pub);if(!(der instanceof ArrayBuffer))return null;
 const owner_public_der=base64(new Uint8Array(der));
 return {trust,policy,owner_public_der};
 }catch{return null;}
}

// Separate exact physical chain provisioning, using the existing owner root.
// No baseline upload policy is refreshed or signed here.
export async function signPhysicalPolicy(proposal:unknown,proof:unknown,nonce:unknown,env:BaselineSignerEnv,{now=Date.now,fetchKeys=fetchAccessKeys}:{now?:()=>number,fetchKeys?:FetchKeys}={}){
 try{
  if(env.PHYSICAL_DELTA_OWNER_ENABLED!=='true'||env.BASELINE_POLICY_SIGNER_ENABLED!=='true'||env.SYNC_AUTHORITY_STATUS_MODE!=='production'||!env.WORKSPACE_ID||!env.BASELINE_POLICY_SIGNING_PRIVATE_JWK||!env.BASELINE_POLICY_AUTHORIZATION?.consumePhysical||!env.BASELINE_POLICY_AUTHORIZATION.retainPhysical||!env.BASELINE_POLICY_AUTHORIZATION.completePhysical||!env.CHUNK_PROGRESS||!env.KEY_ENVELOPE_REGISTRY||!canonical32(nonce)||!exact(proof,['jwt','origin']))return null;
  const {jwt,origin}=proof as {jwt:string,origin:string};if(typeof jwt!=='string'||jwt.length>16384||!origin||origin!==env.DASHBOARD_ORIGIN)return null;
  const req=new Request(origin,{headers:{'cf-access-jwt-assertion':jwt,origin}});
  const access=async()=>sameOriginMutation(req,env)&&await verifyOwner(req,env,{now,fetchKeys})===env.ACCESS_OWNER_SUB;
  if(!await access())return null;
  const p=canonicalPhysicalOwnerProposal(proposal,env.WORKSPACE_ID,Math.floor(now()/1000)),r=p.policy.remote;
  if(r.chain.graphId!==env.SYNC_AUTHORITY_GRAPH_ID)return null;
  const jwk=JSON.parse(env.BASELINE_POLICY_SIGNING_PRIVATE_JWK);
  if(!exact(jwk,['kty','crv','x','y','d'])||jwk.kty!=='EC'||jwk.crv!=='P-256'||![jwk.x,jwk.y,jwk.d].every(canonical32))return null;
  const publicJwk={crv:'P-256',kty:'EC',x:jwk.x,y:jwk.y},ownerFingerprint=await digest(JSON.stringify(publicJwk));
  if(ownerFingerprint!==env.BASELINE_POLICY_OWNER_FINGERPRINT||p.trust.owner_fingerprint!==ownerFingerprint||p.trust.receipt_fingerprint===ownerFingerprint||!canonical32(env.BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT)||env.BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT===ownerFingerprint)return null;
  const pub=await crypto.subtle.importKey('jwk',publicJwk,{name:'ECDSA',namedCurve:'P-256'},true,['verify']);
  if(!await crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},pub,physicalDER(p.trust_signature),enc.encode('wick/control-plane/baseline-trust/v1\0'+JSON.stringify(p.trust)))||
     !await crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},pub,physicalDER(p.source_signature),enc.encode('wick/control-plane-local-baseline-policy/v1\0'+JSON.stringify(p.policy.source))))return null;
  const progress=env.CHUNK_PROGRESS.getByName(env.WORKSPACE_ID),envelopes=env.KEY_ENVELOPE_REGISTRY.getByName(env.WORKSPACE_ID);
  const eligible=async()=>await progress.eligiblePhysicalPolicy(r)===true;
  if(!await eligible()||!await access())return null;
  if(!await env.BASELINE_POLICY_AUTHORIZATION.consumePhysical(nonce,await physicalProposalDigest(p),await digest(jwt)))return null;
  if(!await access()||!await eligible())return null;
  canonicalPhysicalOwnerProposal(p,env.WORKSPACE_ID,Math.floor(now()/1000));
  const c=r.chain;
  const key=await crypto.subtle.importKey('jwk',jwk,{name:'ECDSA',namedCurve:'P-256'},false,['sign']);
  const remote_signature=physicalSignatureText(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},key,enc.encode(physicalPolicyDomain+JSON.stringify(r)))));
  const {format,remote,source,receipt_public_path,local_wrapped_sha256,journal_dir,max_changed_bytes,request_interval_millis}=p.policy;
  const local={format,remote,remote_signature,source,receipt_public_path,local_wrapped_sha256,journal_dir,max_changed_bytes,request_interval_millis};
  const der=await crypto.subtle.exportKey('spki',pub);if(!(der instanceof ArrayBuffer))return null;
  const provisioning=JSON.stringify({owner_public_der:base64(new Uint8Array(der)),policy:local,signature:await signed(key,physicalLocalDomain,local)});
  const result={proposalSHA256:await physicalProposalDigest(p),workspace:c.workspace,actor_node:c.sender,provisioning};
  if(!await access()||!await eligible()||await env.BASELINE_POLICY_AUTHORIZATION.retainPhysical(nonce,result)!==true)return null;
  return completePhysicalPolicy(p,result,env,access,now);
 }catch{return null;}
}

type PhysicalOwnerProposal=ReturnType<typeof canonicalPhysicalOwnerProposal>;
async function completePhysicalPolicy(p:PhysicalOwnerProposal,result:unknown,env:BaselineSignerEnv,access:()=>Promise<boolean>,now:()=>number){
 const pd=await physicalProposalDigest(p),r=p.policy.remote,c=r.chain;
 if(!exact(result,['proposalSHA256','workspace','actor_node','provisioning'])||!env.CHUNK_PROGRESS||!env.KEY_ENVELOPE_REGISTRY||!env.BASELINE_POLICY_AUTHORIZATION?.completePhysical)return null;
 const saved=result as {proposalSHA256:string;workspace:string;actor_node:string;provisioning:string};
 if(saved.proposalSHA256!==pd||saved.workspace!==c.workspace||saved.actor_node!==c.sender||typeof saved.provisioning!=='string'||saved.provisioning.length>65536)return null;
 const body=JSON.parse(saved.provisioning);
 if(!exact(body,['owner_public_der','policy','signature']))return null;
 const {format,remote,source,receipt_public_path,local_wrapped_sha256,journal_dir,max_changed_bytes,request_interval_millis}=p.policy;
 const remote_signature=body.policy?.remote_signature,local={format,remote,remote_signature,source,receipt_public_path,local_wrapped_sha256,journal_dir,max_changed_bytes,request_interval_millis};
 if(typeof remote_signature!=='string'||! /^[A-Za-z0-9_-]{86}$/.test(remote_signature)||JSON.stringify(body.policy)!==JSON.stringify(local))return null;
 const jwk=JSON.parse(env.BASELINE_POLICY_SIGNING_PRIVATE_JWK!),publicJwk={crv:'P-256',kty:'EC',x:jwk.x,y:jwk.y};
 if(await digest(JSON.stringify(publicJwk))!==env.BASELINE_POLICY_OWNER_FINGERPRINT)return null;
 const pub=await crypto.subtle.importKey('jwk',publicJwk,{name:'ECDSA',namedCurve:'P-256'},true,['verify']);
 const der=await crypto.subtle.exportKey('spki',pub);
 if(!(der instanceof ArrayBuffer)||body.owner_public_der!==base64(new Uint8Array(der))||
 !await crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},pub,physicalDER(body.signature),enc.encode(physicalLocalDomain+JSON.stringify(local)))||
 !await crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},pub,bytes(remote_signature),enc.encode(physicalPolicyDomain+JSON.stringify(r))))return null;
 const progress=env.CHUNK_PROGRESS.getByName(c.workspace),envelopes=env.KEY_ENVELOPE_REGISTRY.getByName(c.workspace);
 const eligible=async()=>await progress.eligiblePhysicalPolicy(r)===true;
 if(!await access()||!await eligible())return null;
 canonicalPhysicalOwnerProposal(p,c.workspace,Math.floor(now()/1000));
 const scope={purpose:'delta',workspace:c.workspace,dataset:c.dataset,sender:c.sender,receiver:c.receiver,keyId:c.keyId,keyEpoch:c.keyEpoch,recoveryFingerprint:r.recoveryFingerprint,envelopeSHA256:r.deltaEnvelopeSHA256};
 if(await envelopes.initialApproved(scope)!==true)await envelopes.setPolicy(scope,true,0);
 if(await envelopes.initialApproved(scope)!==true||!await eligible()||!await access()||await progress.installPhysicalPolicy(r,remote_signature)!==true)return null;
 if(await env.BASELINE_POLICY_AUTHORIZATION.completePhysical(pd,saved)!==true)return null;
 return saved;
}
// Resume cannot sign a new proposal. It can only retry installation of the
// exact already-signed package retained under the consumed owner witness.
export async function resumePhysicalPolicy(proposal:unknown,proof:unknown,env:BaselineSignerEnv,{now=Date.now,fetchKeys=fetchAccessKeys}:{now?:()=>number,fetchKeys?:FetchKeys}={}){
 try{
  if(env.PHYSICAL_DELTA_OWNER_ENABLED!=='true'||env.BASELINE_POLICY_SIGNER_ENABLED!=='true'||env.SYNC_AUTHORITY_STATUS_MODE!=='production'||!env.WORKSPACE_ID||!env.BASELINE_POLICY_AUTHORIZATION?.readPhysicalPrepared||!exact(proof,['jwt','origin']))return null;
  const {jwt,origin}=proof as {jwt:string,origin:string};if(typeof jwt!=='string'||jwt.length>16384||!origin||origin!==env.DASHBOARD_ORIGIN)return null;
  const req=new Request(origin,{headers:{'cf-access-jwt-assertion':jwt,origin}}),access=async()=>sameOriginMutation(req,env)&&await verifyOwner(req,env,{now,fetchKeys})===env.ACCESS_OWNER_SUB;
  const p=canonicalPhysicalOwnerProposal(proposal,env.WORKSPACE_ID,Math.floor(now()/1000));
  if(p.policy.remote.chain.graphId!==env.SYNC_AUTHORITY_GRAPH_ID||!await access())return null;
  const saved=await env.BASELINE_POLICY_AUTHORIZATION.readPhysicalPrepared(await physicalProposalDigest(p));
  return completePhysicalPolicy(p,saved,env,access,now);
 }catch{return null;}
}

// Only independently reviewed public pins and exact source baseline evidence.
// This cannot sign a backup policy, record mapping or data grant. The later
// exact mapping still requires the existing passkey ceremony.
import {matchesSuccessorScope,successorDecisionMatches,validJoinSuccessorIntent} from "../worker/src/join-successor.ts";
import type {JoinSuccessorIntent} from "../worker/src/join-successor.ts";
type SuccessorContext={intent:JoinSuccessorIntent;
    old:DatabaseJoinDecision;
    recipient:JoinRecipient};
type ResumeContext={intent:JoinResumeIntent,recipient:JoinRecipient};
export async function signSourceJoinTrust(decision:DatabaseJoinDecision,proof:unknown,env:BaselineSignerEnv,{now=
    Date.now,fetchKeys=fetchAccessKeys,resume,successor}:{now?:()=>number,fetchKeys?:FetchKeys,resume?:ResumeContext,
    successor?:SuccessorContext}={}):Promise<SignedSourceJoinTrust|null>{
 try{
  if(env.BASELINE_JOIN_TRUST_SIGNER_ENABLED!=='true'||env.BASELINE_POLICY_SIGNER_ENABLED!=='true'||env.SYNC_AUTHORITY_STATUS_MODE!=='production'||!env.BASELINE_POLICY_SIGNING_PRIVATE_JWK||!env.BASELINE_POLICY_DEVICE_PIN||!env.JOIN_SOURCE_BOOTSTRAP_PINS||!env.JOIN_SOURCE_BASELINE_EVIDENCE)return null;
  const passkeyRequired=env.JOIN_PASSKEY_REQUIRED==='true';
  // Automatic resume (owner auto-approve window): no owner JWT; the Security
  // grant is spent once via consumeSigner below, for a resume only.
  const auto=isJoinAutoProof(proof)&&!!resume&&!successor&&passkeyRequired&&!!env.JOIN_INVITATION_AUTHORIZATION;
  if(!auto&&!(passkeyRequired?exact(proof,['jwt','origin','joinPasskey'])&&!!env.JOIN_INVITATION_AUTHORIZATION:exact(proof,['jwt','origin'])))return null;
  const {jwt,origin}=(auto?{jwt:'',origin:env.DASHBOARD_ORIGIN}:proof) as {jwt:string,origin:string};if(!auto&&(typeof jwt!=='string'||jwt.length>16384||origin!==env.DASHBOARD_ORIGIN||!origin))return null;
  const request=new Request(origin||'https://invalid.invalid',{headers:{'cf-access-jwt-assertion':jwt,origin}}),access=async()=>auto||sameOriginMutation(request,env)&&await verifyOwner(request,env,{now,fetchKeys,...(passkeyRequired?{}:{maxTokenAgeSeconds:60})})===env.ACCESS_OWNER_SUB;
  if(!await access()||decision.workspace!==env.WORKSPACE_ID||decision.graphId!==env.SYNC_AUTHORITY_GRAPH_ID)return null;
  const resumeValid=async()=>!!resume&&passkeyRequired&&!!env.JOIN_RECIPIENT_IDENTITY&&validResumeJoinIntent(resume.intent,env.WORKSPACE_ID!,env.SYNC_AUTHORITY_GRAPH_ID!,now())&&sameResumeJoinIntent(resume.intent,decision,resume.recipient)&&await env.JOIN_RECIPIENT_IDENTITY.verifyRecipient(decision,resume.recipient)===true;
  const successorValid = async () =>
    !!successor &&
    !resume &&
    env.REBASELINE_OWNER_APPROVAL_ENABLED === 'true' &&
    passkeyRequired &&
    !!env.JOIN_RECIPIENT_IDENTITY &&
    validJoinSuccessorIntent(
      successor.intent,
      env.WORKSPACE_ID!,
      env.SYNC_AUTHORITY_GRAPH_ID!,
      now(),
    ) &&
    successorDecisionMatches(successor.intent, decision) &&
    (await env.JOIN_RECIPIENT_IDENTITY.verifyRecipient(successor.old, successor.recipient)) === true
  const delegated = resume ?? successor
  const delegationValid = () => (successor ? successorValid() : resumeValid())
  if (
    delegated
      ? !(await delegationValid())
      : !joinStepExpiryOK(decision.expiresAt, now())
  )
    return null
  const intent={workspace:decision.workspace,sourceNode:decision.sourceNode,dataset:decision.dataset,strategy:decision.strategy,graphId:decision.graphId,ticketHash:decision.ticketHash,expiresAt:decision.expiresAt};
  if(!parseJoinDecision(decision,intent))return null;
  const bundle=await joinBootstrapToken(env.JOIN_SOURCE_BOOTSTRAP_PINS,decision);
    if(!bundle||successor&&!await joinBootstrapToken(env.JOIN_SOURCE_BOOTSTRAP_PINS,successor.old))return null;
  const p=JSON.parse(env.BASELINE_POLICY_DEVICE_PIN),evidence=async()=>{
   const e=await env.JOIN_SOURCE_BASELINE_EVIDENCE!.evidence(decision.workspace,decision.sourceNode,decision.dataset,decision.graphId);
   if(!e||e.workspace!==decision.workspace||e.sourceNode!==decision.sourceNode||e.graphId!==decision.graphId||
     e.dataset!==decision.dataset||e.manifestDigest!==decision.manifestDigest||
     e.receiptDigest!==decision.receiptDigest||e.generation!==decision.generation||e.keyEpoch!==decision.keyEpoch||
     e.recoveryFingerprint!==p.recovery_fingerprint)return null;
   if(e.workspaceRecoveryKeyId?.startsWith("rb-data-")){
    if(env.REBASELINE_OWNER_APPROVAL_ENABLED!=="true"||!env.OWNER_POLICY_STEPUP_STATE||
      !matchesActiveRebaselineJoinPin(e,
        await env.OWNER_POLICY_STEPUP_STATE.getByName(decision.workspace).activeRebaselineJoinPin(activeRebaselineJoinScope(e))))return null;
   }
   if(successor&&!matchesSuccessorScope(successor.intent,successor.old,successor.recipient,e,now()))return null;
   return e;
  };
  if(p.node_id!==decision.sourceNode||p.graph_id!==decision.graphId||!(/^[a-f0-9]{64}$/u.test(p.recovery_fingerprint))||typeof p.transport_endpoint!=='string')return null;
  const machine=new URL(p.transport_endpoint);if(machine.protocol!=='https:'||machine.pathname!=='/v1/chunks'||machine.username||machine.password||machine.search||machine.hash)return null;
  const first=await evidence();if(!first)return null;
  const jwk=JSON.parse(env.BASELINE_POLICY_SIGNING_PRIVATE_JWK);if(!exact(jwk,['kty','crv','x','y','d'])||jwk.kty!=='EC'||jwk.crv!=='P-256'||![jwk.x,jwk.y,jwk.d].every(canonical32))return null;
  const publicJwk={crv:'P-256',kty:'EC',x:jwk.x,y:jwk.y},ownerFingerprint=await digest(JSON.stringify(publicJwk));
  if(ownerFingerprint!==env.BASELINE_POLICY_OWNER_FINGERPRINT||!canonical32(env.BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT)||env.BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT===ownerFingerprint)return null;
  const owner=await crypto.subtle.importKey('jwk',publicJwk,{name:'ECDSA',namedCurve:'P-256'},true,['verify']),der=await crypto.subtle.exportKey('spki',owner);if(!(der instanceof ArrayBuffer))return null;const ownerDER=encode(new Uint8Array(der));
  if(Object.values(bundle.pins).includes(ownerDER))return null;
  for(const pin of Object.values(bundle.pins)){
   const imported=await crypto.subtle.importKey('spki',bytes(pin),{name:'ECDSA',namedCurve:'P-256'},true,['verify']),jwk=await crypto.subtle.exportKey('jwk',imported) as JsonWebKey,fp=await digest(JSON.stringify({crv:jwk.crv,kty:jwk.kty,x:jwk.x,y:jwk.y}));
   if([ownerFingerprint,env.BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT,p.receipt_fingerprint].includes(fp))return null;
  }
  const key=await crypto.subtle.importKey('jwk',jwk,{name:'ECDSA',namedCurve:'P-256'},false,['sign']);
  if(!await access()||!await evidence()||(delegated?!(await delegationValid()):decision.expiresAt<=now()))return null;
  if(passkeyRequired&&await env.JOIN_INVITATION_AUTHORIZATION!.consumeSigner(delegated?delegated.intent:intent,proof)!==true)return null;
  if(delegated&&(!await access()||!await evidence()||!await delegationValid()))return null;
  const issuedAt=now();
  const claims={decision:bundle.decision,pins:bundle.pins,sourceRecoveryFingerprint:first.recoveryFingerprint,
      origin:machine.origin,issuedAt,expiresAt:delegated?joinStepExpiry(issuedAt):decision.expiresAt+JOIN_CEREMONY_MS,...(delegated?{
        resume:{recipientNode:delegated.recipient.nodeId,recipientFingerprint:delegated.recipient.fingerprint,
          recoveryFingerprint:delegated.recipient.recoveryFingerprint}}:{})};
  return {claims,signature:await signed(key,delegated?'wick/control-plane/source-join-resume-trust/v1\0':
      'wick/control-plane/source-join-trust/v1\0',claims)};
 }catch{return null;}
}
