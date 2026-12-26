// Private receipt-chain pilot for SINGLE-WRITER encrypted physical deltas.
// No public HTTP route, live bindings, shared database merge or default policy.
// The trusted caller must wire proof, policy, storage and signing independently.
import type {Store} from "../worker/src/types.ts";
const hash=/^[0-9a-f]{64}$/u, part=/^[A-Za-z0-9._-]{1,128}$/u;
export const physicalCipherLimit=8*1024*1024;
export const physicalGenerationLimit=4096;
const enc=new TextEncoder();
const deny=()=>Error("physical_delta_not_authorized");
const digest=async(b:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",b)),x=>x.toString(16).padStart(2,"0")).join("");
export type PhysicalChain={workspace:string,sender:string,receiver:string,dataset:string,keyId:string,keyEpoch:number,graphId:string,rootReceiptSHA256:string,policyEpoch:number};
export type PhysicalDelta=PhysicalChain&{generation:number,previousReceiptSHA256:string,cipherBytes:number,cipherSHA256:string};
export type StorageEvidence={object:string,cipherBytes:number,cipherSHA256:string,verified:true};
export type Receipt={body:string,signature:string};
// Root must be independently verified as the exact committed baseline
// receipt under the original snapshot key; delta key is distinct. Verify
// must check current grant, enrolled devices and purpose=delta envelope.
export interface PhysicalAuthorityDeps {
 store:Store;
 approveRoot:(chain:PhysicalChain,ownerProof:unknown)=>Promise<boolean>;
 authorize:(chain:PhysicalChain)=>Promise<boolean>;
 // Optional trusted composition for MACHINE initialization only. This must
 // independently verify both the exact approved root and current authority
 // in one fresh operation. It is never a cached result or a proof substitute.
 authorizeRootAndCurrent?:(chain:PhysicalChain,credential:unknown)=>Promise<boolean>;
 authenticate:(actor:string,intent:string,proof:unknown)=>Promise<boolean>;
 // The only holder of the immutable bucket. Conditional create, then exact
 // readback digest/length, not trust caller-provided metadata. No overwrite.
 storeAndVerify:(object:string,body:Uint8Array,manifest:PhysicalDelta)=>Promise<StorageEvidence>;
 readAndVerify?:(object:string,manifest:PhysicalDelta)=>Promise<Uint8Array>;
 maxBytes?:(chain:PhysicalChain)=>Promise<number>;
 // Dedicated private signer signs exact canonical body and verifies returned signature.
 sign:(body:string)=>Promise<string>;
 verifySignature:(body:string,signature:string)=>Promise<boolean>;
}
type Head={chain:PhysicalChain,generation:number,receiptSHA256:string,active:boolean,pending?:string};
type Committed={manifest:PhysicalDelta,receipt:Receipt,receiptSHA256:string};
function chainOf(v:PhysicalChain):PhysicalChain {return {workspace:v.workspace,sender:v.sender,receiver:v.receiver,dataset:v.dataset,keyId:v.keyId,keyEpoch:v.keyEpoch,graphId:v.graphId,rootReceiptSHA256:v.rootReceiptSHA256,policyEpoch:v.policyEpoch}}
function chainValid(v:PhysicalChain){return [v.workspace,v.sender,v.receiver,v.dataset,v.keyId].every(s=>typeof s==="string"&&part.test(s))&&[v.rootReceiptSHA256,v.graphId].every(s=>typeof s==="string"&&hash.test(s))&&Number.isSafeInteger(v.keyEpoch)&&v.keyEpoch>0&&v.keyEpoch<=0xffffffff&&Number.isSafeInteger(v.policyEpoch)&&v.policyEpoch>0;}
// Private RPC transports can reorder object properties. Rebuild only the exact
// validated scope; callers still authenticate the canonical signed intent.
export function orderedPhysicalRPCChain(raw:unknown):PhysicalChain {
 if(!raw||typeof raw!=="object"||Array.isArray(raw))throw deny();
 const v=chainOf(raw as PhysicalChain);
 const keys=Object.keys(v);
 if(Object.keys(raw).length!==keys.length||!keys.every(k=>Object.hasOwn(raw,k))||!chainValid(v))throw deny();
 return v;
}
export function canonicalPhysicalChain(raw:unknown):PhysicalChain {
 if(!raw||typeof raw!=="object"||Array.isArray(raw))throw deny();
 const v=orderedPhysicalRPCChain(raw);if(JSON.stringify(v)!==JSON.stringify(raw))throw deny();return v;
}
export function parsePhysicalManifest(raw:string):PhysicalDelta {
 if(typeof raw!=="string"||raw.length>4096)throw deny();
 const v=JSON.parse(raw);if(!v||typeof v!=="object"||Array.isArray(v))throw deny();const c=chainOf(v),m={...c,generation:v.generation,previousReceiptSHA256:v.previousReceiptSHA256,cipherBytes:v.cipherBytes,cipherSHA256:v.cipherSHA256};
 if(JSON.stringify(m)!==raw||!chainValid(c)||typeof m.previousReceiptSHA256!=="string"||!hash.test(m.previousReceiptSHA256)||typeof m.cipherSHA256!=="string"||!hash.test(m.cipherSHA256)||!Number.isSafeInteger(m.generation)||m.generation<2||m.generation>physicalGenerationLimit||!Number.isSafeInteger(m.cipherBytes)||m.cipherBytes<1||m.cipherBytes>physicalCipherLimit)throw deny();
 return m;
}
// The receipt body is shared by the authority and machine response boundary.
export function physicalReceiptBody(id:string,m:PhysicalDelta):string {
 return JSON.stringify(["wick-physical-delta-receipt-v1",id,m.workspace,m.sender,m.receiver,
  m.dataset,m.keyId,m.keyEpoch,m.graphId,m.policyEpoch,m.rootReceiptSHA256,
  m.previousReceiptSHA256,m.generation,m.cipherBytes,m.cipherSHA256]);
}
const slot=(c:PhysicalChain)=>"physical:chain:"+JSON.stringify([c.workspace,c.dataset,c.sender,c.receiver]);
const resultKey=(id:string)=>"physical:receipt:"+id;
const generationKey=(c:PhysicalChain,g:number)=>"physical:generation:"+JSON.stringify([c.workspace,c.dataset,c.sender,c.receiver,g]);
const objectKey=(c:PhysicalChain,id:string)=>"physical-delta/v1/"+c.graphId+"/"+id;
const eq=(a:unknown,b:unknown)=>JSON.stringify(a)===JSON.stringify(b);
export function createPhysicalAuthority(d:PhysicalAuthorityDeps){
 function exact(tx:Store,c:PhysicalChain):Head{const h=tx.get<Head>(slot(c));if(!h?.active||!eq(h.chain,chainOf(c)))throw deny();return h;}
 async function current(c:PhysicalChain){if(!chainValid(c)||await d.authorize(chainOf(c))!==true)throw deny();d.store.atomic(tx=>exact(tx,c));}
 async function proof(m:PhysicalDelta,id:string,action:"publish"|"receipt"|"physical_delta_read",credential:unknown){if(await d.authenticate(m.sender,JSON.stringify({action,workspace:m.workspace,actor_node:m.sender,manifestSHA256:id}),credential)!==true)throw deny();await current(m);if(d.maxBytes&&m.cipherBytes>await d.maxBytes(chainOf(m)))throw deny();}
 async function initialize(c:PhysicalChain,ownerProof:unknown){
  const canonical=chainOf(c);if(!eq(c,canonical)||!chainValid(canonical)||await d.approveRoot(canonical,ownerProof)!==true||await d.authorize(canonical)!==true)throw deny();
  d.store.atomic(tx=>{if(tx.get(slot(canonical)))throw deny();tx.put(slot(canonical),{chain:canonical,generation:1,receiptSHA256:canonical.rootReceiptSHA256,active:true} satisfies Head)});
 }
 // Idempotent enrolled bootstrap: no caller-chosen policy is installed.
 async function ensureInitialized(c:PhysicalChain,credential:unknown){
  const canonical=orderedPhysicalRPCChain(c),id=await digest(enc.encode(JSON.stringify(canonical)));
  c=canonical;
  if(await d.authenticate(c.sender,JSON.stringify({action:"initialize_physical_delta",workspace:c.workspace,actor_node:c.sender,manifestSHA256:id}),credential)!==true)throw deny();
  // A reviewed combined verifier checks the same root and current policy
  // in one call. Unrelated generic authorities still require both checks.
  const allowed=d.authorizeRootAndCurrent
   ?await d.authorizeRootAndCurrent(c,credential)===true
   :await d.approveRoot(c,credential)===true&&await d.authorize(c)===true;
  if(!allowed)throw deny();
  return d.store.atomic(tx=>{
   const existing=tx.get<Head>(slot(c));
   if(existing){const h=exact(tx,c);return {generation:h.generation,receiptSHA256:h.receiptSHA256};}
   tx.put(slot(c),{chain:canonical,generation:1,receiptSHA256:c.rootReceiptSHA256,active:true} satisfies Head);
   return {generation:1,receiptSHA256:c.rootReceiptSHA256};
  });
 }
 async function status(c:PhysicalChain,credential:unknown){
  c=orderedPhysicalRPCChain(c);
  const id=await digest(enc.encode(JSON.stringify(c)));
  if(await d.authenticate(c.sender,JSON.stringify({action:"physical_delta_status",workspace:c.workspace,actor_node:c.sender,manifestSHA256:id}),credential)!==true)throw deny();
  await current(c);
  return d.store.atomic(tx=>{const h=exact(tx,c);return {generation:h.generation,receiptSHA256:h.receiptSHA256};});
 }
 // Storage leases are independent of HTTP authorization and bound to
 // exactly one pending or committed ciphertext. They never grant list/delete.
 function checkStorageManifest(m:PhysicalDelta,id:string,read:boolean){
  return d.store.atomic(tx=>{
   const h=exact(tx,m),old=tx.get<Committed>(resultKey(id));
   if(read){if(!old||!eq(old.manifest,m))throw deny();}
   else if(h.pending!==id||h.generation+1!==m.generation||h.receiptSHA256!==m.previousReceiptSHA256)throw deny();
   return true;
  });
 }
 async function authorizedStorage(raw:string,operation:"publish"|"read"){
  const m=parsePhysicalManifest(raw),id=await digest(enc.encode(raw));
  await current(m);
  if(d.maxBytes&&m.cipherBytes>await d.maxBytes(chainOf(m)))throw deny();
  return checkStorageManifest(m,id,operation==="read");
 }
 async function next(c:PhysicalChain,generation:number,credential:unknown){
  c=orderedPhysicalRPCChain(c);
  if(!Number.isSafeInteger(generation)||generation<2||generation>physicalGenerationLimit)throw deny();
  const id=await digest(enc.encode(JSON.stringify({chain:c,generation})));
  if(await d.authenticate(c.receiver,JSON.stringify({action:"physical_delta_next",workspace:c.workspace,actor_node:c.receiver,manifestSHA256:id}),credential)!==true)throw deny();
  await current(c);
  return d.store.atomic(tx=>{
   const h=exact(tx,c);
   if(generation>h.generation+1)throw deny();
   if(generation===h.generation+1)return null;
   const ref=tx.get<string>(generationKey(c,generation)),r=ref&&tx.get<Committed>(resultKey(ref));
   if(!r||!eq(chainOf(r.manifest),c)||r.manifest.generation!==generation)throw deny();
   return {manifest:JSON.stringify(r.manifest),receipt:r.receipt};
  });
 }
 async function download(raw:string,credential:unknown){
  const m=parsePhysicalManifest(raw),id=await digest(enc.encode(raw));
  await proof(m,id,"physical_delta_read",credential);
  if(!d.readAndVerify)throw deny();
  checkStorageManifest(m,id,true);
  const out=await d.readAndVerify(objectKey(m,id),m);
  if(!(out instanceof Uint8Array)||out.length!==m.cipherBytes||await digest(out)!==m.cipherSHA256)throw deny();
  await current(m);
  checkStorageManifest(m,id,true);
  return out;
 }
 // Called only by a separately authorized revocation service; permanent fence.
 function revoke(c:PhysicalChain){d.store.atomic(tx=>{const h=exact(tx,c);tx.put(slot(c),{...h,active:false})});}
 function reserve(m:PhysicalDelta,id:string){return d.store.atomic(tx=>{const h=exact(tx,m), prior=tx.get<Committed>(resultKey(id));if(prior){if(!eq(prior.manifest,m))throw deny();return prior.receipt;}if(h.generation+1!==m.generation||h.receiptSHA256!==m.previousReceiptSHA256||(h.pending&&h.pending!==id))throw deny();tx.put(slot(m),{...h,pending:id});return null;});}
 async function getReceipt(raw:string,credential:unknown){const m=parsePhysicalManifest(raw),id=await digest(enc.encode(raw));await proof(m,id,"receipt",credential);return d.store.atomic(tx=>{const h=exact(tx,m);const prior=tx.get<Committed>(resultKey(id));if(prior){if(!eq(prior.manifest,m))throw deny();return prior.receipt;}if(h.generation+1!==m.generation||h.receiptSHA256!==m.previousReceiptSHA256||(h.pending&&h.pending!==id))throw deny();return null;});}
 async function publish(raw:string,body:Uint8Array,credential:unknown):Promise<Receipt>{
  const m=parsePhysicalManifest(raw),id=await digest(enc.encode(raw));await proof(m,id,"publish",credential);
  if(!(body instanceof Uint8Array)||body.byteLength!==m.cipherBytes||await digest(body)!==m.cipherSHA256)throw deny();
  const exactBody=body.slice(); // caller cannot change after hash check during awaits
  if(await digest(exactBody)!==m.cipherSHA256)throw deny();
  const prior=reserve(m,id);if(prior)return prior;
  // Names are opaque metadata digests, not user paths or dataset plaintext.
  const object=objectKey(m,id);
  await current(m);
  const evidence=await d.storeAndVerify(object,exactBody,m);
  const expected={object,cipherBytes:m.cipherBytes,cipherSHA256:m.cipherSHA256,verified:true};
  const fields=Object.keys(expected) as (keyof StorageEvidence)[];
  if(!evidence||typeof evidence!=="object"||Array.isArray(evidence)||
    Object.keys(evidence).length!==fields.length||
    !fields.every(k=>Object.hasOwn(evidence,k)&&evidence[k]===expected[k]))throw deny();
  await current(m);
  // No plaintext hash, database bytes, keys or tokens in receipt.
  const bodyToSign=physicalReceiptBody(id,m);
  const signature=await d.sign(bodyToSign);
  if(typeof signature!=="string"||signature.length>1024||!signature||await d.verifySignature(bodyToSign,signature)!==true)throw deny();
  await current(m);
  const receipt={body:bodyToSign,signature},receiptSHA256=await digest(enc.encode(JSON.stringify(receipt)));
  return d.store.atomic(tx=>{const h=exact(tx,m),old=tx.get<Committed>(resultKey(id));if(old){if(!eq(old.manifest,m))throw deny();return old.receipt;}if(h.pending!==id||h.generation+1!==m.generation||h.receiptSHA256!==m.previousReceiptSHA256)throw deny();tx.put(resultKey(id),{manifest:m,receipt,receiptSHA256} satisfies Committed);tx.put(generationKey(m,m.generation),id);tx.put(slot(m),{chain:h.chain,generation:m.generation,receiptSHA256,active:true} satisfies Head);return receipt;});
 }
 return {initialize,ensureInitialized,status,revoke,getReceipt,publish,authorizedStorage,next,download};
}
