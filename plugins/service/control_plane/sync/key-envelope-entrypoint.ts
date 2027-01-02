import {memoizedLiveness} from "../worker/src/live-cache.ts";
import {createEnvelopeReadiness} from "./key-envelope-contract.ts";
import type {EnvelopeReplicaDiagnostic} from "./key-envelope-contract.ts";
import {decodeRebaselineRPC,orderedRebaselineRPCApproval,orderedRebaselineRPCActivation} from "./rebaseline-rpc.ts";
import {verifyCurrentRebaselineApproval} from "./rebaseline-approval.ts";
import {verifyRebaselineActivation} from "./rebaseline-activation.ts";
import type {ChunkProgressRegistry} from "./chunk-progress-entrypoint.ts";
import {verifyJoinRestoreSignature} from "./join-r2-restore-policy.ts";
// Distinct private capabilities. No public fetch, R2 bucket, raw key material,
// presigned URL, or grant signer. Never bind the policy manager to a node.
import {DurableObject,WorkerEntrypoint} from "cloudflare:workers";
import {parseRecoveryPublic} from "../worker/src/database-join.ts";
import {verifyWorkspaceRestoreSignature} from "./join-r2-restore-policy.ts";
import type {JoinRestoreIntent} from "./join-r2-restore-policy.ts";
import {canonicalWorkspaceRecoveryDeposit,workspaceRecoveryDepositState,approveWorkspaceRecoveryWithWitness,verifyOriginalWorkspaceRecoverySource} from "./workspace-recovery-deposit.ts";
import type {WorkspaceRecoveryDepositStatus} from "./workspace-recovery-deposit.ts";
import type {OwnerPolicyStepUpState} from "./owner-policy-stepup-entrypoint.ts";
import {SQLiteStore} from "../worker/src/store.ts";
import {createKeyEnvelopeRegistry,parseEnvelopeScope,KEY_ENVELOPE_LIMIT,KEY_ENVELOPE_MIN} from "./key-envelope-registry.ts";
interface Env {
  REBASELINE_OWNER_APPROVAL_ENABLED?:string;
  PHYSICAL_DELTA_POLICY_PUBLIC_JWK?:string;
  REBASELINE_ACTIVATION_PUBLIC_JWK?:string;
  CHUNK_PROGRESS?:DurableObjectNamespace<ChunkProgressRegistry>;

