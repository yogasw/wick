// Shared workspace key release (Stage 2). Every approved device holds the SAME
// workspace recovery key, so it opens every workspace-recovery envelope (each
// baseline/delta data key) itself: no per-recipient rewrap per baseline.
// The seed travels HPKE-sealed to the device's enrolled Join recovery key,
// for transport only. Same suite as the existing chunk-keyset rewrap.
import {CipherSuite,HkdfSha256,Aes256Gcm} from "@hpke/core";
import {XWing} from "@hpke/hybridkem-x-wing";

const kem=new XWing(), suite=new CipherSuite({kem,kdf:new HkdfSha256(),aead:new Aes256Gcm()});
export const workspaceKeyDomain="wick/control-plane/workspace-key-release/v1\u0000";
/** Everything the sealed key is bound to; the device checks the same tuple. */
export type WorkspaceKeyBinding={workspace:string;recipientNode:string;recipientRecoveryFingerprint:string;
  workspaceRecoveryFingerprint:string;epoch:number};
const hash=/^[a-f0-9]{64}$/u,id=/^[A-Za-z0-9_-]{1,64}$/u;
export function workspaceKeyInfo(b:WorkspaceKeyBinding){
  if(!id.test(b.workspace)||!id.test(b.recipientNode)||!hash.test(b.recipientRecoveryFingerprint)||
    !hash.test(b.workspaceRecoveryFingerprint)||b.recipientRecoveryFingerprint===b.workspaceRecoveryFingerprint||
    !Number.isSafeInteger(b.epoch)||b.epoch<1)throw Error("workspace_key_binding_invalid");
  return new TextEncoder().encode(workspaceKeyDomain+JSON.stringify([b.workspace,b.recipientNode,
    b.recipientRecoveryFingerprint,b.workspaceRecoveryFingerprint,b.epoch]));
}
const sha=async(b:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",b)),x=>x.toString(16).padStart(2,"0")).join("");
/** Seals the 32-byte workspace seed to the recipient; checks seed ⇔ pinned public first. */
export async function sealWorkspaceKey(seed:Uint8Array,workspacePublic:Uint8Array,recipientPublic:Uint8Array,b:WorkspaceKeyBinding){
  const info=workspaceKeyInfo(b);
  if(seed.length!==32||await sha(workspacePublic)!==b.workspaceRecoveryFingerprint||
    await sha(recipientPublic)!==b.recipientRecoveryFingerprint)throw Error("workspace_key_pin_mismatch");
  const exact=Uint8Array.from(seed);
  try{
    const pair=await kem.generateKeyPairDerand(exact),derived=new Uint8Array(await kem.serializePublicKey(pair.publicKey));
    if(derived.length!==workspacePublic.length||!derived.every((v,i)=>v===workspacePublic[i]))throw Error("workspace_key_pin_mismatch");
    const sealed=await suite.seal({recipientPublicKey:await kem.deserializePublicKey(recipientPublic),info},exact);
    const enc=new Uint8Array(sealed.enc),ct=new Uint8Array(sealed.ct),out=new Uint8Array(enc.length+ct.length);
    out.set(enc);out.set(ct,enc.length);return out;
  }finally{exact.fill(0);}
}
/** Device-side counterpart (used by tests; the Go node mirrors it). */
export async function openWorkspaceKey(sealed:Uint8Array,recipientSeed:Uint8Array,b:WorkspaceKeyBinding){
  const pair=await kem.generateKeyPairDerand(Uint8Array.from(recipientSeed));
  return new Uint8Array(await suite.open({recipientKey:pair.privateKey,info:workspaceKeyInfo(b),
    enc:sealed.slice(0,kem.encSize)},sealed.slice(kem.encSize)));
}
