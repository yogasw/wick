import { DurableObject, WorkerEntrypoint } from "cloudflare:workers";
import { Approvals, ApprovalError, canonicalRoutineUnlockIntent, canonicalUnlockPolicy, unlockPolicyDigest } from "./approvals.ts";
import type {OwnerPolicyStepUpState} from "../sync/owner-policy-stepup-entrypoint.ts";
import type { Actor, ApprovalInput, ApprovalOperation, Role } from "./approvals.ts";

export interface KmsEnv {
  APPROVAL_STATE: DurableObjectNamespace<ApprovalState>;
  WORKSPACE_ID?:string;
  ACCESS_OWNER_SUB?:string;
  OWNER_POLICY_STEPUP_STATE?:DurableObjectNamespace<OwnerPolicyStepUpState>;
  KMS_UNLOCK_POLICY_ENABLED?:string;
  SYNC_NODE_IDENTITY?:{
    authenticateIntent(workspace:string,node:string,token:unknown,sequence:unknown,proof:unknown,intent:string):Promise<{workspace:string;nodeId:string}|null>;
    isProofRegisteredAndNotRevoked(workspace:string,node:string):Promise<boolean>;
  };
}

export type ApprovalResponse = { result: unknown } | { error: string };

const ownerOperations = new Set<string>(["register", "revoke", "inspect", "decide"]);
// Consumption stays fail-closed until a private entrypoint can independently
// resolve the enrolled signer and call consumeWithSessionProof. Neither the
// gateway nor a direct Durable Object call may take the unproved path.
const nodeOperations = new Set<string>(["request"]);
const workspaceID = /^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$/u;

type ActorClaim = Omit<Actor, "role">;

// Bind the owner and node entrypoints to different trust boundaries. In
// particular, the node gateway must not be able to invoke OwnerApprovalRPC.
async function forward(env: KmsEnv, operation: string, actor: ActorClaim | undefined, input: unknown,
  role: Role): Promise<ApprovalResponse> {
  const allowed = role === "owner" ? ownerOperations : nodeOperations;
  if (!allowed.has(operation) || typeof actor?.workspace !== "string" ||
      !workspaceID.test(actor.workspace)) return { error: "invalid_request" };
  const stub = env.APPROVAL_STATE.get(env.APPROVAL_STATE.idFromName(actor.workspace));
  return stub.apply(operation, { ...actor, role }, input) as Promise<ApprovalResponse>;
}

export class OwnerApprovalRPC extends WorkerEntrypoint<KmsEnv> {
  async apply(operation: string, actor: ActorClaim, input: unknown): Promise<ApprovalResponse> {
    return forward(this.env, operation, actor, input, "owner");
  }
}

export class NodeApprovalRPC extends WorkerEntrypoint<KmsEnv> {
  // Optional private routine request, independently authenticated inside the
  // DO. No active release/consume or public machine route is added here.
  async requestRoutine(raw:unknown,credential:unknown):Promise<ApprovalResponse>{
    const workspace=this.env.WORKSPACE_ID;
    if(this.env.KMS_UNLOCK_POLICY_ENABLED!=="true"||!workspace||!workspaceID.test(workspace))return {error:"invalid_request"};
    return this.env.APPROVAL_STATE.get(this.env.APPROVAL_STATE.idFromName(workspace)).requestRoutine(raw,credential);
  }
  async apply(operation: string, actor: ActorClaim, input: unknown): Promise<ApprovalResponse> {
    return forward(this.env, operation, actor, input, "node");
  }
}

// Give management only permanent node revocation, not the owner's approval
// and registration powers.
export class ManagementNodeRevoker extends WorkerEntrypoint<KmsEnv> {
  async apply(operation: string, actor: ActorClaim, input: unknown): Promise<ApprovalResponse> {
    const request = input as { node?: unknown; permanent?: unknown } | null | undefined;
    if (operation !== "revoke" || request?.permanent !== true) return { error: "invalid_request" };
    const response = await forward(this.env, "revoke", actor, { node: request.node, permanent: true }, "owner");
    return "result" in response && response.result
      ? { result: { ...(response.result as object), workspace: actor.workspace } }
      : response;
  }
}

