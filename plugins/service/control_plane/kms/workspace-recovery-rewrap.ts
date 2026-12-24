// Private Control & Security named entrypoint. No default fetch, R2 bucket
// access, public grant, arbitrary decrypt operation, or plaintext key export.
import {WorkerEntrypoint} from "cloudflare:workers";
import {CipherSuite,HkdfSha256,Aes256Gcm} from "@hpke/core";
import {XWing} from "@hpke/hybridkem-x-wing";
import {bytes,encode} from "../worker/src/auth.ts";
import {parseRecoveryPublic} from "../worker/src/database-join.ts";
import {matchesSource,verifyWorkspaceRestoreSignature} from "../sync/join-r2-restore-policy.ts";
import type {JoinRestoreIntent} from "../sync/join-r2-restore-policy.ts";
import type {JoinSourceEvidence} from "../sync/logical-policy.ts";
import type {KeyEnvelopeRegistry} from "../sync/key-envelope-entrypoint.ts";
import {coreBundleInfo,coreReleaseInfo} from "./session-proof.ts";
import type {CoreBundleContext,CoreReleaseContext} from "./session-proof.ts";
import {parseEnvelopeScope,validEnvelopeBytes,KEY_ENVELOPE_LIMIT,KEY_ENVELOPE_MIN,WORKSPACE_RECOVERY_RECIPIENT} from "../sync/key-envelope-registry.ts";
import type {EnvelopeScope} from "../sync/key-envelope-registry.ts";
const deny=()=>Error("workspace_recovery_release_denied");
const hex=(value:ArrayBuffer)=>Array.from(new Uint8Array(value),x=>x.toString(16).padStart(2,"0")).join("");
const domain="wick/control-plane/chunk-keyset-wrap/v1\u0000";
const info=(s:EnvelopeScope)=>new TextEncoder().encode(domain+"recipient\u0000"+JSON.stringify([domain,s.workspace,s.dataset,s.sender,s.receiver,s.keyId,s.keyEpoch,s.recoveryFingerprint]));
const kem=new XWing(), suite=new CipherSuite({kem,kdf:new HkdfSha256(),aead:new Aes256Gcm()});

// Tink EncryptedKeyset has only length-delimited fields 2 (HPKE protected
// keyset) and 3 (public KeysetInfo). Keep the original public metadata bytes;
// reject unknown/duplicate fields, nonminimal lengths and oversize input.
// This is framing, not a new cryptographic/keyset encoding.
function unpack(raw:Uint8Array){
 if(raw.length<KEY_ENVELOPE_MIN||raw.length>KEY_ENVELOPE_LIMIT)throw deny();
 let offset=0;
 function varint(){let n=0,shift=0,count=0;for(;;){if(offset>=raw.length||count>=3)throw deny();const b=raw[offset++];n|=(b&127)<<shift;count++;if((b&128)===0){if(count>1&&b===0)throw deny();return n;}shift+=7;}}
 function field(tag:number){if(raw[offset++]!==tag)throw deny();const length=varint();if(!length||length>raw.length-offset)throw deny();const b=raw.slice(offset,offset+length);offset+=length;return b;}
 const payload=field(0x12),metadata=offset===raw.length?null:field(0x1a);
 if(offset!==raw.length||payload.length<=kem.encSize+16)throw deny();
 return {payload,metadata};
}
function pack(payload:Uint8Array,metadata:Uint8Array|null){
 const length=(n:number)=>{let v=[];do{v.push(n>=128?(n&127)|128:n);n>>>=7;}while(n);return v;};
 const a=[0x12,...length(payload.length)],b=metadata?[0x1a,...length(metadata.length)]:[];
 const out=new Uint8Array(a.length+payload.length+b.length+(metadata?.length??0));
 out.set(a);out.set(payload,a.length);if(metadata){out.set(b,a.length+payload.length);out.set(metadata,a.length+payload.length+b.length);}
 if(out.length>KEY_ENVELOPE_LIMIT||out.length<KEY_ENVELOPE_MIN)throw deny();return out;
}

