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
  KEY_ENVELOPE_R2_MIRROR?:{mirror(scope:unknown,bytes:Uint8Array):Promise<{verified:boolean}>;verify(scope:unknown):Promise<boolean>};
  KEY_ENVELOPE_R2_REQUIRED?:string;
  KEY_ENVELOPE_REGISTRY?:DurableObjectNamespace<KeyEnvelopeRegistry>;
  SYNC_NODE_IDENTITY?:{
    authenticateIntent(workspace:string,node:string,token:unknown,sequence:unknown,proof:unknown,intent:string):Promise<{workspace:string,nodeId:string}|null>;
    isProofRegisteredAndNotRevoked(workspace:string,node:string):Promise<boolean>;
  };
}
export class KeyEnvelopeRegistry extends DurableObject<Env>{
  private records:ReturnType<typeof createKeyEnvelopeRegistry>;
  constructor(ctx:DurableObjectState,env:Env){
    super(ctx,env);
    this.records=createKeyEnvelopeRegistry({
      store:new SQLiteStore(ctx.storage),
      workspaceRecoveryFingerprint:env.WORKSPACE_RECOVERY_DEPOSIT_ENABLED==="true"?env.WORKSPACE_RECOVERY_FINGERPRINT:undefined,
      authenticate:async(workspace,actor,intent,credential:any)=>{
        if(env.KEY_ENVELOPE_ENABLED!=="true"||workspace!==env.WORKSPACE_ID||!env.SYNC_NODE_IDENTITY||credential?.nodeId!==actor)return false;
        const identity=await env.SYNC_NODE_IDENTITY.authenticateIntent(workspace,actor,credential.token,credential.sequence,credential.proof,intent);
        return identity?.workspace===workspace&&identity?.nodeId===actor;
      },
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

  async initialApproved(scope:unknown){this.check(scope);await this.requireCustodian(scope);return this.records.initialApproved(scope);}
  async setPolicy(...args:Parameters<typeof this.records.setPolicy>){
    this.check(args[0]);const scope=parseEnvelopeScope(args[0]);
    if(args[1])await this.requireCustodian(scope);
    return this.records.setPolicy(scope,args[1],args[2]);
  }
  async publish(...args:Parameters<typeof this.records.publish>){this.check(args[0]);await this.requireCustodian(args[0]);return this.records.publish(...args);}
  read(...args:Parameters<typeof this.records.read>){this.check(args[0]);return this.records.read(...args);}
  // Private DO only, no entrypoint/HTTP exposure. Independent signature,
  // epoch, digest and recipient liveness before returning opaque ciphertext.
  async readWorkspaceRestore(i:JoinRestoreIntent,signature:string){
    if(this.env.WORKSPACE_RECOVERY_RELEASE_ENABLED!=="true"||!this.env.JOIN_GRAPH_ID||
      !await verifyWorkspaceRestoreSignature(i,signature,this.env.WORKSPACE_ID,this.env.JOIN_GRAPH_ID,this.env.JOIN_SIGNING_JWK)||
      await this.env.SYNC_NODE_IDENTITY?.isProofRegisteredAndNotRevoked(i.workspace,i.recipientNode)!==true)throw Error("workspace_recovery_unavailable");
    const scope={purpose:"workspace-recovery",workspace:i.workspace,dataset:i.dataset,sender:i.sourceNode,receiver:"workspace-recovery",keyId:i.workspaceRecoveryKeyId,keyEpoch:i.keyEpoch,recoveryFingerprint:i.workspaceRecoveryFingerprint,envelopeSHA256:i.workspaceRecoveryEnvelopeSHA256};
    this.check(scope);await this.requireCustodian(scope);
    const bytes=await this.records.readWorkspaceCustody(scope);
    if(!await verifyWorkspaceRestoreSignature(i,signature,this.env.WORKSPACE_ID,this.env.JOIN_GRAPH_ID,this.env.JOIN_SIGNING_JWK)||
      await this.env.SYNC_NODE_IDENTITY?.isProofRegisteredAndNotRevoked(i.workspace,i.recipientNode)!==true)throw Error("workspace_recovery_unavailable");
    return bytes;
  }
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
}
// Private Storage-side check: validates the original DO record only. Bind
// this capability exclusively to ciphertext Storage, not the public Gate.
export class KeyEnvelopeReplicaAuthority extends WorkerEntrypoint<Env>{
  committed(scope:unknown){return registry(this.env).committed(scope);}
}
export class KeyEnvelopeReadiness extends WorkerEntrypoint<Env>{
  // Keep per-chunk policy/liveness checks lightweight. R2 verification is
  // performed at baseline begin/commit, not on each 1 MiB chunk phase.
  committed(...args:Parameters<KeyEnvelopeRegistry["committed"]>){return registry(this.env).committed(...args);}
  resolveCommitted(...args:Parameters<KeyEnvelopeRegistry["resolveCommitted"]>){return registry(this.env).resolveCommitted(...args);}
  async verifyReplica(raw:unknown){
    const scope=parseEnvelopeScope(raw);
    if(!this.env.KEY_ENVELOPE_R2_MIRROR)throw Error("key_envelope_replica_unconfigured");
    return await registry(this.env).committed(scope)===true&&
      await this.env.KEY_ENVELOPE_R2_MIRROR.verify(scope)===true&&
      await registry(this.env).committed(scope)===true;
  }
}