  WORKSPACE_ID:string;
  KEY_ENVELOPE_ENABLED?:string;
  KEY_ENVELOPE_OWNER_POLICY_ENABLED?:string;
  ACCESS_OWNER_SUB?:string;
  OWNER_POLICY_STEPUP_STATE?:DurableObjectNamespace<OwnerPolicyStepUpState>;
  WORKSPACE_RECOVERY_DEPOSIT_ENABLED?:string;
  WORKSPACE_RECOVERY_PUBLIC?:string;
  WORKSPACE_RECOVERY_FINGERPRINT?:string;
  WORKSPACE_RECOVERY_RELEASE_ENABLED?:string;
  JOIN_GRAPH_ID?:string;
  JOIN_SIGNING_JWK?:string;
  // Optional only until all existing approved envelopes are backfilled.
  KEY_ENVELOPE_R2_MIRROR?:{mirror(scope:unknown,bytes:Uint8Array):Promise<{verified:boolean}>;
      verify(scope:unknown):Promise<boolean>;
      verifyDiagnostic?(scope:unknown):Promise<EnvelopeReplicaDiagnostic>;
      mirrorRebaseline?(approval:unknown,scope:unknown,bytes:Uint8Array):Promise<{verified:boolean}>;
      verifyRebaseline?(approval:unknown,scope:unknown):Promise<boolean>;
      rebaselineReady?():Promise<boolean>};
  KEY_ENVELOPE_R2_REQUIRED?:string;
  KEY_ENVELOPE_REGISTRY?:DurableObjectNamespace<KeyEnvelopeRegistry>;
  // Authority JoinMirrorAuthority: approved shared-key mirror (released, not revoked).
  JOIN_MIRROR?:{sharedKeyMirror(workspace:string,node:string):Promise<boolean>};
  SYNC_NODE_IDENTITY?:{
    authenticateIntent(workspace:string,node:string,token:unknown,sequence:unknown,proof:unknown,intent:string):Promise<{workspace:string,nodeId:string}|null>;
    isProofRegisteredAndNotRevoked(workspace:string,node:string):Promise<boolean>;
  };
}
export class KeyEnvelopeRegistry extends DurableObject<Env>{
  private records:ReturnType<typeof createKeyEnvelopeRegistry>;
  constructor(ctx:DurableObjectState,env:Env){
    super(ctx,env);
    // One staging/proof pass re-asks the same liveness many times: memoize
    // positive answers for this isolate (denials are never cached).
    env={...env,SYNC_NODE_IDENTITY:memoizedLiveness(env.SYNC_NODE_IDENTITY)};
    const w=env.WORKSPACE_ID,ready=env.REBASELINE_OWNER_APPROVAL_ENABLED==="true"&&ctx.id.name===w&&
      env.OWNER_POLICY_STEPUP_STATE&&env.CHUNK_PROGRESS&&env.PHYSICAL_DELTA_POLICY_PUBLIC_JWK&&
      env.REBASELINE_ACTIVATION_PUBLIC_JWK&&env.KEY_ENVELOPE_R2_MIRROR?.verifyRebaseline&&env.KEY_ENVELOPE_R2_MIRROR.mirrorRebaseline;
    const pin=async(raw:string)=>{const j=JSON.parse(raw);
        if(Object.keys(j).length!==4||j.kty!=="EC"||j.crv!=="P-256"||j.d!==undefined)throw Error("rebaseline_unavailable");
        return crypto.subtle.importKey("jwk",j,{name:"ECDSA",namedCurve:"P-256"},false,["verify"]);
        };
    this.records=createKeyEnvelopeRegistry({
      store:new SQLiteStore(ctx.storage),
      sharedKeyMirror:env.JOIN_MIRROR?async(workspace,node)=>await env.JOIN_MIRROR!.sharedKeyMirror(workspace,node)===true:undefined,
      workspaceRecoveryFingerprint:env.WORKSPACE_RECOVERY_DEPOSIT_ENABLED==="true"?env.WORKSPACE_RECOVERY_FINGERPRINT:undefined,
      authenticate:async(workspace,actor,intent,credential:any)=>{
        if(env.KEY_ENVELOPE_ENABLED!=="true"||workspace!==env.WORKSPACE_ID||!env.SYNC_NODE_IDENTITY||credential?.nodeId!==actor)return false;
        const identity=await env.SYNC_NODE_IDENTITY.authenticateIntent(workspace,actor,credential.token,credential.sequence,credential.proof,intent);
        return identity?.workspace===workspace&&identity?.nodeId===actor;
      },
      verifyCurrentRebaselineApproval:ready?async raw=>verifyCurrentRebaselineApproval(raw,w,
        await pin(env.PHYSICAL_DELTA_POLICY_PUBLIC_JWK!),Math.floor(Date.now()/1000),async(workspace,node,graph)=>
        decodeRebaselineRPC(await env.OWNER_POLICY_STEPUP_STATE!.getByName(w).rebaselineCurrent(workspace,node,graph),65536)):undefined,
      verifyRebaselineReplica:ready?async(a,s)=>await env.KEY_ENVELOPE_R2_MIRROR!.verifyRebaseline!(a,s)===true:undefined,
      verifyRebaselineActivation:ready?async(raw,a)=>verifyRebaselineActivation(raw,a,
        await pin(env.REBASELINE_ACTIVATION_PUBLIC_JWK!),Math.floor(Date.now()/1000),receipt=>
        env.CHUNK_PROGRESS!.getByName(w).durableRebaselineActivation(receipt)):undefined,
      live:async(workspace,node)=>env.KEY_ENVELOPE_ENABLED==="true"&&workspace===env.WORKSPACE_ID&&await env.SYNC_NODE_IDENTITY?.isProofRegisteredAndNotRevoked(workspace,node)===true,
    });
  }
  private check(scope:unknown){
    if(this.env.KEY_ENVELOPE_ENABLED!=="true"||!scope||typeof scope!=="object"||(scope as {workspace?:unknown}).workspace!==this.env.WORKSPACE_ID)throw Error("key_envelope_unavailable");
  }
  private async requireCustodian(raw:unknown){
    const purpose=(raw as {purpose?:unknown})?.purpose;
    if(purpose!=="workspace-recovery")return;
    const pin=await parseRecoveryPublic(this.env.WORKSPACE_RECOVERY_PUBLIC);
    if(this.env.WORKSPACE_RECOVERY_DEPOSIT_ENABLED!=="true"||!pin||pin.recoveryFingerprint!==this.env.WORKSPACE_RECOVERY_FINGERPRINT||
      (Object.hasOwn(raw as object,"recoveryFingerprint")&&(raw as {recoveryFingerprint?:unknown}).recoveryFingerprint!==pin.recoveryFingerprint))throw Error("workspace_recovery_unavailable");
  }
  // Private owner readback: approval is not evidence of an encrypted R2 copy.
  async workspaceRecoveryDepositStatus(raw: unknown): Promise<WorkspaceRecoveryDepositStatus> {
    const env = this.env;
    try {
      const {scope} = canonicalWorkspaceRecoveryDeposit(raw, env.WORKSPACE_ID);
      if (this.ctx.id.name !== env.WORKSPACE_ID || env.KEY_ENVELOPE_OWNER_POLICY_ENABLED !== "true" ||
        !env.KEY_ENVELOPE_R2_MIRROR || !env.SYNC_NODE_IDENTITY) return "blocked";
      this.check(scope);
      await this.requireCustodian(scope);
      return workspaceRecoveryDepositState({scope, enabled:true, expectedRevision:0}, {
        sourceState: current => verifyOriginalWorkspaceRecoverySource(current,{
          live: (workspace,node) => env.SYNC_NODE_IDENTITY!.isProofRegisteredAndNotRevoked(workspace,node),
          resolveCommitted: query => this.records.resolveCommitted(query),
          verifyReplica: original => env.KEY_ENVELOPE_R2_MIRROR!.verify(original),
        }),
        policyState: current => this.records.workspaceDepositPolicyState(current),
        committed: current => this.records.committed(current),
        verifyReplica: current => env.KEY_ENVELOPE_R2_MIRROR!.verify(current),
      });
    } catch { return "blocked"; }
  }