export class ApprovalState extends DurableObject<KmsEnv> {
  // Same Security worker's existing OwnerPolicyStepUpState is the only
  // production caller of this method. No service entrypoint forwards it or
  // supplies a role from caller input. Its exact owner passkey is consumed
  // before dispatch; the workspace/generation/policy CAS is verified here.
  async setUnlockPolicy(actor:Actor,proposal:unknown,nonce:unknown):Promise<ApprovalResponse>{
    if(this.env.KMS_UNLOCK_POLICY_ENABLED!=="true"||this.env.WORKSPACE_ID!==this.ctx.id.name||actor?.workspace!==this.ctx.id.name||!this.env.ACCESS_OWNER_SUB||actor.subject!==this.env.ACCESS_OWNER_SUB||!this.env.OWNER_POLICY_STEPUP_STATE||typeof nonce!=="string"||! /^[A-Za-z0-9_-]{43}$/u.test(nonce))return {error:"invalid_request"};
    const state=new Approvals(this.ctx.id.name!,this.ctx.storage);
    try{
      const exact=canonicalUnlockPolicy(proposal,this.ctx.id.name!);
      if(exact.mode==="auto"&&await this.env.SYNC_NODE_IDENTITY?.isProofRegisteredAndNotRevoked(exact.workspace,exact.node)!==true)return {error:"invalid_request"};
      const witness=this.env.OWNER_POLICY_STEPUP_STATE.get(this.env.OWNER_POLICY_STEPUP_STATE.idFromName(exact.workspace));
      if(await witness.consumeUnlockPolicyApproval(nonce,await unlockPolicyDigest(exact,exact.workspace),actor.subject)!==true)return {error:"invalid_request"};
      return {result:await state.setUnlockPolicy(actor,exact)};
    }
    catch(error){if(error instanceof ApprovalError)return {error:error.code};throw error;}
  }
  async requestRoutine(raw:unknown,credential:unknown):Promise<ApprovalResponse>{
    const workspace=this.env.WORKSPACE_ID,identity=this.env.SYNC_NODE_IDENTITY;
    if(this.env.KMS_UNLOCK_POLICY_ENABLED!=="true"||!workspace||this.ctx.id.name!==workspace||!identity)return {error:"invalid_request"};
    try{
      const intent=canonicalRoutineUnlockIntent(raw,workspace);
      if(!credential||typeof credential!=="object"||Array.isArray(credential)||Object.keys(credential).length!==4||
        !["nodeId","token","sequence","proof"].every(k=>Object.hasOwn(credential,k)))return {error:"invalid_request"};
      const {nodeId,token,sequence,proof}=credential as Record<string,unknown>;
      if(nodeId!==intent.actor_node||typeof token!=="string"||token.length<1||token.length>1024||!Number.isSafeInteger(sequence)||Number(sequence)<1||
        typeof proof!=="string"||! /^[A-Za-z0-9_-]{86}$/u.test(proof))return {error:"invalid_request"};
      const verified=await identity.authenticateIntent(workspace,intent.actor_node,token,sequence,proof,JSON.stringify(intent));
      if(verified?.workspace!==workspace||verified?.nodeId!==intent.actor_node||
        await identity.isProofRegisteredAndNotRevoked(workspace,intent.actor_node)!==true)return {error:"invalid_request"};
      const state=new Approvals(workspace,this.ctx.storage);
      return {result:await state.requestRoutine({role:"node",workspace,subject:intent.actor_node,recipient:intent.recipient},intent)};
    }catch(error){if(error instanceof ApprovalError)return {error:error.code};return {error:"invalid_request"};}
  }
  async apply(operation: string, actor: Actor, input: unknown): Promise<ApprovalResponse> {
    const allowed = actor?.role === "owner" ? ownerOperations : nodeOperations;
    if (!allowed.has(operation) || !input || typeof input !== "object" ||
        this.ctx.id.name !== actor?.workspace) return { error: "invalid_request" };
    const state = new Approvals(this.ctx.id.name, this.ctx.storage);
    try {
      return { result: await state[operation as ApprovalOperation](actor, input as ApprovalInput) };
    } catch (error) {
      if (error instanceof ApprovalError) return { error: error.code };
      throw error;
    }
  }
}

// No public approval or key endpoint. Capability discovery explicitly says
// the live encryption bridges aren't available in this foundation.
export default {
  async fetch(request: Request): Promise<Response> {
    const url = new URL(request.url);
    if (request.method !== "GET" || url.pathname !== "/v1/capabilities") {
      return new Response(null, { status: 404 });
    }
    return Response.json({
      version: 1,
      approval_state: true,
      remote_unlock: false,
      hybrid_hpke: false,
    }, { headers: { "Cache-Control": "no-store" } });
  },
} satisfies ExportedHandler<KmsEnv>;
