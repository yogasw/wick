import {memoizedLiveness} from "../worker/src/live-cache.ts";
import {withRebaselineCurrentScope} from "./rebaseline-staging.ts";
import {rebaselinePairAllowed} from "./rebaseline-same-node.ts";
import {selectLocalEnvelopeReadiness} from "./key-envelope-contract.ts";
import type {EnvelopeReadinessMirror,EnvelopeReplicaDiagnostic} from "./key-envelope-contract.ts";
import type {RebaselineBlockedStage} from "./rebaseline-owner-view.ts";
import type {PhysicalChain} from "./physical-delta-authority.ts";
import {decodeRebaselineRPC,orderedRebaselineRPCApproval,orderedRebaselineRPCActivation,orderedRebaselineRPCActivationBody,orderedRebaselineRPCValidationAccess,orderedRebaselineRPCDetachedEvidence} from "./rebaseline-rpc.ts";
import type {OwnerPolicyStepUpState} from "./owner-policy-stepup-entrypoint.ts";
import type {KeyEnvelopeRegistry} from "./key-envelope-entrypoint.ts";
import type {ProgressDeps,RebaselineValidationAccess} from "./chunk-progress.ts";
import type {SignedRebaselineApproval} from "./rebaseline-approval.ts";
// Local integration candidate. Named private RPC capabilities only.
import {DurableObject,WorkerEntrypoint} from "cloudflare:workers";
import {SQLiteStore} from "../worker/src/store.ts";
import {createChunkProgress,productionGraphId} from "./chunk-progress.ts";
import type {EnvelopeScope} from "./key-envelope-registry.ts";
import {createPhysicalRuntime} from "./physical-delta-runtime.ts";
import type {PhysicalRuntimeEnv} from "./physical-delta-runtime.ts";
import {parseChunkPolicyProbe} from "./chunk-policy-probe.ts";
import type {JoinRestoreAccess,JoinRestoreProof} from "./join-r2-restore-policy.ts";
type Phase="stage"|"promote"|"verify";
interface Env extends PhysicalRuntimeEnv {
  REBASELINE_OWNER_APPROVAL_ENABLED?:string;
  REBASELINE_ACTIVATION_PUBLIC_JWK?:string;
  REBASELINE_SOURCE_NODE_ID?:string;
  REBASELINE_VALIDATOR_NODE_ID?:string;
  REBASELINE_AUTO_APPROVE?:string;
  REBASELINE_SAME_NODE_VALIDATION?:string;
  OWNER_POLICY_STEPUP_STATE?:DurableObjectNamespace<OwnerPolicyStepUpState>;
  KEY_ENVELOPE_REGISTRY?:DurableObjectNamespace<KeyEnvelopeRegistry>;
  JOIN_RECIPIENT_IDENTITY?:{rebaselineValidatorIdentity(workspace:string,source:string,validator:string,graph:string):Promise<unknown>};
  JOIN_REGISTRY?:{getByName(workspace:string):{
    rebaselineReady():Promise<boolean>;
    sharedKeyMirror(node:string):Promise<boolean>;
    revalidateChunk(access:RebaselineValidationAccess):Promise<boolean>;
    readDetached(...a:Parameters<NonNullable<NonNullable<NonNullable<ProgressDeps["rebaseline"]>["activation"]>["readDetached"]>>):
      ReturnType<NonNullable<NonNullable<NonNullable<ProgressDeps["rebaseline"]>["activation"]>["readDetached"]>>;
  }};