  // No named service exposes this mutation. The existing private owner
  // step-up DO consumes a short, exact one-use witness after fresh WebAuthn.
  async approveWorkspaceRecoveryDeposit(raw: unknown, owner: unknown, nonce: unknown) {
    const env = this.env;
    try {
      if (!env.OWNER_POLICY_STEPUP_STATE || this.ctx.id.name !== env.WORKSPACE_ID) return null;
      const witness = env.OWNER_POLICY_STEPUP_STATE.getByName(env.WORKSPACE_ID);
      return approveWorkspaceRecoveryWithWitness(raw,owner,nonce,env.WORKSPACE_ID,env.ACCESS_OWNER_SUB,{
        status: proposal => this.workspaceRecoveryDepositStatus(proposal),
        consume: (n,pd,subject) => witness.consumeWorkspaceRecoveryDepositApproval(n,pd,subject),
        commit: proposal => this.records.setPolicy(proposal.scope,true,0),
      });
    } catch { return null; }
  }

  async rebaselinePrivateReady(){
    try{
      const e=this.env;
      if(e.REBASELINE_OWNER_APPROVAL_ENABLED!=="true"||this.ctx.id.name!==e.WORKSPACE_ID||
        e.KEY_ENVELOPE_ENABLED!=="true"||!e.OWNER_POLICY_STEPUP_STATE||!e.CHUNK_PROGRESS||
        !e.PHYSICAL_DELTA_POLICY_PUBLIC_JWK||!e.REBASELINE_ACTIVATION_PUBLIC_JWK||
        typeof e.KEY_ENVELOPE_R2_MIRROR?.verifyRebaseline!=="function"||
        typeof e.KEY_ENVELOPE_R2_MIRROR?.mirrorRebaseline!=="function"||typeof e.KEY_ENVELOPE_R2_MIRROR?.rebaselineReady!=="function")return false;
      for(const raw of [e.PHYSICAL_DELTA_POLICY_PUBLIC_JWK,e.REBASELINE_ACTIVATION_PUBLIC_JWK]){const j=
          JSON.parse(raw);
          if(Object.keys(j).length!==4||j.kty!=="EC"||j.crv!=="P-256"||j.d!==undefined)return false;
          await crypto.subtle.importKey("jwk",j,{name:"ECDSA",namedCurve:"P-256"},false,["verify"]);}
      return await e.KEY_ENVELOPE_R2_MIRROR.rebaselineReady()===true;
    }catch{return false;}
  }
  private rebaselineEnabled(){if(this.env.REBASELINE_OWNER_APPROVAL_ENABLED!=="true"||
      this.ctx.id.name!==this.env.WORKSPACE_ID||this.env.KEY_ENVELOPE_ENABLED!=="true")throw Error("rebaseline_unavailable");}
  stageRebaseline(...a:Parameters<typeof this.records.stageRebaseline>){this.rebaselineEnabled();
      a[0]=orderedRebaselineRPCApproval(a[0]);
      return this.records.stageRebaseline(...a);}
  rebaselineStaged(...a:Parameters<typeof this.records.rebaselineStaged>){this.rebaselineEnabled();
      a[0]=orderedRebaselineRPCApproval(a[0]);
      return this.records.rebaselineStaged(...a);}
  async publishRebaseline(...a:Parameters<typeof this.records.publishRebaseline>){
    this.rebaselineEnabled();
      this.check(a[1]);
      await this.requireCustodian(a[1]);
    const scope=parseEnvelopeScope(a[1]),bytes=Uint8Array.from(a[2]);
    if(!this.env.KEY_ENVELOPE_R2_MIRROR?.mirrorRebaseline)throw Error("rebaseline_unavailable");
    a[0]=orderedRebaselineRPCApproval(a[0]);
    await this.records.publishRebaseline(a[0],scope,bytes,a[3]);
    if((await this.env.KEY_ENVELOPE_R2_MIRROR.mirrorRebaseline(a[0],scope,bytes)).verified!==true)throw Error("rebaseline_unavailable");
    return {verified:true};
  }
  rebaselineCommitted(...a:Parameters<typeof this.records.rebaselineCommitted>){this.rebaselineEnabled();
      a[0]=orderedRebaselineRPCApproval(a[0]);
      return this.records.rebaselineCommitted(...a);}
  resolveRebaselineCommitted(...a:Parameters<typeof this.records.resolveRebaselineCommitted>){
      this.rebaselineEnabled();
      a[0]=orderedRebaselineRPCApproval(a[0]);
      return this.records.resolveRebaselineCommitted(...a);}
  verifyRebaselineReplica(...a:
    Parameters<NonNullable<NonNullable<Env["KEY_ENVELOPE_R2_MIRROR"]>["verifyRebaseline"]>>){this.rebaselineEnabled();
      return this.env.KEY_ENVELOPE_R2_MIRROR!.verifyRebaseline!(...a);}
  rebaselineStageFence(...a:Parameters<typeof this.records.rebaselineStageFence>){this.rebaselineEnabled();
      a[0]=orderedRebaselineRPCApproval(a[0]);
      return this.records.rebaselineStageFence(...a);}
  freezeRebaseline(...a:Parameters<typeof this.records.freezeRebaseline>){this.rebaselineEnabled();
      a[0]=orderedRebaselineRPCApproval(a[0]);
      return this.records.freezeRebaseline(...a);}
  rebaselineActivationFence(...a:Parameters<typeof this.records.rebaselineActivationFence>){
      this.rebaselineEnabled();
      a[0]=orderedRebaselineRPCApproval(a[0]);
      return this.records.rebaselineActivationFence(...a);}
  retainedRebaselineFreeze(...a:Parameters<typeof this.records.retainedRebaselineFreeze>){this.rebaselineEnabled();
      a[0]=orderedRebaselineRPCApproval(a[0]);
      return this.records.retainedRebaselineFreeze(...a);}
  rebaselineFreezeRecorded(...a:Parameters<typeof this.records.rebaselineFreezeRecorded>){this.rebaselineEnabled();
      a[0]=orderedRebaselineRPCApproval(a[0]);
      return this.records.rebaselineFreezeRecorded(...a);}
  settleRebaseline(...a:Parameters<typeof this.records.settleRebaseline>){this.rebaselineEnabled();
      a[0]=orderedRebaselineRPCApproval(a[0]);
      a[1]=orderedRebaselineRPCActivation(a[1]);
      return this.records.settleRebaseline(...a);}
  rebaselineSettlementVerified(...a:Parameters<typeof this.records.rebaselineSettlementVerified>){
      this.rebaselineEnabled();
      a[0]=orderedRebaselineRPCApproval(a[0]);
      a[1]=orderedRebaselineRPCActivation(a[1]);
      return this.records.rebaselineSettlementVerified(...a);}
  // Private same-Security RKMS only. No generic readiness/recipient RPC.
  async readRebaselineWorkspaceCustody(...a:Parameters<typeof this.records.readRebaselineWorkspaceCustody>){
    this.rebaselineEnabled();
      this.check(a[1]);
      await this.requireCustodian(a[1]);
    if(this.env.WORKSPACE_RECOVERY_RELEASE_ENABLED!=="true")throw Error("rebaseline_unavailable");
    a[0]=orderedRebaselineRPCApproval(a[0]);
      return this.records.readRebaselineWorkspaceCustody(...a);
  }
  async archivedRebaselineEvidence(i:JoinRestoreIntent,scope:unknown,sig:string,receipt:unknown){
    this.rebaselineEnabled();
    if(!this.env.JOIN_GRAPH_ID||!await verifyJoinRestoreSignature(i,sig,this.env.WORKSPACE_ID,
      this.env.JOIN_GRAPH_ID,this.env.JOIN_SIGNING_JWK,Date.now()))return false;
    return this.records.archivedEnvelopeEvidence(i,scope,receipt?orderedRebaselineRPCActivation(receipt):receipt);
  }
  async initialApproved(scope:unknown){this.check(scope);await this.requireCustodian(scope);return this.records.initialApproved(scope);}
  async setPolicy(...args:Parameters<typeof this.records.setPolicy>){
    this.check(args[0]);const scope=parseEnvelopeScope(args[0]);
    if(args[1])await this.requireCustodian(scope);
    return this.records.setPolicy(scope,args[1],args[2]);
  }
  async publish(...args:Parameters<typeof this.records.publish>){this.check(args[0]);await this.requireCustodian(args[0]);return this.records.publish(...args);}
  read(...args:Parameters<typeof this.records.read>){this.check(args[0]);return this.records.read(...args);}
  readMirror(...args:Parameters<typeof this.records.readMirror>){this.check(args[0]);return this.records.readMirror(...args);}
  // Private DO only, no entrypoint/HTTP exposure. Independent signature,
  // epoch, digest and recipient liveness before returning opaque ciphertext.
  async readWorkspaceRestore(rawIntent:JoinRestoreIntent,signature:string){
    const i=structuredClone(rawIntent);
    if(this.env.WORKSPACE_RECOVERY_RELEASE_ENABLED!=="true"||!this.env.JOIN_GRAPH_ID||
      !await verifyWorkspaceRestoreSignature(i,signature,this.env.WORKSPACE_ID,this.env.JOIN_GRAPH_ID,this.env.JOIN_SIGNING_JWK)||
      await this.env.SYNC_NODE_IDENTITY?.isProofRegisteredAndNotRevoked(i.workspace,i.recipientNode)!==true)throw Error("workspace_recovery_unavailable");
    const scope={purpose:"workspace-recovery",workspace:i.workspace,dataset:i.dataset,sender:i.sourceNode,receiver:"workspace-recovery",keyId:i.workspaceRecoveryKeyId,keyEpoch:i.keyEpoch,recoveryFingerprint:i.workspaceRecoveryFingerprint,envelopeSHA256:i.workspaceRecoveryEnvelopeSHA256};
    this.check(scope);await this.requireCustodian(scope);
    const bytes=await this.records.readWorkspaceCustodyForRestore(scope,i);
    if(!await verifyWorkspaceRestoreSignature(i,signature,this.env.WORKSPACE_ID,this.env.JOIN_GRAPH_ID,this.env.JOIN_SIGNING_JWK)||
      await this.env.SYNC_NODE_IDENTITY?.isProofRegisteredAndNotRevoked(i.workspace,i.recipientNode)!==true)throw Error("workspace_recovery_unavailable");
    return bytes;
  }
  async mirrorWritable(scope:unknown){this.check(scope);
      await this.requireCustodian(scope);
      return this.records.mirrorWritable(scope);}
  async committed(...args:Parameters<typeof this.records.committed>){this.check(args[0]);await this.requireCustodian(args[0]);return this.records.committed(...args);}
  async resolveCommitted(...args:Parameters<typeof this.records.resolveCommitted>){this.check(args[0]);await this.requireCustodian(args[0]);return this.records.resolveCommitted(...args);}
}
function registry(env:Env){
  if(env.KEY_ENVELOPE_ENABLED!=="true"||!env.WORKSPACE_ID||!env.KEY_ENVELOPE_REGISTRY)throw Error("key_envelope_unavailable");
  return env.KEY_ENVELOPE_REGISTRY.getByName(env.WORKSPACE_ID);
}
export class KeyEnvelopePolicyManager extends WorkerEntrypoint<Env>{
  setPolicy(...args:Parameters<KeyEnvelopeRegistry["setPolicy"]>){return registry(this.env).setPolicy(...args);}
  initialApproved(scope:unknown){return registry(this.env).initialApproved(scope);}
}
export class KeyEnvelopePublisher extends WorkerEntrypoint<Env>{
  async publish(...args:Parameters<KeyEnvelopeRegistry["publish"]>){
    // Snapshot the exact bounded bytes before awaiting the DO. The existing
    // policy/proof/digest checks remain authoritative.
    const [raw,body,credential]=args;
    const scope=parseEnvelopeScope(raw);
    if(!(body instanceof Uint8Array)||body.byteLength<KEY_ENVELOPE_MIN||body.byteLength>KEY_ENVELOPE_LIMIT)throw Error("key_envelope_unavailable");
    const bytes=Uint8Array.from(body);
    if((this.env.KEY_ENVELOPE_R2_REQUIRED==="true"||scope.purpose==="workspace-recovery")&&!this.env.KEY_ENVELOPE_R2_MIRROR)throw Error("key_envelope_replica_unconfigured");
    const result=await registry(this.env).publish(scope,bytes,credential);
    if(this.env.KEY_ENVELOPE_R2_MIRROR&&
      (await this.env.KEY_ENVELOPE_R2_MIRROR.mirror(scope,bytes)).verified!==true)throw Error("key_envelope_replica_missing");
    return result;
  }
}
export class KeyEnvelopeRecipient extends WorkerEntrypoint<Env>{
  read(...args:Parameters<KeyEnvelopeRegistry["read"]>){return registry(this.env).read(...args);}
  readMirror(...args:Parameters<KeyEnvelopeRegistry["readMirror"]>){return registry(this.env).readMirror(...args);}
}
// Private Storage-side check: validates the original DO record only. Bind
// this capability exclusively to ciphertext Storage, not the public Gate.
export class KeyEnvelopeReplicaAuthority extends WorkerEntrypoint<Env>{
  rebaselineCommitted(...a:Parameters<KeyEnvelopeRegistry["rebaselineCommitted"]>){return registry(this.env).rebaselineCommitted(...a);}

