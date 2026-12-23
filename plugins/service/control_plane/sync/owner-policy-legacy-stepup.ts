import {token,digest,fetchAccessKeys} from "../worker/src/auth.ts";
import type {FetchKeys} from "../worker/src/auth.ts";
import type {Store} from "../worker/src/types.ts";
import {canonicalOwnerPolicyProposal} from "./owner-policy-stepup.ts";
import type {StepUpEnv} from "./owner-policy-stepup.ts";
import {verifyLegacyGateOwner,legacyClientOptions,legacyAssertion} from "./legacy-gate-passkey-policy.ts";
import type {LegacyGateOwnerEnv} from "./legacy-gate-passkey-policy.ts";
interface Env extends StepUpEnv,LegacyGateOwnerEnv{
  OWNER_POLICY_PASSKEY_MODE?:string;
  LEGACY_GATE_PASSKEY_POLICY?:{begin(intent:string,nonce:string,proof:unknown):Promise<unknown>;finish(intent:string,nonce:string,proof:unknown,assertion:unknown):Promise<boolean>};
}
type Pending={nonce:string,intent:string,jwtDigest:string,expiresAt:number,credentialId?:string};
const key="owner-policy:legacy-challenge",deny=()=>Error("owner_policy_stepup_denied");
export function createLegacyOwnerPolicyStepUp(store:Store,env:Env,{now=Date.now,fetchKeys=fetchAccessKeys}:{now?:()=>number,fetchKeys?:FetchKeys}={}){
  async function auth(kind:unknown,proposal:unknown,proof:unknown){
    if(env.OWNER_POLICY_STEPUP_ENABLED!=="true"||env.OWNER_POLICY_PASSKEY_MODE!=="legacy-gate"||
       env.OWNER_PASSKEY_PIN!==undefined||!env.LEGACY_GATE_PASSKEY_POLICY||!env.WORKSPACE_ID)throw deny();
    const a=await verifyLegacyGateOwner(env,proof,{now,fetchKeys});
    const canonical=canonicalOwnerPolicyProposal(kind,proposal,env.WORKSPACE_ID);
    if((kind==="chunk"&&!env.CHUNK_OWNER_POLICY)||(kind==="envelope"&&!env.KEY_ENVELOPE_OWNER_POLICY))throw deny();
    const intent=await digest(JSON.stringify(["wick:legacy-owner-policy-stepup:v1",env.WORKSPACE_ID,a.actor,a.email,a.proof.origin,kind,canonical]));
    return {...a,canonical,intent,kind};
  }
  async function begin(kind:unknown,proposal:unknown,proof:unknown){
    try{
      const a=await auth(kind,proposal,proof);
      const r:Pending={nonce:token(),intent:a.intent,jwtDigest:a.jwtDigest,expiresAt:now()+45000};
      store.atomic(tx=>tx.put(key,r));
      const raw=await env.LEGACY_GATE_PASSKEY_POLICY!.begin(r.intent,r.nonce,a.proof);
      const options=legacyClientOptions(raw,a.rpId);
      store.atomic(tx=>{
        const current=tx.get<Pending>(key);
        if(!current||current.nonce!==r.nonce||current.expiresAt<=now())throw deny();
        tx.put(key,{...r,credentialId:options.allowCredentials[0].id});
      });
      return options;
    }catch{return null;}
  }
  async function finish(kind:unknown,proposal:unknown,proof:unknown,assertion:unknown){
    try{
      const a=await auth(kind,proposal,proof),converted=legacyAssertion(assertion);
      const r=store.get<Pending>(key);
      if(!r||r.intent!==a.intent||r.jwtDigest!==a.jwtDigest||r.expiresAt<=now()||r.credentialId!==converted.id)throw deny();
      // The original legacy DO owns all credential and authenticator counter
      // verification and atomically consumes its original pending ceremony.
      if(await env.LEGACY_GATE_PASSKEY_POLICY!.finish(r.intent,r.nonce,a.proof,assertion)!==true)throw deny();
      const checked=await auth(kind,proposal,proof);
      if(checked.intent!==r.intent||checked.jwtDigest!==r.jwtDigest)throw deny();
      store.atomic(tx=>{
        const current=tx.get<Pending>(key);
        if(!current||current.nonce!==r.nonce||current.intent!==r.intent||current.expiresAt<=now())throw deny();
        tx.remove(key);
      });
      const result=await (kind==="chunk"?env.CHUNK_OWNER_POLICY!.mutate(a.canonical,a.proof):env.KEY_ENVELOPE_OWNER_POLICY!.mutate(a.canonical,a.proof));
      const field=kind==="chunk"?"epoch":"revision";
      const expected=kind==="chunk"?(a.canonical as {expectedEpoch:number}).expectedEpoch:(a.canonical as {expectedRevision:number}).expectedRevision;
      if(!result||typeof result!=="object"||Object.keys(result).length!==1||(result as Record<string,unknown>)[field]!==expected+1)return null;
      return {[field]:expected+1};
    }catch{return null;}
  }
  return {begin,finish};
}
export type LegacyOwnerStepUpEnv=Env;
