import {memoizedLiveness} from "../worker/src/live-cache.ts";
import {rebaselinePairAllowed,sameNodeValidationEnabled} from "./rebaseline-same-node.ts";
import {parseRebaselineCandidateAckIntent,parseRebaselineCandidateAck} from "./rebaseline-candidate-ack.ts";
import {createContinuationOwnerStepup} from "./rebaseline-continuation.ts";
import {verifyLegacyGateOwner} from "./legacy-gate-passkey-policy.ts";
import {decodeRebaselineRPC,orderedRebaselineRPCApproval,orderedRebaselineRPCActivationBody,orderedRebaselineRPCActivation,orderedRebaselineRPCWitness,orderedRebaselineRPCDetachedEvidence} from "./rebaseline-rpc.ts";
import type {JoinRestoreIntent} from "./join-r2-restore-policy.ts";
import {signRebaselineActivation,type RebaselineActivationBody,type SignedRebaselineActivation} from "./rebaseline-activation.ts";
import {physicalHex} from "./physical-delta-policy.ts";
import {activationJobKey,activationJobPoll,activationJobAfterRun,activationJobRetryMillis,type ActivationJob} from "./rebaseline-activation-job.ts";
import {createRebaselineSourceProvisioning,verifyFinalizedRebaselineSourcePackage,type StagedSourcePackage,
    type ActiveRebaselineJoinScope,type ActiveRebaselineJoinPin} from "./rebaseline-source-provisioning.ts";
import {verifyRebaselineSourceCustody,type RebaselineCustodyPin} from "./rebaseline-source-custody.ts";
import {parseEnvelopeScope} from "./key-envelope-registry.ts";
import {createRebaselineCandidateAuthority,canonicalNativePreparedEnvelopes,RebaselineStageDenied,
    nativeRebaselineCandidateDigest,canonicalExpiredNativePreparation,nativeRebaselinePreparationDigest} from "./rebaseline-candidate-authority.ts";
import {createRebaselineOwnerStepUp,verifyRebaselineApproval,rebaselineAutoApprovalEnabled,type RebaselineWitness,
    type SignedRebaselineApproval,type AutoSignResult} from "./rebaseline-approval.ts";
import {createRebaselineOwnerBoundary} from "./rebaseline-owner-boundary.ts";
import {parseRebaselineReference,isRebaselineBlockedStage} from "./rebaseline-owner-view.ts";
import type {ChunkProgressRegistry} from "./chunk-progress-entrypoint.ts";
type ProgressResult<K extends keyof ChunkProgressRegistry["progress"]> =
  ChunkProgressRegistry["progress"][K] extends (...args:any[])=>infer R?Awaited<R>:never;
import type {PhysicalChain} from "./physical-delta-authority.ts";
import {digest} from "../worker/src/auth.ts";
import {DurableObject,WorkerEntrypoint} from "cloudflare:workers";
import {canonicalWorkspaceRecoveryDeposit,consumeWorkspaceRecoveryDepositWitness} from "./workspace-recovery-deposit.ts";
import type {KeyEnvelopeRegistry} from "./key-envelope-entrypoint.ts";
import {verifyOwner} from "../worker/src/auth.ts";
import {SQLiteStore} from "../worker/src/store.ts";
import {createRebaselineStaging,approvalWhenStaged,withRebaselineCurrentScope,stagingMaxAttempts,stagingRetryMillis,stagingStaleMillis,
  type StagingAuthorities} from "./rebaseline-staging.ts";
import {createOwnerPolicyStepUp,consumeUnlockPolicyApproval} from "./owner-policy-stepup.ts";
import {createLegacyOwnerPolicyStepUp} from "./owner-policy-legacy-stepup.ts";
import {createJoinPasskeyApproval} from "./join-passkey-approval.ts";
import type {JoinPasskeyEnv} from "./join-passkey-approval.ts";
import type {LegacyOwnerStepUpEnv} from "./owner-policy-legacy-stepup.ts";
import type {ApprovalState} from "../kms/worker.ts";
interface Env extends LegacyOwnerStepUpEnv {
 REBASELINE_OWNER_APPROVAL_ENABLED?:string;
 REBASELINE_TARGET_SCHEMA_SHA256?:string;
 REBASELINE_AUTO_APPROVE?:string;
 REBASELINE_SAME_NODE_VALIDATION?:string;
 REBASELINE_ACTIVATION_PUBLIC_JWK?:string;
 REBASELINE_SOURCE_CUSTODY_PIN?:string;
 BASELINE_POLICY_SIGNING_PRIVATE_JWK?:string;
 CHUNK_RECEIPT_PRIVATE_JWK?:string;
 JOIN_REGISTRY?:{getByName(workspace:string):{prepare(approval:SignedRebaselineApproval):Promise<unknown>;
       readDetached(approval:SignedRebaselineApproval,manifestSHA256:string,receiptSHA256:string):Promise<{proofSHA256:
         string;
         manifestSHA256:string;
         receiptSHA256:string;
         validatorNode:string;
         validatorProofFingerprint:string;
         validatorRecoveryFingerprint:string}|null>;
       validationStatus?(approval:SignedRebaselineApproval,activation:SignedRebaselineActivation):Promise<{manifestSHA256:
         string;
         receiptSHA256:string;
         validatedAt:number}|null>;
       activationCandidate(approval:SignedRebaselineApproval):Promise<{manifestSHA256:string;
         receiptSHA256:string;
         validatedAt:number}|null>}};

 BASELINE_POLICY_DEVICE_PIN?:string;
 BASELINE_POLICY_OWNER_FINGERPRINT?:string;
 PHYSICAL_DELTA_POLICY_PUBLIC_JWK?:string;
 CHUNK_PROGRESS?:DurableObjectNamespace<ChunkProgressRegistry>;
 JOIN_RECIPIENT_IDENTITY?:{rebaselineValidatorIdentity(workspace:string,source:string,validator:string,graph:string):Promise<unknown>};
 BASELINE_POLICY_SIGNER?:NonNullable<LegacyOwnerStepUpEnv["BASELINE_POLICY_SIGNER"]>&{signRebaseline?(proposal:
     unknown,proof:unknown,nonce:string,witness:RebaselineWitness):Promise<SignedRebaselineApproval|null>;
     signRebaselineAuto?(proposal:unknown,nonce:string,witness:RebaselineWitness):Promise<AutoSignResult|null>};

