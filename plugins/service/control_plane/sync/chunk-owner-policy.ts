// Independent owner Access verification at a private policy mutation seam.
// Caller must also enforce the existing Gate owner/passkey step-up; this does
// not replace that step or expose a browser/public route.
import {sameOriginMutation,verifyOwner,fetchAccessKeys} from "../worker/src/auth.ts";
import type {FetchKeys} from "../worker/src/auth.ts";
import type {WorkerEnv} from "../worker/src/types.ts";
type Policy={workspace:string,sender:string,receiver:string,dataset:string,keyId:string,keyEpoch:number};
interface Env extends WorkerEnv {
  CHUNK_OWNER_POLICY_ENABLED?:string;
  CHUNK_POLICY_MANAGER?:{setRule(policy:Policy,enabled:boolean,expectedEpoch:number):Promise<number>;initialApproved?(policy:Policy):Promise<boolean>};
  SYNC_NODE_IDENTITY?:{isProofRegisteredAndNotRevoked(workspace:string,node:string):Promise<boolean>};
}
const id=/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/u;
const exact=(value:unknown,keys:string[])=>value!==null&&typeof value==="object"&&!Array.isArray(value)&&Object.keys(value).length===keys.length&&keys.every(k=>Object.hasOwn(value,k));
export async function mutateChunkOwnerPolicy(proposal:unknown,proof:unknown,env:Env,
  {now=Date.now,fetchKeys=fetchAccessKeys,initialReadback=false}:{now?:()=>number,fetchKeys?:FetchKeys,initialReadback?:boolean}={}):Promise<{epoch:number}|null>{
  try{
    if(env.CHUNK_OWNER_POLICY_ENABLED!=="true"||!env.CHUNK_POLICY_MANAGER||!env.SYNC_NODE_IDENTITY||
      !exact(proposal,["policy","enabled","expectedEpoch"])||!exact(proof,["jwt","origin"]))return null;
    const {policy,enabled,expectedEpoch}=proposal as {policy:Policy,enabled:boolean,expectedEpoch:number};
    const {jwt,origin}=proof as {jwt:string,origin:string};
    if(!exact(policy,["workspace","sender","receiver","dataset","keyId","keyEpoch"])||
      policy.workspace!==env.WORKSPACE_ID||![policy.workspace,policy.sender,policy.receiver,policy.dataset,policy.keyId].every(v=>typeof v==="string"&&id.test(v))||
      !Number.isSafeInteger(policy.keyEpoch)||policy.keyEpoch<1||policy.keyEpoch>0xffffffff||
      typeof enabled!=="boolean"||!Number.isSafeInteger(expectedEpoch)||expectedEpoch<0||expectedEpoch>=Number.MAX_SAFE_INTEGER||
      typeof jwt!=="string"||!jwt||jwt.length>16384||typeof origin!=="string"||origin.length>256)return null;
    const request=new Request("https://chunk-policy.invalid/",{headers:{"cf-access-jwt-assertion":jwt,origin}});
    if(!sameOriginMutation(request,env)||!await verifyOwner(request,env,{now,fetchKeys,maxTokenAgeSeconds:60}))return null;
    const canonical=Object.freeze({workspace:policy.workspace,sender:policy.sender,receiver:policy.receiver,
      dataset:policy.dataset,keyId:policy.keyId,keyEpoch:policy.keyEpoch});
    // A disabled/revoked device may still need a permanent deny fence.
    // Enabling always requires both enrolled identities currently active.
    if(enabled&&(await env.SYNC_NODE_IDENTITY.isProofRegisteredAndNotRevoked(canonical.workspace,canonical.sender)!==true||
      await env.SYNC_NODE_IDENTITY.isProofRegisteredAndNotRevoked(canonical.workspace,canonical.receiver)!==true))return null;
    if(initialReadback)return enabled&&expectedEpoch===0&&await env.CHUNK_POLICY_MANAGER.initialApproved?.(canonical)===true?{epoch:1}:null;
    const epoch=await env.CHUNK_POLICY_MANAGER.setRule(canonical,enabled,expectedEpoch);
    return epoch===expectedEpoch+1?{epoch}:null;
  }catch{return null;}
}
export type ChunkOwnerPolicyEnv=Env;