  WORKSPACE_ID:string;
  SYNC_AUTHORITY_STATUS_MODE?:string;
  SYNC_AUTHORITY_GRAPH_ID?:string;
  CHUNK_PROGRESS?:DurableObjectNamespace<ChunkProgressRegistry>;
  SYNC_NODE_IDENTITY?:{
    authenticateIntent(workspace:string,node:string,token:unknown,sequence:unknown,proof:unknown,intent:string):Promise<{workspace:string,nodeId:string}|null>;
    isProofRegisteredAndNotRevoked(workspace:string,node:string):Promise<boolean>;
  };
  CHUNK_STORAGE?:{transfer(phase:Phase,entry:unknown,lease:string,body?:Uint8Array):Promise<unknown>;
    pruneStaging?(workspace:string,opts?:{dryRun?:boolean}):Promise<unknown>;
    pruneSuperseded?(workspace:string,keep:string[],opts?:{dryRun?:boolean}):Promise<unknown>};
  KEY_ENVELOPE_R2_REQUIRED?:string;
  KEY_ENVELOPE_ENABLED?:string;
  KEY_ENVELOPE_R2_MIRROR?:EnvelopeReadinessMirror;
  WORKSPACE_RECOVERY_DEPOSIT_ENABLED?:string;
  WORKSPACE_RECOVERY_REQUIRED?:string;
  KEY_ENVELOPE_READINESS?:{resolveCommitted(scope:Omit<EnvelopeScope,"recoveryFingerprint"|"envelopeSHA256">):Promise<EnvelopeScope|null>;verifyReplica?(scope:EnvelopeScope):Promise<boolean>;verifyReplicaDiagnostic?(scope:EnvelopeScope):Promise<EnvelopeReplicaDiagnostic>};
  CHUNK_READER?:{read(entry:unknown,lease:string):Promise<Uint8Array>};
  JOIN_R2_RESTORE_ENABLED?:string;
  JOIN_R2_RESTORE_ACCESS?:{authorize(proof:JoinRestoreProof,credential:unknown):Promise<JoinRestoreAccess>;revalidate(access:JoinRestoreAccess):Promise<boolean>};
  CHUNK_RECEIPT_SIGNER?:{signClaims(claims:readonly (string|number)[]):Promise<string>};
}
export class ChunkProgressRegistry extends DurableObject<Env> {
  progress:ReturnType<typeof createChunkProgress>;
  private physical:ReturnType<typeof createPhysicalRuntime>;
  constructor(ctx:DurableObjectState,env:Env){
    super(ctx,env);
    // One staging/proof pass re-asks the same liveness many times: memoize
    // positive answers for this isolate (denials are never cached).
    env={...env,SYNC_NODE_IDENTITY:memoizedLiveness(env.SYNC_NODE_IDENTITY)};
    const store=new SQLiteStore(ctx.storage);
    const w=env.WORKSPACE_ID,validationStub=env.JOIN_REGISTRY?.getByName(w),g=
      productionGraphId(env.SYNC_AUTHORITY_STATUS_MODE,env.SYNC_AUTHORITY_GRAPH_ID);
    const configured=env.REBASELINE_OWNER_APPROVAL_ENABLED==="true"&&ctx.id.name===w&&g&&
      env.PHYSICAL_DELTA_POLICY_PUBLIC_JWK&&env.REBASELINE_ACTIVATION_PUBLIC_JWK&&env.OWNER_POLICY_STEPUP_STATE&&
      env.KEY_ENVELOPE_REGISTRY&&env.JOIN_RECIPIENT_IDENTITY?.rebaselineValidatorIdentity&&
      typeof validationStub?.readDetached==="function"&&typeof validationStub?.revalidateChunk==="function"&&
      typeof validationStub?.rebaselineReady==="function"&&env.REBASELINE_SOURCE_NODE_ID&&
      env.REBASELINE_VALIDATOR_NODE_ID&&rebaselinePairAllowed(env,env.REBASELINE_SOURCE_NODE_ID,env.REBASELINE_VALIDATOR_NODE_ID)&&
      env.SYNC_NODE_IDENTITY&&env.CHUNK_STORAGE&&env.CHUNK_READER&&env.CHUNK_RECEIPT_SIGNER&&env.PHYSICAL_DELTA_SIGNER;
    let rb:ProgressDeps["rebaseline"];
    if(configured){
      const owner=env.OWNER_POLICY_STEPUP_STATE!.getByName(w),envs=env.KEY_ENVELOPE_REGISTRY!.getByName(w),validation=validationStub!;
      const pin=(raw:string)=>{const j=JSON.parse(raw);
          if(Object.keys(j).length!==4||j.kty!=="EC"||j.crv!=="P-256"||j.d!==undefined)throw Error("rebaseline_unavailable");
          return crypto.subtle.importKey("jwk",j,{name:"ECDSA",namedCurve:"P-256"},true,["verify"]);
          };
      rb={workspace:w,ownerPin:pin(env.PHYSICAL_DELTA_POLICY_PUBLIC_JWK!),current:async(...a)=>
          decodeRebaselineRPC(await owner.rebaselineCurrent(...a),65536),resolveCommitted:(...a)=>envs.resolveRebaselineCommitted(...a),verifyReplica:(...a)=>
          envs.verifyRebaselineReplica(...a),
        checkEnvelopeFence:a=>envs.rebaselineStageFence(a),verifyHistoricalReceipt:r=>
          env.PHYSICAL_DELTA_SIGNER!.verifyRoot(r),verifySourceCustody:a=>owner.rebaselineSourceCustodyVerified(a),
          validation:{revalidate:a=>validation.revalidateChunk(a)},
        readinessStage:async()=>{
          try{if(await validation.rebaselineReady()!==true)return "readiness-validator";}
          catch{return "readiness-validator";}
          try{if(await owner.rebaselinePrivateReady()!==true)return "readiness-owner";}
          catch{return "readiness-owner";}
          try{if(await envs.rebaselinePrivateReady()!==true)return "readiness-envelope";}
          catch{return "readiness-envelope";}
          return null;
        },
        activation:{receiptPin:pin(env.REBASELINE_ACTIVATION_PUBLIC_JWK!),verifyFreeze:(...a)=>
            envs.rebaselineActivationFence(...a),freezeRecorded:(...a)=>envs.rebaselineFreezeRecorded(...a),
          readDetached:async(...a)=>orderedRebaselineRPCDetachedEvidence(await validation.readDetached(...a)),
          verifyProvision:async(a,m,r,d,p)=>decodeRebaselineRPC(await owner.verifyRebaselinePhysical(a,
            JSON.stringify(m),JSON.stringify(r),JSON.stringify(d),p),65536),
          signReserved:async(...a)=>orderedRebaselineRPCActivation(await owner.signRebaselineDecision(...a)),
          recoverSignature:async(...a)=>{const r=await owner.recoverRebaselineDecision(...a);
            return r?orderedRebaselineRPCActivation(r):null;},
          envelopesSettled:(...a)=>envs.rebaselineSettlementVerified(...a),
          validatorLive:async a=>{
            const p=a.proposal;
              if(p.sourceNode!==env.REBASELINE_SOURCE_NODE_ID||p.validator.nodeId!==env.REBASELINE_VALIDATOR_NODE_ID)return false;
            const v=await env.JOIN_RECIPIENT_IDENTITY!.rebaselineValidatorIdentity(w,p.sourceNode,p.validator.nodeId,p.graphId) as any;
            if(v?.live===true&&v.nodeId===p.validator.nodeId&&v.proofFingerprint===p.validator.proofFingerprint&&
              v.recoveryFingerprint===p.validator.recoveryFingerprint)return true;
            return false;
          },archivedEnvelopeEvidence:(...a)=>envs.archivedRebaselineEvidence(...a)}};
    }
    const readiness=selectLocalEnvelopeReadiness({enabled:env.KEY_ENVELOPE_ENABLED,production:!!g,
      workspace:w,objectName:ctx.id.name,registry:env.KEY_ENVELOPE_REGISTRY,mirror:env.KEY_ENVELOPE_R2_MIRROR},
      env.KEY_ENVELOPE_READINESS);
    this.progress=createChunkProgress({
      store,rebaseline:rb,
      productionGraphId:productionGraphId(env.SYNC_AUTHORITY_STATUS_MODE,env.SYNC_AUTHORITY_GRAPH_ID),
      authenticate:async(workspace,sender,intent,cred:any)=>{
        if(workspace!==env.WORKSPACE_ID||!env.SYNC_NODE_IDENTITY||!cred||cred.nodeId!==sender)return false;
        const identity=await env.SYNC_NODE_IDENTITY.authenticateIntent(workspace,sender,cred.token,cred.sequence,cred.proof,intent);
        return identity?.workspace===workspace&&identity?.nodeId===sender;
      },
      live:async(workspace,node)=>workspace===env.WORKSPACE_ID&&await env.SYNC_NODE_IDENTITY?.isProofRegisteredAndNotRevoked(workspace,node)===true,
      transfer:async(...args)=>{if(!env.CHUNK_STORAGE)throw Error("chunk_storage_unconfigured");return env.CHUNK_STORAGE.transfer(...args);},
      resolveEnvelope:async(scope)=>{if(!readiness)throw Error("key_envelope_unconfigured");return readiness.resolveCommitted(scope);},
      verifyEnvelopeReplica:env.KEY_ENVELOPE_R2_REQUIRED==="true"?async(scope)=>await readiness?.verifyReplica?.(scope)===true:undefined,
      verifyPhysicalReplica:async(scope)=>await readiness?.verifyReplica?.(scope)===true,
      verifyPhysicalReplicaDiagnostic:async(scope)=>{
        if(typeof readiness?.verifyReplicaDiagnostic!=="function")return null;
        return readiness.verifyReplicaDiagnostic(scope);
      },
      workspaceRecoveryEnabled:env.WORKSPACE_RECOVERY_DEPOSIT_ENABLED==="true",
      workspaceRecoveryRequired:env.WORKSPACE_RECOVERY_REQUIRED==="true",
      verifyWorkspaceReplica:async(scope)=>await readiness?.verifyReplica?.(scope)===true,
      read:async(...args)=>{if(!env.CHUNK_READER)throw Error("chunk_reader_unconfigured");return env.CHUNK_READER.read(...args);},
      joinRestore:env.JOIN_R2_RESTORE_ENABLED==="true"&&env.JOIN_R2_RESTORE_ACCESS?{
        authorize:(proof,credential)=>env.JOIN_R2_RESTORE_ACCESS!.authorize(proof,credential),
        revalidate:access=>env.JOIN_R2_RESTORE_ACCESS!.revalidate(access),
      }:undefined,
      sign:async(claims)=>{if(!env.CHUNK_RECEIPT_SIGNER)throw Error("chunk_signer_unconfigured");return env.CHUNK_RECEIPT_SIGNER.signClaims(claims);},
    });
    this.physical=createPhysicalRuntime(env,store,p=>this.progress.physicalBaselineEvidence(p),(p,observe)=>
      this.progress.rebaselineBaselineEvidence(p,observe),readiness);
  }
  rebaselineDecisionPhase(id:string){return this.progress.decisionPhase(id);}
  rebaselineStaged(...a:Parameters<typeof this.progress.rebaselineStaged>){a[0]=orderedRebaselineRPCApproval(a[0]);
      return this.progress.rebaselineStaged(...a);}
  stageRebaseline(...a:Parameters<typeof this.progress.stageRebaseline>){a[0]=orderedRebaselineRPCApproval(a[0]);
      return this.scoped(()=>this.progress.stageRebaseline(...a));}
  async activateRebaseline(...a:Parameters<typeof this.progress.activateRebaseline>){a[0]=orderedRebaselineRPCApproval(a[0]);
      return JSON.stringify(await this.scoped(()=>this.progress.activateRebaseline(...a)));}
  async abortRebaseline(...a:Parameters<typeof this.progress.abortRebaseline>){a[0]=orderedRebaselineRPCApproval(a[0]);
      return JSON.stringify(await this.progress.abortRebaseline(...a));}
  finalizeRebaseline(...a:Parameters<typeof this.progress.finalizeRebaseline>){a[0]=orderedRebaselineRPCApproval(a[0]);
      return this.progress.finalizeRebaseline(...a);}
  historicalSourceEvidence(...a:Parameters<typeof this.progress.historicalSourceEvidence>){
    if(this.env.REBASELINE_OWNER_APPROVAL_ENABLED!=="true")throw Error("rebaseline_unavailable");
    return this.progress.historicalSourceEvidence(...a);
  }
  async activeRebaselineJoinEvidence(...a:Parameters<typeof this.progress.activeRebaselineJoinEvidence>){
      a[0]=orderedRebaselineRPCApproval(a[0]);
      return JSON.stringify(await this.progress.activeRebaselineJoinEvidence(...a));}
  async rebaselineOwnerEvidence(...a:Parameters<typeof this.progress.rebaselineOwnerEvidence>){
      a[0]=orderedRebaselineRPCApproval(a[0]);
      return JSON.stringify(await this.scoped(()=>this.progress.rebaselineOwnerEvidence(...a)));}
  async finalizedSourceActivation(...a:Parameters<typeof this.progress.finalizedSourceActivation>){
      a[0]=orderedRebaselineRPCApproval(a[0]);
      return JSON.stringify(await this.scoped(()=>this.progress.finalizedSourceActivation(...a)));}
  async retainedRebaselineDecision(...a:Parameters<typeof this.progress.retainedDecision>){a[0]=orderedRebaselineRPCApproval(a[0]);
      return JSON.stringify(await this.progress.retainedDecision(...a));}
  preparedRebaselineDecision(...a:Parameters<typeof this.progress.preparedMatches>){return this.progress.preparedMatches(orderedRebaselineRPCActivationBody(a[0]));}
  durableRebaselineActivation(...a:Parameters<typeof this.progress.durableActivation>){return this.progress.durableActivation(orderedRebaselineRPCActivation(a[0]));}
  async readStagedRebaselineEvidence(...a:Parameters<typeof this.progress.readStagedRebaselineEvidence>){
      a[0]=orderedRebaselineRPCApproval(a[0]);
      return JSON.stringify(await this.scoped(()=>this.progress.readStagedRebaselineEvidence(...a)));}
  stagedValidationFence(...a:Parameters<typeof this.progress.stagedValidationFence>){a[0]=orderedRebaselineRPCApproval(a[0]);
      return this.progress.stagedValidationFence(...a);}
  readStagedRebaselineChunk(...a:Parameters<typeof this.progress.readStagedRebaselineChunk>){
      a[0]=orderedRebaselineRPCValidationAccess(a[0]);
      return this.progress.readStagedRebaselineChunk(...a);}
  readStagedRebaselineChunks(...a:Parameters<typeof this.progress.readStagedRebaselineChunks>){
      a[0]=orderedRebaselineRPCValidationAccess(a[0]);
      return this.progress.readStagedRebaselineChunks(...a);}
  // Begin/commit/stage/activation re-verify the approval through the owner,
  // envelope and replica authorities; one owner proof scope per call keeps
  // that to a single physical proof pass instead of one per callback.
  private scoped<T>(work:()=>T|Promise<T>):Promise<T>{
    const owner=this.env.REBASELINE_OWNER_APPROVAL_ENABLED==="true"&&this.env.OWNER_POLICY_STEPUP_STATE?
      this.env.OWNER_POLICY_STEPUP_STATE.getByName(this.env.WORKSPACE_ID):null;
    return withRebaselineCurrentScope(owner,async()=>await work());
  }
  // Readiness fans out to the validation, owner, envelope and replica
  // authorities (4+ Durable Object requests) and every source request and
  // owner poll asks for it. A "ready" answer is reused for 60 s per object;
  // a blocked stage is never cached.
  private readyUntil=0;
  async rebaselineReadinessStage(){
    if(Date.now()<this.readyUntil)return null;
    const stage=await this.progress.rebaselineReadinessStage();
    this.readyUntil=stage===null?Date.now()+60_000:0;
    return stage;
  }
  async rebaselineReady(){return await this.rebaselineReadinessStage()===null;}
  async rebaselineCurrent(raw:string){
    let stage:RebaselineBlockedStage="physical-current";
    try{
      const chain=decodeRebaselineRPC<PhysicalChain>(raw,4096);
      return JSON.stringify({evidence:await this.physical.rebaselineCurrent(chain,value=>{stage=value;})});
    }catch{return JSON.stringify({blockedStage:stage});}
  }
  eligiblePhysicalPolicy(policy:unknown){return this.physical.eligiblePhysicalPolicy(policy);}
  installPhysicalPolicy(policy:unknown,signature:unknown){return this.physical.installPhysicalPolicy(policy,signature);}
  physicalInitialize(...args:Parameters<typeof this.physical.ensureInitialized>){return this.physical.ensureInitialized(...args);}
  physicalStatus(...args:Parameters<typeof this.physical.status>){return this.physical.status(...args);}
  physicalReceipt(...args:Parameters<typeof this.physical.getReceipt>){return this.physical.getReceipt(...args);}
  physicalPublish(...args:Parameters<typeof this.physical.publish>){return this.physical.publish(...args);}
  physicalNext(...args:Parameters<typeof this.physical.next>){return this.physical.next(...args);}
  physicalRead(...args:Parameters<typeof this.physical.download>){return this.physical.download(...args);}
  authorizePhysicalStorage(...args:Parameters<typeof this.physical.authorizePhysicalStorage>){return this.physical.authorizePhysicalStorage(...args);}
  async readiness(){
    const graphId=productionGraphId(this.env.SYNC_AUTHORITY_STATUS_MODE,this.env.SYNC_AUTHORITY_GRAPH_ID);
    if(!graphId||!this.env.SYNC_NODE_IDENTITY||!this.env.CHUNK_STORAGE||!this.env.KEY_ENVELOPE_READINESS||!this.env.CHUNK_READER||!this.env.CHUNK_RECEIPT_SIGNER)
      throw Error("sync_authority_status_unavailable");
    return {version:1,workspaceId:this.env.WORKSPACE_ID,graphId,mode:"production",
      status:await this.progress.hasVerifiedBaseline(this.env.WORKSPACE_ID)?"verified":"linked"};
  }
  joinSourceEvidence(workspace:string,sourceNode:string,dataset:string,graph:string){if(workspace!==this.env.WORKSPACE_ID)throw Error("join_source_evidence_denied");return this.progress.joinSourceEvidence(workspace,sourceNode,dataset,graph);}
  backupProgress(){
    const graphId=productionGraphId(this.env.SYNC_AUTHORITY_STATUS_MODE,this.env.SYNC_AUTHORITY_GRAPH_ID);
    if(!graphId)throw Error("sync_authority_status_unavailable");
    return {version:1,workspaceId:this.env.WORKSPACE_ID,graphId,mode:"production",rows:this.progress.backupProgress(this.env.WORKSPACE_ID)};
  }
  // Storage cleanup after promotion/expiry. Dry run unless dryRun===false.
  // The retained set comes from this authority, never from the caller.
  async pruneChunks(opts?:{dryRun?:boolean}){
    const storage=this.env.CHUNK_STORAGE;
    if(typeof storage?.pruneStaging!=="function"||typeof storage?.pruneSuperseded!=="function")throw Error("chunk_prune_storage_rpc_missing");
    const dryRun=opts?.dryRun!==false,keep=this.progress.retainedChunkManifests(this.env.WORKSPACE_ID);
    return {dryRun,retainedManifests:keep.length,
      staging:await storage.pruneStaging(this.env.WORKSPACE_ID,{dryRun}),
      superseded:await storage.pruneSuperseded(this.env.WORKSPACE_ID,keep,{dryRun})};
  }
  setRule(p:any,enabled:boolean,expectedEpoch:number){if(p?.workspace!==this.env.WORKSPACE_ID)throw Error("chunk_scope_invalid");return this.progress.setRule(p,enabled,expectedEpoch);}
  initialApproved(p:any){return p?.workspace===this.env.WORKSPACE_ID&&this.progress.initialApproved(p);}
  begin(...args:Parameters<typeof this.progress.begin>){return this.scoped(()=>this.progress.begin(...args));}
  receipt(...args:Parameters<typeof this.progress.receipt>){return this.scoped(()=>this.progress.receipt(...args));}
  operation(...args:Parameters<typeof this.progress.operation>){return this.progress.operation(...args);}
  ensure(...args:Parameters<typeof this.progress.ensure>){return this.progress.ensure(...args);}
  ensureRange(...args:Parameters<typeof this.progress.ensureRange>){return this.progress.ensureRange(...args);}
  status(...args:Parameters<typeof this.progress.status>){return this.progress.status(...args);}
  commit(...args:Parameters<typeof this.progress.commit>){return this.scoped(()=>this.progress.commit(...args));}
  renewReceipt(...args:Parameters<typeof this.progress.renewReceipt>){return this.scoped(()=>this.progress.renewReceipt(...args));}
  readChunk(...args:Parameters<typeof this.progress.readChunk>){return this.progress.readChunk(...args);}
  readJoinManifest(...args:Parameters<typeof this.progress.readJoinManifest>){if(this.env.JOIN_R2_RESTORE_ENABLED!=="true")throw Error("join_restore_unavailable");return this.progress.readJoinManifest(...args);}
  readJoinChunk(...args:Parameters<typeof this.progress.readJoinChunk>){if(this.env.JOIN_R2_RESTORE_ENABLED!=="true")throw Error("join_restore_unavailable");return this.progress.readJoinChunk(...args);}
  joinCommittedChunk(...args:Parameters<typeof this.progress.joinCommittedChunk>){return this.env.JOIN_R2_RESTORE_ENABLED==="true"?this.progress.joinCommittedChunk(...args):false;}
  verifyPolicy(...args:Parameters<typeof this.progress.verifyPolicy>){return this.progress.verifyPolicy(...args);}
  eligible(raw:unknown){const probe=parseChunkPolicyProbe(raw);if(probe.workspace!==this.env.WORKSPACE_ID)return false;return this.progress.eligible(probe);}
  authorizeLease(lease:string,entry:unknown,phase:Phase){
    if(!["stage","promote","verify"].includes(phase))throw Error("chunk_write_lease_invalid");
    return this.progress.authorizeLease(lease,entry,phase);
  }
  authorizeReadLease(lease:string,entry:unknown){return this.progress.authorizeLease(lease,entry,"read");}
}
function registry(env:Env){
  if(!env.CHUNK_PROGRESS||!env.WORKSPACE_ID)throw Error("chunk_authority_unconfigured");
  return env.CHUNK_PROGRESS.getByName(env.WORKSPACE_ID);
}
// Bind only to trusted owner policy manager, never storage or browser.
export class ChunkPolicyManager extends WorkerEntrypoint<Env>{
  setRule(...args:Parameters<ChunkProgressRegistry["setRule"]>){return registry(this.env).setRule(...args);}
  initialApproved(p:unknown){return registry(this.env).initialApproved(p);}
}
// Bind to authenticated private transport only. No storage keys or grants.
export class ChunkCoordinator extends WorkerEntrypoint<Env>{
  begin(...args:Parameters<ChunkProgressRegistry["begin"]>){return registry(this.env).begin(...args);}
  receipt(...args:Parameters<ChunkProgressRegistry["receipt"]>){return registry(this.env).receipt(...args);}
  operation(...args:Parameters<ChunkProgressRegistry["operation"]>){return registry(this.env).operation(...args);}
  ensure(...args:Parameters<ChunkProgressRegistry["ensure"]>){return registry(this.env).ensure(...args);}
  ensureRange(...args:Parameters<ChunkProgressRegistry["ensureRange"]>){return registry(this.env).ensureRange(...args);}
  status(...args:Parameters<ChunkProgressRegistry["status"]>){return registry(this.env).status(...args);}
  commit(...args:Parameters<ChunkProgressRegistry["commit"]>){return registry(this.env).commit(...args);}
  verifyPolicy(raw:unknown,credential:unknown){const probe=parseChunkPolicyProbe(raw);if(probe.mode!=="backup")throw Error("chunk_policy_probe_invalid");return registry(this.env).verifyPolicy(probe,credential);}
}
export class ChunkLeaseVerifier extends WorkerEntrypoint<Env>{
  authorizeLease(...args:Parameters<ChunkProgressRegistry["authorizeLease"]>){return registry(this.env).authorizeLease(...args);}
}