 PHYSICAL_DELTA_OWNER_ENABLED?:string;
 JOIN_PASSKEY_REQUIRED?:string; JOIN_GRAPH_ID?:string;
 LEGACY_GATE_PASSKEY_POLICY?:NonNullable<LegacyOwnerStepUpEnv["LEGACY_GATE_PASSKEY_POLICY"]>&NonNullable<JoinPasskeyEnv["LEGACY_GATE_PASSKEY_POLICY"]>;
 OWNER_POLICY_STEPUP_STATE?:DurableObjectNamespace<OwnerPolicyStepUpState>;
 APPROVAL_STATE?:DurableObjectNamespace<ApprovalState>;
 KEY_ENVELOPE_OWNER_POLICY_ENABLED?:string;
 KEY_ENVELOPE_REGISTRY?:DurableObjectNamespace<KeyEnvelopeRegistry>;
 SYNC_NODE_IDENTITY?:{authenticateIntent(workspace:string,node:string,token:unknown,sequence:unknown,proof:unknown,intent:string):Promise<{workspace:string,nodeId:string}|null>;isProofRegisteredAndNotRevoked(workspace:string,node:string):Promise<boolean>};
}
export class OwnerPolicyStepUpState extends DurableObject<Env>{
  private stepup:ReturnType<typeof createOwnerPolicyStepUp>|ReturnType<typeof createLegacyOwnerPolicyStepUp>;
  private rebaselineCandidate:ReturnType<typeof createRebaselineCandidateAuthority>|null=null;
  private rebaselineStepup:ReturnType<typeof createRebaselineOwnerStepUp>|null=null;
  private rebaselineOwner:ReturnType<typeof createRebaselineOwnerBoundary>|null=null;
  private continuation:ReturnType<typeof createContinuationOwnerStepup>|null=null;
  private joinApproval:ReturnType<typeof createJoinPasskeyApproval>;
  private staging:ReturnType<typeof createRebaselineStaging>|null=null;
  // One full physical proof pass per approval read / staging run. Every
  // caller inside the scope (review, auto approval, the signer's fresh
  // checks, both staging authorities) re-enters this DO and reuses the same
  // verified evidence instead of repeating ~40 sequential private RPCs.
  private currentScope:CurrentScope|null=null;
  private scopeIds=new Map<string,CurrentScope>();
  private scopedCurrent(raw:string,read:(raw:string)=>Promise<string>):Promise<string>{
    const scope=this.currentScope;
    if(!scope||Date.now()-scope.at>=rebaselineCurrentScopeMillis)return read(raw);
    let pass=scope.memo.get(raw);
    if(!pass){pass=read(raw);
        scope.memo.set(raw,pass);
        pass.catch(()=>{if(scope.memo.get(raw)===pass)scope.memo.delete(raw);});}
    return pass;
  }
  private openScope():CurrentScope{
    const t=Date.now();
    if(!this.currentScope||t-this.currentScope.at>=rebaselineCurrentScopeMillis)
      this.currentScope={at:t,memo:new Map<string,Promise<string>>(),holders:0};
    this.currentScope.holders++;
    return this.currentScope;
  }
  private closeScope(scope:CurrentScope){
    scope.holders--;
    if(scope.holders<=0&&this.currentScope===scope)this.currentScope=null;
  }
  private async inCurrentScope<T>(work:()=>Promise<T>):Promise<T>{
    const scope=this.openScope();
    try{return await work();}finally{this.closeScope(scope);}
  }
  // Request-wide scope for private callers whose request fans out through
  // other DOs (source delivery, chunk begin/commit/activation). Memoization
  // only: it grants nothing and expires with rebaselineCurrentScopeMillis.
  openRebaselineCurrentScope():string{
    const t=Date.now();
    for(const [k,v] of this.scopeIds)if(t-v.at>=rebaselineCurrentScopeMillis){this.scopeIds.delete(k);
        this.closeScope(v);}
    if(this.scopeIds.size>=64)return "";
    const id=crypto.randomUUID();
    this.scopeIds.set(id,this.openScope());
    return id;
  }
  closeRebaselineCurrentScope(id:string){
    const scope=this.scopeIds.get(id);
    if(scope){this.scopeIds.delete(id);
        this.closeScope(scope);}
  }
  constructor(ctx:DurableObjectState,env:Env){
    super(ctx,env);this.joinApproval=createJoinPasskeyApproval(new SQLiteStore(ctx.storage),env);
    // The adapter is constructed inside Security. Never trust an environment
    // RPC named KMS_UNLOCK_POLICY or expose policy mutation to a caller.
    const policyEnv={...env,WORKSPACE_RECOVERY_DEPOSIT_APPROVAL:env.WORKSPACE_RECOVERY_DEPOSIT_ENABLED==="true"&&
      env.KEY_ENVELOPE_OWNER_POLICY_ENABLED==="true"&&env.WORKSPACE_ID&&ctx.id.name===env.WORKSPACE_ID&&env.KEY_ENVELOPE_REGISTRY?
      {mutate:async(proposal:unknown,owner:string,nonce:string)=>{
        return env.KEY_ENVELOPE_REGISTRY!.getByName(env.WORKSPACE_ID!).approveWorkspaceRecoveryDeposit(proposal,owner,nonce);
      }}:undefined,KMS_UNLOCK_POLICY:env.KMS_UNLOCK_POLICY_ENABLED==="true"&&env.WORKSPACE_ID&&ctx.id.name===env.WORKSPACE_ID&&env.APPROVAL_STATE?
      {mutate:async(proposal:unknown,owner:string,nonce:string)=>{
        const workspace=env.WORKSPACE_ID!,stub=env.APPROVAL_STATE!.get(env.APPROVAL_STATE!.idFromName(workspace));
        const out=await stub.setUnlockPolicy({role:"owner",workspace,subject:owner},proposal,nonce);
        return "result" in out?out.result:null;
      }}:undefined,KMS_MANUAL_DECISION:env.KMS_UNLOCK_POLICY_ENABLED==="true"&&env.WORKSPACE_ID&&ctx.id.name===env.WORKSPACE_ID&&env.APPROVAL_STATE?
      {mutate:async(proposal:unknown,owner:string,nonce:string)=>{
        const workspace=env.WORKSPACE_ID!,stub=env.APPROVAL_STATE!.get(env.APPROVAL_STATE!.idFromName(workspace));
        const out=await stub.decideManual({role:"owner",workspace,subject:owner},proposal,nonce);
        return "result" in out?out.result:null;
      }}:undefined,
      KMS_REGISTRATION:env.KMS_REGISTRATION_ENABLED==="true"&&env.KMS_UNLOCK_POLICY_ENABLED==="true"&&env.WORKSPACE_ID&&ctx.id.name===env.WORKSPACE_ID&&env.APPROVAL_STATE?
      {mutate:async(proposal:unknown,owner:string,nonce:string)=>{
        const workspace=env.WORKSPACE_ID!,stub=env.APPROVAL_STATE!.getByName(workspace);
        const out=await stub.approveRegistration({role:"owner",workspace,subject:owner},proposal,nonce);
        return "result" in out?out.result:null;
      }}:undefined};
    this.stepup=env.OWNER_POLICY_PASSKEY_MODE==="legacy-gate"?createLegacyOwnerPolicyStepUp(new SQLiteStore(ctx.storage),policyEnv):createOwnerPolicyStepUp(new SQLiteStore(ctx.storage),policyEnv);
    const w=env.WORKSPACE_ID,g=env.SYNC_AUTHORITY_GRAPH_ID,source=env.REBASELINE_SOURCE_NODE_ID,validator=env.REBASELINE_VALIDATOR_NODE_ID;
    if(env.REBASELINE_OWNER_APPROVAL_ENABLED==="true"&&env.OWNER_POLICY_PASSKEY_MODE==="legacy-gate"&&w&&
      ctx.id.name===w&&g&&source&&validator&&rebaselinePairAllowed(env,source,validator)&&
      env.PHYSICAL_DELTA_POLICY_PUBLIC_JWK&&env.BASELINE_POLICY_OWNER_FINGERPRINT&&env.BASELINE_POLICY_DEVICE_PIN&&
        env.BASELINE_POLICY_SIGNER?.signRebaseline&&env.CHUNK_PROGRESS&&
        env.JOIN_RECIPIENT_IDENTITY?.rebaselineValidatorIdentity&&env.SYNC_NODE_IDENTITY&&
        env.LEGACY_GATE_PASSKEY_POLICY?.beginMapping&&env.LEGACY_GATE_PASSKEY_POLICY.finishMapping){
      const store=new SQLiteStore(ctx.storage),chunk=env.CHUNK_PROGRESS.getByName(w),identity=memoizedLiveness(env.SYNC_NODE_IDENTITY)!;
      if(env.KEY_ENVELOPE_REGISTRY)this.staging=createRebaselineStaging({store,
        authorities:rebaselineStagingAuthorities(env.KEY_ENVELOPE_REGISTRY.getByName(w),chunk),
        setAlarm:at=>{console.log(JSON.stringify({event:"rebaseline_staging_alarm_scheduled",at:new Date(at).toISOString()}));
          return this.scheduleAlarm(at);},record:(node,operationId,reason)=>this.recordAutoStatus(node,operationId,reason)});
      const ownerPackages=async(workspace:string,node:string)=>"readRebaselineOwnerPackages" in this.stepup?
        this.stepup.readRebaselineOwnerPackages(workspace,node):null;
      const verifyPin=async()=>{
        const j=JSON.parse(env.PHYSICAL_DELTA_POLICY_PUBLIC_JWK!);
        if(Object.keys(j).length!==4||j.crv!=="P-256"||j.kty!=="EC"||await digest(JSON.stringify({crv:j.crv,kty:
            j.kty,x:j.x,y:j.y}))!==env.BASELINE_POLICY_OWNER_FINGERPRINT)throw Error("rebaseline_unavailable");
        return crypto.subtle.importKey("jwk",j,{name:"ECDSA",namedCurve:"P-256"},false,["verify"]);
      };
      this.rebaselineCandidate=createRebaselineCandidateAuthority({store,workspace:w,graphId:g,ownerPublicJWK:
          env.PHYSICAL_DELTA_POLICY_PUBLIC_JWK,ownerFingerprint:env.BASELINE_POLICY_OWNER_FINGERPRINT,sourcePin:env.BASELINE_POLICY_DEVICE_PIN,
        targetSchema: env.REBASELINE_TARGET_SCHEMA_SHA256,autoApprove:rebaselineAutoApprovalEnabled(env),sameNodeValidation:sameNodeValidationEnabled(env),
        authenticate:async(workspace,node,intent,raw)=>{
          if(workspace!==w||node!==source||!raw||typeof raw!=="object"||Object.keys(raw).length!==4)return false;
          const credential=raw as Record<string,unknown>;
          if(credential.nodeId!==node||!Object.hasOwn(credential,"token")||!Object.hasOwn(credential,"sequence")||
            !Object.hasOwn(credential,"proof"))return false;
          const verified=await identity.authenticateIntent(workspace,node,credential.token,credential.sequence,credential.proof,intent);
          return verified?.workspace===w&&verified.nodeId===node;
        },
        live:(workspace,node)=>identity.isProofRegisteredAndNotRevoked(workspace,node),ownerPackages,
        validatorIdentity:async(workspace,node,graph)=>{
          if(workspace!==w||node!==source||graph!==g)return null;
          const r=await env.JOIN_RECIPIENT_IDENTITY!.rebaselineValidatorIdentity(workspace,node,validator,graph) as any;
          return r?.live===true&&r.nodeId===validator?{nodeId:r.nodeId,proofFingerprint:r.proofFingerprint,
              recoveryFingerprint:r.recoveryFingerprint,mode:r.mode}:null;
        },signedNeverActivated:async(operationId:string,proposalSHA256:string)=>{
          // Evidence, not a grant: the exact retained signed approval, no
          // chunk activation decision row and no recorded envelope freeze.
          try{
            const a=await this.rebaselineStepup?.readRetainedForActivation(w,source,operationId,proposalSHA256);
            if(!a||a.proposal.expiresAt>Math.floor(Date.now()/1000))return false;
            if(await chunk.rebaselineDecisionPhase(a.witness.proposalSHA256)!==null)return false;
            const envs=env.KEY_ENVELOPE_REGISTRY?.getByName(w);
            if(!envs||await envs.retainedRebaselineFreeze(a))return false;
            console.log(JSON.stringify({event:"rebaseline_expired_signed_release_eligible"}));
            return true;
          }catch{return false;}
        },current:async(chain:PhysicalChain)=>{
          const r=decodeRebaselineRPC<{evidence?:Awaited<ReturnType<ReturnType<typeof import("./physical-delta-runtime.ts").createPhysicalRuntime>["rebaselineCurrent"]>>;blockedStage?:unknown}>(
            await this.scopedCurrent(JSON.stringify(chain),raw=>chunk.rebaselineCurrent(raw)),65536);
          if(Object.keys(r).length!==1)throw Error("rebaseline_unavailable");
          if(isRebaselineBlockedStage(r.blockedStage))throw new RebaselineStageDenied(r.blockedStage);
          if(!r.evidence)throw Error("rebaseline_unavailable");
          return r.evidence;
        }});
      this.rebaselineStepup=createRebaselineOwnerStepUp(store,env,{beginMapping:(...a)=>
          env.LEGACY_GATE_PASSKEY_POLICY!.beginMapping!(...a),finishMapping:(...a)=>
          env.LEGACY_GATE_PASSKEY_POLICY!.finishMapping!(...a)},this.rebaselineCandidate.current,
        async(...a)=>{const signed=await env.BASELINE_POLICY_SIGNER!.signRebaseline!(...a);
          return signed?orderedRebaselineRPCApproval(signed):null;},async(raw,workspace,now)=>
          verifyRebaselineApproval(raw,workspace,await verifyPin(),now));
      this.continuation=createContinuationOwnerStepup({store,env,
        resolve:ref=>this.rebaselineCandidate!.continuationReview(ref),
        stillCurrent:(tx,scope)=>this.rebaselineCandidate!.continuationStillCurrent(tx,scope),
        passkey:{beginMapping:(...a)=>env.LEGACY_GATE_PASSKEY_POLICY!.beginMapping!(...a),
          finishMapping:(...a)=>env.LEGACY_GATE_PASSKEY_POLICY!.finishMapping!(...a)}});
      this.rebaselineOwner=createRebaselineOwnerBoundary({env,graph:g,sourceNode:source,
        sourcePin:env.BASELINE_POLICY_DEVICE_PIN,ready:()=>
          chunk.rebaselineReady(),readinessStage:()=>chunk.rebaselineReadinessStage(),
          latestStage:()=>this.rebaselineCandidate?.latestStage(source),review:this.rebaselineCandidate.review,stepup:this.rebaselineStepup,retained:async()=>{
        const ref=await this.rebaselineCandidate!.retainedReference(w,source,g);
        return ref?this.rebaselineStepup!.readRetainedForActivation(w,source,ref.operationId,ref.proposalSHA256):null;
      },readEvidence:async a=>{
        const state=decodeRebaselineRPC<ProgressResult<"rebaselineOwnerEvidence">>(await chunk.rebaselineOwnerEvidence(a),262144),validation=env.JOIN_REGISTRY?.getByName(w);
        if(state.status==="approved"||state.status==="staging"||state.status==="blocked")return {status:
            state.status,...("progress" in state&&state.progress?{progress:state.progress}:{})};
        if(!("committed" in state)||!state.committed)throw Error("rebaseline_unavailable");
        const result="activation" in state&&state.activation?await validation?.validationStatus?.(a,
          state.activation):await validation?.activationCandidate(a);
        if(state.status==="staged"&&!result)return {status:"staged",progress:state.progress,committed:state.committed};
        if(!result||result.manifestSHA256!==state.committed.manifestSHA256||
          result.receiptSHA256!==state.committed.receiptSHA256)throw Error("rebaseline_unavailable");
        const active=state.status==="active"&&"activation" in state&&state.activation?.body.decision==="commit";
        return {status:active?"active":state.status==="activating"?"activating":"validated",
            ...(state.status==="staged"?{progress:state.progress}:{}),committed:{...state.committed,validatedAt:
              result.validatedAt,...(active?{activatedAt:state.activation!.body.decidedAt}:{})}};
      }});
    }
  }
  async rebaselinePrivateReady(){
    try{
      if(!this.rebaselineCandidate||!this.rebaselineStepup||!this.rebaselineOwner||
        !this.env.CHUNK_RECEIPT_PRIVATE_JWK||!this.env.REBASELINE_ACTIVATION_PUBLIC_JWK)return false;
      const {custodyPin}=await this.sourceProvisioning();
        await this.sourceSigningKey();
      const publicJWK=JSON.parse(custodyPin.publicJWK),hash=/^[a-f0-9]{64}$/u;
      if(Object.keys(custodyPin).length!==5||Object.keys(publicJWK).length!==4||publicJWK.crv!=="P-256"||
        publicJWK.kty!=="EC"||publicJWK.d!==undefined||![custodyPin.localCustodyRef,custodyPin.corePQPublicFingerprint,
        custodyPin.corePQBundleSHA256].every(v=>typeof v==="string"&&hash.test(v))||await digest(JSON.stringify({crv:
          publicJWK.crv,kty:publicJWK.kty,x:publicJWK.x,y:publicJWK.y}))!==custodyPin.custodySignerFingerprint||
        custodyPin.custodySignerFingerprint===this.env.BASELINE_POLICY_OWNER_FINGERPRINT)return false;
      await crypto.subtle.importKey("jwk",publicJWK,{name:"ECDSA",namedCurve:"P-256"},false,["verify"]);
      const j=JSON.parse(this.env.CHUNK_RECEIPT_PRIVATE_JWK),p=JSON.parse(this.env.REBASELINE_ACTIVATION_PUBLIC_JWK);
      return j.kty==="EC"&&j.crv==="P-256"&&!!j.d&&p.x===j.x&&p.y===j.y&&p.d===undefined&&
        await digest(JSON.stringify({crv:p.crv,kty:p.kty,x:p.x,y:p.y}))!==custodyPin.custodySignerFingerprint;
    }catch{return false;}
  }
  async rebaselineOverview(proof:unknown){
    if(this.rebaselineOwner){
      const view=await this.rebaselineOwner.overview(proof);
      if(!view)return null;
      const source=this.env.REBASELINE_SOURCE_NODE_ID;
      const continuation=source?this.rebaselineCandidate?.continuationReference(source):null;
      const auto=source?this.rebaselineAutoStatus(source):null;
      return {...view,...(continuation?{continuation}:{}),...(auto?{auto}:{})};
    }
    const e=this.env,w=e.WORKSPACE_ID,g=e.SYNC_AUTHORITY_GRAPH_ID;
    if(e.REBASELINE_OWNER_APPROVAL_ENABLED!=="true"||!w||this.ctx.id.name!==w||
      !g||!e.REBASELINE_SOURCE_NODE_ID||!e.REBASELINE_VALIDATOR_NODE_ID)return null;
    try{
      await verifyLegacyGateOwner(e,proof,{readOnly:true});
      return {version:1,workspaceId:w,graphId:g,ready:false,rows:[],blockedStage:"readiness-owner"};
    }catch{return null;}
  }
  rebaselineBegin(ref:unknown,proof:unknown){return this.rebaselineOwner?.begin(ref,proof)??null;}
  rebaselineFinish(ref:unknown,proof:unknown,assertion:unknown){return this.rebaselineOwner?.finish(ref,proof,assertion)??null;}
  rebaselineStatus(ref:unknown,proof:unknown){return this.rebaselineOwner?.status(ref,proof)??null;}
  // Queue staging for an approval the source already read through this DO.
  // Called only by the private source delivery after proof authentication;
  // the alarm runs the unchanged envelope and chunk staging authorities.
  async requestRebaselineStaging(workspace:string,node:string,raw:unknown){
    if(!this.staging||workspace!==this.env.WORKSPACE_ID||node!==this.env.REBASELINE_SOURCE_NODE_ID)
      throw Error("rebaseline_staging_unavailable");
    return this.staging.request(node,orderedRebaselineRPCApproval(raw as SignedRebaselineApproval));
  }
  override async alarm(){
    const before=this.staging?.status()?.phase??null;
    const after=this.staging?await this.inCurrentScope(()=>this.staging!.run()):null;
    console.log(JSON.stringify({event:"rebaseline_staging_alarm_ran",before,after,reason:this.staging?.status()?.reason??null}));
    await this.runValidationPrepare();
    await this.runActivation();
  }
  async rebaselineCurrent(workspace:string,node:string,graph:string){
    return JSON.stringify(await this.rebaselineCandidate?.current(workspace,node,graph)??null);
  }
  consumeRebaseline(...a:Parameters<ReturnType<typeof createRebaselineOwnerStepUp>["consume"]>){
      return this.rebaselineStepup?.consume(a[0],a[1],orderedRebaselineRPCWitness(a[2]),a[3])??false;}
  async enrollRebaseline(raw:unknown,credential:unknown){
    if(!this.rebaselineCandidate||!this.env.CHUNK_PROGRESS||
      !await this.env.CHUNK_PROGRESS.getByName(this.env.WORKSPACE_ID!).rebaselineReady())return null;
    return this.rebaselineCandidate.enroll(
      decodeRebaselineRPC(raw,32768),decodeRebaselineRPC(credential,4096));
  }
  async lookupRebaselineAck(raw:unknown,credential:unknown){
    if(!this.rebaselineCandidate)return null;
    return this.rebaselineCandidate.lookupAck(decodeRebaselineRPC(raw,2048),decodeRebaselineRPC(credential,4096));
  }
  continuationBegin(ref:unknown,proof:unknown){return this.continuation?.begin(ref,proof)??null;}
  continuationFinish(ref:unknown,proof:unknown,assertion:unknown){return this.continuation?.finish(ref,proof,assertion)??null;}
  async recoverExpiredRebaseline(raw:unknown,credential:unknown,continuationGrantSHA256?:string){
    if(!this.rebaselineCandidate)return null;
    // Expired unsigned metadata cleanup verifies the old authority, not the
    // future validator. Fresh proposal/upload still requires full readiness.
    return this.rebaselineCandidate.recoverExpired(
      decodeRebaselineRPC(raw,32768),decodeRebaselineRPC(credential,4096),continuationGrantSHA256);
  }
  // Called only after the existing machine proof boundary authenticates the
  // exact source and consumes a fresh sequence. No Gate owner access.
  async activeRebaselineJoinPin(i:ActiveRebaselineJoinScope):Promise<ActiveRebaselineJoinPin|null>{
    try{
      const e=this.env,w=e.WORKSPACE_ID!,g=e.SYNC_AUTHORITY_GRAPH_ID!;
      if(e.REBASELINE_OWNER_APPROVAL_ENABLED!=="true"||!i||i.workspace!==w||
        i.sourceNode!==e.REBASELINE_SOURCE_NODE_ID||i.graphId!==g||!this.rebaselineCandidate||!this.rebaselineStepup||
        !e.CHUNK_PROGRESS||!e.PHYSICAL_DELTA_POLICY_PUBLIC_JWK||!e.BASELINE_POLICY_OWNER_FINGERPRINT||
        !e.BASELINE_POLICY_DEVICE_PIN||!e.REBASELINE_SOURCE_CUSTODY_PIN||!("readRebaselineOwnerPackages" in this.stepup))return null;
      const ref=await this.rebaselineCandidate.retainedReference(w,i.sourceNode,g);
        if(!ref)return null;
      const a=await this.rebaselineStepup.readRetainedForActivation(w,i.sourceNode,ref.operationId,ref.proposalSHA256);
        if(!a)return null;
      const chunk=e.CHUNK_PROGRESS.getByName(w),proof=decodeRebaselineRPC<ProgressResult<"activeRebaselineJoinEvidence">>(await chunk.activeRebaselineJoinEvidence(a,i),262144);
      const r=new SQLiteStore(this.ctx.storage).get<{approval:SignedRebaselineApproval;
          pkg:StagedSourcePackage;
          bundle:string}>("rebaseline:source-custody:"+ref.operationId),old=this.stepup.readRebaselineOwnerPackages(w,i.sourceNode);
      if(!r||!old||JSON.stringify(r.approval)!==JSON.stringify(a)||!proof.activation.body.target)return null;
      const ownerPin=await crypto.subtle.importKey("jwk",JSON.parse(e.PHYSICAL_DELTA_POLICY_PUBLIC_JWK),{name:
          "ECDSA",namedCurve:"P-256"},true,["verify"]);
      const source=await verifyFinalizedRebaselineSourcePackage(a,r.pkg,old,{workspace:w,graphId:g,ownerPublicJWK:
          e.PHYSICAL_DELTA_POLICY_PUBLIC_JWK,ownerFingerprint:e.BASELINE_POLICY_OWNER_FINGERPRINT,sourcePin:e.BASELINE_POLICY_DEVICE_PIN,ownerPin});
      if(!await verifyRebaselineSourceCustody(r.bundle,r.pkg,JSON.parse(e.REBASELINE_SOURCE_CUSTODY_PIN),
        proof.activation.body.decidedAt)||source.policy.capture.Scope.KeyID!==a.proposal.target.keyId||
        source.policy.capture.ExpectedSchema!==a.proposal.schemaSHA256||
        source.policy.envelope_sha256!==a.proposal.target.envelopeSHA256||
        JSON.stringify(decodeRebaselineRPC<ProgressResult<"activeRebaselineJoinEvidence">>(await chunk.activeRebaselineJoinEvidence(a,i),262144))!==JSON.stringify(proof))return null;
      const v=proof.evidence;
      return {workspace:w,sourceNode:i.sourceNode,graphId:g,manifestDigest:v.manifestDigest,receiptDigest:
          v.receiptDigest,keyId:a.proposal.target.keyId,keyEpoch:v.keyEpoch,policyEpoch:v.policyEpoch,recoveryFingerprint:
          v.recoveryFingerprint,schemaDigest:source.policy.capture.ExpectedSchema,
          ...(source.priorSchemaDigest!==source.policy.capture.ExpectedSchema?
            {priorSchemaDigest:source.priorSchemaDigest}:{}),workspaceRecoveryFingerprint:
          v.workspaceRecoveryFingerprint!,workspaceRecoveryEnvelopeSHA256:v.workspaceRecoveryEnvelopeSHA256!};
    }catch{return null;}
  }
  async readRebaselineActivation(workspace:string,node:string,raw:unknown){
    const r=await this.readRebaselineActivationResult(workspace,node,raw);
    return "activation" in r?r.activation:null;
  }
  // Same checks as before. Validation prepare (validator assignment) runs in
  // the owner DO alarm, never on this poll; a refusal names what is missing.
  async readRebaselineActivationResult(workspace:string,node:string,raw:unknown):Promise<{activation:string}|{reason:string}>{
   return this.inCurrentScope(async()=>{
    try{
      if(!this.rebaselineStepup||workspace!==this.env.WORKSPACE_ID||node!==this.env.REBASELINE_SOURCE_NODE_ID||
        !this.env.CHUNK_PROGRESS)return {reason:"activation_authority_not_configured"};
      const ref=parseRebaselineReference(raw);
        if(ref.sourceNode!==node)return {reason:"activation_source_mismatch"};
      const a=await this.rebaselineStepup.readRetainedForActivation(workspace,node,ref.operationId,ref.proposalSHA256);
        if(!a)return {reason:"activation_approval_not_retained"};
      const chunk=this.env.CHUNK_PROGRESS.getByName(workspace),envs=
        this.env.KEY_ENVELOPE_REGISTRY!.getByName(workspace),validation=this.env.JOIN_REGISTRY?.getByName(workspace);
      let receipt=decodeRebaselineRPC<ProgressResult<"retainedDecision">>(await chunk.retainedRebaselineDecision(a),262144);
      if(!receipt){
        // Expired operation never grants a new root. Release an exact
        // recorded freeze only with the authority's durable no-CAS abort.
        if(a.proposal.expiresAt<=Math.floor(Date.now()/1000)){
          const freeze=await envs.retainedRebaselineFreeze(a);
          if(freeze){const aborted=decodeRebaselineRPC<ProgressResult<"abortRebaseline">>(await chunk.abortRebaseline(a,freeze),262144);
              await envs.settleRebaseline(a,aborted);}
          return {reason:"activation_attempt_expired"};
        }
        if(!validation)return {reason:"activation_validation_not_configured"};
        const candidate=await validation.activationCandidate(a);
        if(!candidate)return {reason:await this.queueValidationPrepare(a)};
        // The proof/sign/commit pass runs once in the owner DO alarm, never
        // on this poll: it can outlive the node's request limit.
        return {reason:await this.queueActivation(a)};
      }
      if(receipt.body.decision==="abort"){await envs.settleRebaseline(a,receipt);
          return {reason:"activation_aborted"};}
      if(receipt.body.decision!=="commit")return {reason:"activation_decision_invalid"};
      // Recover exact interrupted post-CAS settlement, never grant another
      // root or replay the passkey. Revoked/mixed envelope state denies.
      await envs.settleRebaseline(a,receipt);
      await chunk.finalizeRebaseline(a);
      const out=await chunk.finalizedSourceActivation(a);
      return out?{activation:out}:{reason:"activation_not_finalized"};
    }catch{return {reason:"activation_read_failed"};}
   });
  }
  // Single-flight activation job for the alarm (see rebaseline-activation-job.ts).
  private async queueActivation(a:SignedRebaselineApproval):Promise<string>{
    const store=new SQLiteStore(this.ctx.storage),t=Date.now(),id=a.witness.proposalSHA256;
    const poll=activationJobPoll(store.get<ActivationJob>(activationJobKey),id,t);
    if(poll.queue){store.put(activationJobKey,{proposalSHA256:id,approval:a,phase:"queued",attempts:0,at:t} satisfies ActivationJob);
      await this.scheduleAlarm(t);}
    return poll.reason;
  }
  private async runActivation(){
    const store=new SQLiteStore(this.ctx.storage),job=store.get<ActivationJob>(activationJobKey);
    if(!job||job.phase!=="queued")return;
    store.put(activationJobKey,{...job,phase:"running",at:Date.now()} satisfies ActivationJob);
    const started=Date.now();
    let reason:string|null;
    try{reason=await this.inCurrentScope(()=>this.commitActivation(job.approval));}catch{reason="activation_commit_failed";}
    const next=activationJobAfterRun(job,reason,Date.now());
    store.put(activationJobKey,next);
    console.log(JSON.stringify({event:"rebaseline_activation_job",phase:next.phase,attempts:next.attempts,
      reason:next.reason??null,millis:Date.now()-started}));
    if(next.phase==="queued")await this.scheduleAlarm(Date.now()+activationJobRetryMillis*next.attempts);
  }
  // The former inline activation body, unchanged checks. null = committed,
  // settled and finalized; otherwise the specific refusal.
  private async commitActivation(a:SignedRebaselineApproval):Promise<string|null>{
    const w=this.env.WORKSPACE_ID!,validation=this.env.JOIN_REGISTRY?.getByName(w);
    if(!this.env.CHUNK_PROGRESS||!this.env.KEY_ENVELOPE_REGISTRY)return "activation_authority_not_configured";
    const chunk=this.env.CHUNK_PROGRESS.getByName(w),envs=this.env.KEY_ENVELOPE_REGISTRY.getByName(w);
    let receipt=decodeRebaselineRPC<ProgressResult<"retainedDecision">>(await chunk.retainedRebaselineDecision(a),262144);
    if(!receipt){
      if(a.proposal.expiresAt<=Math.floor(Date.now()/1000))return "activation_attempt_expired";
      if(!validation)return "activation_validation_not_configured";
      // Existing owner approval already binds source and independent
      // validator. This prepares only an exact staged committed grant,
      // never returns a recipient envelope or permit to the source.
      const candidate=await validation.activationCandidate(a);
      if(!candidate)return "activation_awaiting_validator_report";
      let stage:ProgressResult<"readStagedRebaselineEvidence">;
      try{stage=decodeRebaselineRPC<ProgressResult<"readStagedRebaselineEvidence">>(await chunk.readStagedRebaselineEvidence(a),262144);}
      catch{return "activation_stage_unreadable";}
      if(stage.manifestSHA256!==candidate.manifestSHA256||stage.receiptSHA256!==candidate.receiptSHA256)return "activation_candidate_stage_mismatch";
      const detached=orderedRebaselineRPCDetachedEvidence(await validation.readDetached(a,stage.manifestSHA256,stage.receiptSHA256));
      if(!detached)return "activation_detached_evidence_missing";
      let provisioning:string;
      try{provisioning=await this.signedRebaselinePhysical(a,stage.manifest,stage.receipt,detached);}
      catch{return "activation_provisioning_failed";}
      let freeze:{freezeSHA256:string};
      try{freeze=await envs.freezeRebaseline(a);}catch{return "activation_freeze_failed";}
      try{receipt=decodeRebaselineRPC<ProgressResult<"activateRebaseline">>(await chunk.activateRebaseline(a,freeze.freezeSHA256,provisioning),262144);}
      catch{return "activation_commit_failed";}
    }
    if(receipt.body.decision==="abort"){await envs.settleRebaseline(a,receipt);return "activation_aborted";}
    if(receipt.body.decision!=="commit")return "activation_decision_invalid";
    try{await envs.settleRebaseline(a,receipt);await chunk.finalizeRebaseline(a);}catch{return "activation_settle_failed";}
    return null;
  }
  // Queue validation prepare for the alarm; idempotent per proposal. Returns
  // the fixed reason the source poll reports.
  private async queueValidationPrepare(a:SignedRebaselineApproval):Promise<string>{
    const store=new SQLiteStore(this.ctx.storage),t=Date.now(),id=a.witness.proposalSHA256;
    const job=store.get<ValidationPrepareJob>(validationPrepareKey),same=job?.proposalSHA256===id;
    if(same&&job.phase==="done"&&t-job.at<validationPrepareRefreshMillis)return "activation_awaiting_validator_report";
    if(same&&(job.phase==="queued"||job.phase==="running")&&t-job.at<stagingStaleMillis)return "activation_validation_preparing";
    if(same&&job.phase==="failed"&&t-job.at<stagingRetryMillis)return "activation_validation_prepare_failed";
    store.put(validationPrepareKey,{proposalSHA256:id,approval:a,phase:"queued",attempts:same&&job.phase!=="done"?job.attempts:0,
      at:t} satisfies ValidationPrepareJob);
    await this.scheduleAlarm(t);
    return "activation_validation_preparing";
  }
  private async runValidationPrepare(){
    const store=new SQLiteStore(this.ctx.storage),job=store.get<ValidationPrepareJob>(validationPrepareKey);
    if(!job||job.phase!=="queued")return;
    store.put(validationPrepareKey,{...job,phase:"running",at:Date.now()});
    try{
      const validation=this.env.JOIN_REGISTRY?.getByName(this.env.WORKSPACE_ID!);
      if(!validation)throw Error("validation_registry_missing");
      await this.inCurrentScope(async()=>{await validation.prepare(job.approval);});
      store.put(validationPrepareKey,{...job,phase:"done",attempts:0,at:Date.now(),reason:undefined});
      console.log(JSON.stringify({event:"rebaseline_validation_prepared"}));
    }catch(e){
      const attempts=job.attempts+1,message=e instanceof Error?e.message.replace(/[^a-z0-9_]/gu,"").slice(0,64):"";
      store.put(validationPrepareKey,{...job,phase:attempts>=stagingMaxAttempts?"failed":"queued",attempts,at:Date.now(),
        reason:"validation_prepare_failed"});
      console.warn(JSON.stringify({event:"rebaseline_validation_prepare_failed",attempts,message}));
      if(attempts<stagingMaxAttempts)await this.scheduleAlarm(Date.now()+stagingRetryMillis*attempts);
    }
  }
  // One DO alarm serves staging and validation prepare: keep the earliest.
  private async scheduleAlarm(at:number){
    const current=await this.ctx.storage.getAlarm();
    if(current===null||at<current)await this.ctx.storage.setAlarm(at);
  }
  async readRebaselineApproval(workspace:string,node:string,raw:unknown){
    const r=await this.readRebaselineApprovalResult(workspace,node,raw);
    return "approval" in r?r.approval:null;
  }
  // Same checks as before; a refusal now carries a fixed reason code that the
  // source delivery passes to the node instead of an opaque 403.
  async readRebaselineApprovalResult(workspace:string,node:string,raw:unknown):Promise<{approval:string}|{reason:string}>{
    return this.inCurrentScope(async()=>{
      try{
        if(!this.rebaselineCandidate||!this.rebaselineStepup)return {reason:"approval_authority_not_configured"};
        if(workspace!==this.env.WORKSPACE_ID||node!==this.env.REBASELINE_SOURCE_NODE_ID)return {reason:"source_not_configured"};
        const ref=parseRebaselineReference(raw);
          if(ref.sourceNode!==node)return {reason:"source_mismatch"};
        let proposal;
        try{proposal=await this.rebaselineCandidate.review(workspace,node,this.env.SYNC_AUTHORITY_GRAPH_ID!);}
        catch(e){return {reason:e instanceof RebaselineStageDenied?"candidate_blocked_"+e.stage:"candidate_review_failed"};}
        if(!proposal)return {reason:"candidate_not_current"};
        if(proposal.operationId!==ref.operationId)return {reason:"operation_mismatch"};
        const a=await this.rebaselineStepup.readForSource(proposal,workspace,node,ref.proposalSHA256);
        if(a)return {approval:JSON.stringify(a)};
        // Owner opted into automatic rebaseline: sign on the source's own
        // approval poll. The independent signer repeats every scope check.
        if(!rebaselineAutoApprovalEnabled(this.env))return {reason:"awaiting_owner_approval"};
        const signer=this.env.BASELINE_POLICY_SIGNER;
        const out=signer?.signRebaselineAuto?await this.rebaselineStepup.autoApprove(proposal,async(p,nonce,witness)=>{
            const r=await signer.signRebaselineAuto!(p,nonce,witness);
            return r&&"approval" in r?{approval:orderedRebaselineRPCApproval(r.approval)}:r;
          }):{status:"denied" as const,reason:"signer_auto_rpc_missing"};
        this.recordAutoStatus(node,ref.operationId,out.status==="signed"?"signed":out.reason);
        if(out.status!=="signed")console.log(JSON.stringify({event:"rebaseline_auto_approve_refused",reason:out.reason}));
        return out.status==="signed"?{approval:JSON.stringify(out.approval)}:{reason:"auto_"+out.reason};
      }catch{return {reason:"approval_read_failed"};}
    });
  }
  // Last automatic-approval outcome for the Gate status line (no secrets).
  private recordAutoStatus(node:string,operationId:string,reason:string){
    try{new SQLiteStore(this.ctx.storage).put("rebaseline:auto-status:"+node,{operationId,reason,at:Math.floor(Date.now()/1000)});}catch{}
  }
  rebaselineAutoStatus(node:string):{operationId:string;reason:string;at:number}|null{
    if(!rebaselineAutoApprovalEnabled(this.env))return null;
    return new SQLiteStore(this.ctx.storage).get<{operationId:string;reason:string;at:number}>("rebaseline:auto-status:"+node)??null;
  }
  private async sourceProvisioning(){
    const e=this.env,w=e.WORKSPACE_ID!,g=e.SYNC_AUTHORITY_GRAPH_ID;
    if(!this.rebaselineCandidate||!g||!e.BASELINE_POLICY_DEVICE_PIN||!e.PHYSICAL_DELTA_POLICY_PUBLIC_JWK||
      !e.BASELINE_POLICY_OWNER_FINGERPRINT||!e.REBASELINE_ACTIVATION_PUBLIC_JWK||!e.REBASELINE_SOURCE_CUSTODY_PIN||
      !e.KEY_ENVELOPE_REGISTRY||!e.JOIN_REGISTRY||!("readRebaselineOwnerPackages" in this.stepup))throw Error("rebaseline_unavailable");
    const store=new SQLiteStore(this.ctx.storage),envs=e.KEY_ENVELOPE_REGISTRY.getByName(w),custodyPin=
      JSON.parse(e.REBASELINE_SOURCE_CUSTODY_PIN) as RebaselineCustodyPin;
    const pin=(raw:string)=>{const j=JSON.parse(raw);
        if(Object.keys(j).length!==4||j.kty!=="EC"||j.crv!=="P-256"||j.d!==undefined)throw Error("rebaseline_unavailable");
        return crypto.subtle.importKey("jwk",j,{name:"ECDSA",namedCurve:"P-256"},true,["verify"]);
        };
    const ownerPin=await pin(e.PHYSICAL_DELTA_POLICY_PUBLIC_JWK),receiptPin=await pin(e.REBASELINE_ACTIVATION_PUBLIC_JWK);
    const custody=async(a:SignedRebaselineApproval,pkg:StagedSourcePackage)=>{
      const r=store.get<{approval:SignedRebaselineApproval;
          pkg:StagedSourcePackage;
          bundle:string}>("rebaseline:source-custody:"+a.proposal.operationId);
      return !!r&&JSON.stringify(r.approval)===JSON.stringify(a)&&JSON.stringify(r.pkg)===JSON.stringify(pkg)&&
        await verifyRebaselineSourceCustody(r.bundle,pkg,custodyPin,Math.floor(Date.now()/1000));
    };
    const factory=createRebaselineSourceProvisioning({store,workspace:w,graphId:g,ownerPublicJWK:
        e.PHYSICAL_DELTA_POLICY_PUBLIC_JWK,ownerFingerprint:e.BASELINE_POLICY_OWNER_FINGERPRINT,sourcePin:
        e.BASELINE_POLICY_DEVICE_PIN,ownerPin,receiptPin,current:this.rebaselineCandidate.current,
      ownerPackages:async(workspace,node)=>"readRebaselineOwnerPackages" in this.stepup?
        this.stepup.readRebaselineOwnerPackages(workspace,node):null,
      staged:async a=>{
        const p=a.proposal,t=p.target,base={workspace:p.workspace,sender:p.sourceNode,receiver:p.sourceNode,
            dataset:p.dataset,keyId:t.keyId,keyEpoch:t.keyEpoch};
        if(!await envs.rebaselineStageFence(a))return false;
        const scopes=[parseEnvelopeScope({purpose:"snapshot",...base,recoveryFingerprint:
            t.sourceRecoveryFingerprint,envelopeSHA256:t.envelopeSHA256}),parseEnvelopeScope({purpose:"workspace-recovery",
            ...base,receiver:"workspace-recovery",recoveryFingerprint:p.workspaceRecoveryFingerprint,envelopeSHA256:
            t.workspaceEnvelopeSHA256}),parseEnvelopeScope({purpose:"delta",...base,dataset:"sqlite-db",keyId:t.deltaKeyId,
            keyEpoch:t.deltaKeyEpoch,recoveryFingerprint:t.sourceRecoveryFingerprint,envelopeSHA256:t.deltaEnvelopeSHA256})];
        for(const s of scopes)if(await envs.verifyRebaselineReplica(a,s)!==true)return false;
        return envs.rebaselineStageFence(a);
      },custody,detached:async(...a)=>orderedRebaselineRPCDetachedEvidence(
        await e.JOIN_REGISTRY!.getByName(w).readDetached(...a))});
    return {factory,store,custodyPin,custody};
  }
  private async sourceSigningKey(){
    // Existing Security-only owner signer secret; never passed through RPC.
    const raw=this.env.BASELINE_POLICY_SIGNING_PRIVATE_JWK;
    if(!raw)throw Error("rebaseline_unavailable");
    const j=JSON.parse(raw);
      if(Object.keys(j).length!==5||j.kty!=="EC"||j.crv!=="P-256"||!j.d)throw Error("rebaseline_unavailable");
    if(await digest(JSON.stringify({crv:j.crv,kty:j.kty,x:j.x,y:
        j.y}))!==this.env.BASELINE_POLICY_OWNER_FINGERPRINT)throw Error("rebaseline_unavailable");
    return crypto.subtle.importKey("jwk",j,{name:"ECDSA",namedCurve:"P-256"},false,["sign"]);
  }
  async signRebaselineDecision(body:RebaselineActivationBody,approval:SignedRebaselineApproval){
    body=orderedRebaselineRPCActivationBody(body);
    approval=orderedRebaselineRPCApproval(approval);
    const e=this.env,w=e.WORKSPACE_ID!;
    if(e.REBASELINE_OWNER_APPROVAL_ENABLED!=="true"||!e.CHUNK_PROGRESS||!e.CHUNK_RECEIPT_PRIVATE_JWK||
      !e.REBASELINE_ACTIVATION_PUBLIC_JWK||body.workspace!==w)throw Error("rebaseline_unavailable");
    const j=JSON.parse(e.CHUNK_RECEIPT_PRIVATE_JWK),pin=JSON.parse(e.REBASELINE_ACTIVATION_PUBLIC_JWK);
    if(j.kty!=="EC"||j.crv!=="P-256"||!j.d||Object.keys(pin).length!==4||pin.kty!==j.kty||pin.crv!==j.crv||
      pin.x!==j.x||pin.y!==j.y)throw Error("rebaseline_unavailable");
    const stub=e.CHUNK_PROGRESS.getByName(w),prepared=(b:RebaselineActivationBody)=>stub.preparedRebaselineDecision(b);
    if(await prepared(body)!==true)throw Error("rebaseline_unavailable");
    const store=new SQLiteStore(this.ctx.storage),key=
      "rebaseline:activation-signature:"+await physicalHex(JSON.stringify(body)),record={body,approval};
    const old=store.atomic(tx=>{const r=tx.get<{body:RebaselineActivationBody;
          approval:SignedRebaselineApproval;
          receipt?:SignedRebaselineActivation}>(key);
        if(r){if(JSON.stringify(r.body)!==JSON.stringify(body)||JSON.stringify(r.approval)!==JSON.stringify(approval)||
          !r.receipt)throw Error("rebaseline_unavailable");
          return r.receipt;
          }tx.put(key,record);
        return null;
        });
    if(old)return old;
    const signing=await crypto.subtle.importKey("jwk",j,{name:"ECDSA",namedCurve:"P-256"},false,["sign"]);
    const receipt=await signRebaselineActivation(body,approval,signing,Math.floor(Date.now()/1000),prepared);
    return store.atomic(tx=>{
        if(JSON.stringify(tx.get(key))!==JSON.stringify(record))throw Error("rebaseline_unavailable");
        tx.put(key,{...record,receipt});
        return receipt;
        });
  }
  async recoverRebaselineDecision(body:RebaselineActivationBody,approval:SignedRebaselineApproval){
    body=orderedRebaselineRPCActivationBody(body);
    approval=orderedRebaselineRPCApproval(approval);
    if(this.env.REBASELINE_OWNER_APPROVAL_ENABLED!=="true"||body.workspace!==this.env.WORKSPACE_ID||
      !this.env.CHUNK_PROGRESS||!await this.env.CHUNK_PROGRESS.getByName(body.workspace).preparedRebaselineDecision(body))return null;
    const store=new SQLiteStore(this.ctx.storage),r=store.get<{body:RebaselineActivationBody;
        approval:SignedRebaselineApproval;
        receipt?:SignedRebaselineActivation}>("rebaseline:activation-signature:"+await physicalHex(JSON.stringify(body)));
    return r&&JSON.stringify(r.body)===JSON.stringify(body)&&JSON.stringify(r.approval)===JSON.stringify(approval)?r.receipt??null:null;
  }
  async signedRebaselineSource(a:SignedRebaselineApproval){
    a=orderedRebaselineRPCApproval(a);
    const {factory}=await this.sourceProvisioning();
      return factory.signSource(a,await this.sourceSigningKey());
  }
  async recordRebaselineCustody(a:SignedRebaselineApproval,bundle:string){
    a=orderedRebaselineRPCApproval(a);
    const {factory,store,custodyPin}=await this.sourceProvisioning(),pkg=await factory.signSource(a,await this.sourceSigningKey());
    await factory.verifySource(a,pkg);
    if(!await verifyRebaselineSourceCustody(bundle,pkg,custodyPin,Math.floor(Date.now()/1000)))return false;
    return store.atomic(tx=>{
      const key="rebaseline:source-custody:"+a.proposal.operationId,record={approval:a,pkg,bundle},old=tx.get(key);
      if(old&&JSON.stringify(old)!==JSON.stringify(record))return false;
      if(!old)tx.put(key,record);
        return true;
    });
  }
  async rebaselineSourceCustodyVerified(a:SignedRebaselineApproval){
    a=orderedRebaselineRPCApproval(a);
    try{
      const {factory,store,custody}=await this.sourceProvisioning(),r=store.get<{pkg:
          StagedSourcePackage}>("rebaseline:source-custody:"+a.proposal.operationId);
        if(!r?.pkg)return false;
      await factory.verifySource(a,r.pkg);
        return custody(a,r.pkg);
    }catch{return false;}
  }
  async signedRebaselinePhysical(a:SignedRebaselineApproval,manifest:
    Parameters<ReturnType<typeof createRebaselineSourceProvisioning>["signProvision"]>[2],receipt:
    Parameters<ReturnType<typeof createRebaselineSourceProvisioning>["signProvision"]>[3],detached:
    Parameters<ReturnType<typeof createRebaselineSourceProvisioning>["signProvision"]>[4]){
    const {factory,store}=await this.sourceProvisioning(),r=store.get<{pkg:
        StagedSourcePackage}>("rebaseline:source-custody:"+a.proposal.operationId);
    if(!r?.pkg)throw Error("rebaseline_unavailable");
    return factory.signProvision(a,r.pkg,manifest,receipt,detached,await this.sourceSigningKey());
  }
  async verifyRebaselinePhysical(a:SignedRebaselineApproval,manifest:string,receipt:string,detached:string,raw:unknown){
    try{a=orderedRebaselineRPCApproval(a);
      const {factory,store}=await this.sourceProvisioning(),r=store.get<{pkg:
          StagedSourcePackage}>("rebaseline:source-custody:"+a.proposal.operationId);
        if(!r?.pkg||typeof raw!=="string")return "null";
        return JSON.stringify(await factory.verifyProvision(a,r.pkg,decodeRebaselineRPC(manifest,65536),
          decodeRebaselineRPC(receipt,4096),decodeRebaselineRPC(detached,4096),raw));
        }catch{return "null";}
  }
  async registrationCandidate(node:unknown,proof:unknown){
    const env=this.env,workspace=env.WORKSPACE_ID;
    if(env.KMS_REGISTRATION_ENABLED!=="true"||!workspace||this.ctx.id.name!==workspace||!env.APPROVAL_STATE||
      typeof node!=="string"||!/^[A-Za-z0-9_-]{1,64}$/.test(node)||!proof||typeof proof!=="object")return null;
    const p=proof as {jwt?:unknown,origin?:unknown};
    if(typeof p.jwt!=="string"||p.jwt.length>16384||p.origin!==env.DASHBOARD_ORIGIN)return null;
    const owner=await verifyOwner(new Request(env.DASHBOARD_ORIGIN!,{headers:{"cf-access-jwt-assertion":p.jwt}}),env);
    if(!owner||owner!==env.ACCESS_OWNER_SUB)return null;
    const result=await env.APPROVAL_STATE.getByName(workspace).registrationCandidate({role:"owner",workspace,subject:owner},node);
    return "result" in result?result.result:null;
  }
  async workspaceRecoveryDepositStatus(raw: unknown, proof: unknown) {
    const env = this.env, workspace = env.WORKSPACE_ID;
    if (env.WORKSPACE_RECOVERY_DEPOSIT_ENABLED !== "true" ||
      env.KEY_ENVELOPE_OWNER_POLICY_ENABLED !== "true" || !workspace ||
      this.ctx.id.name !== workspace || !env.KEY_ENVELOPE_REGISTRY || !proof || typeof proof !== "object") return null;
    try {
      const proposal = canonicalWorkspaceRecoveryDeposit(raw, workspace);
      const p = proof as {jwt?: unknown; origin?: unknown};
      if (Object.keys(p).length !== 2 || typeof p.jwt !== "string" ||
        p.jwt.length > 16384 || p.origin !== env.DASHBOARD_ORIGIN) return null;
      const owner = await verifyOwner(new Request(env.DASHBOARD_ORIGIN!, {headers:{"cf-access-jwt-assertion":p.jwt}}), env);
      if (!owner || owner !== env.ACCESS_OWNER_SUB) return null;
      return env.KEY_ENVELOPE_REGISTRY.getByName(workspace).workspaceRecoveryDepositStatus(proposal);
    } catch { return null; }
  }
  consumeWorkspaceRecoveryDepositApproval(nonce: unknown, proposalDigest: unknown, owner: unknown) {
    if (this.env.WORKSPACE_RECOVERY_DEPOSIT_ENABLED !== "true" ||
      this.env.KEY_ENVELOPE_OWNER_POLICY_ENABLED !== "true" || this.ctx.id.name !== this.env.WORKSPACE_ID ||
      owner !== this.env.ACCESS_OWNER_SUB) return false;
    return consumeWorkspaceRecoveryDepositWitness(new SQLiteStore(this.ctx.storage), nonce, proposalDigest, owner, Date.now());
  }
  begin(kind:unknown,proposal:unknown,proof:unknown){return this.stepup.begin(kind,proposal,proof);}
  finish(kind:unknown,proposal:unknown,proof:unknown,assertion:unknown){return this.stepup.finish(kind,proposal,proof,assertion);}
  status(kind:unknown,proposal:unknown,proof:unknown){return "status" in this.stepup?this.stepup.status(kind,proposal,proof):null;}
  resume(kind:unknown,proposal:unknown,proof:unknown){return "resume" in this.stepup?this.stepup.resume(kind,proposal,proof):null;}
  readSignedSetup(workspace:unknown,node:unknown,digest:unknown){return "readSignedSetup" in this.stepup?this.stepup.readSignedSetup(workspace,node,digest):null;}
  consumeMappingApproval(nonce:unknown,pd:unknown,jd:unknown){return "consumeMappingApproval" in this.stepup?this.stepup.consumeMappingApproval(nonce,pd,jd):false;}
  beginJoin(i:unknown,label:unknown,p:unknown){return this.joinApproval.beginDetailed(i,label,p);}
  consumeJoin(i:unknown,p:unknown){return this.joinApproval.consume(i,p);}
  consumeJoinSigner(i:unknown,p:unknown){return this.joinApproval.consumeSigner(i,p);}
  // Auto-approve grant maintenance (Gate only): progress/complete/revoke and status.
  joinAutoUpdate(ticketHash:string,change:unknown){return change==='progress'||change==='complete'||change==='revoke'?
      this.joinApproval.updateGrant(ticketHash,change):false;}
  joinAutoStatus(ticketHash:string){return this.joinApproval.autoStatus(ticketHash);}
  joinAutoConsume(i:unknown){return this.joinApproval.consumeAuto(i);}
  // Only ApprovalState uses this DO method; neither the Gate entrypoint
  // nor a device can obtain a reusable authorization token.
  consumeUnlockPolicyApproval(nonce:unknown,pd:unknown,owner:unknown){
    if(this.env.KMS_UNLOCK_POLICY_ENABLED!=="true"||this.ctx.id.name!==this.env.WORKSPACE_ID||owner!==this.env.ACCESS_OWNER_SUB)return false;
    return consumeUnlockPolicyApproval(new SQLiteStore(this.ctx.storage),nonce,pd,owner,Date.now());
  }
  consumePhysicalApproval(...a:Parameters<ReturnType<typeof createLegacyOwnerPolicyStepUp>["consumePhysicalApproval"]>){return "consumePhysicalApproval" in this.stepup?this.stepup.consumePhysicalApproval(...a):false;}
  retainPhysicalResult(...a:Parameters<ReturnType<typeof createLegacyOwnerPolicyStepUp>["retainPhysicalResult"]>){return "retainPhysicalResult" in this.stepup?this.stepup.retainPhysicalResult(...a):false;}
  readPhysicalPrepared(...a:Parameters<ReturnType<typeof createLegacyOwnerPolicyStepUp>["readPhysicalPrepared"]>){return "readPhysicalPrepared" in this.stepup?this.stepup.readPhysicalPrepared(...a):null;}
  completePhysical(...a:Parameters<ReturnType<typeof createLegacyOwnerPolicyStepUp>["completePhysical"]>){return "completePhysical" in this.stepup?this.stepup.completePhysical(...a):false;}
  proposePhysical(...a:Parameters<ReturnType<typeof createLegacyOwnerPolicyStepUp>["proposePhysical"]>){return "proposePhysical" in this.stepup?this.stepup.proposePhysical(...a):null;}
  physicalCandidate(...a:Parameters<ReturnType<typeof createLegacyOwnerPolicyStepUp>["physicalCandidate"]>){return "physicalCandidate" in this.stepup?this.stepup.physicalCandidate(...a):null;}
  readSignedPhysical(...a:Parameters<ReturnType<typeof createLegacyOwnerPolicyStepUp>["readSignedPhysical"]>){return "readSignedPhysical" in this.stepup?this.stepup.readSignedPhysical(...a):null;}
  consumeBaselineApproval(nonce:unknown,pd:unknown,jd:unknown){return "consumeBaselineApproval" in this.stepup?this.stepup.consumeBaselineApproval(nonce,pd,jd):false;}
}
// One DO RPC per check; the readbacks never throw into the request path.
const rebaselineCurrentScopeMillis=90_000;
const validationPrepareKey="rebaseline:validation-prepare",validationPrepareRefreshMillis=10*60_000;
type ValidationPrepareJob={proposalSHA256:string;approval:SignedRebaselineApproval;phase:"queued"|"running"|"done"|"failed";
  attempts:number;at:number;reason?:string};
