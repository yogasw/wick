// Private receipt-chain pilot for SINGLE-WRITER encrypted physical deltas.
// No public HTTP route, live bindings, shared database merge or default policy.
// The trusted caller must wire proof, policy, storage and signing independently.
import type {Store} from "../worker/src/types.ts";
const hash=/^[0-9a-f]{64}$/u, part=/^[A-Za-z0-9._-]{1,128}$/u;
const maxCipher=8*1024*1024;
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
 authenticate:(actor:string,intent:string,proof:unknown)=>Promise<boolean>;
 // The only holder of the immutable bucket. Conditional create, then exact
 // readback digest/length, not trust caller-provided metadata. No overwrite.
 storeAndVerify:(object:string,body:Uint8Array)=>Promise<StorageEvidence>;
 // Dedicated private signer signs exact canonical body and verifies returned signature.
 sign:(body:string)=>Promise<string>;
 verifySignature:(body:string,signature:string)=>Promise<boolean>;
}
type Head={chain:PhysicalChain,generation:number,receiptSHA256:string,active:boolean,pending?:string};
type Committed={manifest:PhysicalDelta,receipt:Receipt,receiptSHA256:string};
function chainOf(v:PhysicalChain):PhysicalChain {return {workspace:v.workspace,sender:v.sender,receiver:v.receiver,dataset:v.dataset,keyId:v.keyId,keyEpoch:v.keyEpoch,graphId:v.graphId,rootReceiptSHA256:v.rootReceiptSHA256,policyEpoch:v.policyEpoch}}
function chainValid(v:PhysicalChain){return [v.workspace,v.sender,v.receiver,v.dataset,v.keyId].every(s=>typeof s==="string"&&part.test(s))&&[v.rootReceiptSHA256,v.graphId].every(s=>typeof s==="string"&&hash.test(s))&&Number.isSafeInteger(v.keyEpoch)&&v.keyEpoch>0&&v.keyEpoch<=0xffffffff&&Number.isSafeInteger(v.policyEpoch)&&v.policyEpoch>0;}
function parse(raw:string):PhysicalDelta {
 if(typeof raw!=="string"||raw.length>4096)throw deny();
 const v=JSON.parse(raw);if(!v||typeof v!=="object"||Array.isArray(v))throw deny();const c=chainOf(v),m={...c,generation:v.generation,previousReceiptSHA256:v.previousReceiptSHA256,cipherBytes:v.cipherBytes,cipherSHA256:v.cipherSHA256};
 if(JSON.stringify(m)!==raw||!chainValid(c)||!hash.test(m.previousReceiptSHA256)||!hash.test(m.cipherSHA256)||!Number.isSafeInteger(m.generation)||m.generation<2||!Number.isSafeInteger(m.cipherBytes)||m.cipherBytes<1||m.cipherBytes>maxCipher)throw deny();
 return m;
}
const slot=(c:PhysicalChain)=>"physical:chain:"+JSON.stringify([c.workspace,c.dataset,c.sender,c.receiver]);
const resultKey=(id:string)=>"physical:receipt:"+id;
const eq=(a:unknown,b:unknown)=>JSON.stringify(a)===JSON.stringify(b);
export function createPhysicalAuthority(d:PhysicalAuthorityDeps){
 function exact(tx:Store,c:PhysicalChain):Head{const h=tx.get<Head>(slot(c));if(!h?.active||!eq(h.chain,chainOf(c)))throw deny();return h;}
 async function current(c:PhysicalChain){if(!chainValid(c)||await d.authorize(chainOf(c))!==true)throw deny();d.store.atomic(tx=>exact(tx,c));}
 async function proof(m:PhysicalDelta,id:string,action:"publish"|"receipt",credential:unknown){if(await d.authenticate(m.sender,JSON.stringify({action,workspace:m.workspace,actor_node:m.sender,manifestSHA256:id}),credential)!==true)throw deny();await current(m);}
 async function initialize(c:PhysicalChain,ownerProof:unknown){
  const canonical=chainOf(c);if(!eq(c,canonical)||!chainValid(canonical)||await d.approveRoot(canonical,ownerProof)!==true||await d.authorize(canonical)!==true)throw deny();
  d.store.atomic(tx=>{if(tx.get(slot(canonical)))throw deny();tx.put(slot(canonical),{chain:canonical,generation:1,receiptSHA256:canonical.rootReceiptSHA256,active:true} satisfies Head)});
 }
 // Called only by a separately authorized revocation service; permanent fence.
 function revoke(c:PhysicalChain){d.store.atomic(tx=>{const h=exact(tx,c);tx.put(slot(c),{...h,active:false})});}
 function reserve(m:PhysicalDelta,id:string){return d.store.atomic(tx=>{const h=exact(tx,m), prior=tx.get<Committed>(resultKey(id));if(prior){if(!eq(prior.manifest,m))throw deny();return prior.receipt;}if(h.generation+1!==m.generation||h.receiptSHA256!==m.previousReceiptSHA256||(h.pending&&h.pending!==id))throw deny();tx.put(slot(m),{...h,pending:id});return null;});}
 async function getReceipt(raw:string,credential:unknown){const m=parse(raw),id=await digest(enc.encode(raw));await proof(m,id,"receipt",credential);return d.store.atomic(tx=>{const h=exact(tx,m);const prior=tx.get<Committed>(resultKey(id));if(prior){if(!eq(prior.manifest,m))throw deny();return prior.receipt;}if(h.generation+1!==m.generation||h.receiptSHA256!==m.previousReceiptSHA256||(h.pending&&h.pending!==id))throw deny();return null;});}
 async function publish(raw:string,body:Uint8Array,credential:unknown):Promise<Receipt>{
  const m=parse(raw),id=await digest(enc.encode(raw));await proof(m,id,"publish",credential);
  if(!(body instanceof Uint8Array)||body.byteLength!==m.cipherBytes||await digest(body)!==m.cipherSHA256)throw deny();
  const exactBody=body.slice(); // caller cannot change after hash check during awaits
  if(await digest(exactBody)!==m.cipherSHA256)throw deny();
  const prior=reserve(m,id);if(prior)return prior;
  // Names are opaque metadata digests, not user paths or dataset plaintext.
  const object="physical-delta/v1/"+m.graphId+"/"+id;
  await current(m);
  const evidence=await d.storeAndVerify(object,exactBody);
  if(!eq(evidence,{object,cipherBytes:m.cipherBytes,cipherSHA256:m.cipherSHA256,verified:true}))throw deny();
  await current(m);
  // No plaintext hash, database bytes, keys or tokens in receipt.
  const bodyToSign=JSON.stringify(["wick-physical-delta-receipt-v1",id,m.workspace,m.sender,m.receiver,m.dataset,m.keyId,m.keyEpoch,m.graphId,m.policyEpoch,m.rootReceiptSHA256,m.previousReceiptSHA256,m.generation,m.cipherBytes,m.cipherSHA256]);
  const signature=await d.sign(bodyToSign);
  if(typeof signature!=="string"||signature.length>1024||!signature||await d.verifySignature(bodyToSign,signature)!==true)throw deny();
  await current(m);
  const receipt={body:bodyToSign,signature},receiptSHA256=await digest(enc.encode(JSON.stringify(receipt)));
  return d.store.atomic(tx=>{const h=exact(tx,m),old=tx.get<Committed>(resultKey(id));if(old){if(!eq(old.manifest,m))throw deny();return old.receipt;}if(h.pending!==id||h.generation+1!==m.generation||h.receiptSHA256!==m.previousReceiptSHA256)throw deny();tx.put(resultKey(id),{manifest:m,receipt,receiptSHA256} satisfies Committed);tx.put(slot(m),{chain:h.chain,generation:m.generation,receiptSHA256,active:true} satisfies Head);return receipt;});
 }
 return {initialize,revoke,getReceipt,publish};
}
