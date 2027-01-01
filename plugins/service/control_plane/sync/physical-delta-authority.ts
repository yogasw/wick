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
 // Read-only mirrors (Stage 2 follower): an approved, live Join recipient
 // that holds the shared workspace key may read the source's signed deltas.
 mirrorReader?:(workspace:string,actor:string,chain:PhysicalChain)=>Promise<boolean>;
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
export const physicalPolicyStorageKey=(c:PhysicalChain)=>"physical:policy:"+JSON.stringify([c.workspace,c.dataset,c.sender,c.receiver]);
// Synchronous same-DO fence used only after full independent rebaseline
// approval verification. Pending writes, revocation, head or policy change
// invalidate staged transfer without an expensive remote owner proof per chunk.
export function readPhysicalRebaselineFence(tx:Store,c:PhysicalChain){
 const h=tx.get<Head>(slot(c)),policy=tx.get<unknown>(physicalPolicyStorageKey(c));
 if(!h||h.active!==true||h.pending||!eq(h.chain,chainOf(c))||!Number.isSafeInteger(h.generation)||h.generation<1||
   h.generation>physicalGenerationLimit||!hash.test(h.receiptSHA256)||!policy||!physicalActivationReady(tx,c))throw deny();
 return {generation:h.generation,receiptSHA256:h.receiptSHA256,policy};
}
const physicalActivationKey=(c:PhysicalChain)=>"physical:rebaseline:active:"+JSON.stringify([c.workspace,c.dataset,c.sender,c.receiver]);
const archivedPhysicalKey=(c:PhysicalChain)=>"physical:rebaseline:archive:"+JSON.stringify(chainOf(c));
const physicalFreezeKey=(c:PhysicalChain)=>"physical:rebaseline:freeze:"+JSON.stringify([c.workspace,c.dataset,c.sender,c.receiver]);
export function freezePhysicalRebaseline(tx:Store,c:PhysicalChain,operationId:string,expected:
  ReturnType<typeof readPhysicalRebaselineFence>){
 if(!hash.test(operationId)||!eq(readPhysicalRebaselineFence(tx,c),expected))throw deny();
 const record={chain:chainOf(c),operationId},old=tx.get<unknown>(physicalFreezeKey(c));
   if(old!==undefined&&!eq(old,record))throw deny();
   if(old===undefined)tx.put(physicalFreezeKey(c),record);
}
export function releasePhysicalRebaselineFreeze(tx:Store,c:PhysicalChain,operationId:string){
 const old=tx.get<unknown>(physicalFreezeKey(c));
   if(old===undefined)return;
 if(!eq(old,{chain:chainOf(c),operationId}))throw deny();
   tx.remove(physicalFreezeKey(c));
}
type PhysicalActivation={operationId:string;
    chain:PhysicalChain;
    finalized:boolean};
