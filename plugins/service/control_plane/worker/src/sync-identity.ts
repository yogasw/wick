import {rebaselinePairAllowed} from "../../sync/rebaseline-same-node.ts";
import { WorkerEntrypoint } from "cloudflare:workers";
import { cachedIdentity, cachedLive, rememberLive } from "./live-cache.ts";
import { chunkIdentityEnabled, MAX_SYNC_INTENT_BYTES, SYNC_PROOF_PATH } from "./device-proof.ts";
import type {DatabaseJoinDecision,JoinRecipient} from "./database-join.ts"
import type { WorkerEnv } from "./types.ts";

export interface SyncIdentity { workspace: string; nodeId: string; signer?:{fingerprint:string;jwk:{kty:"EC";crv:"P-256";x:string;y:string}} }

export class RegistrySyncIdentity extends WorkerEntrypoint<WorkerEnv> {
  async #registry(workspace: unknown, nodeId: unknown, token: unknown, sequence: unknown, live: boolean,
    proof: unknown = null, intent: unknown = null, signed = false): Promise<SyncIdentity | null> {
    if (this.env.ENROLLED_SYNC_STAGING !== "true" || workspace !== this.env.WORKSPACE_ID ||
        typeof nodeId !== "string" || !this.env.REGISTRY) return null;
    if (!live && (typeof token !== "string" || !Number.isSafeInteger(sequence) || (sequence as number) <= 0)) return null;
    if (signed && !live && (typeof proof !== "string" || proof.length !== 86 ||
        typeof intent !== "string" || intent.length > MAX_SYNC_INTENT_BYTES ||
        new TextEncoder().encode(intent).byteLength > MAX_SYNC_INTENT_BYTES)) return null;
    const headers: Record<string, string> = {"x-wick-workspace":workspace as string,"x-wick-node":nodeId};
    if (!live) {
      headers.authorization = "Bearer " + token;
      headers["x-wick-sequence"] = String(sequence);
    }
    if (signed && !live) {
      headers["content-type"] = "application/json";
      headers["x-wick-device-proof"] = proof as string;
    }
    const path = (signed ? SYNC_PROOF_PATH : "/__wick-private/enrolled-sync") + (live ? "/live" : "");
    const stub = this.env.REGISTRY.get(this.env.REGISTRY.idFromName(workspace as string));
    const response = await stub.fetch(new Request("https://internal.invalid" + path,{method:"POST",headers,body:signed && !live ? intent as string : undefined}));
    return response.ok ? response.json<SyncIdentity>() : null;
  }
  async authenticate(workspace: unknown,nodeId: unknown,token: unknown,sequence: unknown): Promise<SyncIdentity | null> {
    return this.#registry(workspace,nodeId,token,sequence,false);
  }
  async authenticateIntent(workspace: unknown,nodeId: unknown,token: unknown,sequence: unknown,proof: unknown,intent: unknown): Promise<SyncIdentity | null> {
    return this.#registry(workspace,nodeId,token,sequence,false,proof,intent,true);
  }
  // Metadata-only liveness; must never act as authentication.
  async isProofRegisteredAndNotRevoked(workspace: unknown,nodeId: unknown): Promise<boolean> {
    return !!await this.#registry(workspace,nodeId,null,null,true,null,null,true);
  }
  // Metadata-only liveness; not authentication or an authorization decision.
  async isRegisteredAndNotRevoked(workspace: unknown,nodeId: unknown): Promise<boolean> {
    return !!await this.#registry(workspace,nodeId,null,null,true);
  }
}

// Production scoped identity: no legacy bearer-only authenticate method.
// Bind this named RPC only to a reviewed chunk authority, never public HTTP.
export class RegistryChunkIdentity extends WorkerEntrypoint<WorkerEnv> {
  async #registry(workspace: unknown, nodeId: unknown, credential: {token:unknown;sequence:unknown;proof:unknown;intent:unknown} | null): Promise<SyncIdentity | null> {
    if (!chunkIdentityEnabled(this.env) || typeof workspace !== "string" || !workspace || workspace !== this.env.WORKSPACE_ID ||
        typeof nodeId !== "string" || !this.env.REGISTRY) return null;
    const headers: Record<string,string> = {"x-wick-workspace":workspace as string,"x-wick-node":nodeId};
    let body: string | undefined;
    if (credential) {
      const {token,sequence,proof,intent}=credential;
      if (typeof token !== "string" || !Number.isSafeInteger(sequence) || (sequence as number)<=0 ||
          typeof proof !== "string" || proof.length!==86 || typeof intent !== "string" ||
          intent.length>MAX_SYNC_INTENT_BYTES || new TextEncoder().encode(intent).byteLength>MAX_SYNC_INTENT_BYTES) return null;
      headers.authorization="Bearer "+token;
      headers["x-wick-sequence"]=String(sequence);
      headers["x-wick-device-proof"]=proof;
      headers["content-type"]="application/json";
      body=intent;
    }
    const path=SYNC_PROOF_PATH+(credential?"":"/live");
    const stub=this.env.REGISTRY.get(this.env.REGISTRY.idFromName(workspace as string));
    const response=await stub.fetch(new Request("https://internal.invalid"+path,{method:"POST",headers,body}));
    return response.ok ? response.json<SyncIdentity>() : null;
  }
  authenticateIntent(workspace:unknown,nodeId:unknown,token:unknown,sequence:unknown,proof:unknown,intent:unknown):Promise<SyncIdentity|null> {
    return this.#registry(workspace,nodeId,{token,sequence,proof,intent});
  }
  async isProofRegisteredAndNotRevoked(workspace:unknown,nodeId:unknown):Promise<boolean> {
    const key=typeof workspace==="string"&&typeof nodeId==="string"?workspace+"\0"+nodeId:"";
    if(key&&workspace===this.env.WORKSPACE_ID&&chunkIdentityEnabled(this.env)&&cachedLive(key))return true;
    const live=!!await this.#registry(workspace,nodeId,null);
    if(live&&key)rememberLive(key);
    return live;
  }
}

