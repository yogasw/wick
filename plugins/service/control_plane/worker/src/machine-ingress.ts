import {validatorModeMatches,sameNodeValidatorMode,sameNodeValidationEnabled,rebaselinePairAllowed} from "../../sync/rebaseline-same-node.ts";
import {parseRebaselineCandidateAckIntent,parseRebaselineCandidateAck} from "../../sync/rebaseline-candidate-ack.ts";
import {decodeRebaselineRPC} from "../../sync/rebaseline-rpc.ts";
import {parseManifest} from "../../sync/chunk-progress.ts";
import {canonicalRebaselineProposal,rebaselineProposalSHA256,type SignedRebaselineApproval} from "../../sync/rebaseline-approval.ts";
import {canonicalRebaselineActivationBody} from "../../sync/rebaseline-activation.ts";
import {physicalHex} from "../../sync/physical-delta-policy.ts";
import {goJSON} from '../../sync/logical-apply-permit.ts';
import {privatePhysicalDeltaHTTP} from "../../sync/physical-delta-http.ts";
import {
  gateMachineEnabled, gateMachineOrigin, gateMachineRequest, gateSiteOrigin,
} from './index.ts'
import { GATE_MACHINE_PREFIX } from './device-proof.ts'
import type { WorkerEnv } from './types.ts'
import { privateChunkHTTP } from '../../sync/chunk-private-http.ts'
import { privateJoinChallengeHTTP } from '../../sync/join-challenge-http.ts'
import {privateJoinR2HTTP} from '../../sync/join-r2-private-http.ts'
import {ownerPolicyStepUpHTTP} from "./owner-policy-stepup-http.ts"
import { privateKeyEnvelopeHTTP } from '../../sync/key-envelope-private-http.ts'
import {canonicalRegistrationIntent,canonicalRegistrationProposal} from "../../kms/approvals.ts"
import {unbase64,requireEmptyBody,readBoundedBody} from '../../sync/private-device-http.ts'

export const PHYSICAL_DELTA_MACHINE_PATH='/v1/physical-delta'
const physicalDeltaPath=(p:string)=>p===PHYSICAL_DELTA_MACHINE_PATH||p.startsWith(PHYSICAL_DELTA_MACHINE_PATH+'/')
export const CHUNK_MACHINE_PATH = '/v1/chunks'
export const KEY_ENVELOPE_MACHINE_PATH = '/v1/key-envelopes'
export const LOGICAL_MACHINE_PATH = '/v1/logical-sync'
const JOIN_MACHINE_PATH='/v1/database-join'
const rebaselineSourcePrefix="/v1/device/rebaseline-source/";
const rebaselineValidatorPrefix="/v1/device/rebaseline-validation/";
const rebaselinePath=(p:string)=>p.startsWith(rebaselineSourcePrefix)||p.startsWith(rebaselineValidatorPrefix);
const KMS_MACHINE_PATH='/v1/kms-unlock'
const kmsPath=(path:string)=>path===KMS_MACHINE_PATH||path.startsWith(KMS_MACHINE_PATH+'/')
const joinPath=(path:string)=>path===JOIN_MACHINE_PATH||path.startsWith(JOIN_MACHINE_PATH+'/')
const logicalPath=(path:string)=>path===LOGICAL_MACHINE_PATH||path.startsWith(LOGICAL_MACHINE_PATH+'/')
const chunkPost = new Set(['receipt','begin','status','promote','verify','commit','renew_receipt','read_chunk','verify_policy'])
function isChunkPath(path:string):boolean {
  return path === CHUNK_MACHINE_PATH || path.startsWith(CHUNK_MACHINE_PATH + '/')
}
function isKeyEnvelopePath(path:string):boolean {
  return path === KEY_ENVELOPE_MACHINE_PATH || path.startsWith(KEY_ENVELOPE_MACHINE_PATH + '/')
}

export interface OwnerIngress {
  fetch(request: Request, env: WorkerEnv, ctx: ExecutionContext): Response | Promise<Response>
}

function error(code: string, status: number, headers: Record<string, string> = {}): Response {
  return Response.json({ error: code }, { status, headers: { 'cache-control': 'no-store', ...headers } })
}

function edgeIP(request: Request): string | null {
  // Cloudflare supplies this for direct traffic. Do not consult forwarded or
  // client-selectable IP headers, and do not use IP in device authorization.
  const value = request.headers.get('cf-connecting-ip') ?? ''
  if (value.length > 45) return null
  if (/^(?:0|[1-9]\d{0,2})(?:\.(?:0|[1-9]\d{0,2})){3}$/.test(value)) {
    return value.split('.').every(part => Number(part) <= 255) ? value : null
  }
  if (!value.includes(':') || !/^[0-9a-f:.]+$/i.test(value)) return null
  try {
    const ip = new URL('https://[' + value + ']/').hostname.slice(1, -1)
    // This provider-assigned value represents cross-zone Worker subrequests.
    return ip === '2a06:98c0:3600::103' ? null : ip
  } catch {
    return null
  }
}

// Native device HTTPS only. The private coordinator authenticates independently
// against the enrolled proof-v1 identity service. This edge handler never
// receives a bucket, signing key, grant issuer or raw storage capability.
export async function chunkMachineFetch(request: Request, env: WorkerEnv): Promise<Response> {
  const url = new URL(request.url)
  const origin = gateMachineOrigin(env)
  const action = url.pathname.startsWith(CHUNK_MACHINE_PATH + '/') ? url.pathname.slice(CHUNK_MACHINE_PATH.length + 1) : ''
  if (!origin || request.url !== origin + CHUNK_MACHINE_PATH + '/' + action ||
      !(((action === 'stage' || action === 'ensure' || action === 'ensure_range') && request.method === 'PUT') || (chunkPost.has(action) && request.method === 'POST')) ||
      env.GATE_MACHINE_INGRESS_ENABLED !== 'true' || env.GATE_CHUNK_INGRESS_ENABLED !== 'true') {
    return error('not_found', 404)
  }
  if (!gateMachineEnabled(env) || env.ENROLLED_SYNC_CHUNK_IDENTITY !== 'true' ||
      typeof env.GATE_MACHINE_RATE_LIMITER?.limit !== 'function' ||
      !env.CHUNK_COORDINATOR || !env.CHUNK_RECIPIENT_COORDINATOR ||
      !['receipt','begin','status','operation','commit'].every(k => typeof (env.CHUNK_COORDINATOR as any)[k] === 'function') ||
      !['renewReceipt','readChunk'].every(k => typeof (env.CHUNK_RECIPIENT_COORDINATOR as any)[k] === 'function')) {
    return error('machine_unavailable', 503)
  }
  // A compact range is bounded to four existing chunks. Debit the shared
  // rate limiter once per chunk rather than bypassing its admission budget.
  let weight=1
  if(action==='ensure_range'){
    try{
      const intent=JSON.parse(unbase64(request.headers.get("Wick-Chunk-Intent")??"",2048));
      if(!Number.isSafeInteger(intent?.count)||intent.count<2||intent.count>4)return error('machine_request_denied',403);
      weight=intent.count;
    }catch{return error('machine_request_denied',403);}
  }
  const denied=await backupMachineAdmission(request,env,weight)
  if(denied)return denied
  try {
    return await privateChunkHTTP(origin + CHUNK_MACHINE_PATH,env.CHUNK_COORDINATOR,env.CHUNK_RECIPIENT_COORDINATOR)(request)
  } catch {
    return error('machine_unavailable', 503)
  }
}