// Same-DO transaction only. The caller has independently verified the exact
// signed activation, staged baseline and signed new physical policy. Old
// immutable receipt/index data is never deleted, and old writes are fenced.
export function applyPhysicalRebaselineCAS(tx:Store,old:PhysicalChain,expected:
  ReturnType<typeof readPhysicalRebaselineFence>,next:PhysicalChain,newPolicy:unknown,operationId:string){
 const current=readPhysicalRebaselineFence(tx,old);
 if(!eq(current,expected)||slot(old)!==slot(next)||eq(old,next)||!chainValid(next)||
   next.rootReceiptSHA256===old.rootReceiptSHA256||next.keyId===old.keyId||next.keyEpoch<=old.keyEpoch||
   next.policyEpoch<=old.policyEpoch||!hash.test(operationId)||tx.get(archivedPhysicalKey(old))!==undefined||
   !physicalActivationReady(tx,old)||!eq(tx.get(physicalFreezeKey(old)),{chain:chainOf(old),operationId}))throw deny();
 const oldHead=tx.get<Head>(slot(old))!;
 tx.put(archivedPhysicalKey(old),{head:oldHead,policy:expected.policy});
 tx.put(slot(next),{chain:chainOf(next),generation:1,receiptSHA256:next.rootReceiptSHA256,active:true} satisfies Head);
 tx.put(physicalPolicyStorageKey(next),newPolicy);
 tx.put(physicalActivationKey(next),{operationId,chain:chainOf(next),finalized:
     false} satisfies PhysicalActivation);
   releasePhysicalRebaselineFreeze(tx,old,operationId);
}
export function finalizePhysicalRebaselineCAS(tx:Store,c:PhysicalChain,operationId:string){
 const a=tx.get<PhysicalActivation>(physicalActivationKey(c)),head=tx.get<Head>(slot(c));
 if(!a||a.operationId!==operationId||!eq(a.chain,chainOf(c))||!head?.active||!eq(head.chain,chainOf(c)))throw deny();
 if(!a.finalized)tx.put(physicalActivationKey(c),{...a,finalized:true});
}
export function physicalActivationReady(tx:Store,c:PhysicalChain){
 const a=tx.get<PhysicalActivation>(physicalActivationKey(c));
   return !a||(a.finalized&&eq(a.chain,chainOf(c)));
}
const resultKey=(id:string)=>"physical:receipt:"+id;
const legacyGenerationKey=(c:PhysicalChain,g:number)=>"physical:generation:"+JSON.stringify([c.workspace,c.dataset,c.sender,c.receiver,g]);
// A generation belongs to one exact receipt chain, not to the mutable
// device/dataset slot. Keep a non-overwriting legacy alias during the
// existing single-root rollout for backward-compatible recovery.
const generationKey=(c:PhysicalChain,g:number)=>"physical:generation:v2:"+JSON.stringify([chainOf(c),g]);
const objectKey=(c:PhysicalChain,id:string)=>"physical-delta/v1/"+c.graphId+"/"+id;
const eq=(a:unknown,b:unknown)=>JSON.stringify(a)===JSON.stringify(b);
type GenerationResult={id:string,committed:Committed};
function indexedGeneration(tx:Store,c:PhysicalChain,g:number,key:string):GenerationResult|undefined {
 const id=tx.get<unknown>(key);
 if(id===undefined)return undefined;
 if(typeof id!=="string"||!hash.test(id))throw deny();
 const committed=tx.get<Committed>(resultKey(id));
 if(!committed||!committed.manifest||!committed.receipt)throw deny();
 const manifest=parsePhysicalManifest(JSON.stringify(committed.manifest));
 // Legacy indexes can legitimately name an older root of this tuple. A
 // pointer to another tuple/generation or a malformed result is corruption.
 if(slot(manifest)!==slot(c)||manifest.generation!==g||
   committed.receipt.body!==physicalReceiptBody(id,manifest))throw deny();
 return {id,committed};
}
function committedGeneration(tx:Store,c:PhysicalChain,g:number):GenerationResult|undefined {
 const current=indexedGeneration(tx,c,g,generationKey(c,g));
 if(current&&!eq(chainOf(current.committed.manifest),chainOf(c)))throw deny();
 const legacy=indexedGeneration(tx,c,g,legacyGenerationKey(c,g));
 const applicable=legacy&&eq(chainOf(legacy.committed.manifest),chainOf(c))?legacy:undefined;
 if(current&&applicable&&current.id!==applicable.id)throw deny();
 // Do not migrate on reads: an older deployment may still need the
 // historical index, and removing it would destroy its recovery path.
 return current??applicable;
}