  committed(scope:unknown){return registry(this.env).committed(scope);}
  mirrorWritable(scope:unknown){return registry(this.env).mirrorWritable(scope);}
}
export class KeyEnvelopeReadiness extends WorkerEntrypoint<Env>{
  // Keep per-chunk policy/liveness checks lightweight. R2 verification is
  // performed at baseline begin/commit, not on each 1 MiB chunk phase.
  committed(...args:Parameters<KeyEnvelopeRegistry["committed"]>){return registry(this.env).committed(...args);}
  resolveCommitted(...args:Parameters<KeyEnvelopeRegistry["resolveCommitted"]>){return registry(this.env).resolveCommitted(...args);}
  verifyReplica(raw:unknown){
    return createEnvelopeReadiness(()=>registry(this.env),this.env.KEY_ENVELOPE_R2_MIRROR).verifyReplica(raw);
  }
  // Same exact four committed checks and provider byte read as verifyReplica.
  // Only rebaseline owner diagnostics consume this fixed failure enum.
  verifyReplicaDiagnostic(raw:unknown):Promise<EnvelopeReplicaDiagnostic>{
    return createEnvelopeReadiness(()=>registry(this.env),this.env.KEY_ENVELOPE_R2_MIRROR).verifyReplicaDiagnostic(raw);
  }
}