// Bind only to the approved recipient ingress, never storage or policy manager.
export class ChunkRecipientCoordinator extends WorkerEntrypoint<Env>{
  renewReceipt(...args:Parameters<ChunkProgressRegistry["renewReceipt"]>){return registry(this.env).renewReceipt(...args);}
  readChunk(...args:Parameters<ChunkProgressRegistry["readChunk"]>){return registry(this.env).readChunk(...args);}
  verifyPolicy(raw:unknown,credential:unknown){const probe=parseChunkPolicyProbe(raw);if(probe.mode!=="restore")throw Error("chunk_policy_probe_invalid");return registry(this.env).verifyPolicy(probe,credential);}
}
export class ChunkReadLeaseVerifier extends WorkerEntrypoint<Env>{
  authorizeReadLease(...args:Parameters<ChunkProgressRegistry["authorizeReadLease"]>){return registry(this.env).authorizeReadLease(...args);}
}

// Bind only to Gate's existing owner-authenticated overview. No mutation,
 // object names, manifest data, caller scope or grant methods.
export class ChunkAuthorityStatus extends WorkerEntrypoint<Env>{
  readiness(){return registry(this.env).readiness();}
  backupProgress(){return registry(this.env).backupProgress();}
}


// Bind only to the independently approved baseline policy signer.
export class BaselinePolicyEligibility extends WorkerEntrypoint<Env>{eligible(raw:unknown){return registry(this.env).eligible(raw);}}