// Private verifier for only the exact pending join claim; no list or mutate.
export class RegistryJoinIdentity extends WorkerEntrypoint<WorkerEnv> {
  private async assignment(operation:"record-assignment"|"clear-assignment",workspace:string,sourceNode:string,
    validatorNode:string,graphId:string,assignment:unknown){
    const e=this.env;
    if(!e.REGISTRY||e.GATE_REBASELINE_OWNER_SETUP_ENABLED!=="true"||!chunkIdentityEnabled(e)||
      workspace!==e.WORKSPACE_ID||sourceNode!==e.REBASELINE_SOURCE_NODE_ID||
      validatorNode!==e.REBASELINE_VALIDATOR_NODE_ID||!rebaselinePairAllowed(e,sourceNode,validatorNode)||graphId!==e.SYNC_AUTHORITY_GRAPH_ID)return false;
    const stub=e.REGISTRY.get(e.REGISTRY.idFromName(workspace)),r=
      await stub.fetch(new Request("https://internal.invalid/__wick-private/rebaseline/"+operation,{method:"POST",
        headers:{"content-type":"application/json"},body:JSON.stringify({workspace,sourceNode,validatorNode,graphId,assignment})}));
    const body=await r.json<{recorded?:boolean,error?:string}>().catch(()=>({} as {recorded?:boolean,error?:string}));
    if(!r.ok||body.recorded!==true)console.warn(JSON.stringify({event:"rebaseline_assignment_refused",operation,
      status:r.status,code:typeof body.error==="string"?body.error.replace(/[^a-z_]/gu,"").slice(0,64):null}));
    return r.ok&&body.recorded===true;
  }
  recordRebaselineAssignment(workspace:string,sourceNode:string,validatorNode:string,graphId:string,assignment:
    unknown){return this.assignment("record-assignment",workspace,sourceNode,validatorNode,graphId,assignment);}
  clearRebaselineAssignment(workspace:string,sourceNode:string,validatorNode:string,graphId:string,assignment:
    unknown){return this.assignment("clear-assignment",workspace,sourceNode,validatorNode,graphId,assignment);}
  async rebaselineValidatorIdentity(workspace:string,sourceNode:string,validatorNode:string,graphId:string){
    const e=this.env;
    if(!e.REGISTRY||e.GATE_REBASELINE_OWNER_SETUP_ENABLED!=='true'||!chunkIdentityEnabled(e)||
      workspace!==e.WORKSPACE_ID||sourceNode!==e.REBASELINE_SOURCE_NODE_ID||
      validatorNode!==e.REBASELINE_VALIDATOR_NODE_ID||graphId!==e.SYNC_AUTHORITY_GRAPH_ID||!rebaselinePairAllowed(e,sourceNode,validatorNode))return null;
    const registry=e.REGISTRY;
    return cachedIdentity([workspace,sourceNode,validatorNode,graphId].join("\0"),async()=>{
      const stub=registry.get(registry.idFromName(workspace));
      const response=await stub.fetch(new Request('https://internal.invalid/__wick-private/rebaseline/validator-identity',
        {method:'POST',headers:{'content-type':'application/json'},body:JSON.stringify({workspace,sourceNode,validatorNode,graphId})}));
      return response.ok?response.json():null;
    });
  }
  async verifyRecipient(decision:DatabaseJoinDecision,recipient:JoinRecipient):Promise<boolean>{
    if(!this.env.REGISTRY||!chunkIdentityEnabled(this.env)||decision?.workspace!==this.env.WORKSPACE_ID||decision.graphId!==this.env.SYNC_AUTHORITY_GRAPH_ID)return false;
    const stub=this.env.REGISTRY.get(this.env.REGISTRY.idFromName(decision.workspace));const response=await stub.fetch(new Request('https://internal.invalid/__wick-private/database-join/verify-recipient',{method:'POST',headers:{'content-type':'application/json'},body:JSON.stringify({decision,recipient})}));
    return response.ok&&(await response.json<{verified?:boolean}>()).verified===true;
  }
}
export { Registry, default } from "./index.ts";