type CurrentScope={at:number,memo:Map<string,Promise<string>>,holders:number};
export const rebaselineApprovalRefused="rebaseline_approval_refused:";
export const rebaselineSourceDenied="rebaseline_denied:";
function rebaselineStagingAuthorities(envs:DurableObjectStub<KeyEnvelopeRegistry>,
  chunk:DurableObjectStub<ChunkProgressRegistry>):StagingAuthorities{
  return {envelopeStaged:async a=>await envs.rebaselineStaged(a)===true,chunkStaged:async a=>await chunk.rebaselineStaged(a)===true,
    stageEnvelope:a=>envs.stageRebaseline(a),stageChunk:a=>chunk.stageRebaseline(a)};
}
function state(env:Env){
  if(env.OWNER_POLICY_STEPUP_ENABLED!=="true"||!env.WORKSPACE_ID||!env.OWNER_POLICY_STEPUP_STATE)throw Error("owner_policy_stepup_unavailable");
  return env.OWNER_POLICY_STEPUP_STATE.getByName(env.WORKSPACE_ID);
}
// Only reviewed Gate owner ingress gets this private binding. No default fetch.
export class OwnerPolicyStepUp extends WorkerEntrypoint<Env>{
  rebaselineOverview(...a:Parameters<OwnerPolicyStepUpState["rebaselineOverview"]>){return state(this.env).rebaselineOverview(...a);}
  continuationBegin(...a:Parameters<OwnerPolicyStepUpState["continuationBegin"]>){return state(this.env).continuationBegin(...a);}
  continuationFinish(...a:Parameters<OwnerPolicyStepUpState["continuationFinish"]>){return state(this.env).continuationFinish(...a);}
  rebaselineBegin(...a:Parameters<OwnerPolicyStepUpState["rebaselineBegin"]>){return state(this.env).rebaselineBegin(...a);}
  rebaselineFinish(...a:Parameters<OwnerPolicyStepUpState["rebaselineFinish"]>){return state(this.env).rebaselineFinish(...a);}
  rebaselineStatus(...a:Parameters<OwnerPolicyStepUpState["rebaselineStatus"]>){return state(this.env).rebaselineStatus(...a);}