// Private custody verifier only. Never expose through public Gate or device HTTP.
export class JoinBaselineEvidence extends WorkerEntrypoint<Env>{evidence(workspace:string,node:string,dataset:string,graph:string){return registry(this.env).joinSourceEvidence(workspace,node,dataset,graph);}}

// Bind only to the separately reviewed machine ingress in the existing Gate
// Worker. No ordinary recipient or public RPC can use this capability.
export class JoinR2ChunkReader extends WorkerEntrypoint<Env>{
  readManifest(...args:Parameters<ChunkProgressRegistry["readJoinManifest"]>){return registry(this.env).readJoinManifest(...args);}
  readChunk(...args:Parameters<ChunkProgressRegistry["readJoinChunk"]>){return registry(this.env).readJoinChunk(...args);}
}
export class JoinR2ChunkEvidence extends WorkerEntrypoint<Env>{
  committedChunk(...args:Parameters<ChunkProgressRegistry["joinCommittedChunk"]>){return registry(this.env).joinCommittedChunk(...args);}
}

// Bind to proof-authenticated machine ingress only; no owner mutation or leases.
export class PhysicalDeltaCoordinator extends WorkerEntrypoint<Env>{
  initialize(...args:Parameters<ChunkProgressRegistry["physicalInitialize"]>){return registry(this.env).physicalInitialize(...args);}
  status(...args:Parameters<ChunkProgressRegistry["physicalStatus"]>){return registry(this.env).physicalStatus(...args);}
  receipt(...args:Parameters<ChunkProgressRegistry["physicalReceipt"]>){return registry(this.env).physicalReceipt(...args);}
  publish(...args:Parameters<ChunkProgressRegistry["physicalPublish"]>){return registry(this.env).physicalPublish(...args);}
  next(...args:Parameters<ChunkProgressRegistry["physicalNext"]>){return registry(this.env).physicalNext(...args);}
  read(...args:Parameters<ChunkProgressRegistry["physicalRead"]>){return registry(this.env).physicalRead(...args);}
}
// Private Storage lease verifier only. Cannot initialize or publish.
export class PhysicalDeltaLeaseVerifier extends WorkerEntrypoint<Env>{
 authorizePhysicalStorage(...args:Parameters<ChunkProgressRegistry["authorizePhysicalStorage"]>){return registry(this.env).authorizePhysicalStorage(...args);}
}
