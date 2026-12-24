// Private ciphertext-only recovery-envelope registry. The producer encrypts
// locally; this module never parses, decrypts, generates or receives raw keys.
// The policy pins a specific approved recovery public-key fingerprint and
// exact ciphertext digest before any opaque envelope may be stored.
import type {Store} from "../worker/src/types.ts";
export const KEY_ENVELOPE_LIMIT=16*1024;
// Hybrid ML-KEM768/X25519 encapsulation alone exceeds one KiB. This
// guards against accidentally passing a raw 32-byte key without parsing
// or claiming cryptographic validation of arbitrary opaque ciphertext.
export const KEY_ENVELOPE_MIN=1024;
export const WORKSPACE_RECOVERY_RECIPIENT="workspace-recovery";
export type EnvelopePurpose="snapshot"|"delta"|"workspace-recovery";
export interface EnvelopeScope {
  purpose:EnvelopePurpose,workspace:string,dataset:string,sender:string,receiver:string,
  keyId:string,keyEpoch:number,recoveryFingerprint:string,envelopeSHA256:string,
}
type Policy={scope:EnvelopeScope,revision:number,enabled:boolean};
type RecordValue={scope:EnvelopeScope,ciphertext:string,length:number};
const id=/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/u;
const hash=/^[a-f0-9]{64}$/u;
const deny=()=>Error("key_envelope_not_authorized");
const sha=async(bytes:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",bytes)),b=>b.toString(16).padStart(2,"0")).join("");
export function parseEnvelopeScope(raw:unknown):EnvelopeScope {
  if(raw===null||typeof raw!=="object"||Array.isArray(raw))throw deny();
  const {purpose,workspace,dataset,sender,receiver,keyId,keyEpoch,recoveryFingerprint,envelopeSHA256}=raw as EnvelopeScope;
  const s={purpose,workspace,dataset,sender,receiver,keyId,keyEpoch,recoveryFingerprint,envelopeSHA256};
  if(Object.keys(raw).length!==Object.keys(s).length||!Object.keys(s).every(k=>Object.hasOwn(raw,k))||
    !["snapshot","delta","workspace-recovery"].includes(purpose)||
    sender===WORKSPACE_RECOVERY_RECIPIENT||(purpose==="workspace-recovery"?receiver!==WORKSPACE_RECOVERY_RECIPIENT:receiver===WORKSPACE_RECOVERY_RECIPIENT)||
    ![workspace,dataset,sender,receiver,keyId].every(v=>typeof v==="string"&&id.test(v))||
    !Number.isSafeInteger(keyEpoch)||keyEpoch<1||keyEpoch>0xffffffff||
    typeof recoveryFingerprint!=="string"||!hash.test(recoveryFingerprint)||
    typeof envelopeSHA256!=="string"||!hash.test(envelopeSHA256))throw deny();
  return s;
}
// Deterministic, immutable replica identity. Do not expose workspace/node
// names in the R2 object key. The scope is authenticated by the existing
// registry before the private Storage Worker may act on this object.
export async function envelopeReplicaRef(raw:unknown):Promise<string>{
  const scope=parseEnvelopeScope(raw);
  return "wick-key-envelope/v1/"+await sha(new TextEncoder().encode(JSON.stringify(scope)));
}
export const validEnvelopeBytes=async(scope:EnvelopeScope,bytes:unknown):Promise<boolean>=>
  bytes instanceof Uint8Array&&bytes.byteLength>=KEY_ENVELOPE_MIN&&bytes.byteLength<=KEY_ENVELOPE_LIMIT&&await sha(bytes)===scope.envelopeSHA256;
const equal=(a:EnvelopeScope,b:EnvelopeScope)=>JSON.stringify(a)===JSON.stringify(b);
const scopeKey=(s:EnvelopeScope)=>JSON.stringify([s.purpose,s.workspace,s.dataset,s.sender,s.receiver]);
const policyKey=(s:EnvelopeScope)=>"key-envelope:policy:"+scopeKey(s);
const objectKey=(s:EnvelopeScope)=>"key-envelope:opaque:"+scopeKey(s)+":"+s.keyEpoch;
function opaqueEncode(bytes:Uint8Array):string {
  return btoa(String.fromCharCode(...bytes));
}
function opaqueDecode(row:RecordValue):Uint8Array {
  if(!Number.isSafeInteger(row.length)||row.length<KEY_ENVELOPE_MIN||row.length>KEY_ENVELOPE_LIMIT||
    typeof row.ciphertext!=="string"||row.ciphertext.length>Math.ceil(KEY_ENVELOPE_LIMIT/3)*4)throw deny();
  const bytes=Uint8Array.from(atob(row.ciphertext),x=>x.charCodeAt(0));
  if(bytes.byteLength!==row.length||opaqueEncode(bytes)!==row.ciphertext)throw deny();
  return bytes;
}
export interface EnvelopeDeps {
  store:Store;
  authenticate:(workspace:string,actor:string,intent:string,credential:unknown)=>Promise<boolean>;
  live:(workspace:string,node:string)=>Promise<boolean>;
  workspaceRecoveryFingerprint?:string;
}
export function createKeyEnvelopeRegistry({store,authenticate,live,workspaceRecoveryFingerprint}:EnvelopeDeps) {
  function sourcePolicy(tx:Store,scope:EnvelopeScope){
    if(scope.purpose!=="workspace-recovery")return;
    if(!workspaceRecoveryFingerprint||scope.recoveryFingerprint!==workspaceRecoveryFingerprint)throw deny();
    const source={...scope,purpose:"snapshot" as const,receiver:scope.sender};
    const p=tx.get<Policy>(policyKey(source));
    if(!p?.enabled||p.scope.keyId!==scope.keyId||p.scope.keyEpoch!==scope.keyEpoch||
      p.scope.recoveryFingerprint===scope.recoveryFingerprint||p.scope.envelopeSHA256===scope.envelopeSHA256)throw deny();
    const original=tx.get<RecordValue>(objectKey(p.scope));
    if(!original||!equal(original.scope,p.scope))throw deny();
  }
  function requirePolicy(tx:Store,scope:EnvelopeScope,revision?:number):Policy {
    sourcePolicy(tx,scope);
    const p=tx.get<Policy>(policyKey(scope));
    if(!p?.enabled||!equal(p.scope,scope)||(revision!==undefined&&p.revision!==revision))throw deny();
    return p;
  }
  // Only an independently authenticated owner policy manager gets this
  // capability. Policy revisions CAS; retired epoch cannot be re-enabled
  // or changed to another key, recipient fingerprint, or ciphertext digest.
  function setPolicy(raw:unknown,enabled:boolean,expectedRevision:number){
    const scope=parseEnvelopeScope(raw);
    if(typeof enabled!=="boolean"||!Number.isSafeInteger(expectedRevision)||
        expectedRevision<0||expectedRevision>=Number.MAX_SAFE_INTEGER)throw deny();
    return store.atomic(tx=>{
      const prior=tx.get<Policy>(policyKey(scope));
      if(enabled)sourcePolicy(tx,scope);
      // Ordinary snapshot and delta remain separate; workspace custody
      // is additionally pinned to the exact existing source epoch.
      if(scope.purpose!=="workspace-recovery"){
        const other=tx.get<Policy>(policyKey({...scope,purpose:scope.purpose==="snapshot"?"delta":"snapshot"}));
        if(other?.scope.envelopeSHA256===scope.envelopeSHA256)throw deny();
      }
      if((prior?.revision??0)!==expectedRevision||
        (prior&&(scope.keyEpoch<prior.scope.keyEpoch||
          (scope.keyEpoch>prior.scope.keyEpoch&&scope.envelopeSHA256===prior.scope.envelopeSHA256)||
          (scope.keyEpoch===prior.scope.keyEpoch&&(!equal(scope,prior.scope)||(!prior.enabled&&enabled))))))throw deny();
      tx.put(policyKey(scope),{scope,enabled,revision:expectedRevision+1});
      return {revision:expectedRevision+1};
    });
  }
  function initialApproved(raw:unknown){
    try{const scope=parseEnvelopeScope(raw),prior=store.get<Policy>(policyKey(scope));sourcePolicy(store,scope);return prior?.enabled===true&&prior.revision===1&&equal(prior.scope,scope);}catch{return false;}
  }
  async function checkLive(scope:EnvelopeScope){
    if(await live(scope.workspace,scope.sender)!==true)throw deny();
    if(scope.purpose==="workspace-recovery"){
      if(scope.recoveryFingerprint!==workspaceRecoveryFingerprint)throw deny();
    }else if(await live(scope.workspace,scope.receiver)!==true)throw deny();
  }
  async function proof(scope:EnvelopeScope,actor:string,action:"store_key_envelope"|"read_key_envelope",credential:unknown){
    const intent=JSON.stringify({action,workspace:scope.workspace,actor_node:actor,purpose:scope.purpose,
      dataset:scope.dataset,sender:scope.sender,receiver:scope.receiver,keyId:scope.keyId,keyEpoch:scope.keyEpoch,
      recoveryFingerprint:scope.recoveryFingerprint,envelopeSHA256:scope.envelopeSHA256});
    if(await authenticate(scope.workspace,actor,intent,credential)!==true)throw deny();
    await checkLive(scope);
  }
  async function publish(raw:unknown,ciphertext:Uint8Array,credential:unknown) {
    const scope=parseEnvelopeScope(raw);
    if(!(ciphertext instanceof Uint8Array)||ciphertext.byteLength<KEY_ENVELOPE_MIN||ciphertext.byteLength>KEY_ENVELOPE_LIMIT)throw deny();
    const bytes=Uint8Array.from(ciphertext);
    await proof(scope,scope.sender,"store_key_envelope",credential);
    const p=requirePolicy(store,scope);
    if(await sha(bytes)!==scope.envelopeSHA256)throw deny();
    await checkLive(scope);
    return store.atomic(tx=>{
      requirePolicy(tx,scope,p.revision);
      const existing=tx.get<RecordValue>(objectKey(scope)),encoded=opaqueEncode(bytes);
      if(existing){
        if(!equal(existing.scope,scope)||existing.length!==bytes.length||existing.ciphertext!==encoded)throw deny();
        return {envelopeSHA256:scope.envelopeSHA256,stored:true,created:false};
      }
      tx.put(objectKey(scope),{scope,ciphertext:encoded,length:bytes.length});
      return {envelopeSHA256:scope.envelopeSHA256,stored:true,created:true};
    });
  }
  async function read(raw:unknown,credential:unknown) {
    const scope=parseEnvelopeScope(raw);
    // Custody is not an enrolled node. No device-readable workspace envelope.
    if(scope.purpose==="workspace-recovery")throw deny();
    await proof(scope,scope.receiver,"read_key_envelope",credential);
    const p=requirePolicy(store,scope);
    let existing=store.get<RecordValue>(objectKey(scope));
    if(!existing){
      // Only an authenticated exact recipient with current approved scope can
      // observe durable absence. Transport/provider errors always throw.
      await checkLive(scope);requirePolicy(store,scope,p.revision);
      existing=store.get<RecordValue>(objectKey(scope));
      if(!existing)return null;
    }
    if(!equal(existing.scope,scope))throw deny();
    const bytes=opaqueDecode(existing);
    if(await sha(bytes)!==scope.envelopeSHA256)throw deny();
    await checkLive(scope);
    requirePolicy(store,scope,p.revision);
    return bytes;
  }
  // Metadata-only capability for trusted chunk or delta authority. It checks
  // exact policy, recipient public hash, purpose, key epoch, opaque digest and
  // liveness; it returns no ciphertext or key material. Each use rechecks
  // current state; do not cache readiness across revocation/policy changes.
  // Internal ciphertext-only read after the private DO has independently
  // verified an exact signed workspace restore permit. No device or named
  // public-facing publisher/recipient RPC has access to this method.
  async function readWorkspaceCustody(raw:unknown){
    const scope=parseEnvelopeScope(raw);if(scope.purpose!=="workspace-recovery")throw deny();
    const p=requirePolicy(store,scope);
    const existing=store.get<RecordValue>(objectKey(scope));if(!existing||!equal(existing.scope,scope))throw deny();
    const bytes=opaqueDecode(existing);if(await sha(bytes)!==scope.envelopeSHA256)throw deny();
    await checkLive(scope);requirePolicy(store,scope,p.revision);
    return bytes;
  }
  async function committed(raw:unknown) {
    const scope=parseEnvelopeScope(raw);
    const p=requirePolicy(store,scope);
    const existing=store.get<RecordValue>(objectKey(scope));
    if(!existing||!equal(existing.scope,scope))return false;
    if(await sha(opaqueDecode(existing))!==scope.envelopeSHA256)throw deny();
    await checkLive(scope);
    requirePolicy(store,scope,p.revision);
    return true;
  }
  async function resolveCommitted(raw:unknown):Promise<EnvelopeScope|null>{
    const keys=["purpose","workspace","dataset","sender","receiver","keyId","keyEpoch"];
    if(raw===null||typeof raw!=="object"||Array.isArray(raw)||Object.keys(raw).length!==keys.length||
         !keys.every(k=>Object.hasOwn(raw,k)))throw deny();
    const query=parseEnvelopeScope({...raw,recoveryFingerprint:"0".repeat(64),envelopeSHA256:"0".repeat(64)});
    const p=store.get<Policy>(policyKey(query));
    if(!p?.enabled||p.scope.keyId!==query.keyId||p.scope.keyEpoch!==query.keyEpoch)throw deny();
    return await committed(p.scope)?p.scope:null;
  }
  return {initialApproved,setPolicy,publish,read,committed,resolveCommitted,readWorkspaceCustody};
}