  begin(...args:Parameters<OwnerPolicyStepUpState["begin"]>){return state(this.env).begin(...args);}
  finish(...args:Parameters<OwnerPolicyStepUpState["finish"]>){return state(this.env).finish(...args);}
  physicalCandidate(...args:Parameters<OwnerPolicyStepUpState["physicalCandidate"]>){return state(this.env).physicalCandidate(...args);}
  registrationCandidate(...args:Parameters<OwnerPolicyStepUpState["registrationCandidate"]>){return state(this.env).registrationCandidate(...args);}
  workspaceRecoveryDepositStatus(...args:Parameters<OwnerPolicyStepUpState["workspaceRecoveryDepositStatus"]>){return state(this.env).workspaceRecoveryDepositStatus(...args);}
  status(...args:Parameters<OwnerPolicyStepUpState["status"]>){return state(this.env).status(...args);}
  resume(...args:Parameters<OwnerPolicyStepUpState["resume"]>){return state(this.env).resume(...args);}
}

// Bind only to the dedicated native policy signer; never Gate or browser.
export class BaselinePolicyAuthorization extends WorkerEntrypoint<Env>{
 rebaselineCurrent(...a:Parameters<OwnerPolicyStepUpState["rebaselineCurrent"]>){return state(this.env).rebaselineCurrent(...a);}
 consumeRebaseline(...a:Parameters<OwnerPolicyStepUpState["consumeRebaseline"]>){return state(this.env).consumeRebaseline(...a);}