export async function rewrapWorkspaceCiphertext(scope:EnvelopeScope,raw:Uint8Array,seed:Uint8Array,publicPin:Uint8Array,recipient:EnvelopeScope,recipientPublic:Uint8Array){
 if(scope.purpose!=="workspace-recovery"||scope.receiver!==WORKSPACE_RECOVERY_RECIPIENT||recipient.purpose!=="snapshot"||
    scope.workspace!==recipient.workspace||scope.dataset!==recipient.dataset||scope.sender!==recipient.sender||scope.keyId!==recipient.keyId||scope.keyEpoch!==recipient.keyEpoch||
    recipient.receiver===scope.receiver||recipient.receiver===scope.sender||recipient.recoveryFingerprint===scope.recoveryFingerprint||seed.length!==32||publicPin.length!==1216||recipientPublic.length!==1216||
    !await validEnvelopeBytes(scope,raw)||hex(await crypto.subtle.digest("SHA-256",publicPin))!==scope.recoveryFingerprint||hex(await crypto.subtle.digest("SHA-256",recipientPublic))!==recipient.recoveryFingerprint)throw deny();
 const {payload,metadata}=unpack(raw);
 let plain:Uint8Array|undefined;const exactSeed=Uint8Array.from(seed);
 try{
  // The exact pinned private seed must derive the configured public key.
  const pair=await kem.generateKeyPairDerand(exactSeed);
  const derived=new Uint8Array(await kem.serializePublicKey(pair.publicKey));
  if(!derived.every((b,i)=>b===publicPin[i]))throw deny();
  const key=await kem.deserializePublicKey(recipientPublic);
  plain=new Uint8Array(await suite.open({recipientKey:pair.privateKey,info:info(scope),enc:payload.slice(0,kem.encSize)},payload.slice(kem.encSize)));
  if(!plain.length||plain.length>KEY_ENVELOPE_LIMIT)throw deny();
  const sealed=await suite.seal({recipientPublicKey:key,info:info(recipient)},plain);
  const enc=new Uint8Array(sealed.enc),ct=new Uint8Array(sealed.ct),out=new Uint8Array(enc.length+ct.length);out.set(enc);out.set(ct,enc.length);
  return pack(out,metadata);
 }finally{plain?.fill(0);exactSeed.fill(0);}
}
// Separate core/exchange payload, never the SQLite/Tink backup keyset.
// Existing X-Wing HPKE suite; authenticated scope + key ID/epoch + exact
// request/session fingerprint. The 64-byte native payload contains the
// scoped master and PQ deployment key; never emit either as plaintext.
// Shared proof/context codec lives in the existing session-proof module.
// Open only the exact pinned encrypted core bundle. Plaintext is scoped to
// this trusted private operation and always cleared by the caller.
async function openCoreUnlockBundle(s:CoreBundleContext,cipher:Uint8Array,seed:Uint8Array,pin:Uint8Array){
  if(cipher.length!==kem.encSize+64+16||seed.length!==32||pin.length!==1216||
    (s.scope!=="core"&&s.scope!=="secure_exchange")||
    hex(await crypto.subtle.digest("SHA-256",Uint8Array.from(pin)))!==s.keyId)throw deny();
  const exactSeed=Uint8Array.from(seed);
  try{
    const pair=await kem.generateKeyPairDerand(exactSeed);
    const derived=new Uint8Array(await kem.serializePublicKey(pair.publicKey));
    if(!derived.every((b,i)=>b===pin[i]))throw deny();
    const plain=new Uint8Array(await suite.open({
      recipientKey:pair.privateKey,info:coreBundleInfo(s),enc:cipher.slice(0,kem.encSize),
    },cipher.slice(kem.encSize)));
    if(plain.length!==64){plain.fill(0);throw deny();}
    return plain;
  }finally{exactSeed.fill(0);}
}

// Prove the candidate is decryptable by this exact workspace custodian before
// the owner is asked to approve it. Do not return the key or its derived bytes.
export async function verifyCoreUnlockBundle(s:CoreBundleContext,cipher:Uint8Array,seed:Uint8Array,pin:Uint8Array){
  const plain=await openCoreUnlockBundle(s,cipher,seed,pin);
  plain.fill(0);
}

