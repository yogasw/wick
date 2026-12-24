// Reuse only the established GatePasskeys DO authentication ceremony and
// its original credential/counter. Never read/export or register/reset it.
import {bytes,encode,verifyOwner,sameOriginMutation,fetchAccessKeys} from "../worker/src/auth.ts";
import type {FetchKeys} from "../worker/src/auth.ts";
import type {WorkerEnv} from "../worker/src/types.ts";
export interface LegacyGateOwnerEnv extends WorkerEnv{
  LEGACY_GATE_PASSKEY_POLICY_ENABLED?:string;
  LEGACY_GATE_OWNER_EMAIL?:string;
}
interface LegacyEnv extends LegacyGateOwnerEnv { PASSKEY_STORE?:DurableObjectNamespace }
type Proof={jwt:string,origin:string};
const enc=new TextEncoder(),dec=new TextDecoder("utf-8",{fatal:true});
const exact=(v:unknown,keys:string[])=>v!==null&&typeof v==="object"&&!Array.isArray(v)&&Object.keys(v).length===keys.length&&keys.every(k=>Object.hasOwn(v,k));
const deny=()=>Error("legacy_gate_passkey_policy_denied");
const sha=async(raw:string)=>Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",enc.encode(raw))),b=>b.toString(16).padStart(2,"0")).join("");
function canonical(v:unknown,min:number,max:number){
  if(typeof v!=="string"||v.length>Math.ceil(max*4/3))throw deny();
  const data=bytes(v);if(data.length<min||data.length>max||encode(data)!==v)throw deny();return v;
}
export async function verifyLegacyGateOwner(env:LegacyGateOwnerEnv,rawProof:unknown,{now=Date.now,fetchKeys=fetchAccessKeys,readOnly=false}:{now?:()=>number,fetchKeys?:FetchKeys,readOnly?:boolean}={}){
  if(!exact(rawProof,["jwt","origin"])||!env.LEGACY_GATE_OWNER_EMAIL||env.LEGACY_GATE_OWNER_EMAIL.length>254||
    !/^[^\s@]+@[^\s@]+\.[^\s@]+$/u.test(env.LEGACY_GATE_OWNER_EMAIL)||env.LEGACY_GATE_OWNER_EMAIL!==env.LEGACY_GATE_OWNER_EMAIL.toLowerCase()||!env.WORKSPACE_ID)throw deny();
  const {jwt,origin}=rawProof as Proof;
  const site=new URL(env.DASHBOARD_ORIGIN??"");
  if(site.origin!==env.DASHBOARD_ORIGIN||site.protocol!=="https:"||site.port||site.origin!==origin||typeof jwt!=="string"||jwt.length>16384)throw deny();
  const request=new Request(site.origin,{headers:{"cf-access-jwt-assertion":jwt,origin}});
  const actor=await verifyOwner(request,env,{now,fetchKeys,...(readOnly?{}:{maxTokenAgeSeconds:60})});
  if(!actor||actor!==env.ACCESS_OWNER_SUB||!sameOriginMutation(request,env))throw deny();
  // Read email only AFTER full RSA signature/issuer/audience/subject checks.
  // Pin the exact lowercase owner email used by legacy idFromName(email).
  const claims=JSON.parse(dec.decode(bytes(jwt.split(".")[1])));
  if(typeof claims.email!=="string"||claims.email.toLowerCase()!==env.LEGACY_GATE_OWNER_EMAIL)throw deny();
  return {actor,email:env.LEGACY_GATE_OWNER_EMAIL,rpId:site.hostname,proof:{jwt,origin},jwtDigest:await sha(jwt)};
}
export function legacyClientOptions(raw:unknown,rpId:string){
  const r=raw as Record<string,unknown>;
  if(!r||typeof r!=="object"||Array.isArray(r)||r.rpId!==rpId||r.userVerification!=="required"||
    !Array.isArray(r.allowCredentials)||r.allowCredentials.length!==1)throw deny();
  const cred=r.allowCredentials[0] as Record<string,unknown>;
  if(!cred||cred.type!=="public-key")throw deny();
  return {challenge:canonical(r.challenge,32,32),rpId,allowCredentials:[{type:"public-key",id:canonical(cred.id,1,1024)}],userVerification:"required",timeout:45000};
}
export function legacyAssertion(raw:unknown){
  if(!exact(raw,["credentialId","userHandle","clientDataJSON","authenticatorData","signature"]))throw deny();
  const a=raw as Record<string,unknown>;
  const id=canonical(a.credentialId,1,1024);
  const response={clientDataJSON:canonical(a.clientDataJSON,1,2048),authenticatorData:canonical(a.authenticatorData,37,1024),signature:canonical(a.signature,8,72),
    ...(a.userHandle===null?{}:{userHandle:canonical(a.userHandle,1,64)})};
  // Match the original SimpleWebAuthn AuthenticationResponseJSON interface.
  // The old DO's verifier, not a browser claim, decides whether it verifies.
  return {id,rawId:id,type:"public-key",response,clientExtensionResults:{}};
}
export function createLegacyGatePasskeyPolicy(env:LegacyEnv,{now=Date.now,fetchKeys=fetchAccessKeys}:{now?:()=>number,fetchKeys?:FetchKeys}={}){
  async function call(path:"auth-options"|"auth-verify",intent:unknown,nonce:unknown,proof:unknown,data:unknown,purpose:"policy"|"join"|"mapping"|"kms"="policy"){
    if(env.LEGACY_GATE_PASSKEY_POLICY_ENABLED!=="true"||!env.PASSKEY_STORE)throw deny();
    canonical(intent,32,32);canonical(nonce,32,32);
    const a=await verifyLegacyGateOwner(env,proof,{now,fetchKeys,readOnly:purpose!=="policy"});
    // Exact JWT digest is part of this session. Access token replacement,
    // other proposal, other owner, nonce or origin cannot consume it.
    const session=await sha(JSON.stringify([purpose==="join"?"wick:legacy-gate-join-auth:v1":purpose==="mapping"?"wick:legacy-gate-mapping-auth:v1":purpose==="kms"?"wick:legacy-gate-kms-auth:v1":"wick:legacy-gate-policy-auth:v1",env.WORKSPACE_ID,a.actor,a.email,a.proof.origin,intent,nonce,a.jwtDigest]));
    const stub=env.PASSKEY_STORE.get(env.PASSKEY_STORE.idFromName(a.email));
    const response=await stub.fetch(new Request("https://internal.invalid/"+path,{method:"POST",headers:{"content-type":"application/json"},body:JSON.stringify({email:a.email,session,data})}));
    if(!response.ok){
      if(purpose==="join"&&path==="auth-options"&&response.status===409)throw Error("join_passkey_not_enrolled");
      if(purpose==="join"&&path==="auth-options"&&response.status===429)throw Error("join_passkey_busy");
      throw deny();
    }const value=await response.json();
    return {value,rpId:a.rpId};
  }
  async function begin(intent:unknown,nonce:unknown,proof:unknown){
    try{const {value,rpId}=await call("auth-options",intent,nonce,proof,{});if(!exact(value,["options"]))throw deny();return legacyClientOptions((value as {options:unknown}).options,rpId);}catch{return null;}
  }
  async function finish(intent:unknown,nonce:unknown,proof:unknown,assertion:unknown){
    try{const {value}=await call("auth-verify",intent,nonce,proof,legacyAssertion(assertion));return exact(value,["verified"])&&(value as {verified:unknown}).verified===true;}catch{return false;}
  }
  async function beginJoin(intent:unknown,nonce:unknown,proof:unknown){
    try{const {value,rpId}=await call("auth-options",intent,nonce,proof,{},"join");if(!exact(value,["options"]))throw deny();return legacyClientOptions((value as {options:unknown}).options,rpId);}
    catch(e){const code=e instanceof Error?e.message:"";return {error:code==="join_passkey_not_enrolled"||code==="join_passkey_busy"?code:"join_passkey_legacy_unavailable"};}
  }
  async function finishJoin(intent:unknown,nonce:unknown,proof:unknown,assertion:unknown){
    try{const {value}=await call("auth-verify",intent,nonce,proof,legacyAssertion(assertion),"join");return exact(value,["verified"])&&(value as {verified:unknown}).verified===true;}catch{return false;}
  }
  async function beginMapping(intent:unknown,nonce:unknown,proof:unknown){
    try{const {value,rpId}=await call("auth-options",intent,nonce,proof,{},"mapping");if(!exact(value,["options"]))throw deny();return legacyClientOptions((value as {options:unknown}).options,rpId);}catch{return null;}
  }
  async function finishMapping(intent:unknown,nonce:unknown,proof:unknown,assertion:unknown){
    try{const {value}=await call("auth-verify",intent,nonce,proof,legacyAssertion(assertion),"mapping");return exact(value,["verified"])&&(value as {verified:unknown}).verified===true;}catch{return false;}
  }
  async function beginKMS(intent:unknown,nonce:unknown,proof:unknown){
    try{const {value,rpId}=await call("auth-options",intent,nonce,proof,{},"kms");if(!exact(value,["options"]))throw deny();return legacyClientOptions((value as {options:unknown}).options,rpId);}catch{return null;}
  }
  async function finishKMS(intent:unknown,nonce:unknown,proof:unknown,assertion:unknown){
    try{const {value}=await call("auth-verify",intent,nonce,proof,legacyAssertion(assertion),"kms");return exact(value,["verified"])&&(value as {verified:unknown}).verified===true;}catch{return false;}
  }
  return {begin,finish,beginJoin,finishJoin,beginMapping,finishMapping,beginKMS,finishKMS};
}