 consume(nonce:unknown,pd:unknown,jd:unknown){return state(this.env).consumeBaselineApproval(nonce,pd,jd);}
 consumePhysical(nonce:unknown,pd:unknown,jd:unknown){return state(this.env).consumePhysicalApproval(nonce,pd,jd);}
 retainPhysical(nonce:unknown,result:unknown){return state(this.env).retainPhysicalResult(nonce,result);}
 readPhysicalPrepared(pd:unknown){return state(this.env).readPhysicalPrepared(pd);}
 completePhysical(pd:unknown,result:unknown){return state(this.env).completePhysical(pd,result);}
}


// Bound only to reviewed native machine ingress. Exact enrolled proof consumes
// a fresh sequence; only the approved device can retrieve the signed public pair.
export class BaselinePolicyDelivery extends WorkerEntrypoint<Env>{
 async rebaselineSource(raw:unknown,credential:unknown,body?:Uint8Array){
  let owner:ReturnType<typeof state>|null=null;
  try{owner=state(this.env);}catch{owner=null;}
  return withRebaselineCurrentScope(owner,()=>this.rebaselineSourceRequest(raw,credential,body));
 }
 private async rebaselineSourceRequest(raw:unknown,credential:unknown,body?:Uint8Array){
  const e=this.env,w=e.WORKSPACE_ID,source=e.REBASELINE_SOURCE_NODE_ID,g=e.SYNC_AUTHORITY_GRAPH_ID;
  // Every refusal names a fixed code (no request/provider text) in the error
  // the Gate returns and in a console.warn, so the live log says which check.
  let act:unknown=null;
  const fail=(code:string)=>{console.warn(JSON.stringify({event:"rebaseline_source_denied",action:typeof act==="string"?act:null,code}));
      return Error(rebaselineSourceDenied+code);},hash=/^[a-f0-9]{64}$/u;
  if(e.REBASELINE_OWNER_APPROVAL_ENABLED!=="true"||!w||!source||!g||!e.SYNC_NODE_IDENTITY||!e.CHUNK_PROGRESS||
    !e.KEY_ENVELOPE_REGISTRY)throw fail("signer_not_configured");
  const i=decodeRebaselineRPC<Record<string,unknown>>(raw,2048),
    c=decodeRebaselineRPC<Record<string,unknown>>(credential,4096);
  if(!i||Array.isArray(i)||typeof i!=="object"||!c||Array.isArray(c)||typeof c!=="object")throw fail("intent_malformed");
  const {action,workspace,actor_node}=i;
  if(workspace!==w)throw fail("intent_workspace_mismatch");
  if(actor_node!==source)throw fail("intent_actor_not_source");
  if(Object.keys(c).length!==4||c.nodeId!==source||typeof c.token!=="string"||
    !Number.isSafeInteger(c.sequence)||Number(c.sequence)<1||typeof c.proof!=="string"||c.proof.length!==86)throw fail("credential_malformed");
  const chunk=e.CHUNK_PROGRESS.getByName(w),owner=state(e),envs=e.KEY_ENVELOPE_REGISTRY.getByName(w);
  act=action;
  const notReady=async()=>{try{const stage=await chunk.rebaselineReadinessStage();
      return "not_ready_"+(typeof stage==="string"&&/^[a-z0-9-]{1,48}$/u.test(stage)?stage:"unknown");}catch{return "not_ready_stage_rpc";}};
  if(action!=="recover_expired_rebaseline_preparation"&&action!=="recover_rebaseline_continuation"&&action!=="read_rebaseline_candidate_ack"&&!await chunk.rebaselineReady())throw fail(await notReady());
  const live=()=>e.SYNC_NODE_IDENTITY!.isProofRegisteredAndNotRevoked(w,source);
  const authenticate=async()=>{
    const n=await e.SYNC_NODE_IDENTITY!.authenticateIntent(w,source,c.token,c.sequence,c.proof,raw as string);
    if(n?.workspace!==w||n.nodeId!==source)throw fail("proof_rejected");
    if(!await live())throw fail("source_not_live");
  };
  if(action==="read_rebaseline_candidate_ack"){
    if(body?.length)throw fail("ack_body_present");
    const intent=parseRebaselineCandidateAckIntent(i);
    if(raw!==JSON.stringify(intent))throw fail("ack_intent_noncanonical");
    const result=await owner.lookupRebaselineAck(raw,credential);
    if(!result||!await live())throw fail("ack_lookup_failed");
    return JSON.stringify(parseRebaselineCandidateAck(result));
  }
  if(action==="recover_expired_rebaseline_preparation"||action==="recover_rebaseline_continuation"){
    const continuation=action==="recover_rebaseline_continuation";
    if(!body||body.length>32768||Object.keys(i).length!==(continuation?8:7)||
      continuation&&(typeof i.continuationGrantSHA256!=="string"||!hash.test(i.continuationGrantSHA256)))throw fail("recover_intent_invalid");
    const text=new TextDecoder("utf-8",{fatal:true}).decode(body),
      p=canonicalExpiredNativePreparation(JSON.parse(text),w,g,Math.floor(Date.now()/1000));
    const preparationSHA256=await nativeRebaselinePreparationDigest(p);
    const canonical={action,workspace,actor_node,operationId:p.operationId,preparationSHA256,
      priorPhysicalProvisionSHA256:p.priorPhysicalProvisionSHA256,expiresAt:p.expiresAt,...(continuation?{continuationGrantSHA256:i.continuationGrantSHA256}:{})};
    if(p.sourceNode!==source||JSON.stringify(p)!==text||raw!==JSON.stringify(canonical))throw fail("recover_noncanonical");
    // Owner authority consumes the proof and atomically checks old operation rows.
    const result=await owner.recoverExpiredRebaseline(text,credential,continuation?String(i.continuationGrantSHA256):undefined);
    if(!result||!await live())throw fail("recover_failed");
    return JSON.stringify(result);
  }
  if(action==="propose_rebaseline_candidate"){
    if(!body||body.length>32768||Object.keys(i).length!==4)throw fail("propose_body_invalid");
    const text=new TextDecoder("utf-8",{fatal:true}).decode(body),candidate=
      canonicalNativePreparedEnvelopes(JSON.parse(text),w,g,Math.floor(Date.now()/1000));
    if(JSON.stringify(candidate)!==text||i.candidateSHA256!==await nativeRebaselineCandidateDigest(candidate)||
      JSON.stringify(i)!==JSON.stringify({action,workspace,actor_node,candidateSHA256:i.candidateSHA256}))throw fail("propose_noncanonical");
    // The candidate authority consumes this exact proof itself. No duplicate
    // sequence consumption or stage/envelope write before owner approval.
    const result=await owner.enrollRebaseline(text,credential);
      if(!result||!await live())throw fail("propose_enroll_failed");
      return JSON.stringify(result);
  }
  const ref=parseRebaselineReference({operationId:i.operationId,proposalSHA256:i.proposalSHA256,sourceNode:
      actor_node}),prefix={action,workspace,actor_node,operationId:ref.operationId,proposalSHA256:ref.proposalSHA256};
  if(action==="store_rebaseline_key_envelope"){
    const scope=parseEnvelopeScope({purpose:i.purpose,workspace,dataset:i.dataset,sender:i.sender,receiver:
        i.receiver,keyId:i.keyId,keyEpoch:i.keyEpoch,recoveryFingerprint:i.recoveryFingerprint,envelopeSHA256:i.envelopeSHA256});
    const canonical={...prefix,purpose:scope.purpose,dataset:scope.dataset,sender:scope.sender,receiver:
        scope.receiver,keyId:scope.keyId,keyEpoch:scope.keyEpoch,recoveryFingerprint:scope.recoveryFingerprint,envelopeSHA256:scope.envelopeSHA256};
    if(JSON.stringify(canonical)!==JSON.stringify(i)||!body||body.length<1024||body.length>16384||!await live())throw fail("envelope_intent_invalid");
    const signed=await owner.readRebaselineApproval(w,source,ref);
    const a=signed?decodeRebaselineRPC<SignedRebaselineApproval>(signed,65536):null;
    if(!a)throw fail("envelope_approval_missing");
    // The staged envelope authority independently consumes the signed intent
    // and verifies exact body digest, then immutable provider readback.
    const result=await envs.publishRebaseline(a,scope,body,c);
      if(result?.verified!==true||!await live())throw fail("envelope_publish_failed");
      return JSON.stringify(result);
  }
  if(action==="record_rebaseline_custody"){
    if(!body||body.length>262144||typeof i.custodySHA256!=="string"||!hash.test(i.custodySHA256)||
      JSON.stringify(i)!==JSON.stringify({...prefix,custodySHA256:i.custodySHA256}))throw fail("custody_intent_invalid");
    const text=new TextDecoder("utf-8",{fatal:true}).decode(body);
    if(await physicalHex(text)!==i.custodySHA256)throw fail("custody_digest_mismatch");
      await authenticate();
    const signed=await owner.readRebaselineApproval(w,source,ref);
    const a=signed?decodeRebaselineRPC<SignedRebaselineApproval>(signed,65536):null;
    if(!a||!await owner.recordRebaselineCustody(a,text)||!await live())throw fail("custody_record_failed");
      return JSON.stringify({verified:true});
  }
  if(body!==undefined||JSON.stringify(i)!==JSON.stringify(prefix)||!["read_rebaseline_approval",
    "read_rebaseline_setup","verify_rebaseline_setup","read_rebaseline_activation"].includes(String(action)))throw fail("ref_intent_invalid");
  await authenticate();
  if(action==="read_rebaseline_activation"){
    const read=await owner.readRebaselineActivationResult(w,source,ref);
      if(!("activation" in read))throw fail(/^activation_[a-z_]{1,64}$/u.test(read.reason)?read.reason:"activation_not_available");
      if(!await live())throw fail("approval_source_not_live");
      return read.activation;
  }
  if(action==="read_rebaseline_approval"){
    const read=await owner.readRebaselineApprovalResult(w,source,ref);
    if(!("approval" in read))throw Error(rebaselineApprovalRefused+read.reason);
    const a=decodeRebaselineRPC<SignedRebaselineApproval>(read.approval,65536);
    if(!a)throw fail("approval_undecodable");
    // Staging runs in the owner DO alarm, never on this request: two cheap
    // stage readbacks here, or a named pending/failed state for the node.
    await approvalWhenStaged(a,{authorities:rebaselineStagingAuthorities(envs,chunk),
      enqueue:x=>owner.requestRebaselineStaging(w,source,x)});
    if(!await live())throw fail("approval_source_not_live");
      return JSON.stringify({approval:a});
  }
  const signed=await owner.readRebaselineApproval(w,source,ref);
    const a=signed?decodeRebaselineRPC<SignedRebaselineApproval>(signed,65536):null;
    if(!a)throw fail("setup_approval_missing");
  const pkg=await owner.signedRebaselineSource(a);
    if(!pkg||!await live())throw fail("setup_package_failed");
  return JSON.stringify(action==="read_rebaseline_setup"?{approval:a,package:pkg}:{verified:true});
 }