// The envelope endpoint and chunk endpoint share the already configured
// machine limiter budget. No new namespace or throughput bypass.
async function backupMachineAdmission(request:Request,env:WorkerEnv,weight=1):Promise<Response|null>{
  const ip=edgeIP(request)
  if(!ip||request.headers.has('origin'))return error('machine_request_denied',403)
  if(typeof env.GATE_MACHINE_RATE_LIMITER?.limit!=='function')return error('machine_unavailable',503)
  try{
    for(let n=0;n<weight;n++){
      const limited=await env.GATE_MACHINE_RATE_LIMITER.limit({key:env.WORKSPACE_ID+':chunks:'+ip})
      if(limited?.success===false)return error('rate_limited',429,{'retry-after':'60'})
      if(limited?.success!==true)return error('machine_unavailable',503)
    }
    return null
  }catch{return error('machine_unavailable',503)}
}

// Native machine origin only, independent default-off flag. The two
// capabilities handle only opaque bounded ciphertext, not policy or raw keys.
export async function keyEnvelopeMachineFetch(request:Request,env:WorkerEnv):Promise<Response>{
  const url=new URL(request.url),origin=gateMachineOrigin(env)
  const action=url.pathname.startsWith(KEY_ENVELOPE_MACHINE_PATH+'/')?url.pathname.slice(KEY_ENVELOPE_MACHINE_PATH.length+1):''
  if(!origin||request.url!==origin+KEY_ENVELOPE_MACHINE_PATH+'/'+action||
    !((action==='store_key_envelope'&&request.method==='PUT')||(action==='read_key_envelope'&&request.method==='POST'))||
    env.GATE_MACHINE_INGRESS_ENABLED!=='true'||env.GATE_KEY_ENVELOPE_INGRESS_ENABLED!=='true')return error('not_found',404)
  if(!gateMachineEnabled(env)||env.ENROLLED_SYNC_CHUNK_IDENTITY!=='true'||
    typeof env.KEY_ENVELOPE_PUBLISHER?.publish!=='function'||typeof env.KEY_ENVELOPE_RECIPIENT?.read!=='function'||
    typeof env.GATE_MACHINE_RATE_LIMITER?.limit!=='function')return error('machine_unavailable',503)
  const denied=await backupMachineAdmission(request,env)
  if(denied)return denied
  try{return await privateKeyEnvelopeHTTP(origin+KEY_ENVELOPE_MACHINE_PATH,env.KEY_ENVELOPE_PUBLISHER,env.KEY_ENVELOPE_RECIPIENT)(request)}
  catch{return error('machine_unavailable',503)}
}

export async function joinChallengeMachineFetch(request:Request,env:WorkerEnv):Promise<Response>{
 const origin=gateMachineOrigin(env),action=new URL(request.url).pathname.slice(JOIN_MACHINE_PATH.length+1);
 if(!origin||request.method!=='POST'||!['source','recipient','offer','answer','successor'].includes(action)||
   action==='successor'&&env.GATE_REBASELINE_OWNER_SETUP_ENABLED!=='true'||
   request.url!==origin+JOIN_MACHINE_PATH+'/'+action||env.GATE_DATABASE_JOIN_ENABLED!=='true'||
   env.GATE_JOIN_CHALLENGE_INGRESS_ENABLED!=='true')return error('not_found',404);
 if(!gateMachineEnabled(env)||env.ENROLLED_SYNC_CHUNK_IDENTITY!=='true'||!env.WORKSPACE_ID||typeof env.JOIN_REVOKER?.revokeNode!=='function'||!env.DATABASE_JOIN_AUTHORITY||!env.DATABASE_JOIN_CHALLENGE||!['challengeSource','challengeRecipient','offerChallenge','answerChallenge'].every(k=>typeof (env.DATABASE_JOIN_CHALLENGE as any)[k]==='function'))return error('machine_unavailable',503);
 const denied=await backupMachineAdmission(request,env);if(denied)return denied;
 try{return await privateJoinChallengeHTTP(origin+JOIN_MACHINE_PATH,env.WORKSPACE_ID,env.DATABASE_JOIN_CHALLENGE,
     env.GATE_REBASELINE_OWNER_SETUP_ENABLED==='true')(request)}catch{return error('machine_unavailable',503)}
}

async function joinR2MachineFetch(request:Request,env:WorkerEnv):Promise<Response>{
 const origin=gateMachineOrigin(env);
 if(!origin||env.GATE_JOIN_R2_RESTORE_ENABLED!=='true'||env.GATE_DATABASE_JOIN_ENABLED!=='true'||!gateMachineEnabled(env)||env.ENROLLED_SYNC_CHUNK_IDENTITY!=='true'||!env.WORKSPACE_ID||!env.JOIN_R2_ENVELOPE||!env.JOIN_R2_CHUNK_READER||typeof env.JOIN_REVOKER?.revokeNode!=='function')return error('not_found',404);
 const denied=await backupMachineAdmission(request,env);if(denied)return denied;
 try{return await privateJoinR2HTTP(origin+JOIN_MACHINE_PATH+'/r2',env.WORKSPACE_ID,env.JOIN_R2_ENVELOPE,env.JOIN_R2_CHUNK_READER)(request)}catch{return error('machine_unavailable',503)}
}

// Continuous logical sync and mapping setup were removed (Join = R2 restore +
// physical mirror). The path stays reserved so old nodes get a fixed reason.
export async function logicalMachineFetch(_request:Request,_env:WorkerEnv):Promise<Response>{
 return error('logical_sync_removed',410)
}

