import { DurableObject, WorkerEntrypoint } from "cloudflare:workers";
import { Approvals, ApprovalError, canonicalRoutineUnlockIntent, canonicalUnlockPolicy, unlockPolicyDigest, canonicalManualUnlock, manualUnlockDigest, canonicalRegistrationIntent, canonicalRegistrationProposal, registrationDigest } from "./approvals.ts";
import type {OwnerPolicyStepUpState} from "../sync/owner-policy-stepup-entrypoint.ts";
import {createProofAuthority} from "./proof-authority.ts";
import {rewrapCoreUnlockBundle,verifyCoreUnlockBundle} from "./workspace-recovery-rewrap.ts";
import {coreReleaseReceiptInput} from "./session-proof.ts";
import type {CoreReleaseContext,CoreReleaseReceipt} from "./session-proof.ts";
import {bytes,encode} from "../worker/src/auth.ts";
import {parseRecoveryPublic} from "../worker/src/database-join.ts";
import type { Actor, ApprovalInput, ApprovalOperation, Role } from "./approvals.ts";

export interface KmsEnv {
  APPROVAL_STATE: DurableObjectNamespace<ApprovalState>;
  WORKSPACE_ID?:string;
  ACCESS_OWNER_SUB?:string;
  OWNER_POLICY_STEPUP_STATE?:DurableObjectNamespace<OwnerPolicyStepUpState>;
  KMS_UNLOCK_POLICY_ENABLED?:string;
  KMS_CORE_RELEASE_ENABLED?:string;
  KMS_REGISTRATION_ENABLED?:string;
  WORKSPACE_RECOVERY_PRIVATE?:string;
  WORKSPACE_RECOVERY_PUBLIC?:string;
  WORKSPACE_RECOVERY_FINGERPRINT?:string;
  WORKSPACE_RECOVERY_KEY_EPOCH?:string;
  JOIN_SIGNING_JWK?:string;
  SYNC_NODE_IDENTITY?:{
    authenticateIntent(workspace:string,node:string,token:unknown,sequence:unknown,proof:unknown,intent:string):Promise<{workspace:string;nodeId:string;signer?:unknown}|null>;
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

// Read only the exact proof-v1 envelope used by both request and release.
function parseRoutineCredential(raw: unknown, actorNode: string) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw) || Object.keys(raw).length !== 4 ||
      !["nodeId", "token", "sequence", "proof"].every(key => Object.hasOwn(raw, key))) {
    throw Error("invalid_request");
  }
  const { nodeId, token, sequence, proof } = raw as Record<string, unknown>;
  if (nodeId !== actorNode || typeof token !== "string" || token.length < 1 || token.length > 1024 ||
      !Number.isSafeInteger(sequence) || Number(sequence) < 1 ||
      typeof proof !== "string" || !/^[A-Za-z0-9_-]{86}$/u.test(proof)) {
    throw Error("invalid_request");
  }
  return { token, sequence, proof };
}