export function createPhysicalAuthority(d:PhysicalAuthorityDeps){
 function exact(tx:Store,c:PhysicalChain):Head{const h=tx.get<Head>(slot(c));
     if(!h?.active||!eq(h.chain,chainOf(c))||!physicalActivationReady(tx,c))throw deny();
     return h;}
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
 // Trusted same-authority read for a proposed rebaseline, never a machine
 // authentication substitute. Pending generation or inconsistent receipt
 // prevents rotation; this does not mutate any state or expose ciphertext.
 async function rebaselineHeadWithEvidence(c:PhysicalChain,checkCurrent:(c:PhysicalChain)=>Promise<void>){
  c=orderedPhysicalRPCChain(c);
  await checkCurrent(c);
  const read=()=>d.store.atomic(tx=>{
   const h=exact(tx,c);
   if(h.pending||!Number.isSafeInteger(h.generation)||h.generation<1||h.generation>physicalGenerationLimit||
     !hash.test(h.receiptSHA256))throw deny();
   if(h.generation===1){if(h.receiptSHA256!==c.rootReceiptSHA256)throw deny();
       return {generation:h.generation,receiptSHA256:h.receiptSHA256,committed:null};}
   const indexed=committedGeneration(tx,c,h.generation);
   if(!indexed||indexed.committed.receiptSHA256!==h.receiptSHA256)throw deny();
   return {generation:h.generation,receiptSHA256:h.receiptSHA256,committed:indexed.committed};
  });
  const first=read();
  if(first.committed&&(await digest(enc.encode(JSON.stringify(first.committed.receipt)))!==first.receiptSHA256||
    await d.verifySignature(first.committed.receipt.body,first.committed.receipt.signature)!==true))throw deny();
  await checkCurrent(c);
  if(!eq(read(),first))throw deny();
  return {generation:first.generation,receiptSHA256:first.receiptSHA256};
 }
 // Local trusted composition only; existing callers retain both full checks.
 async function rebaselineHead(c:PhysicalChain){return rebaselineHeadWithEvidence(c,current);}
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
 async function mirror(c:PhysicalChain,actor:string){
  if(actor===c.receiver)return;
  if(!d.mirrorReader||await d.mirrorReader(c.workspace,actor,chainOf(c))!==true)throw Error("physical_mirror_not_allowed");
 }
 async function next(c:PhysicalChain,generation:number,credential:unknown,actor:string=c.receiver){
  c=orderedPhysicalRPCChain(c);
  if(!Number.isSafeInteger(generation)||generation<2||generation>physicalGenerationLimit)throw deny();
  const id=await digest(enc.encode(JSON.stringify({chain:c,generation})));
  await mirror(c,actor);
  if(await d.authenticate(actor,JSON.stringify({action:"physical_delta_next",workspace:c.workspace,actor_node:actor,manifestSHA256:id}),credential)!==true)throw deny();
  await current(c);
  return d.store.atomic(tx=>{
   const h=exact(tx,c);
   if(generation>h.generation+1)throw deny();
   if(generation===h.generation+1)return null;
   const indexed=committedGeneration(tx,c,generation);
   if(!indexed)throw deny();
   return {manifest:JSON.stringify(indexed.committed.manifest),receipt:indexed.committed.receipt};
  });
 }
 async function download(raw:string,credential:unknown,actor?:string){
  const m=parsePhysicalManifest(raw),id=await digest(enc.encode(raw));
  if(actor!==undefined&&actor!==m.sender){
   await mirror(m,actor);
   if(await d.authenticate(actor,JSON.stringify({action:"physical_delta_read",workspace:m.workspace,actor_node:actor,manifestSHA256:id}),credential)!==true)throw deny();
   await current(m);
  }else await proof(m,id,"physical_delta_read",credential);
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
 function reserve(m:PhysicalDelta,id:string){return d.store.atomic(tx=>{const h=exact(tx,m), prior=
       tx.get<Committed>(resultKey(id));
       if(prior){if(!eq(prior.manifest,m))throw deny();
         return prior.receipt;
         }if(tx.get(physicalFreezeKey(m))!==undefined||h.generation+1!==m.generation||
       h.receiptSHA256!==m.previousReceiptSHA256||(h.pending&&h.pending!==id)||committedGeneration(tx,m,
       m.generation))throw deny();
       tx.put(slot(m),{...h,pending:id});
       return null;
       });}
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
  return d.store.atomic(tx=>{const h=exact(tx,m),old=tx.get<Committed>(resultKey(id));
      if(old){if(!eq(old.manifest,m))throw deny();
        return old.receipt;
        }if(h.pending!==id||h.generation+1!==m.generation||h.receiptSHA256!==m.previousReceiptSHA256||
      committedGeneration(tx,m,m.generation))throw deny();
      tx.put(resultKey(id),{manifest:m,receipt,receiptSHA256} satisfies Committed);
      tx.put(generationKey(m,m.generation),id);
   // Existing single-root deployments may roll back to the legacy reader.
   // Never overwrite a historical root's alias. Future root rotation must
   // explicitly stop writing legacy aliases before the new head is activated.
   const legacy=legacyGenerationKey(m,m.generation);
   if(tx.get(physicalActivationKey(m))===undefined&&tx.get(legacy)===undefined)tx.put(legacy,id);
   tx.put(slot(m),{chain:h.chain,generation:m.generation,receiptSHA256,active:true} satisfies Head);
     return receipt;
     });
 }
 return {initialize,ensureInitialized,status,rebaselineHead,rebaselineHeadWithEvidence,revoke,getReceipt,publish,authorizedStorage,next,download};
}