async function backupSetupMachineFetch(request:Request,env:WorkerEnv):Promise<Response>{
 const origin=gateMachineOrigin(env);
 if(!origin||request.method!=="POST"||request.url!==origin+"/v1/backup-setup/read"||env.GATE_OWNER_POLICY_STEPUP_ENABLED!=="true"||!gateMachineEnabled(env)||env.ENROLLED_SYNC_CHUNK_IDENTITY!=="true"||typeof env.BASELINE_POLICY_DELIVERY?.read!=="function")return error("not_found",404);
 const denied=await backupMachineAdmission(request,env);if(denied)return denied;
 try{
  const intentRaw=unbase64(request.headers.get("Wick-Chunk-Intent")??"",1536),credentialRaw=unbase64(request.headers.get("Wick-Chunk-Credential")??"",4096);
  const i=JSON.parse(intentRaw),c=JSON.parse(credentialRaw);
  if(i.action==="read_physical_setup"||i.action==="propose_physical_setup"){
   if(env.GATE_PHYSICAL_DELTA_OWNER_ENABLED!=="true")throw Error("physical_setup_unavailable");
   const canonical={action:i.action,workspace:i.workspace,actor_node:i.actor_node,proposalSHA256:i.proposalSHA256};
   if(intentRaw!==JSON.stringify(canonical)||canonical.workspace!==env.WORKSPACE_ID||typeof canonical.proposalSHA256!=="string"||! /^[a-f0-9]{64}$/.test(canonical.proposalSHA256))throw Error("physical_setup_unavailable");
   if(i.action==="propose_physical_setup"){
    if(typeof env.BASELINE_POLICY_DELIVERY.proposePhysical!=="function"||request.headers.get("content-type")!=="application/json")throw Error("physical_setup_unavailable");
    const bytes=await readBoundedBody(request,65536),proposal=JSON.parse(new TextDecoder("utf-8",{fatal:true}).decode(bytes));
    const result=await env.BASELINE_POLICY_DELIVERY.proposePhysical(canonical,c,proposal) as Record<string,unknown>;
    if(!result||Object.keys(result).length!==2||result.proposalSHA256!==canonical.proposalSHA256||typeof result.status!=="string"||!["awaiting-owner","prepared","approved"].includes(result.status))throw Error("physical_setup_unavailable");
    // Match the native PhysicalSetupStatus struct's exact canonical bytes.
    return new Response(goJSON({status:result.status,proposalSHA256:result.proposalSHA256}),{
      headers:{"content-type":"application/json","cache-control":"no-store"},
    });
   }
   await requireEmptyBody(request);
   const result=await env.BASELINE_POLICY_DELIVERY.read(canonical,c) as Record<string,unknown>;
   if(!result||Object.keys(result).length!==4||result.proposalSHA256!==canonical.proposalSHA256||result.workspace!==canonical.workspace||result.actor_node!==canonical.actor_node||typeof result.provisioning!=="string"||result.provisioning.length>65536)throw Error("physical_setup_unavailable");
   // Private service property order is not a wire contract. The Go client
   // checks exact json.Marshal(PhysicalSetup) bytes, including escaping.
   return new Response(goJSON({
     workspace:result.workspace,actor_node:result.actor_node,
     proposalSHA256:result.proposalSHA256,provisioning:result.provisioning,
   }),{headers:{"content-type":"application/json","cache-control":"no-store"}});

  }
  const canonical={action:i.action,workspace:i.workspace,actor_node:i.actor_node,envelopeSHA256:i.envelopeSHA256};
  if(intentRaw!==JSON.stringify(canonical)||canonical.action!=="read_baseline_setup")throw Error("invalid_setup");
  await requireEmptyBody(request);
  const result=await env.BASELINE_POLICY_DELIVERY.read(canonical,c) as Record<string,unknown>;
  if(!result||Object.keys(result).length!==6||result.envelopeSHA256!==canonical.envelopeSHA256||result.workspace!==canonical.workspace||result.actor_node!==canonical.actor_node||!["trust","policy","owner_public_der"].every(k=>typeof result[k]==="string"&&(result[k] as string).length<=16384))throw Error("invalid_setup");
  return Response.json({envelopeSHA256:result.envelopeSHA256,workspace:result.workspace,actor_node:result.actor_node,trust:result.trust,policy:result.policy,owner_public_der:result.owner_public_der},{headers:{"cache-control":"no-store"}});
 }catch{return error("baseline_setup_unavailable",403);}
}
async function sourceApprovalView(raw:unknown,env:WorkerEnv,ref:Record<string,unknown>,historicalAt?:number):
  Promise<SignedRebaselineApproval>{
  const r=raw as SignedRebaselineApproval,hash=/^[a-f0-9]{64}$/u;
  const exact=(v:unknown,k:string[])=>!!v&&typeof v==="object"&&!Array.isArray(v)&&
    Object.keys(v).length===k.length&&k.every(x=>Object.hasOwn(v,x));
  if(!exact(r,["proposal","witness","signature"])||!exact(r.witness,["proposalSHA256","intentDigest",
    "challengeDigest","nonceDigest"])||typeof r.signature!=="string"||
    ! /^[A-Za-z0-9_-]{86}$/.test(r.signature))throw Error("rebaseline_denied:gate_approval_shape");
  const p=canonicalRebaselineProposal(r.proposal,env.WORKSPACE_ID!,historicalAt??Math.floor(Date.now()/1000)),w=r.witness;
  // Same witness format as the signer's canonical witness: three hex SHA-256
  // digests and a base64url intent digest (43 chars). Each check names itself.
  if(p.operationId!==ref.operationId)throw Error("rebaseline_denied:gate_approval_operation_mismatch");
  if(p.sourceNode!==ref.actor_node)throw Error("rebaseline_denied:gate_approval_source_mismatch");
  if(p.graphId!==env.SYNC_AUTHORITY_GRAPH_ID)throw Error("rebaseline_denied:gate_approval_graph_mismatch");
  if(![w.proposalSHA256,w.challengeDigest,w.nonceDigest].every(v=>typeof v==="string"&&hash.test(v))||
    typeof w.intentDigest!=="string"||! /^[A-Za-z0-9_-]{43}$/u.test(w.intentDigest))
    throw Error("rebaseline_denied:gate_approval_witness_format");
  if(w.proposalSHA256!==ref.proposalSHA256)throw Error("rebaseline_denied:gate_approval_reference_mismatch");
  if(await rebaselineProposalSHA256(p)!==w.proposalSHA256)throw Error("rebaseline_denied:gate_approval_digest_mismatch");
  return {proposal:p,witness:{proposalSHA256:w.proposalSHA256,intentDigest:w.intentDigest,challengeDigest:
        w.challengeDigest,nonceDigest:w.nonceDigest},signature:r.signature};
}
async function rebaselineSourceMachineFetch(request:Request,env:WorkerEnv):Promise<Response>{
  const origin=gateMachineOrigin(env),path=new URL(request.url).pathname,operation=path.slice(rebaselineSourcePrefix.length);
  const actions:Record<string,string>={propose:"propose_rebaseline_candidate",approval:"read_rebaseline_approval",
      setup:"read_rebaseline_setup",verify_setup:"verify_rebaseline_setup",envelope:"store_rebaseline_key_envelope",
      custody:"record_rebaseline_custody",activation:"read_rebaseline_activation",
      recover_expired:"recover_expired_rebaseline_preparation",recover_continuation:"recover_rebaseline_continuation",ack:"read_rebaseline_candidate_ack"};
  if(!origin||request.method!=="POST"||request.url!==origin+rebaselineSourcePrefix+operation||
    !Object.hasOwn(actions,operation)||env.GATE_REBASELINE_OWNER_SETUP_ENABLED!=="true"||
    env.GATE_OWNER_POLICY_STEPUP_ENABLED!=="true"||!gateMachineEnabled(env)||
    env.ENROLLED_SYNC_CHUNK_IDENTITY!=="true"||typeof env.BASELINE_POLICY_DELIVERY?.rebaselineSource!=="function")return error("not_found",404);
  const denied=await backupMachineAdmission(request,env);
    if(denied)return denied;
  try{
    const raw=unbase64(request.headers.get("Wick-Chunk-Intent")??"",2048),cred=
      unbase64(request.headers.get("Wick-Chunk-Credential")??"",4096),i=JSON.parse(raw),c=JSON.parse(cred);
    if(JSON.stringify(i)!==raw||JSON.stringify(c)!==cred||i.action!==actions[operation]||
      i.workspace!==env.WORKSPACE_ID||i.actor_node!==env.REBASELINE_SOURCE_NODE_ID||c.nodeId!==i.actor_node)throw Error("rebaseline_denied:gate_intent_scope_mismatch");
    if(operation==="ack")parseRebaselineCandidateAckIntent(i);
    if(operation==="recover_expired"||operation==="recover_continuation"){
      const continuation=operation==="recover_continuation";
      const keys=["action","workspace","actor_node","operationId","preparationSHA256",
        "priorPhysicalProvisionSHA256","expiresAt",...(continuation?["continuationGrantSHA256"]:[])],hash=/^[a-f0-9]{64}$/u;
      if(Object.keys(i).length!==keys.length||!keys.every((key,index)=>Object.keys(i)[index]===key)||
        ![i.operationId,i.preparationSHA256,i.priorPhysicalProvisionSHA256,...(continuation?[i.continuationGrantSHA256]:[])].every(x=>typeof x==="string"&&hash.test(x))||
        !Number.isSafeInteger(i.expiresAt)||i.expiresAt<=0||i.expiresAt>Math.floor(Date.now()/1000))
        throw Error("rebaseline_denied:gate_recover_intent_invalid");
    }
    let body:Uint8Array|undefined;
    if(operation==="propose"||operation==="custody"||operation==="recover_expired"||operation==="recover_continuation"){
      if(request.headers.get("content-type")!=="application/json")throw Error("rebaseline_denied:gate_content_type_json");
      body=await readBoundedBody(request,operation==="custody"?262144:32768);
    }else if(operation==="envelope"){
      if(request.headers.get("content-type")!=="application/octet-stream")throw Error("rebaseline_denied:gate_content_type_octet");
      body=await readBoundedBody(request,16384);
    }else await requireEmptyBody(request);
    const result=await env.BASELINE_POLICY_DELIVERY.rebaselineSource(raw,cred,body);
    const r=decodeRebaselineRPC<Record<string,unknown>>(result,262144);
    if(!r||Array.isArray(r)||typeof r!=="object")throw Error("rebaseline_denied:gate_signer_result_not_object");
    // Never pass a broad private response through machine ingress: each
    // source-only operation has a fixed public signed-metadata return shape.
    let out:unknown;
    if(operation==="propose"&&Object.keys(r).length===2&&typeof r.proposalSHA256==="string"&&
      /^[a-f0-9]{64}$/u.test(r.proposalSHA256)&&r.status==="awaiting-owner")out={proposalSHA256:r.proposalSHA256,status:r.status};
    else if(operation==="ack")out=parseRebaselineCandidateAck(r);
    else if((operation==="recover_expired"||operation==="recover_continuation")&&
      (r.status==="expired-unsigned-abandoned"||r.status==="retained")&&
      r.operationId===i.operationId&&typeof r.operationId==="string"&&/^[a-f0-9]{64}$/u.test(r.operationId)&&
      r.preparationSHA256===i.preparationSHA256&&typeof r.preparationSHA256==="string"&&
      /^[a-f0-9]{64}$/u.test(r.preparationSHA256)&&
      (operation==="recover_continuation"?Object.keys(r).length===6&&Number.isSafeInteger(r.continuationGrantExpiresAt)&&Number(r.continuationGrantExpiresAt)>0&&r.continuationGrantSHA256===i.continuationGrantSHA256&&typeof r.proposalSHA256==="string"&&/^[a-f0-9]{64}$/u.test(r.proposalSHA256):
       Object.keys(r).length===3&&r.status==="expired-unsigned-abandoned"&&!Object.hasOwn(r,"proposalSHA256")||
       Object.keys(r).length===4&&typeof r.proposalSHA256==="string"&&/^[a-f0-9]{64}$/u.test(r.proposalSHA256))){
      out={status:r.status,operationId:r.operationId,preparationSHA256:r.preparationSHA256,
        ...(Object.hasOwn(r,"proposalSHA256")?{proposalSHA256:r.proposalSHA256}:{}),...(operation==="recover_continuation"?{continuationGrantSHA256:r.continuationGrantSHA256,continuationGrantExpiresAt:r.continuationGrantExpiresAt}:{})};
    }
    else if(operation==="approval"&&Object.keys(r).length===1&&r.approval)out={approval:await sourceApprovalView(r.approval,env,i)};
    else if(operation==="setup"&&Object.keys(r).length===2&&r.approval&&r.package){
      const p=r.package as Record<string,unknown>;
      if(typeof p!=="object"||Object.keys(p).length!==3||!["trust","policy","owner_public_der"].every(k=>
        typeof p[k]==="string"&&(p[k] as string).length<=65536))throw Error("rebaseline_denied:gate_setup_package_shape");
      out={approval:await sourceApprovalView(r.approval,env,i),package:{trust:p.trust,policy:p.policy,owner_public_der:p.owner_public_der}};
    }
    else if(operation==="activation"&&Object.keys(r).length===4&&r.approval&&r.activation&&
      typeof r.provisioning==="string"&&r.provisioning.length<=65536&&r.finalized===true){
      const signed=r.activation as {body:unknown,signature:string};
      if(typeof signed!=="object"||Object.keys(signed).length!==2||typeof signed.signature!=="string"||
        ! /^[A-Za-z0-9_-]{86}$/.test(signed.signature)||!signed.body||typeof signed.body!=="object")throw Error("rebaseline_denied:gate_activation_signature_shape");
      const at=(signed.body as {decidedAt:number}).decidedAt;
      if(!Number.isSafeInteger(at))throw Error("rebaseline_denied:gate_activation_decided_at");
      const approved=await sourceApprovalView(r.approval,env,i,at),body=
        canonicalRebaselineActivationBody(signed.body,approved,Math.floor(Date.now()/1000));
      if(body.decision!=="commit"||!body.target||
        await physicalHex(r.provisioning)!==body.target.physicalPolicySHA256)throw Error("rebaseline_denied:gate_activation_body_mismatch");
      out={approval:approved,activation:{body,signature:signed.signature},provisioning:r.provisioning,finalized:true};
    }
    else if(["envelope","custody","verify_setup"].includes(operation)&&Object.keys(r).length===1&&r.verified===true)out={verified:true};
    else throw Error("rebaseline_denied:gate_response_shape_"+operation);
    const response=goJSON(out);
      if(new TextEncoder().encode(response).length>262144)throw Error("rebaseline_denied:gate_response_too_large");
    return new Response(response,{headers:{"content-type":"application/json","cache-control":"no-store"}});
  }catch(e){
    // Staging runs off the request path in the owner DO. Only these two exact
    // names pass through, as retryable 503s; every other failure is unchanged.
    const name=e instanceof Error?e.message:"";
    // Fixed denial codes from the Gate or the signer pass through in the 403
    // body; anything else stays opaque, with its sanitized message logged.
    console.warn(JSON.stringify({event:"rebaseline_source_gate_error",operation,
      message:name.replace(/[^A-Za-z0-9_:. -]/gu,"?").slice(0,220)}));
    // "rebaseline_staging_failed:<phase>:<code>" names the persisted staging
    // failure; the reason is a fixed-charset code from the owner DO job.
    const staging=/^rebaseline_staging_(pending|failed)(?::[a-z0-9_.:-]{1,160})?$/u.exec(name);
    if(operation==="approval"&&staging)
      return error(name,503,{"retry-after":staging[1]==="pending"?"60":"300"});
    // Fixed reason code from the owner authority (no request or provider text).
    if(operation==="approval"&&/^rebaseline_approval_refused:[a-z0-9_-]{1,96}$/u.test(name))return error(name,409);
    if(/^rebaseline_denied:[a-z0-9_-]{1,96}$/u.test(name))return error(name,403);
    return error("rebaseline_unavailable",403);
  }
}
// Token-keyed bulk range read after one open_bulk proof pass. The token is a
// short-lived capability for one operation's staged chunks only; the signer
// rechecks it, the durable permit and the staged fence on every request.
async function rebaselineValidatorBulkFetch(request:Request,env:WorkerEnv):Promise<Response>{
  const denied=await backupMachineAdmission(request,env);
    if(denied)return denied;
  try{
    const raw=unbase64(request.headers.get("Wick-Rebaseline-Validation-Bulk")??"",512);
    let r:any;
    try{r=JSON.parse(raw);}catch{throw Error("rebaseline_denied:gate_bulk_header_shape");}
    if(!r||typeof r!=="object"||Array.isArray(r)||JSON.stringify(r)!==raw||JSON.stringify(r)!==JSON.stringify({operationId:r.operationId,
      token:r.token,start:r.start,count:r.count})||typeof r.operationId!=="string"||!/^[a-f0-9]{64}$/u.test(r.operationId)||
      typeof r.token!=="string"||!/^[A-Za-z0-9_-]{43}$/u.test(r.token)||!Number.isInteger(r.start)||r.start<0||r.start>=512||
      !Number.isInteger(r.count)||r.count<1||r.count>8)throw Error("rebaseline_denied:gate_bulk_header_shape");
    await requireEmptyBody(request);
    if(typeof env.JOIN_R2_ENVELOPE?.rebaselineValidationBulk!=="function")throw Error("rebaseline_denied:gate_bulk_unavailable");
    const result=await env.JOIN_R2_ENVELOPE.rebaselineValidationBulk(raw);
    if(!(result instanceof Uint8Array)||result.byteLength<1||result.byteLength>r.count*1048576)
      throw Error("rebaseline_denied:gate_bulk_bytes_mismatch");
    return new Response(Uint8Array.from(result),{headers:{"content-type":"application/octet-stream","cache-control":"no-store"}});
  }catch(e){
    const name=e instanceof Error?e.message:"";
    console.warn(JSON.stringify({event:"rebaseline_validation_gate_error",operation:"read_chunks",
      message:name.replace(/[^A-Za-z0-9_:. -]/gu,"?").slice(0,220)}));
    if(/^rebaseline_denied:[a-z0-9_-]{1,96}$/u.test(name))return error(name,403);
    return error("rebaseline_unavailable",403);
  }
}
async function rebaselineValidatorMachineFetch(request:Request,env:WorkerEnv):Promise<Response>{
  const origin=gateMachineOrigin(env),operation=
    new URL(request.url).pathname.slice(rebaselineValidatorPrefix.length),hash=/^[a-f0-9]{64}$/u;
  if(origin&&request.method==="POST"&&operation==="read_chunks"&&request.url===origin+rebaselineValidatorPrefix+operation&&
    env.GATE_REBASELINE_OWNER_SETUP_ENABLED==="true"&&env.GATE_OWNER_POLICY_STEPUP_ENABLED==="true"&&
    gateMachineEnabled(env)&&env.ENROLLED_SYNC_CHUNK_IDENTITY==="true"&&
    typeof env.JOIN_R2_ENVELOPE?.rebaselineValidationBulk==="function")return rebaselineValidatorBulkFetch(request,env);
  if(!origin||request.method!=="POST"||request.url!==origin+rebaselineValidatorPrefix+operation||!["poll",
    "read_manifest","read_envelope","read_chunk","report","open_bulk"].includes(operation)||
    env.GATE_REBASELINE_OWNER_SETUP_ENABLED!=="true"||env.GATE_OWNER_POLICY_STEPUP_ENABLED!=="true"||
    !gateMachineEnabled(env)||env.ENROLLED_SYNC_CHUNK_IDENTITY!=="true"||
    typeof env.JOIN_R2_ENVELOPE?.rebaselineValidation!=="function")return error("not_found",404);
  const denied=await backupMachineAdmission(request,env);
    if(denied)return denied;
  try{
    const raw=unbase64(request.headers.get("Wick-Rebaseline-Validation-Intent")??"",4096),cred=
      unbase64(request.headers.get("Wick-Rebaseline-Validation-Credential")??"",4096),i=JSON.parse(raw),c=JSON.parse(cred);
    if(JSON.stringify(i)!==raw||JSON.stringify(c)!==cred)throw Error("rebaseline_denied:gate_validation_header_not_canonical");
    if(i.action!=="rebaseline_validation_"+operation)throw Error("rebaseline_denied:gate_validation_action_mismatch");
    if(i.workspace!==env.WORKSPACE_ID)throw Error("rebaseline_denied:gate_validation_workspace_mismatch");
    if(i.actor_node!==env.REBASELINE_VALIDATOR_NODE_ID)throw Error("rebaseline_denied:gate_validation_not_configured_validator");
    // Separate validator nodes stay mandatory unless the owner opted into
    // same-node validation (auto approve + same-node), where the configured
    // validator is the source node itself.
    if(!rebaselinePairAllowed(env,env.REBASELINE_SOURCE_NODE_ID,i.actor_node))
      throw Error("rebaseline_denied:gate_validation_validator_is_source");
    if(i.validatorNode!==i.actor_node||c.nodeId!==i.actor_node)throw Error("rebaseline_denied:gate_validation_actor_mismatch");
    if(!hash.test(i.operationId))throw Error("rebaseline_denied:gate_validation_operation_id");
    const keys=["action","workspace","actor_node","operationId",...(operation==="poll"?[]:["permitSHA256",
      "manifestSHA256","receiptSHA256"]),"validatorNode",...(operation==="read_envelope"?["envelopeSHA256"]:
      operation==="read_chunk"?["index","chunkSHA256"]:operation==="report"?["reportSHA256"]:[])];
    if(Object.keys(i).length!==keys.length||!keys.every((k,j)=>Object.keys(i)[j]===k)||keys.filter(k=>
      k.endsWith("SHA256")).some(k=>typeof i[k]!=="string"||!hash.test(i[k]))||operation==="read_chunk"&&
      (!Number.isInteger(i.index)||i.index<0||i.index>=512))throw Error("rebaseline_denied:gate_validation_intent_shape");
    let body:Uint8Array|undefined;
    if(operation==="report"){
      if(request.headers.get("content-type")!=="application/json")throw Error("rebaseline_denied:gate_validation_content_type_json");
      body=await readBoundedBody(request,4096);
        if(await physicalHex(body)!==i.reportSHA256)throw Error("rebaseline_denied:gate_validation_report_digest");
    }else await requireEmptyBody(request);
    const result=await env.JOIN_R2_ENVELOPE.rebaselineValidation(operation,raw,cred,body);
    if(operation==="read_chunk"||operation==="read_envelope"){
      if(!(result instanceof Uint8Array)||result.byteLength<1||result.byteLength>(operation==="read_chunk"?1048576:
        16384)||operation==="read_envelope"&&result.byteLength<1024||await physicalHex(result)!==(operation==="read_chunk"?
        i.chunkSHA256:i.envelopeSHA256))throw Error("rebaseline_denied:gate_validation_bytes_mismatch");
      return new Response(Uint8Array.from(result),{headers:{"content-type":"application/octet-stream","cache-control":"no-store"}});
    }
    const r=decodeRebaselineRPC<Record<string,unknown>>(result,262144);
    if(!r||Array.isArray(r)||typeof r!=="object")throw Error("rebaseline_denied:gate_validation_signer_result_not_object");
      let out:unknown;
    if(operation==="poll"&&Object.keys(r).length===1&&Object.hasOwn(r,"permit")){
      if(r.permit===null)out={permit:null};
      else{
        const permit=r.permit as {body:any,signature:string},p=permit?.body;
        const fields=["version","audience","operationId","proposalSHA256","workspace","sourceNode","validator",
          "graphId","manifestSHA256","receiptSHA256","snapshotId","keyId","keyEpoch","policyEpoch","generation",
          "schemaSHA256","recipientEnvelopeSHA256","expiresAt"];
        if(!permit||typeof permit!=="object"||Object.keys(permit).length!==2||typeof permit.signature!=="string"||
          ! /^[A-Za-z0-9_-]{86}$/.test(permit.signature)||!p||Object.keys(p).length!==fields.length||!fields.every(k=>
          Object.hasOwn(p,k))||p.version!==1||p.audience!=="wick-control-plane-rebaseline-validation-v1"||
          p.operationId!==i.operationId||p.workspace!==env.WORKSPACE_ID||p.sourceNode!==env.REBASELINE_SOURCE_NODE_ID||
          p.graphId!==env.SYNC_AUTHORITY_GRAPH_ID||!p.validator||Object.keys(p.validator).length!==4||
          p.validator.nodeId!==i.actor_node||!validatorModeMatches(p.validator.mode,p.sourceNode,p.validator.nodeId)||
          (p.validator.mode===sameNodeValidatorMode&&!sameNodeValidationEnabled(env))||!fields.filter(k=>
          k.endsWith("SHA256")).every(k=>hash.test(p[k]))||! /^[A-Za-z0-9_-]{43}$/.test(p.validator.proofFingerprint)||
          !hash.test(p.validator.recoveryFingerprint)||p.generation!==1||p.snapshotId!=="rb-"+i.operationId||
          p.keyId!=="rb-data-"+i.operationId||!Number.isSafeInteger(p.keyEpoch)||p.keyEpoch<1||
          !Number.isSafeInteger(p.policyEpoch)||p.policyEpoch<1||!Number.isSafeInteger(p.expiresAt)||
          p.expiresAt<=Math.floor(Date.now()/1000))throw Error("rebaseline_denied:gate_validation_permit_shape");
        out={permit:{body:Object.fromEntries(fields.map(k=>[k,p[k]])),signature:permit.signature}};
      }
    }else if(operation==="read_manifest"&&Object.keys(r).length===3&&r.manifest&&r.receipt&&
      typeof r.envelopeDigest==="string"&&hash.test(r.envelopeDigest)){
      const manifest=parseManifest(JSON.stringify(r.manifest)),receipt=r.receipt as {claims:unknown[],signature:string};
      if(await physicalHex(JSON.stringify(manifest))!==i.manifestSHA256||!receipt||
        Object.keys(receipt).length!==2||!Array.isArray(receipt.claims)||receipt.claims.length!==16||
        typeof receipt.signature!=="string"||await physicalHex(JSON.stringify(receipt))!==i.receiptSHA256)throw Error("rebaseline_denied:gate_validation_manifest_mismatch");
      out={manifest,receipt:{claims:receipt.claims,signature:receipt.signature},envelopeDigest:r.envelopeDigest};
    }else if(operation==="open_bulk"&&Object.keys(r).length===3&&typeof r.token==="string"&&
      /^[A-Za-z0-9_-]{43}$/u.test(r.token)&&Number.isSafeInteger(r.expiresAt)&&(r.expiresAt as number)>Math.floor(Date.now()/1000)&&
      r.maxChunks===8)out={token:r.token,expiresAt:r.expiresAt,maxChunks:r.maxChunks};
    else if(operation==="report"&&Object.keys(r).length===2&&r.status==="accepted"&&
      r.reportSHA256===i.reportSHA256)out={status:"accepted",reportSHA256:r.reportSHA256};
    else throw Error("rebaseline_denied:gate_validation_response_shape_"+operation);
    const text=goJSON(out);
      if(new TextEncoder().encode(text).length>65536)throw Error("rebaseline_denied:gate_validation_response_too_large");
    return new Response(text,{headers:{"content-type":"application/json","cache-control":"no-store"}});
  }catch(e){
    // Fixed denial codes from the Gate or the signer pass through in the 403
    // body; anything else stays opaque, with its sanitized message logged.
    const name=e instanceof Error?e.message:"";
    console.warn(JSON.stringify({event:"rebaseline_validation_gate_error",operation,
      message:name.replace(/[^A-Za-z0-9_:. -]/gu,"?").slice(0,220)}));
    if(/^rebaseline_denied:[a-z0-9_-]{1,96}$/u.test(name))return error(name,403);
    return error("rebaseline_unavailable",403);
  }
}
// Gate forwards only exact device proof credentials to the private Security
// authority. The owner dashboard never exposes a raw key or release RPC.
async function kmsMachineFetch(request: Request, env: WorkerEnv): Promise<Response> {
  const origin = gateMachineOrigin(env);
  const action = new URL(request.url).pathname.slice(KMS_MACHINE_PATH.length + 1);
  if (!origin || request.method !== "POST" || !["request", "release", "register"].includes(action) ||
      request.url !== origin + KMS_MACHINE_PATH + "/" + action ||
      (action==="register"?env.GATE_KMS_REGISTRATION_ENABLED!=="true":env.GATE_KMS_CORE_RELEASE_ENABLED!=="true")) {
    return error("not_found", 404);
  }

  const authority = env.KMS_NODE_APPROVAL;
  if (!gateMachineEnabled(env) || env.ENROLLED_SYNC_CHUNK_IDENTITY !== "true" ||
      (action==="register"?typeof authority?.stageRegistration!=="function":typeof authority?.requestRoutine !== "function" || typeof authority?.releaseRoutine !== "function")) {
    return error("machine_unavailable", 503);
  }
  const denied = await backupMachineAdmission(request, env);
  if (denied) return denied;

  try {
    const intent = JSON.parse(unbase64(request.headers.get("Wick-KMS-Intent") ?? "", 2048));
    const credential = JSON.parse(unbase64(request.headers.get("Wick-KMS-Credential") ?? "", 4096));
    const expectedAction = action==="register"?"stage_kms_registration":action === "request" ? "request_routine_unlock" : "consume_routine_unlock";
    if (!intent || intent.workspace !== env.WORKSPACE_ID ||
        intent.action !== expectedAction || !credential || credential.nodeId !== intent.actor_node) {
      throw Error("kms_denied");
    }
    if(action==="register"){
      if(request.headers.has("Wick-KMS-Session-Public")||request.headers.has("Wick-KMS-Session-Signature")||
        request.headers.get("content-type")!=="application/json")throw Error("kms_denied");
      const canonical=canonicalRegistrationIntent(intent,env.WORKSPACE_ID!);
      const encryptedBundles=JSON.parse(new TextDecoder("utf-8",{fatal:true}).decode(await readBoundedBody(request,4096)));
      const response=await authority!.stageRegistration!(canonical,credential,encryptedBundles) as
        {result?:{proposal?:unknown;expiresAt?:unknown}};
      const proposal=canonicalRegistrationProposal(response.result?.proposal,env.WORKSPACE_ID!);
      if(JSON.stringify(proposal)!==JSON.stringify(canonical.proposal)||!Number.isSafeInteger(response.result?.expiresAt))throw Error("kms_denied");
      return Response.json({proposal,expiresAt:response.result!.expiresAt},{headers:{"cache-control":"no-store"}});
    }
    await requireEmptyBody(request);

    if (action === "request") {
      if (request.headers.has("Wick-KMS-Session-Public") || request.headers.has("Wick-KMS-Session-Signature")) {
        throw Error("kms_denied");
      }
      const reply = await authority!.requestRoutine(intent, credential) as { result?: Record<string, unknown> };
      return approvedKMSRequest(reply?.result);
    }

    const publicKey = request.headers.get("Wick-KMS-Session-Public") ?? "";
    const signature = request.headers.get("Wick-KMS-Session-Signature") ?? "";
    if (!/^[A-Za-z0-9_-]{1622}$/.test(publicKey) || !/^[A-Za-z0-9_-]{86}$/.test(signature)) {
      throw Error("kms_denied");
    }
    const reply = await authority!.releaseRoutine(intent, credential, publicKey, signature) as
      { result?: Record<string, unknown> };
    return releasedKMSRequest(intent, reply?.result);
  } catch {
    return error("kms_unlock_unavailable", 403);
  }
}

