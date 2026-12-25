// Owner-only WebAuthn step-up for exact private policy proposals. No
// credential enrollment, public grant endpoint, or blind Access AMR trust.
import {bytes,encode,token,digest,verifyOwner,sameOriginMutation,fetchAccessKeys} from "../worker/src/auth.ts";
import type {FetchKeys} from "../worker/src/auth.ts";
import type {WorkerEnv,Store} from "../worker/src/types.ts";
import {parseEnvelopeScope} from "./key-envelope-registry.ts";
import {isWorkspaceRecoveryDeposit,createWorkspaceRecoveryDepositWitness,retainWorkspaceRecoveryDepositWitness} from "./workspace-recovery-deposit.ts";
import {canonicalUnlockPolicy,unlockPolicyDigest,canonicalManualUnlock,manualUnlockDigest,canonicalRegistrationProposal,registrationDigest,kmsPolicyKind} from "../kms/approvals.ts";
const enc=new TextEncoder(),dec=new TextDecoder("utf-8",{fatal:true});
const id=/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/u;
const exact=(v:unknown,keys:string[])=>v!==null&&typeof v==="object"&&!Array.isArray(v)&&Object.keys(v).length===keys.length&&keys.every(k=>Object.hasOwn(v,k));
import type {KMSKind} from "../kms/approvals.ts";
type Kind="chunk"|"envelope"|KMSKind;
type Proof={jwt:string,origin:string};
type Pin={credentialId:string,userHandle:string,publicJwk:{kty:"EC",crv:"P-256",x:string,y:string},signCount:number};
type Challenge={challenge:string,intent:string,pin:string,expiresAt:number};
const denial=()=>Error("owner_policy_stepup_denied");
const canonicalBytes=(v:unknown,min:number,max:number):Uint8Array<ArrayBuffer>=>{
  if(typeof v!=="string"||v.length>Math.ceil(max*4/3))throw denial();
  const b=bytes(v);if(b.length<min||b.length>max||encode(b)!==v)throw denial();return b;
};
export function canonicalOwnerPolicyProposal(kind:unknown,raw:unknown,workspace:string){
  if(kind==="chunk"){
    if(!exact(raw,["policy","enabled","expectedEpoch"]))throw denial();
    const {policy,enabled,expectedEpoch}=raw as {policy:Record<string,unknown>,enabled:boolean,expectedEpoch:number};
    if(!exact(policy,["workspace","sender","receiver","dataset","keyId","keyEpoch"])||
      policy.workspace!==workspace||![policy.workspace,policy.sender,policy.receiver,policy.dataset,policy.keyId].every(v=>typeof v==="string"&&id.test(v))||
      !Number.isSafeInteger(policy.keyEpoch)||Number(policy.keyEpoch)<1||Number(policy.keyEpoch)>0xffffffff||
      typeof enabled!=="boolean"||!Number.isSafeInteger(expectedEpoch)||expectedEpoch<0||expectedEpoch>=Number.MAX_SAFE_INTEGER)throw denial();
    const {workspace:ws,sender,receiver,dataset,keyId,keyEpoch}=policy;
    return {policy:{workspace:ws,sender,receiver,dataset,keyId,keyEpoch},enabled,expectedEpoch};
  }
  if(kind==="envelope"){
    if(!exact(raw,["scope","enabled","expectedRevision"]))throw denial();
    const {scope:input,enabled,expectedRevision}=raw as {scope:unknown,enabled:boolean,expectedRevision:number};
    const scope=parseEnvelopeScope(input);
    if(scope.workspace!==workspace||typeof enabled!=="boolean"||!Number.isSafeInteger(expectedRevision)||expectedRevision<0||expectedRevision>=Number.MAX_SAFE_INTEGER)throw denial();
    return {scope,enabled,expectedRevision};
  }
  if(kind==="kms-unlock")return canonicalUnlockPolicy(raw,workspace);
  if(kind==="kms-manual")return canonicalManualUnlock(raw,workspace);
  if(kind==="kms-register")return canonicalRegistrationProposal(raw,workspace);
  throw denial();
}
export interface StepUpEnv extends WorkerEnv{
  OWNER_POLICY_STEPUP_ENABLED?:string;
  OWNER_POLICY_PASSKEY_MODE?:string;
  KMS_UNLOCK_POLICY_ENABLED?:string;
  KMS_REGISTRATION_ENABLED?:string;
  WORKSPACE_RECOVERY_DEPOSIT_ENABLED?:string;
  // In-process only: the private DO constructs this exact witness adapter.
  WORKSPACE_RECOVERY_DEPOSIT_APPROVAL?:{mutate(proposal:unknown,owner:string,nonce:string):Promise<unknown>};
  KMS_REGISTRATION?:{mutate(proposal:unknown,owner:string,nonce:string):Promise<unknown>};
  // In-process adapter only, constructed by the private step-up DO; not a
  // service binding that Gate or a node can invoke.
  KMS_UNLOCK_POLICY?:{mutate(proposal:unknown,owner:string,nonce:string):Promise<unknown>};
  KMS_MANUAL_DECISION?:{mutate(proposal:unknown,owner:string,nonce:string):Promise<unknown>};
  // Approved *existing* credential only, from independent trusted enrollment.
  OWNER_PASSKEY_PIN?:string;
  CHUNK_OWNER_POLICY?:{mutate(proposal:unknown,proof:Proof):Promise<unknown>;initialApproved?(proposal:unknown,proof:Proof):Promise<unknown>};
  KEY_ENVELOPE_OWNER_POLICY?:{mutate(proposal:unknown,proof:Proof):Promise<unknown>;initialApproved?(proposal:unknown,proof:Proof):Promise<unknown>};
}
function pin(env:StepUpEnv){
  if(env.OWNER_POLICY_STEPUP_ENABLED!=="true"||env.OWNER_POLICY_PASSKEY_MODE!=="pinned-independent"||!env.OWNER_PASSKEY_PIN||env.OWNER_PASSKEY_PIN.length>4096||
      !env.WORKSPACE_ID||!env.ACCESS_OWNER_SUB||!env.DASHBOARD_ORIGIN)throw denial();
  const origin=new URL(env.DASHBOARD_ORIGIN);
  if(origin.protocol!=="https:"||origin.origin!==env.DASHBOARD_ORIGIN||origin.port||!origin.hostname.includes("."))throw denial();
  const p=JSON.parse(env.OWNER_PASSKEY_PIN) as Pin;
  if(!exact(p,["credentialId","userHandle","publicJwk","signCount"])||!exact(p.publicJwk,["kty","crv","x","y"])||p.publicJwk.kty!=="EC"||p.publicJwk.crv!=="P-256"||
    !Number.isSafeInteger(p.signCount)||p.signCount<0||p.signCount>0xffffffff)throw denial();
  canonicalBytes(p.credentialId,1,1024);canonicalBytes(p.userHandle,1,64);
  canonicalBytes(p.publicJwk.x,32,32);canonicalBytes(p.publicJwk.y,32,32);
  const publicJwk={kty:"EC" as const,crv:"P-256" as const,x:p.publicJwk.x,y:p.publicJwk.y};
  return {p:{...p,publicJwk},rpId:origin.hostname,origin:origin.origin,owner:env.ACCESS_OWNER_SUB};
}
// Flat client-data parser: reject duplicate member names, including escaped
// equivalents. Unknown primitive members are safe to ignore; nested data is
// refused. Require explicit non-cross-origin evidence in modern WebAuthn.
function parseClientData(data:Uint8Array){
  const source=dec.decode(data);
  let i=0;
  const ws=()=>{while(i<source.length&&/[ \r\n\t]/u.test(source[i]))i++;};
  function take(c:string){ws();if(source[i++]!==c)throw denial();}
  const scalar=()=>{ws();const re=/"(?:[^"\\\u0000-\u001f]|\\.)*"|true|false|null/uy;re.lastIndex=i;const m=re.exec(source);if(!m)throw denial();i=re.lastIndex;return JSON.parse(m[0]);};
  const result:Record<string,unknown>=Object.create(null);
  take("{");ws();
  if(source[i]!=="}")while(true){
    const key=scalar();if(typeof key!=="string"||Object.hasOwn(result,key))throw denial();
    take(":");result[key]=scalar();ws();if(source[i]!==",")break;i++;
  }
  take("}");ws();if(i!==source.length)throw denial();return result;
}
// WebAuthn ES256 signature is an ASN.1 DER sequence; WebCrypto expects
// fixed-width IEEE-P1363. Accept only strict minimal positive integers.
function ecdsaRaw(der:Uint8Array):Uint8Array<ArrayBuffer>{
  if(der.length<8||der.length>72||der[0]!==0x30||der[1]!==der.length-2)throw denial();
  let offset=2;const out=new Uint8Array(64);
  for(let part=0;part<2;part++){
    if(der[offset++]!==2)throw denial();const n=der[offset++];
    if(n<1||n>33||offset+n>der.length)throw denial();
    let b=der.subarray(offset,offset+n);offset+=n;
    if(b[0]&128)throw denial();
    if(b.length>1&&b[0]===0){if(!(b[1]&128))throw denial();b=b.subarray(1);}
    if(b.length>32||b.every(x=>x===0))throw denial();
    out.set(b,part*32+32-b.length);
  }
  if(offset!==der.length)throw denial();return out;
}
async function assertion(raw:unknown,challenge:string,config:ReturnType<typeof pin>){
  if(!exact(raw,["credentialId","userHandle","clientDataJSON","authenticatorData","signature"]))throw denial();
  const a=raw as Record<string,unknown>,p=config.p;
  if(a.credentialId!==p.credentialId||(a.userHandle!==null&&a.userHandle!==p.userHandle))throw denial();
  const data=canonicalBytes(a.clientDataJSON,1,2048),auth=canonicalBytes(a.authenticatorData,37,37);
  const client=parseClientData(data);
  if(client.type!=="webauthn.get"||client.challenge!==challenge||client.origin!==config.origin||client.crossOrigin!==false||Object.hasOwn(client,"topOrigin"))throw denial();
  const rp=new Uint8Array(await crypto.subtle.digest("SHA-256",enc.encode(config.rpId)));
  if(!rp.every((v,i)=>v===auth[i]))throw denial();
  // UP + UV required. Valid synchronised credentials are allowed, but no
  // attestation, extensions, reserved bits or invalid backup-state flags.
  const flags=auth[32];
  if((flags&0x05)!==0x05||(flags&~0x1d)!==0||((flags&0x10)!==0&&(flags&0x08)===0))throw denial();
  const signed=new Uint8Array(69);signed.set(auth);signed.set(new Uint8Array(await crypto.subtle.digest("SHA-256",data)),37);
  const key=await crypto.subtle.importKey("jwk",p.publicJwk,{name:"ECDSA",namedCurve:"P-256"},false,["verify"]);
  if(!await crypto.subtle.verify({name:"ECDSA",hash:"SHA-256"},key,ecdsaRaw(canonicalBytes(a.signature,8,72)),signed))throw denial();
  return new DataView(auth.buffer,auth.byteOffset,auth.byteLength).getUint32(33,false);
}
// Separate, short one-use witness. ApprovalState must consume this exact
// witness before changing policy, even on a direct private DO invocation.
const unlockApprovalKey="owner-policy:kms-unlock-approval";
export type UnlockPolicyApproval={nonce:string;proposalDigest:string;owner:string;expiresAt:number};
export async function createUnlockPolicyApproval(proposal:unknown,workspace:string,owner:string,expiresAt:number,now:number,kind:KMSKind="kms-unlock"):Promise<UnlockPolicyApproval>{
 return {nonce:token(),proposalDigest:await (kind==="kms-register"?registrationDigest(proposal,workspace):kind==="kms-manual"?manualUnlockDigest(proposal,workspace):unlockPolicyDigest(proposal,workspace)),owner,expiresAt:Math.min(expiresAt,now+15000)};
}
export function retainUnlockPolicyApproval(tx:Store,approval:UnlockPolicyApproval,now:number){
 const prior=tx.get<UnlockPolicyApproval>(unlockApprovalKey);
 if(approval.expiresAt<=now||prior&&prior.expiresAt>now)throw denial();
 tx.put(unlockApprovalKey,approval);
}
export function consumeUnlockPolicyApproval(store:Store,nonce:unknown,pd:unknown,owner:unknown,now:number):boolean{
 try{return store.atomic(tx=>{
   const a=tx.get<UnlockPolicyApproval>(unlockApprovalKey);
   if(!a||a.expiresAt<=now||a.nonce!==nonce||a.proposalDigest!==pd||a.owner!==owner)return false;
   tx.remove(unlockApprovalKey);return true;
 });}catch{return false;}
}
const challengeKey="owner-policy:challenge";
const timeoutMs=45_000;
export function createOwnerPolicyStepUp(store:Store,env:StepUpEnv,{now=Date.now,fetchKeys=fetchAccessKeys}:{now?:()=>number,fetchKeys?:FetchKeys}={}){
  async function authorize(kind:unknown,input:unknown,rawProof:unknown){
    const config=pin(env);
    if(!exact(rawProof,["jwt","origin"]))throw denial();
    const {jwt,origin}=rawProof as Proof;
    if(typeof jwt!=="string"||!jwt||jwt.length>16384||origin!==config.origin)throw denial();
    if(!env.WORKSPACE_ID)throw denial();
    const canonical=canonicalOwnerPolicyProposal(kind,input,env.WORKSPACE_ID);
    const deposit=env.WORKSPACE_RECOVERY_DEPOSIT_ENABLED==="true"&&!!env.WORKSPACE_RECOVERY_DEPOSIT_APPROVAL&&
      isWorkspaceRecoveryDeposit(kind,canonical,env.WORKSPACE_ID);
    const req=new Request(config.origin,{headers:{"cf-access-jwt-assertion":jwt,origin}});
    if(!sameOriginMutation(req,env)||await verifyOwner(req,env,{now,fetchKeys,...(kmsPolicyKind(kind)||deposit?{}:{maxTokenAgeSeconds:60})})!==config.owner)throw denial();
    if((kind==="chunk"&&!env.CHUNK_OWNER_POLICY)||(kind==="envelope"&&!deposit&&!env.KEY_ENVELOPE_OWNER_POLICY)||(kind==="kms-unlock"&&(env.KMS_UNLOCK_POLICY_ENABLED!=="true"||!env.KMS_UNLOCK_POLICY))||(kind==="kms-manual"&&(env.KMS_UNLOCK_POLICY_ENABLED!=="true"||!env.KMS_MANUAL_DECISION))||(kind==="kms-register"&&(env.KMS_UNLOCK_POLICY_ENABLED!=="true"||env.KMS_REGISTRATION_ENABLED!=="true"||!env.KMS_REGISTRATION)))throw denial();
    const counterId=await digest(JSON.stringify([config.owner,config.origin,env.WORKSPACE_ID,config.p.credentialId,config.p.publicJwk]));
    const pinId=await digest(JSON.stringify([counterId,config.p.userHandle]));
    const intent=await digest(JSON.stringify(["wick:owner-policy-stepup:v1",config.owner,config.origin,env.WORKSPACE_ID,kind,canonical]));
    return {config,canonical,pinId,counterId,intent,proof:{jwt,origin},kind:kind as Kind,deposit};
  }
  async function begin(kind:unknown,input:unknown,proof:unknown){
    try{
      const a=await authorize(kind,input,proof);
      // Import the pinned key now so a malformed pin never issues a challenge.
      await crypto.subtle.importKey("jwk",a.config.p.publicJwk,{name:"ECDSA",namedCurve:"P-256"},false,["verify"]);
      const record={challenge:token(),intent:a.intent,pin:a.pinId,expiresAt:now()+timeoutMs};
      store.atomic(tx=>tx.put(challengeKey,record));
      return {challenge:record.challenge,rpId:a.config.rpId,allowCredentials:[{type:"public-key",id:a.config.p.credentialId}],userVerification:"required",timeout:timeoutMs};
    }catch{return null;}
  }
  async function finish(kind:unknown,input:unknown,proof:unknown,rawAssertion:unknown){
    try{
      const a=await authorize(kind,input,proof);
      const r=store.get<Challenge>(challengeKey);
      if(!r||r.intent!==a.intent||r.pin!==a.pinId||r.expiresAt<=now())throw denial();
      const count=await assertion(rawAssertion,r.challenge,a.config);
      // Recheck fresh signed Access after asynchronous crypto. Do not consume
      // proof in one DO and hand an approval token to another caller.
      const fresh=await authorize(kind,input,proof);
      if(fresh.intent!==a.intent||fresh.pinId!==a.pinId)throw denial();
      const depositWitness=a.deposit?await createWorkspaceRecoveryDepositWitness(a.canonical,env.WORKSPACE_ID!,a.config.owner,r.expiresAt,now()):null;
      const unlockApproval=kmsPolicyKind(a.kind)?await createUnlockPolicyApproval(a.canonical,env.WORKSPACE_ID!,a.config.owner,r.expiresAt,now(),a.kind):null;
      store.atomic(tx=>{
        const current=tx.get<Challenge>(challengeKey);
        if(!current||current.challenge!==r.challenge||current.intent!==a.intent||current.pin!==a.pinId||current.expiresAt<=now())throw denial();
        const countKey="owner-policy:counter:"+a.counterId;
        const previous=Math.max(tx.get<number>(countKey)??0,a.config.p.signCount);
        if((previous!==0||count!==0)&&count<=previous)throw denial();
        tx.put(countKey,count);tx.remove(challengeKey);if(unlockApproval)retainUnlockPolicyApproval(tx,unlockApproval,now());if(depositWitness)retainWorkspaceRecoveryDepositWitness(tx,depositWitness,now());
      });
      // At-most-once authorization: even ambiguous manager failures consume
      // the proof. The owner must check policy state and request a fresh proof.
      const result=await (depositWitness?env.WORKSPACE_RECOVERY_DEPOSIT_APPROVAL!.mutate(a.canonical,a.config.owner,depositWitness.nonce):a.kind==="chunk"?env.CHUNK_OWNER_POLICY!.mutate(a.canonical,a.proof):a.kind==="kms-unlock"?env.KMS_UNLOCK_POLICY!.mutate(a.canonical,a.config.owner,unlockApproval!.nonce):a.kind==="kms-manual"?env.KMS_MANUAL_DECISION!.mutate(a.canonical,a.config.owner,unlockApproval!.nonce):a.kind==="kms-register"?env.KMS_REGISTRATION!.mutate(a.canonical,a.config.owner,unlockApproval!.nonce):env.KEY_ENVELOPE_OWNER_POLICY!.mutate(a.canonical,a.proof));
      if(a.kind==="kms-register"){
        const expected=canonicalRegistrationProposal(a.canonical,env.WORKSPACE_ID!).expectedGeneration+1;
        return exact(result,["generation"])&&(result as Record<string,unknown>).generation===expected?{generation:expected}:null;
      }
      if(a.kind==="kms-manual")return exact(result,["approved"])&&typeof (result as Record<string,unknown>).approved==="boolean"?result:null;
      const field=a.kind==="chunk"?"epoch":"revision";
      if(!exact(result,[field]))return null;
      const expected=a.kind==="chunk"?(a.canonical as {expectedEpoch:number}).expectedEpoch:(a.canonical as {expectedRevision:number}).expectedRevision;
      if((result as Record<string,unknown>)[field]!==expected+1)return null;
      return {[field]:expected+1};
    }catch{return null;}
  }
  return {begin,finish};
}
