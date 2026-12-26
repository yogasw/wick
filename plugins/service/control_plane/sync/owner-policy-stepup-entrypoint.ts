import {DurableObject,WorkerEntrypoint} from "cloudflare:workers";
import {canonicalWorkspaceRecoveryDeposit,consumeWorkspaceRecoveryDepositWitness} from "./workspace-recovery-deposit.ts";
import type {KeyEnvelopeRegistry} from "./key-envelope-entrypoint.ts";
import {verifyOwner} from "../worker/src/auth.ts";
import {SQLiteStore} from "../worker/src/store.ts";
import {createOwnerPolicyStepUp,consumeUnlockPolicyApproval} from "./owner-policy-stepup.ts";
import {createLegacyOwnerPolicyStepUp} from "./owner-policy-legacy-stepup.ts";
import {createJoinPasskeyApproval} from "./join-passkey-approval.ts";
import type {JoinPasskeyEnv} from "./join-passkey-approval.ts";
import type {LegacyOwnerStepUpEnv} from "./owner-policy-legacy-stepup.ts";
import type {ApprovalState} from "../kms/worker.ts";
interface Env extends LegacyOwnerStepUpEnv {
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
  private joinApproval:ReturnType<typeof createJoinPasskeyApproval>;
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
function state(env:Env){
  if(env.OWNER_POLICY_STEPUP_ENABLED!=="true"||!env.WORKSPACE_ID||!env.OWNER_POLICY_STEPUP_STATE)throw Error("owner_policy_stepup_unavailable");
  return env.OWNER_POLICY_STEPUP_STATE.getByName(env.WORKSPACE_ID);
}
// Only reviewed Gate owner ingress gets this private binding. No default fetch.
export class OwnerPolicyStepUp extends WorkerEntrypoint<Env>{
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
 consume(nonce:unknown,pd:unknown,jd:unknown){return state(this.env).consumeBaselineApproval(nonce,pd,jd);}
 consumePhysical(nonce:unknown,pd:unknown,jd:unknown){return state(this.env).consumePhysicalApproval(nonce,pd,jd);}
 retainPhysical(nonce:unknown,result:unknown){return state(this.env).retainPhysicalResult(nonce,result);}
 readPhysicalPrepared(pd:unknown){return state(this.env).readPhysicalPrepared(pd);}
 completePhysical(pd:unknown,result:unknown){return state(this.env).completePhysical(pd,result);}
}


// Bound only to reviewed native machine ingress. Exact enrolled proof consumes
// a fresh sequence; only the approved device can retrieve the signed public pair.
export class BaselinePolicyDelivery extends WorkerEntrypoint<Env>{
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
export class LogicalMappingAuthorization extends WorkerEntrypoint<Env>{consume(nonce:unknown,pd:unknown,jd:unknown){return state(this.env).consumeMappingApproval(nonce,pd,jd);}}

// Separate issuance and verification capabilities. Gate gets challenge only;
// private Join and source-trust signers consume exact one-use approval.
export class JoinInvitationApproval extends WorkerEntrypoint<Env>{begin(i:unknown,label:unknown,p:unknown){return state(this.env).beginJoin(i,label,p);}}
export class JoinInvitationAuthorization extends WorkerEntrypoint<Env>{consume(i:unknown,p:unknown){return state(this.env).consumeJoin(i,p);}consumeSigner(i:unknown,p:unknown){return state(this.env).consumeJoinSigner(i,p);}}