 private async physical(raw:unknown,credential:unknown,proposal?:unknown){
  const fail=()=>Error("physical_setup_unavailable");
  if(this.env.PHYSICAL_DELTA_OWNER_ENABLED!=="true"||!raw||typeof raw!=="object"||Array.isArray(raw)||Object.keys(raw).length!==4||!credential||typeof credential!=="object"||Array.isArray(credential)||Object.keys(credential).length!==4)throw fail();
  const {action,workspace,actor_node,proposalSHA256}=raw as Record<string,unknown>,{nodeId,token,sequence,proof}=credential as Record<string,unknown>;
  if((proposal===undefined?action!=="read_physical_setup":action!=="propose_physical_setup")||typeof workspace!=="string"||workspace!==this.env.WORKSPACE_ID||typeof actor_node!=="string"||!/^[A-Za-z0-9_-]{1,64}$/.test(actor_node)||nodeId!==actor_node||typeof proposalSHA256!=="string"||! /^[a-f0-9]{64}$/.test(proposalSHA256)||typeof token!=="string"||!Number.isSafeInteger(sequence)||Number(sequence)<1||typeof proof!=="string"||proof.length!==86||!this.env.SYNC_NODE_IDENTITY)throw fail();
  const identity=await this.env.SYNC_NODE_IDENTITY.authenticateIntent(workspace,actor_node,token,sequence,proof,JSON.stringify({action,workspace,actor_node,proposalSHA256}));
  if(identity?.workspace!==workspace||identity.nodeId!==actor_node||await this.env.SYNC_NODE_IDENTITY.isProofRegisteredAndNotRevoked(workspace,actor_node)!==true)throw fail();
  const result=proposal===undefined?await state(this.env).readSignedPhysical(workspace,actor_node,proposalSHA256):await state(this.env).proposePhysical(workspace,actor_node,proposalSHA256,proposal);
  if(!result||await this.env.SYNC_NODE_IDENTITY.isProofRegisteredAndNotRevoked(workspace,actor_node)!==true)throw fail();
  return result;
 }
 proposePhysical(raw:unknown,credential:unknown,proposal:unknown){return this.physical(raw,credential,proposal);}
 async read(raw:unknown,credential:unknown){
  const fail=()=>Error("baseline_setup_unavailable");
  if(!raw||typeof raw!=="object"||Array.isArray(raw)||Object.keys(raw).length!==4||!credential||typeof credential!=="object"||Array.isArray(credential)||Object.keys(credential).length!==4)throw fail();
  const physical=raw as Record<string,unknown>;
  if(physical.action==="read_physical_setup")return this.physical(raw,credential);
  const {action,workspace,actor_node,envelopeSHA256}=raw as Record<string,unknown>;
  const {nodeId,token,sequence,proof}=credential as Record<string,unknown>;
  if(action!=="read_baseline_setup"||typeof workspace!=="string"||workspace!==this.env.WORKSPACE_ID||typeof actor_node!=="string"||!/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/.test(actor_node)||nodeId!==actor_node||typeof envelopeSHA256!=="string"||!/^[a-f0-9]{64}$/.test(envelopeSHA256)||typeof token!=="string"||!Number.isSafeInteger(sequence)||Number(sequence)<1||typeof proof!=="string"||proof.length!==86||!this.env.SYNC_NODE_IDENTITY)throw fail();
  const intent={action,workspace,actor_node,envelopeSHA256};
  const identity=await this.env.SYNC_NODE_IDENTITY.authenticateIntent(workspace,actor_node,token,sequence,proof,JSON.stringify(intent));
  if(identity?.workspace!==workspace||identity.nodeId!==actor_node||await this.env.SYNC_NODE_IDENTITY.isProofRegisteredAndNotRevoked(workspace,actor_node)!==true)throw fail();
  const result=await state(this.env).readSignedSetup(workspace,actor_node,envelopeSHA256);
  if(!result||await this.env.SYNC_NODE_IDENTITY.isProofRegisteredAndNotRevoked(workspace,actor_node)!==true)throw fail();
  return result;
 }
}


// Different nonce namespace and exact digest: baseline passkey approvals
// cannot authorize mapping registration.

// Separate issuance and verification capabilities. Gate gets challenge only;
// private Join and source-trust signers consume exact one-use approval.
export class JoinInvitationApproval extends WorkerEntrypoint<Env>{begin(i:unknown,label:unknown,p:unknown){return state(this.env).beginJoin(i,label,p);}
  joinAutoUpdate(ticketHash:string,change:unknown){return state(this.env).joinAutoUpdate(ticketHash,change);}
  joinAutoStatus(ticketHash:string){return state(this.env).joinAutoStatus(ticketHash);}}
export class JoinInvitationAuthorization extends WorkerEntrypoint<Env>{consume(i:unknown,p:unknown){return state(this.env).consumeJoin(i,p);}consumeSigner(i:unknown,p:unknown){return state(this.env).consumeJoinSigner(i,p);}
  joinAutoUpdate(ticketHash:string,change:unknown){return state(this.env).joinAutoUpdate(ticketHash,change);}
  joinAutoStatus(ticketHash:string){return state(this.env).joinAutoStatus(ticketHash);}}
