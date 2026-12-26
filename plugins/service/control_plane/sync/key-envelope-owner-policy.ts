// Independent owner proof seam. The existing Gate passkey/owner step-up must
// precede this private RPC; no public mutation route or raw policy capability.
import {verifyOwner,sameOriginMutation,fetchAccessKeys} from "../worker/src/auth.ts";
import type {FetchKeys} from "../worker/src/auth.ts";
import type {WorkerEnv} from "../worker/src/types.ts";
import {parseEnvelopeScope} from "./key-envelope-registry.ts";
import {parseRecoveryPublic} from "../worker/src/database-join.ts";
import type {EnvelopeScope} from "./key-envelope-registry.ts";
export interface KeyEnvelopeOwnerEnv extends WorkerEnv{
  KEY_ENVELOPE_OWNER_POLICY_ENABLED?:string;
  WORKSPACE_RECOVERY_DEPOSIT_ENABLED?:string;
  WORKSPACE_RECOVERY_PUBLIC?:string;
  WORKSPACE_RECOVERY_FINGERPRINT?:string;
  KEY_ENVELOPE_POLICY_MANAGER?:{setPolicy(scope:EnvelopeScope,enabled:boolean,expectedRevision:number):Promise<{revision:number}>;initialApproved?(scope:EnvelopeScope):Promise<boolean>};
  SYNC_NODE_IDENTITY?:{isProofRegisteredAndNotRevoked(workspace:string,node:string):Promise<boolean>};
}
const exact=(value:unknown,keys:string[])=>value!==null&&typeof value==="object"&&!Array.isArray(value)&&Object.keys(value).length===keys.length&&keys.every(k=>Object.hasOwn(value,k));
export async function mutateKeyEnvelopePolicy(proposal:unknown,proof:unknown,env:KeyEnvelopeOwnerEnv,
  {now=Date.now,fetchKeys=fetchAccessKeys,initialReadback=false}:{now?:()=>number,fetchKeys?:FetchKeys,initialReadback?:boolean}={}){
  try{
    if(env.KEY_ENVELOPE_OWNER_POLICY_ENABLED!=="true"||!env.KEY_ENVELOPE_POLICY_MANAGER||!env.SYNC_NODE_IDENTITY||
      !exact(proposal,["scope","enabled","expectedRevision"])||!exact(proof,["jwt","origin"]))return null;
    const {scope:raw,enabled,expectedRevision}=proposal as {scope:unknown,enabled:boolean,expectedRevision:number};
    const scope=parseEnvelopeScope(raw),{jwt,origin}=proof as {jwt:string,origin:string};
    if(scope.workspace!==env.WORKSPACE_ID||typeof enabled!=="boolean"||!Number.isSafeInteger(expectedRevision)||
      expectedRevision<0||expectedRevision>=Number.MAX_SAFE_INTEGER||typeof jwt!=="string"||!jwt||jwt.length>16384||
      typeof origin!=="string"||origin.length>256)return null;
    const req=new Request("https://key-envelope-policy.invalid/",{headers:{"cf-access-jwt-assertion":jwt,origin}});
    if(!sameOriginMutation(req,env)||!await verifyOwner(req,env,{now,fetchKeys,maxTokenAgeSeconds:60}))return null;
    if(enabled){
      if(await env.SYNC_NODE_IDENTITY.isProofRegisteredAndNotRevoked(scope.workspace,scope.sender)!==true)return null;
      if(scope.purpose==="workspace-recovery"){
        const pin=await parseRecoveryPublic(env.WORKSPACE_RECOVERY_PUBLIC);
        if(env.WORKSPACE_RECOVERY_DEPOSIT_ENABLED!=="true"||!pin||pin.recoveryFingerprint!==env.WORKSPACE_RECOVERY_FINGERPRINT||scope.recoveryFingerprint!==pin.recoveryFingerprint)return null;
      }else if(await env.SYNC_NODE_IDENTITY.isProofRegisteredAndNotRevoked(scope.workspace,scope.receiver)!==true)return null;
    }
    if(initialReadback)return enabled&&expectedRevision===0&&await env.KEY_ENVELOPE_POLICY_MANAGER.initialApproved?.(scope)===true?{revision:1}:null;
    const result=await env.KEY_ENVELOPE_POLICY_MANAGER.setPolicy(scope,enabled,expectedRevision);
    return result?.revision===expectedRevision+1?{revision:result.revision}:null;
  }catch{return null;}
}