// Allowlist response metadata rather than forwarding the private authority
// object, which may contain the persisted signer or internal approval state.
function approvedKMSRequest(result: Record<string, unknown> | undefined): Response {
  if (!result || typeof result.id !== "string" || result.id.length > 128 ||
      !["pending", "approved"].includes(result.status as string) || !Number.isSafeInteger(result.expiresAt)) {
    throw Error("kms_denied");
  }
  return Response.json({ id: result.id, status: result.status, expiresAt: result.expiresAt },
    { headers: { "cache-control": "no-store" } });
}

function releasedKMSRequest(intent: Record<string, unknown>, result: Record<string, unknown> | undefined): Response {
  if (!result || result.status !== "released" || result.id !== intent.id || result.scope !== intent.scope ||
      result.keyId !== intent.keyId || result.keyEpoch !== intent.keyEpoch ||
      typeof result.ciphertext !== "string" || !/^[A-Za-z0-9_-]{1600}$/.test(result.ciphertext) ||
      typeof result.receiptSignature !== "string" || !/^[A-Za-z0-9_-]{86}$/.test(result.receiptSignature) ||
      !Number.isSafeInteger(result.expiresAt)) {
    throw Error("kms_denied");
  }
  return Response.json({
    status: "released",
    id: result.id,
    scope: result.scope,
    keyId: result.keyId,
    keyEpoch: result.keyEpoch,
    ciphertext: result.ciphertext,
    receiptSignature: result.receiptSignature,
    expiresAt: result.expiresAt,
  }, { headers: { "cache-control": "no-store" } });
}

