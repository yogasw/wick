import {parseRebaselineReference} from "../../sync/rebaseline-owner-view.ts";
import {canonicalPhysicalOwnerProposal,physicalProposalDigest} from "../../sync/physical-owner-contract.ts";
// Optional integration seam for the existing Gate owner wrapper. It is NOT
// mounted by default and cannot be reached through machine ingress.
import {verifyOwner,sameOriginMutation} from "./auth.ts";
import type {VerifyOwnerOptions} from "./auth.ts";
import type {WorkerEnv} from "./types.ts";
import {notifyOwnerApproval} from "./wake.ts";
import {canonicalMappingProposal} from "../../sync/logical-mapping-registry.ts";
import type {MappingOwnerProposal} from "../../sync/logical-mapping-registry.ts";
import {canonicalRegistrationProposal,canonicalRegistrationView,kmsPolicyKind} from "../../kms/approvals.ts";
import {canonicalBaselineProposal} from "../../sync/baseline-policy-contract.ts";
import {canonicalWorkspaceRecoveryDeposit,configuredWorkspaceRecoveryDeposits,isWorkspaceRecoveryDeposit,workspaceRecoveryDepositStatuses} from "../../sync/workspace-recovery-deposit-contract.ts";
import type {WorkspaceRecoveryDepositStatus} from "../../sync/workspace-recovery-deposit-contract.ts";
interface Env extends WorkerEnv{
  GATE_OWNER_POLICY_STEPUP_ENABLED?:string;
  GATE_KMS_UNLOCK_POLICY_ENABLED?:string;
  GATE_BACKUP_SETUP_PROPOSALS?:string;
  GATE_WORKSPACE_RECOVERY_DEPOSIT_ENABLED?:string;
  GATE_WORKSPACE_RECOVERY_DEPOSIT_PROPOSALS?:string;
  OWNER_POLICY_STEPUP?:WorkerEnv["OWNER_POLICY_STEPUP"];
}
const paths=new Set(["/v1/owner/policy/challenge","/v1/owner/policy/commit","/v1/owner/policy/setup","/v1/owner/policy/resume","/v1/owner/policy/mappings","/v1/owner/policy/kms-registration","/v1/owner/policy/workspace-recovery","/v1/owner/policy/physical"]);
const deviceReads=new Set(["/v1/owner/policy/kms-registration","/v1/owner/policy/workspace-recovery","/v1/owner/policy/physical"]);
const generalReads=new Set(["/v1/owner/policy/setup","/v1/owner/policy/mappings"]);
const policyWrites=new Set(["/v1/owner/policy/challenge","/v1/owner/policy/commit","/v1/owner/policy/resume"]);
function exactOwnerNode(url:URL):string|null{
  const node=url.searchParams.get("node");
  return node&&/^[A-Za-z0-9_-]{1,64}$/u.test(node)&&url.search==="?node="+node?node:null;
}
// Shared outer-wrapper match, not an authorization check. All accepted
// requests still pass exact owner Access/passkey validation in the handler.
export function ownerPolicyRoute(request:Request,origin:unknown):boolean{
  const url=new URL(request.url);
  if(url.origin!==origin)return false;
  if(request.method==="GET"&&deviceReads.has(url.pathname))return exactOwnerNode(url)!==null&&request.url===url.origin+url.pathname+url.search;
  return request.url===url.origin+url.pathname&&(
    request.method==="GET"&&generalReads.has(url.pathname)||request.method==="POST"&&policyWrites.has(url.pathname));
}
const headers={"content-type":"application/json","cache-control":"private, no-store","x-content-type-options":"nosniff"};
const reply=(status:number,result:unknown)=>Response.json(result,{status,headers});
const exact=(v:unknown,keys:string[])=>v!==null&&typeof v==="object"&&!Array.isArray(v)&&Object.keys(v).length===keys.length&&keys.every(k=>Object.hasOwn(v,k));
async function read(request:Request){
  const limit=65536,reader=request.body?.getReader();
  if(!reader)throw Error("invalid_body");
  const buffer=new Uint8Array(limit);let length=0;
  try{while(true){const part=await reader.read();if(part.done)break;if(length+part.value.length>limit){await reader.cancel();throw Error("too_large");}buffer.set(part.value,length);length+=part.value.length;}}
  finally{reader.releaseLock();}
  return JSON.parse(new TextDecoder("utf-8",{fatal:true}).decode(buffer.subarray(0,length)));
}
// Only exact bounded public proposals supplied by trusted deployment configuration.
function configuredProposals(env:Env){
 if(!env.GATE_BACKUP_SETUP_PROPOSALS)return [];
 if(env.GATE_BACKUP_SETUP_PROPOSALS.length>65536||!env.WORKSPACE_ID)throw Error("invalid_proposal_config");
 const raw=JSON.parse(env.GATE_BACKUP_SETUP_PROPOSALS);
 if(!Array.isArray(raw)||raw.length>16)throw Error("invalid_proposal_config");
 return raw.map(p=>canonicalBaselineProposal(p,env.WORKSPACE_ID!));
}
function signedResult(result:unknown,proposal:any){
 if(!exact(result,["trust","policy","owner_public_der"]))throw Error("invalid_response");
 const r=result as {trust:unknown,policy:unknown,owner_public_der:unknown};
 const b64=(v:unknown,max:number):v is string=>typeof v==="string"&&v.length>0&&v.length<=max&&/^[A-Za-z0-9+/]+={0,2}$/u.test(v)&&v.length%4===0;
 if(typeof r.trust!=="string"||r.trust.length>8192||typeof r.policy!=="string"||r.policy.length>8192||!b64(r.owner_public_der,1024))throw Error("invalid_response");
 const t=JSON.parse(r.trust),p=JSON.parse(r.policy);
 const sorted=(v:unknown):unknown=>Array.isArray(v)?v.map(sorted):v&&typeof v==="object"?Object.fromEntries(Object.entries(v).sort(([a],[b])=>a<b?-1:a>b?1:0).map(([k,x])=>[k,sorted(x)])):v;
 const same=(a:unknown,b:unknown)=>JSON.stringify(sorted(a))===JSON.stringify(sorted(b));
 if(!exact(t,["trust","signature"])||!exact(p,["policy","signature"])||!b64(t.signature,128)||!b64(p.signature,128)||!same(t.trust,proposal?.trust)||!same(p.policy,proposal?.policy))throw Error("invalid_response");
 return {trust:r.trust,policy:r.policy,owner_public_der:r.owner_public_der};
}
function setupStatus(raw:unknown,proposal:unknown){
 if(!exact(raw,["envelopeApproved","scopeApproved","signed","blocked","approval"]))throw Error("invalid_status");
 const s=raw as {envelopeApproved:unknown,scopeApproved:unknown,signed:unknown,blocked:unknown,approval:unknown};
 if(typeof s.envelopeApproved!=="boolean"||typeof s.scopeApproved!=="boolean"||typeof s.blocked!=="boolean"||!["none","active","expired"].includes(s.approval as string)||(s.scopeApproved&&!s.envelopeApproved)||(s.signed!==null&&!s.scopeApproved))throw Error("invalid_status");
 return {envelopeApproved:s.envelopeApproved,scopeApproved:s.scopeApproved,blocked:s.blocked,approval:s.approval,signed:s.signed===null?null:signedResult(s.signed,proposal)};
}
async function mappingCandidates(env:Env){
 if(env.GATE_LOGICAL_MAPPING_SETUP_ENABLED!=="true"||!env.WORKSPACE_ID||!env.LOGICAL_MAPPING_CANDIDATES)throw Error("mapping_setup_unavailable");
 const raw=await env.LOGICAL_MAPPING_CANDIDATES.candidates(env.WORKSPACE_ID);if(!Array.isArray(raw)||raw.length>64)throw Error("invalid_mapping_candidates");
 return raw.map(r=>{if(!exact(r,["proposal","expiresAt"])||!Number.isSafeInteger(r.expiresAt))throw Error("invalid_mapping_candidate");return {proposal:canonicalMappingProposal(r.proposal,env.WORKSPACE_ID!),expiresAt:r.expiresAt};});
}
function mappingSignedResult(raw:unknown,proposal:MappingOwnerProposal){
 if(!exact(raw,["approval","signature","grantPublicDER","recoveryPublic"]))throw Error("invalid_mapping_receipt");
 const r=raw as {approval:unknown,signature:unknown,grantPublicDER:unknown,recoveryPublic:unknown};
 if(typeof r.signature!=="string"||!/^[A-Za-z0-9_-]{86}$/u.test(r.signature)||JSON.stringify(canonicalMappingProposal({approval:r.approval,grantPublicDER:r.grantPublicDER,recoveryPublic:r.recoveryPublic},proposal.approval.workspace))!==JSON.stringify(proposal))throw Error("invalid_mapping_receipt");
 return {approval:proposal.approval,signature:r.signature,grantPublicDER:proposal.grantPublicDER,recoveryPublic:proposal.recoveryPublic};
}
export async function ownerPolicyStepUpHTTP(request:Request,env:Env,verifyOptions:VerifyOwnerOptions={}):Promise<Response|null>{
  const url=new URL(request.url);
  if(!paths.has(url.pathname))return null;
  if(env.GATE_OWNER_POLICY_STEPUP_ENABLED!=="true"||!env.OWNER_POLICY_STEPUP||url.origin!==env.DASHBOARD_ORIGIN||!ownerPolicyRoute(request,env.DASHBOARD_ORIGIN))return reply(404,{error:"not_found"});
 if(url.pathname==="/v1/owner/policy/kms-registration"){
   if(request.method!=="GET"||env.GATE_KMS_REGISTRATION_ENABLED!=="true"||
     !env.OWNER_POLICY_STEPUP.registrationCandidate)return reply(404,{error:"not_found"});
   if(!await verifyOwner(request,env,verifyOptions))return reply(403,{error:"owner_reauth"});
   const node=exactOwnerNode(url);
   if(!node)return reply(400,{error:"invalid_request"});
   try{
     const proof={jwt:request.headers.get("cf-access-jwt-assertion"),origin:env.DASHBOARD_ORIGIN};
     const result=await env.OWNER_POLICY_STEPUP.registrationCandidate(node,proof);
     return reply(200,canonicalRegistrationView(result,env.WORKSPACE_ID!,node));
   }catch{return reply(503,{error:"registration_unavailable"});}
 }
 if(url.pathname==="/v1/owner/policy/workspace-recovery"){
   if(request.method!=="GET"||env.GATE_WORKSPACE_RECOVERY_DEPOSIT_ENABLED!=="true"||
     !env.OWNER_POLICY_STEPUP.workspaceRecoveryDepositStatus||!env.WORKSPACE_ID)return reply(404,{error:"not_found"});
   if(!await verifyOwner(request,env,verifyOptions))return reply(403,{error:"owner_reauth"});
   const node=exactOwnerNode(url);
   if(!node)return reply(400,{error:"invalid_request"});
   try{
     const proposals=configuredWorkspaceRecoveryDeposits(env.GATE_WORKSPACE_RECOVERY_DEPOSIT_PROPOSALS,env.WORKSPACE_ID);
     const proposal=proposals.find(p=>p.scope.sender===node);
     if(!proposal)return reply(200,{proposal:null,status:"not-configured"});
     const proof={jwt:request.headers.get("cf-access-jwt-assertion"),origin:env.DASHBOARD_ORIGIN};
     const status=await env.OWNER_POLICY_STEPUP.workspaceRecoveryDepositStatus(proposal,proof);
     if(!workspaceRecoveryDepositStatuses.has(status as WorkspaceRecoveryDepositStatus))throw Error("invalid_status");
     return reply(200,{proposal,status});
   }catch{return reply(503,{error:"workspace_recovery_unavailable"});}
 }
 if(url.pathname==="/v1/owner/policy/physical"){
   if(request.method!=="GET"||env.GATE_PHYSICAL_DELTA_OWNER_ENABLED!=="true"||!env.OWNER_POLICY_STEPUP.physicalCandidate||!env.WORKSPACE_ID)return reply(404,{error:"not_found"});
   if(!await verifyOwner(request,env,verifyOptions))return reply(403,{error:"owner_reauth"});
   const node=exactOwnerNode(url);if(!node)return reply(400,{error:"invalid_request"});
   try{
    const proof={jwt:request.headers.get("cf-access-jwt-assertion"),origin:env.DASHBOARD_ORIGIN},raw=await env.OWNER_POLICY_STEPUP.physicalCandidate(node,proof) as {proposal:unknown;status:string};
    if(!raw||!["not-configured","awaiting-owner","pending","prepared","approved","scope-conflict"].includes(raw.status))throw Error("physical_unavailable");
    const proposal=raw.proposal===null?null:canonicalPhysicalOwnerProposal(raw.proposal,env.WORKSPACE_ID);
    if(proposal&&proposal.policy.source.node_id!==node)throw Error("physical_unavailable");
    return reply(200,{proposal,status:raw.status});
   }catch{return reply(503,{error:"physical_unavailable"});}
 }
 if(url.pathname==="/v1/owner/policy/mappings"){
   if(request.method!=="GET"||!await verifyOwner(request,env,verifyOptions))return reply(403,{error:"owner_reauth"});
   try{return reply(200,{candidates:await mappingCandidates(env)});}catch{return reply(503,{error:"mapping_setup_unavailable"});}
 }
 if(url.pathname==="/v1/owner/policy/setup"){
   if(request.method!=="GET")return reply(405,{error:"method_not_allowed"});
   if(!await verifyOwner(request,env,verifyOptions))return reply(403,{error:"owner_reauth"});
   // A missing status RPC is a deployment gap, not an expired owner session.
   if(!env.OWNER_POLICY_STEPUP.status)return reply(503,{error:"setup_status_rpc_missing"});
   let configured:ReturnType<typeof configuredProposals>;
   try{configured=configuredProposals(env);}catch{return reply(503,{error:"setup_proposal_config_invalid"});}
   const proof={jwt:request.headers.get("cf-access-jwt-assertion"),origin:env.DASHBOARD_ORIGIN};
   // One proposal whose status cannot be read must not hide the others: each
   // row carries its own fixed error code instead of failing the whole card.
   const proposals=await Promise.all(configured.map(async proposal=>{
     let raw:unknown;
     try{raw=await env.OWNER_POLICY_STEPUP!.status!("setup",proposal,proof);}catch{return {proposal,status:null,error:"setup_status_rpc_failed"};}
     try{return {proposal,status:setupStatus(raw,proposal)};}catch(e){
       const code=e instanceof Error&&["invalid_status","invalid_response"].includes(e.message)?"setup_status_"+e.message:"setup_status_malformed";
       return {proposal,status:null,error:code};
     }
   }));
   return reply(200,{proposals});
 }
 if(request.method!=="POST")return reply(404,{error:"not_found"});
 if(env.DASHBOARD_MODE!==undefined&&env.DASHBOARD_MODE!=="manage")return reply(403,{error:"read_only"});
  if(!sameOriginMutation(request,env)||!await verifyOwner(request,env,verifyOptions))return reply(403,{error:"owner_reauth"});
  try{
    if(request.headers.get("content-type")!=="application/json")return reply(400,{error:"invalid_request"});
    const input=await read(request);
    const commit=url.pathname.endsWith("/commit"),resume=url.pathname.endsWith("/resume");
    if(!exact(input,commit?["kind","proposal","assertion"]:["kind","proposal"])||!["chunk","envelope","baseline",
      "setup","logical-mapping","kms-unlock","kms-manual","kms-register","physical",
      "rebaseline","rebaseline-continuation"].includes(input.kind))return reply(400,{error:"invalid_request"});
    if((input.kind==="kms-unlock"||input.kind==="kms-manual")&&env.GATE_KMS_UNLOCK_POLICY_ENABLED!=="true")return reply(404,{error:"not_found"});
    if(input.kind==="kms-register"&&(env.GATE_KMS_REGISTRATION_ENABLED!=="true"||env.GATE_KMS_UNLOCK_POLICY_ENABLED!=="true"))return reply(404,{error:"not_found"});
    if(resume&&input.kind!=="setup"&&input.kind!=="physical"&&input.kind!=="rebaseline")return reply(400,{error:"invalid_request"});
    // Exact KMS, mapping and initial configured custody use fresh passkeys.
    // All other policy writes retain their original fresh Access requirement.
    const proof={jwt:request.headers.get("cf-access-jwt-assertion"),origin:request.headers.get("origin")};
    const deposit=env.GATE_WORKSPACE_RECOVERY_DEPOSIT_ENABLED==="true"&&
      isWorkspaceRecoveryDeposit(input.kind,input.proposal,env.WORKSPACE_ID);
    if(deposit){
      const proposal=canonicalWorkspaceRecoveryDeposit(input.proposal,env.WORKSPACE_ID!);
      if(!env.OWNER_POLICY_STEPUP.workspaceRecoveryDepositStatus||
        !configuredWorkspaceRecoveryDeposits(env.GATE_WORKSPACE_RECOVERY_DEPOSIT_PROPOSALS,env.WORKSPACE_ID!).some(p=>JSON.stringify(p)===JSON.stringify(proposal)))return reply(403,{error:"workspace_recovery_not_configured"});
      if(await env.OWNER_POLICY_STEPUP.workspaceRecoveryDepositStatus(proposal,proof)!=="ready")return reply(409,{error:"workspace_recovery_not_ready"});
    }
    if(input.kind!=="physical"&&input.kind!=="rebaseline"&&input.kind!=="rebaseline-continuation"&&!kmsPolicyKind(input.kind)&&!deposit&&
      !(input.kind==="logical-mapping"&&env.GATE_JOIN_PASSKEY_REQUIRED==="true")&&!await verifyOwner(request,env,{
        ...verifyOptions,maxTokenAgeSeconds:60}))return reply(403,{error:"owner_reauth"});
    if(input.kind==="physical"){
      if(env.GATE_PHYSICAL_DELTA_OWNER_ENABLED!=="true"||!env.OWNER_POLICY_STEPUP.physicalCandidate||!env.WORKSPACE_ID)return reply(404,{error:"not_found"});
      const p=canonicalPhysicalOwnerProposal(input.proposal,env.WORKSPACE_ID);
      const candidate=await env.OWNER_POLICY_STEPUP.physicalCandidate(p.policy.source.node_id,proof) as {proposal:unknown;status:string};
      if(!candidate||JSON.stringify(candidate.proposal)!==JSON.stringify(p)||!["awaiting-owner","pending","prepared","approved"].includes(candidate.status))return reply(403,{error:"physical_not_pending"});
    }
    if(input.kind==="logical-mapping"){
      const p=canonicalMappingProposal(input.proposal,env.WORKSPACE_ID!);
      if(!(await mappingCandidates(env)).some(x=>JSON.stringify(x.proposal)===JSON.stringify(p)))return reply(403,{error:"mapping_not_pending"});
    }
    if(input.kind==="setup"){
      const p=canonicalBaselineProposal(input.proposal,env.WORKSPACE_ID!);
      if(!configuredProposals(env).some(x=>JSON.stringify(x)===JSON.stringify(p)))return reply(403,{error:"setup_not_configured"});
    }
    let ref:ReturnType<typeof parseRebaselineReference>|null=null;
    const continuation=input.kind==="rebaseline-continuation";
    if(input.kind==="rebaseline"||continuation){try{ref=parseRebaselineReference(input.proposal);
          }catch{return reply(400,{error:"invalid_request"});
          }}
    if(ref&&continuation&&(env.GATE_REBASELINE_OWNER_SETUP_ENABLED!=="true"||typeof env.OWNER_POLICY_STEPUP.continuationBegin!=="function"||typeof env.OWNER_POLICY_STEPUP.continuationFinish!=="function"))return reply(404,{error:"not_found"});
    if(ref&&!continuation&&(env.GATE_REBASELINE_OWNER_SETUP_ENABLED!=="true"||
      typeof env.OWNER_POLICY_STEPUP.rebaselineBegin!=="function"||
      typeof env.OWNER_POLICY_STEPUP.rebaselineFinish!=="function"||
      typeof env.OWNER_POLICY_STEPUP.rebaselineStatus!=="function"||
      typeof env.OWNER_POLICY_STEPUP.rebaselineOverview!=="function"))return reply(404,{error:"not_found"});
    const result=ref&&continuation?(commit?await env.OWNER_POLICY_STEPUP.continuationFinish!(ref,proof,input.assertion):await env.OWNER_POLICY_STEPUP.continuationBegin!(ref,proof)):ref?(resume?await env.OWNER_POLICY_STEPUP.rebaselineStatus!(ref,proof):commit?
      await env.OWNER_POLICY_STEPUP.rebaselineFinish!(ref,proof,input.assertion):await env.OWNER_POLICY_STEPUP.rebaselineBegin!(ref,proof)):
      resume?await env.OWNER_POLICY_STEPUP.resume?.(input.kind,input.proposal,proof):commit?
        await env.OWNER_POLICY_STEPUP.finish(input.kind,input.proposal,proof,input.assertion):
        await env.OWNER_POLICY_STEPUP.begin(input.kind,input.proposal,proof);
    if(!result)return reply(403,{error:"stepup_denied"});
    if(ref&&continuation&&commit){
      const r=result as Record<string,unknown>,hash=/^[a-f0-9]{64}$/u;
      if(!exact(r,["status","operationId","preparationSHA256","proposalSHA256","continuationGrantSHA256","targetSchemaSHA256","expiresAt"])||
        r.status!=="approved"||r.operationId!==ref.operationId||r.proposalSHA256!==ref.proposalSHA256||
        ![r.preparationSHA256,r.continuationGrantSHA256,r.targetSchemaSHA256].every(v=>typeof v==="string"&&hash.test(v))||
        !Number.isSafeInteger(r.expiresAt)||Number(r.expiresAt)<=Math.floor(Date.now()/1000)||Number(r.expiresAt)>Math.floor(Date.now()/1000)+300)throw Error("rebaseline_unavailable");
      return reply(200,{status:"approved",operationId:r.operationId,preparationSHA256:r.preparationSHA256,proposalSHA256:r.proposalSHA256,continuationGrantSHA256:r.continuationGrantSHA256,targetSchemaSHA256:r.targetSchemaSHA256,expiresAt:r.expiresAt});
    }
    if(ref&&(commit||resume)){
      const r=result as Record<string,unknown>;
        if(!exact(r,["status","operationId","proposalSHA256"])||r.status!=="approved"||r.operationId!==ref.operationId||
        r.proposalSHA256!==ref.proposalSHA256)throw Error("rebaseline_unavailable");
      await notifyOwnerApproval(env,ref.sourceNode,"rebaseline",ref.proposalSHA256);
      return reply(200,{status:"approved",operationId:ref.operationId,proposalSHA256:ref.proposalSHA256});
    }
    // Allowlist all returned fields instead of forwarding private provider
    // diagnostics, Access proof, keys or policy records.
    if(input.kind==="physical"&&(commit||resume)){
      const p=canonicalPhysicalOwnerProposal(input.proposal,env.WORKSPACE_ID!),r=result as Record<string,unknown>;
      if(!r||Object.keys(r).length!==4||r.proposalSHA256!==await physicalProposalDigest(p)||r.actor_node!==p.policy.source.node_id||r.workspace!==env.WORKSPACE_ID||typeof r.provisioning!=="string"||r.provisioning.length>65536)throw Error("physical_unavailable");
      // Owner dashboard receives status only. Native signed package is
      // delivered through the exact proof-bound machine identity route.
      await notifyOwnerApproval(env,p.policy.source.node_id,"physical",String(r.proposalSHA256));
      return reply(200,{status:"approved",proposalSHA256:r.proposalSHA256});
    }
    if(resume){if(input.kind!=="setup")return reply(400,{error:"invalid_request"});return reply(200,setupStatus(result,input.proposal));}
    if(commit){
      if(input.kind==="setup")return reply(200,setupStatus(result,input.proposal));
      if(input.kind==="baseline")return reply(200,signedResult(result,input.proposal));
      if(input.kind==="logical-mapping"){
        const approved=mappingSignedResult(result,canonicalMappingProposal(input.proposal,env.WORKSPACE_ID!));
        await notifyOwnerApproval(env,approved.approval.node,"logical-mapping",approved.approval.policySHA256);
        return reply(200,approved);
      }
      if(input.kind==="kms-register"){
        const expected=canonicalRegistrationProposal(input.proposal,env.WORKSPACE_ID!).expectedGeneration+1;
        if(!exact(result,["generation"])||(result as Record<string,unknown>).generation!==expected)throw Error("invalid_response");
        return reply(200,{generation:expected});
      }
      if(input.kind==="kms-manual"){if(!exact(result,["approved"])||typeof (result as Record<string,unknown>).approved!=="boolean")throw Error("invalid_response");return reply(200,{approved:(result as Record<string,unknown>).approved});}
      if(deposit&&(!exact(result,["revision"])||(result as Record<string,unknown>).revision!==1))throw Error("invalid_response");
      const field=input.kind==="chunk"?"epoch":"revision";
      if(!exact(result,[field])||!Number.isSafeInteger((result as Record<string,unknown>)[field]))throw Error("invalid_response");
      return reply(200,{[field]:(result as Record<string,unknown>)[field]});
    }
    if(!exact(result,["challenge","rpId","allowCredentials","userVerification","timeout"]))throw Error("invalid_response");
    const r=result as {challenge:string,rpId:string,allowCredentials:unknown[],userVerification:string,timeout:number};
    if(!/^[A-Za-z0-9_-]{43}$/u.test(r.challenge)||r.rpId!==url.hostname||r.userVerification!=="required"||
      r.timeout!==45000||!Array.isArray(r.allowCredentials)||r.allowCredentials.length!==1||!exact(r.allowCredentials[0],["type","id"]))throw Error("invalid_response");
    const cred=r.allowCredentials[0] as {type:string,id:string};
    if(cred.type!=="public-key"||typeof cred.id!=="string"||!/^[A-Za-z0-9_-]{1,1366}$/u.test(cred.id))throw Error("invalid_response");
    return reply(200,{challenge:r.challenge,rpId:r.rpId,allowCredentials:[{type:"public-key",id:cred.id}],userVerification:"required",timeout:45000});
  }catch{return reply(503,{error:"stepup_unavailable"});}
}