async function authenticateRoutine(
  identity: NonNullable<KmsEnv["SYNC_NODE_IDENTITY"]>,
  workspace: string,
  actorNode: string,
  credential: unknown,
  canonicalIntent: unknown,
) {
  const { token, sequence, proof } = parseRoutineCredential(credential, actorNode);
  const verified = await identity.authenticateIntent(
    workspace, actorNode, token, sequence, proof, JSON.stringify(canonicalIntent),
  );
  if (verified?.workspace !== workspace || verified.nodeId !== actorNode ||
      await identity.isProofRegisteredAndNotRevoked(workspace, actorNode) !== true) {
    throw Error("invalid_request");
  }
  return verified;
}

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
  async stageRegistration(raw:unknown,credential:unknown,encryptedBundles:unknown):Promise<ApprovalResponse>{
    const workspace=this.env.WORKSPACE_ID;
    if(this.env.KMS_REGISTRATION_ENABLED!=="true"||!workspace||!workspaceID.test(workspace))return {error:"invalid_request"};
    return this.env.APPROVAL_STATE.getByName(workspace).stageRegistration(raw,credential,encryptedBundles);
  }
  async releaseRoutine(raw:unknown,credential:unknown,sessionPublic:string,sessionSignature:string):Promise<ApprovalResponse>{
    const workspace=this.env.WORKSPACE_ID;if(this.env.KMS_CORE_RELEASE_ENABLED!=="true"||!workspace||!workspaceID.test(workspace))return {error:"invalid_request"};
    return this.env.APPROVAL_STATE.get(this.env.APPROVAL_STATE.idFromName(workspace)).releaseRoutine(raw,credential,sessionPublic,sessionSignature);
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
  async decideManual(actor:Actor,proposal:unknown,nonce:unknown):Promise<ApprovalResponse>{
    const env=this.env,workspace=env.WORKSPACE_ID;
    if(env.KMS_UNLOCK_POLICY_ENABLED!=="true"||!workspace||this.ctx.id.name!==workspace||actor?.workspace!==workspace||actor.subject!==env.ACCESS_OWNER_SUB||!env.OWNER_POLICY_STEPUP_STATE||typeof nonce!=="string")return {error:"invalid_request"};
    try{
      const exact=canonicalManualUnlock(proposal,workspace);
      const witness=env.OWNER_POLICY_STEPUP_STATE.get(env.OWNER_POLICY_STEPUP_STATE.idFromName(workspace));
      if(await witness.consumeUnlockPolicyApproval(nonce,await manualUnlockDigest(exact,workspace),actor.subject)!==true)return {error:"invalid_request"};
      return {result:await new Approvals(workspace,this.ctx.storage).decideManual(actor,exact)};
    }catch(error){return {error:error instanceof ApprovalError?error.code:"invalid_request"};}
  }
  // Node proof alone can only stage an opaque candidate. Validate the
  // independently configured workspace key and ciphertext before retaining it.
  async stageRegistration(raw:unknown,credential:unknown,encryptedBundles:unknown):Promise<ApprovalResponse>{
    const env=this.env,workspace=env.WORKSPACE_ID,identity=env.SYNC_NODE_IDENTITY;
    if(env.KMS_REGISTRATION_ENABLED!=="true"||env.KMS_UNLOCK_POLICY_ENABLED!=="true"||
      !workspace||this.ctx.id.name!==workspace||!identity)return {error:"invalid_request"};
    try{
      const intent=canonicalRegistrationIntent(raw,workspace),proposal=intent.proposal;
      const verified=await authenticateRoutine(identity,workspace,intent.actor_node,credential,intent);
      if(!verified.signer)return {error:"invalid_request"};
      const pin=await parseRecoveryPublic(env.WORKSPACE_RECOVERY_PUBLIC);
      if(!pin||pin.recoveryFingerprint!==env.WORKSPACE_RECOVERY_FINGERPRINT||
        pin.recoveryFingerprint!==proposal.keyId||String(proposal.keyEpoch)!==env.WORKSPACE_RECOVERY_KEY_EPOCH||
        typeof env.WORKSPACE_RECOVERY_PRIVATE!=="string")return {error:"invalid_request"};
      if(!encryptedBundles||typeof encryptedBundles!=="object"||Array.isArray(encryptedBundles)||
        Object.keys(encryptedBundles).length!==Object.keys(proposal.bundles).length)return {error:"invalid_request"};
      const seed=bytes(env.WORKSPACE_RECOVERY_PRIVATE);
      try{
        if(seed.length!==32||encode(seed)!==env.WORKSPACE_RECOVERY_PRIVATE)return {error:"invalid_request"};
        for(const scope of Object.keys(proposal.bundles) as ("core"|"secure_exchange")[]){
          const ciphertext=(encryptedBundles as Record<string,unknown>)[scope];
          if(typeof ciphertext!=="string"||ciphertext.length!==1600)return {error:"invalid_request"};
          const raw=bytes(ciphertext);
          if(encode(raw)!==ciphertext)return {error:"invalid_request"};
          await verifyCoreUnlockBundle({workspace,node:proposal.node,scope,keyId:proposal.keyId,keyEpoch:proposal.keyEpoch},
            raw,seed,bytes(pin.recoveryPublic));
        }
        if(await identity.isProofRegisteredAndNotRevoked(workspace,proposal.node)!==true)return {error:"invalid_request"};
        const state=new Approvals(workspace,this.ctx.storage);
        return {result:await state.stageRegistration({role:"node",workspace,subject:proposal.node,recipient:proposal.recipient},
          proposal,encryptedBundles,verified.signer)};
      }finally{seed.fill(0);}
    }catch(error){return {error:error instanceof ApprovalError?error.code:"invalid_request"};}
  }
  // Only the existing owner step-up DO can call these private methods.
  async registrationCandidate(actor:Actor,node:string):Promise<ApprovalResponse>{
    const env=this.env,workspace=env.WORKSPACE_ID;
    if(env.KMS_REGISTRATION_ENABLED!=="true"||!workspace||this.ctx.id.name!==workspace||
      actor?.workspace!==workspace||actor.subject!==env.ACCESS_OWNER_SUB||
      await env.SYNC_NODE_IDENTITY?.isProofRegisteredAndNotRevoked(workspace,node)!==true)return {error:"invalid_request"};
    try{return {result:await new Approvals(workspace,this.ctx.storage).registrationCandidate(actor,node)};}
    catch{return {error:"invalid_request"};}
  }
  async approveRegistration(actor:Actor,raw:unknown,nonce:unknown):Promise<ApprovalResponse>{
    const env=this.env,workspace=env.WORKSPACE_ID;
    if(env.KMS_REGISTRATION_ENABLED!=="true"||env.KMS_UNLOCK_POLICY_ENABLED!=="true"||!workspace||
      this.ctx.id.name!==workspace||actor?.workspace!==workspace||actor.subject!==env.ACCESS_OWNER_SUB||
      !env.OWNER_POLICY_STEPUP_STATE||typeof nonce!=="string")return {error:"invalid_request"};
    try{
      const proposal=canonicalRegistrationProposal(raw,workspace);
      if(proposal.keyId!==env.WORKSPACE_RECOVERY_FINGERPRINT||String(proposal.keyEpoch)!==env.WORKSPACE_RECOVERY_KEY_EPOCH||
        await env.SYNC_NODE_IDENTITY?.isProofRegisteredAndNotRevoked(workspace,proposal.node)!==true)return {error:"invalid_request"};
      const witness=env.OWNER_POLICY_STEPUP_STATE.getByName(workspace);
      if(await witness.consumeUnlockPolicyApproval(nonce,await registrationDigest(proposal,workspace),actor.subject)!==true)return {error:"invalid_request"};
      if(await env.SYNC_NODE_IDENTITY?.isProofRegisteredAndNotRevoked(workspace,proposal.node)!==true)return {error:"invalid_request"};
      return {result:await new Approvals(workspace,this.ctx.storage).approveRegistration(actor,proposal)};
    }catch(error){return {error:error instanceof ApprovalError?error.code:"invalid_request"};}
  }
  async requestRoutine(raw:unknown,credential:unknown):Promise<ApprovalResponse>{
    const workspace=this.env.WORKSPACE_ID,identity=this.env.SYNC_NODE_IDENTITY;
    if(this.env.KMS_UNLOCK_POLICY_ENABLED!=="true"||!workspace||this.ctx.id.name!==workspace||!identity)return {error:"invalid_request"};
    try{
      const intent=canonicalRoutineUnlockIntent(raw,workspace);
      const verified = await authenticateRoutine(identity, workspace, intent.actor_node, credential, intent);
      const state=new Approvals(workspace,this.ctx.storage);
      return {result:await state.requestRoutine({role:"node",workspace,subject:intent.actor_node,recipient:intent.recipient},intent,verified.signer)};
    }catch(error){if(error instanceof ApprovalError)return {error:error.code};return {error:"invalid_request"};}
  }
  // Exact approval + independently verified enrolled proof + ephemeral HPKE
  // key. No raw key return. Generic apply still cannot consume any approval.
  async releaseRoutine(raw:unknown,credential:unknown,sessionPublic:unknown,sessionSignature:unknown):Promise<ApprovalResponse>{
    const env=this.env,workspace=env.WORKSPACE_ID,identity=env.SYNC_NODE_IDENTITY;
    if(env.KMS_CORE_RELEASE_ENABLED!=="true"||env.KMS_UNLOCK_POLICY_ENABLED!=="true"||!workspace||this.ctx.id.name!==workspace||!identity)return {error:"invalid_request"};
    try{
      if(!raw||typeof raw!=="object"||Array.isArray(raw)||Object.keys(raw).length!==10)return {error:"invalid_request"};
      const r=raw as Record<string,unknown>,keys=["action","workspace","actor_node","id","scope","bundle","recipient","session","keyId","keyEpoch"];
      if(!keys.every(k=>Object.hasOwn(r,k))||r.action!=="consume_routine_unlock"||r.workspace!==workspace||typeof r.actor_node!=="string"||!workspaceID.test(r.actor_node)||typeof r.id!=="string"||!workspaceID.test(r.id)||(r.scope!=="core"&&r.scope!=="secure_exchange")||
         ![r.bundle,r.recipient,r.session,r.keyId].every(v=>typeof v==="string"&&/^[a-f0-9]{64}$/.test(v))||!Number.isSafeInteger(r.keyEpoch)||Number(r.keyEpoch)<1)return {error:"invalid_request"};
      const i={action:"consume_routine_unlock",workspace,actor_node:r.actor_node,id:r.id,scope:r.scope,bundle:r.bundle as string,recipient:r.recipient as string,session:r.session as string,keyId:r.keyId as string,keyEpoch:Number(r.keyEpoch)};
      if(typeof sessionPublic!=="string"||sessionPublic.length!==1622||typeof sessionSignature!=="string"||sessionSignature.length!==86)return {error:"invalid_request"};
      const sp=bytes(sessionPublic),ss=bytes(sessionSignature);if(sp.length!==1216||ss.length!==64||encode(sp)!==sessionPublic||encode(ss)!==sessionSignature)return {error:"invalid_request"};
      // Check independently provisioned workspace key identity before burning
      // the one-use grant. A configuration error must stay locked.
      const pin=await parseRecoveryPublic(env.WORKSPACE_RECOVERY_PUBLIC);
      if(!pin||pin.recoveryFingerprint!==env.WORKSPACE_RECOVERY_FINGERPRINT||pin.recoveryFingerprint!==i.keyId||String(i.keyEpoch)!==env.WORKSPACE_RECOVERY_KEY_EPOCH||
        typeof env.WORKSPACE_RECOVERY_PRIVATE!=="string"||env.WORKSPACE_RECOVERY_PRIVATE.length!==43||!env.JOIN_SIGNING_JWK)return {error:"invalid_request"};
      const seed=bytes(env.WORKSPACE_RECOVERY_PRIVATE);
      try{
        if(seed.length!==32||encode(seed)!==env.WORKSPACE_RECOVERY_PRIVATE)return {error:"invalid_request"};
        const verified = await authenticateRoutine(identity, workspace, i.actor_node, credential, i);
        if (!verified.signer) return {error: "invalid_request"};
        const actor={role:"node" as const,workspace,subject:i.actor_node,recipient:i.recipient};
        const exchange={id:i.id,scope:i.scope as "core"|"secure_exchange",bundle:i.bundle,recipient:i.recipient,session:i.session};
        const state=new Approvals(workspace,this.ctx.storage);
        let epoch=0,witness="",consumed:Awaited<ReturnType<Approvals["consumeRelease"]>>|undefined;
        const consume=createProofAuthority({
          inspectExchange:async(handle,exact)=>{
            if(handle!==i.actor_node)return null;
            const resolved=await state.inspectRelease(actor,exact);
            const signer=verified.signer as {fingerprint?:unknown;jwk?:{kty?:unknown;crv?:unknown;x?:unknown;y?:unknown}};
            if(resolved.keyId!==i.keyId||resolved.keyEpoch!==i.keyEpoch||signer?.fingerprint!==resolved.fingerprint||signer.jwk?.kty!==resolved.enrolledJWK.kty||signer.jwk.crv!==resolved.enrolledJWK.crv||signer.jwk.x!==resolved.enrolledJWK.x||signer.jwk.y!==resolved.enrolledJWK.y)return null;
            return resolved;
          },
          consumeIfCurrent:async(handle,request)=>{
            if(handle!==i.actor_node||request.workspace!==workspace||request.node!==i.actor_node)return null;
            epoch=request.epoch;witness=request.witness;
            consumed=await state.consumeRelease(actor,request.exchange,epoch,witness);
            return consumed;
          }
        });
        const approved=await consume(i.actor_node,{...exchange,sessionPublicKey:sp,signature:ss});
        if(!consumed||consumed.status!=="consumed"||consumed.keyId!==i.keyId||consumed.keyEpoch!==i.keyEpoch)return {error:"invalid_request"};
        const jwk=JSON.parse(env.JOIN_SIGNING_JWK);
        if(jwk.kty!=="EC"||jwk.crv!=="P-256"||!jwk.d||!jwk.x||!jwk.y)return {error:"invalid_request"};
        const signing=await crypto.subtle.importKey("jwk",jwk,{name:"ECDSA",namedCurve:"P-256"},false,["sign"]);
        const context:CoreReleaseContext={workspace,node:i.actor_node,scope:i.scope as "core"|"secure_exchange",keyId:i.keyId,keyEpoch:i.keyEpoch,id:i.id,bundle:i.bundle,recipient:i.recipient,session:i.session};
        const sealed=await rewrapCoreUnlockBundle(context,bytes(consumed.ciphertext),seed,bytes(pin.recoveryPublic),approved.hpkeRecipient);
        // A revocation/manual switch while crypto was running discards the
        // sealed result. No re-release of a consumed exchange.
        const cipherSHA256=Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",sealed)),n=>n.toString(16).padStart(2,"0")).join("");
        const receipt:CoreReleaseReceipt={...context,cipherSHA256,expiresAt:Date.now()+15000};
        const signature=encode(new Uint8Array(await crypto.subtle.sign({name:"ECDSA",hash:"SHA-256"},signing,coreReleaseReceiptInput(receipt))));
        if(await identity.isProofRegisteredAndNotRevoked(workspace,i.actor_node)!==true||!await state.releaseStillCurrent(actor,exchange,epoch,witness))return {error:"invalid_request"};
        return {result:{status:"released",id:i.id,scope:i.scope,keyId:i.keyId,keyEpoch:i.keyEpoch,ciphertext:encode(sealed),receiptSignature:signature,expiresAt:receipt.expiresAt}};
      }finally{seed.fill(0);}
    }catch(error){return {error:error instanceof ApprovalError?error.code:"invalid_request"};}
  }
  async apply(operation: string, actor: Actor, input: unknown): Promise<ApprovalResponse> {
    const allowed = actor?.role === "owner" ? ownerOperations : nodeOperations;
    if (!allowed.has(operation) || !input || typeof input !== "object" ||
        this.ctx.id.name !== actor?.workspace) return { error: "invalid_request" };
    if(operation==="register"&&Object.hasOwn(input,"encryptedBundles"))return {error:"invalid_request"};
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