export async function physicalDeltaMachineFetch(request:Request,env:WorkerEnv):Promise<Response>{
  const origin=gateMachineOrigin(env),action=new URL(request.url).pathname.slice(PHYSICAL_DELTA_MACHINE_PATH.length+1);
  if(!origin||request.url!==origin+PHYSICAL_DELTA_MACHINE_PATH+'/'+action||
    !['initialize','status','receipt','publish','next','read'].includes(action)||request.method!==(action==='publish'?'PUT':'POST')||
    env.GATE_PHYSICAL_DELTA_INGRESS_ENABLED!=='true')return error('not_found',404);
  if(!gateMachineEnabled(env)||env.ENROLLED_SYNC_CHUNK_IDENTITY!=='true'||!env.WORKSPACE_ID||!env.PHYSICAL_DELTA_COORDINATOR||
    !['initialize','status','receipt','publish','next','read'].every(name=>typeof (env.PHYSICAL_DELTA_COORDINATOR as any)[name]==='function'))return error('machine_unavailable',503);
  const admission=await backupMachineAdmission(request,env);
  if(admission)return admission;
  try{return await privatePhysicalDeltaHTTP(origin+PHYSICAL_DELTA_MACHINE_PATH,env.PHYSICAL_DELTA_COORDINATOR,env.WORKSPACE_ID)(request);}
  catch{return error('machine_unavailable',503);}
}
export async function machineFetch(request: Request, env: WorkerEnv): Promise<Response> {
  if(new URL(request.url).pathname.startsWith(rebaselineSourcePrefix))return rebaselineSourceMachineFetch(request,env);
  if(new URL(request.url).pathname.startsWith(rebaselineValidatorPrefix))return rebaselineValidatorMachineFetch(request,env);
  if(physicalDeltaPath(new URL(request.url).pathname))return physicalDeltaMachineFetch(request,env);
  if(kmsPath(new URL(request.url).pathname))return kmsMachineFetch(request,env);
  if(new URL(request.url).pathname==="/v1/backup-setup/read")return backupSetupMachineFetch(request,env);
  if(new URL(request.url).pathname.startsWith(JOIN_MACHINE_PATH+'/r2/'))return joinR2MachineFetch(request,env);
  if(joinPath(new URL(request.url).pathname))return joinChallengeMachineFetch(request,env);
  if(logicalPath(new URL(request.url).pathname))return logicalMachineFetch(request,env);
  if (isChunkPath(new URL(request.url).pathname)) return chunkMachineFetch(request,env)
  if (isKeyEnvelopePath(new URL(request.url).pathname)) return keyEnvelopeMachineFetch(request,env)
  const route = gateMachineRequest(request, env)
  if (!route || env.GATE_MACHINE_INGRESS_ENABLED !== 'true') return error('not_found', 404)
  // Every 503 below logs which fact failed (no request data); the response
  // code stays machine_unavailable for existing clients.
  const unavailable=(reason:string,detail?:unknown)=>{
    console.warn(JSON.stringify({event:'gate_machine_unavailable',operation:route.operation,reason,
      ...(detail instanceof Error?{message:detail.message.replace(/[^A-Za-z0-9_:. -]/gu,'?').slice(0,160)}:{})}))
    return error('machine_unavailable', 503)
  }
  if (!gateMachineEnabled(env)) return unavailable('machine_ingress_unconfigured')
  if (typeof env.GATE_MACHINE_RATE_LIMITER?.limit !== 'function') return unavailable('rate_limiter_binding_missing')
  if (typeof env.REGISTRY?.idFromName !== 'function' || typeof env.REGISTRY?.get !== 'function') return unavailable('registry_binding_missing')

  const ip = edgeIP(request)
  if (!ip) return error('machine_request_denied', 403)
  try {
    const limited = await env.GATE_MACHINE_RATE_LIMITER!.limit({
      key: env.WORKSPACE_ID + ':' + route.operation + ':' + ip,
    })
    if (limited?.success === false) return error('rate_limited', 429, { 'retry-after': '60' })
    if (limited?.success !== true) return unavailable('rate_limiter_unexpected_result')

    const url = new URL(request.url)
    url.pathname = GATE_MACHINE_PREFIX + url.pathname
    const forwarded = new Request(url, request)
    forwarded.headers.set('x-wick-gate-machine-workspace', env.WORKSPACE_ID as string)
    const registry = env.REGISTRY!.get(env.REGISTRY!.idFromName(env.WORKSPACE_ID as string))
    const response = await registry.fetch(forwarded)
    if (response.status >= 500) console.warn(JSON.stringify({event:'gate_machine_registry_5xx',operation:route.operation,status:response.status}))
    return response
  } catch (e) {
    return unavailable('rate_limiter_or_registry_threw', e)
  }
}

// Compose with the existing owner Access wrapper. Do not pass the raw registry
// Worker as ownerIngress; keep its existing Access and owner allowlist intact.
export function withMachineIngress(ownerIngress: OwnerIngress) {
  return {
    async fetch(request: Request, env: WorkerEnv, ctx: ExecutionContext): Promise<Response> {
      const origin = new URL(request.url).origin
      if (origin === gateMachineOrigin(env)) return machineFetch(request, env)
      if (rebaselinePath(new URL(request.url).pathname)||physicalDeltaPath(new URL(request.url).pathname)||
        kmsPath(new URL(request.url).pathname)||joinPath(new URL(request.url).pathname)||
        logicalPath(new URL(request.url).pathname)||isChunkPath(new URL(request.url).pathname)||
        isKeyEnvelopePath(new URL(request.url).pathname)||new URL(request.url).pathname==="/v1/backup-setup/read") return error('not_found', 404)
      if (origin === gateSiteOrigin(env.DASHBOARD_ORIGIN)) {const policy=await ownerPolicyStepUpHTTP(request,env);return policy??await ownerIngress.fetch(request,env,ctx)}
      return error('not_found', 404)
    },
  }
}