export async function rewrapCoreUnlockBundle(s:CoreReleaseContext,cipher:Uint8Array,seed:Uint8Array,pin:Uint8Array,sessionPublic:Uint8Array){
  if(sessionPublic.length!==1216||
    hex(await crypto.subtle.digest("SHA-256",Uint8Array.from(cipher)))!==s.bundle||
    hex(await crypto.subtle.digest("SHA-256",Uint8Array.from(sessionPublic)))!==s.session)throw deny();
  const plain=await openCoreUnlockBundle(s,cipher,seed,pin);
  try{
    const recipient=await kem.deserializePublicKey(sessionPublic);
    const sealed=await suite.seal({recipientPublicKey:recipient,info:coreReleaseInfo(s)},plain);
    const enc=new Uint8Array(sealed.enc),ct=new Uint8Array(sealed.ct),out=new Uint8Array(enc.length+ct.length);
    out.set(enc);out.set(ct,enc.length);
    return out;
  }finally{plain.fill(0);}
}
interface Env{
 WORKSPACE_ID:string; JOIN_GRAPH_ID?:string; JOIN_SIGNING_JWK?:string;
 WORKSPACE_RECOVERY_RELEASE_ENABLED?:string;
 WORKSPACE_RECOVERY_PRIVATE?:string; WORKSPACE_RECOVERY_PUBLIC?:string; WORKSPACE_RECOVERY_FINGERPRINT?:string;
 BASELINE_POLICY_DEVICE_PIN?:string;
 JOIN_SOURCE_BASELINE_EVIDENCE?:{evidence(workspace:string,source:string,dataset:string,graph:string):Promise<JoinSourceEvidence|null>};
 KEY_ENVELOPE_REGISTRY?:DurableObjectNamespace<KeyEnvelopeRegistry>;
}
export class WorkspaceRecoveryRewrapper extends WorkerEntrypoint<Env>{
 async rewrap(i:JoinRestoreIntent,signature:string,recipientPublic:string){
  const env=this.env;
  if(env.WORKSPACE_RECOVERY_RELEASE_ENABLED!=="true"||!env.JOIN_GRAPH_ID||!env.KEY_ENVELOPE_REGISTRY||!env.JOIN_SOURCE_BASELINE_EVIDENCE||!env.BASELINE_POLICY_DEVICE_PIN||
    !await verifyWorkspaceRestoreSignature(i,signature,env.WORKSPACE_ID,env.JOIN_GRAPH_ID,env.JOIN_SIGNING_JWK))throw deny();
  const pin=JSON.parse(env.BASELINE_POLICY_DEVICE_PIN);
  // Existing independent owner-configured baseline device/schema/key pin,
  // not a schema digest supplied by the requesting recipient.
  if(pin.node_id!==i.sourceNode||pin.graph_id!==i.graphId||pin.key_id!==i.workspaceRecoveryKeyId||pin.recovery_fingerprint!==i.sourceRecoveryFingerprint||typeof pin.expected_schema!=="string"||! /^[a-f0-9]{64}$/.test(pin.expected_schema))throw deny();
  const evidence=async()=>matchesSource(i,await env.JOIN_SOURCE_BASELINE_EVIDENCE!.evidence(i.workspace,i.sourceNode,i.dataset,i.graphId));
  if(!await evidence())throw deny();
  const publicPin=await parseRecoveryPublic(env.WORKSPACE_RECOVERY_PUBLIC),target=await parseRecoveryPublic(recipientPublic);
  if(!publicPin||publicPin.recoveryFingerprint!==env.WORKSPACE_RECOVERY_FINGERPRINT||publicPin.recoveryFingerprint!==i.workspaceRecoveryFingerprint||!target||target.recoveryFingerprint!==i.recipientRecoveryFingerprint||
     typeof env.WORKSPACE_RECOVERY_PRIVATE!=="string"||env.WORKSPACE_RECOVERY_PRIVATE.length!==43)throw deny();
  const seed=bytes(env.WORKSPACE_RECOVERY_PRIVATE);
  try{
   if(seed.length!==32||encode(seed)!==env.WORKSPACE_RECOVERY_PRIVATE)throw deny();
   const scope=parseEnvelopeScope({purpose:"workspace-recovery",workspace:i.workspace,dataset:i.dataset,sender:i.sourceNode,receiver:WORKSPACE_RECOVERY_RECIPIENT,keyId:i.workspaceRecoveryKeyId,keyEpoch:i.keyEpoch,recoveryFingerprint:i.workspaceRecoveryFingerprint,envelopeSHA256:i.workspaceRecoveryEnvelopeSHA256});
   const receiver=parseEnvelopeScope({...scope,purpose:"snapshot",receiver:i.recipientNode,recoveryFingerprint:i.recipientRecoveryFingerprint});
   // Private same-Security DO returns exact ciphertext only after its own
   // signature, policy, epoch, and enrolled recipient checks.
   const original=await env.KEY_ENVELOPE_REGISTRY.getByName(i.workspace).readWorkspaceRestore(i,signature);
   const body=await rewrapWorkspaceCiphertext(scope,original,seed,bytes(publicPin.recoveryPublic),receiver,bytes(target.recoveryPublic));
   if(!await evidence()||!await verifyWorkspaceRestoreSignature(i,signature,env.WORKSPACE_ID,env.JOIN_GRAPH_ID,env.JOIN_SIGNING_JWK))throw deny();
   return {body,schemaDigest:pin.expected_schema as string};
  }finally{seed.fill(0);}
 }
}
