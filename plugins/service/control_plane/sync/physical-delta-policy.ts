// Exact owner-approved physical-delta provisioning; no caller-provided grant.
import type {PhysicalChain} from './physical-delta-authority.ts';
import {canonicalPhysicalChain,physicalCipherLimit} from './physical-delta-authority.ts';

export type PhysicalDeltaPolicy = {
  chain:PhysicalChain;
  baselineManifestSHA256:string;
  baselineKeyId:string;
  baselineKeyEpoch:number;
  baselinePolicyEpoch:number;
  recoveryFingerprint:string;
  baselineEnvelopeSHA256:string;
  deltaEnvelopeSHA256:string;
  maxCipherBytes:number;
  issuedAt:number;
  expiresAt:number;
};
const deny=()=>Error('physical_delta_policy_denied');
const hash=/^[a-f0-9]{64}$/u;
const id=/^[A-Za-z0-9._-]{1,128}$/u;
const enc=new TextEncoder();
export const physicalPolicyDomain='wick/physical-delta-policy/v1\0';
export const physicalHex=async(value:string|Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',typeof value==='string'?enc.encode(value):value)),b=>b.toString(16).padStart(2,'0')).join('');
export const equalPhysical=(a:unknown,b:unknown)=>JSON.stringify(a)===JSON.stringify(b);
export function parsePhysicalPolicy(raw:unknown):PhysicalDeltaPolicy {
  if(!raw||typeof raw!=='object'||Array.isArray(raw))throw deny();
  const v=raw as PhysicalDeltaPolicy;
  const p:PhysicalDeltaPolicy={
    chain:canonicalPhysicalChain(v.chain),baselineManifestSHA256:v.baselineManifestSHA256,
    baselineKeyId:v.baselineKeyId,baselineKeyEpoch:v.baselineKeyEpoch,baselinePolicyEpoch:v.baselinePolicyEpoch,
    recoveryFingerprint:v.recoveryFingerprint,baselineEnvelopeSHA256:v.baselineEnvelopeSHA256,
    deltaEnvelopeSHA256:v.deltaEnvelopeSHA256,maxCipherBytes:v.maxCipherBytes,issuedAt:v.issuedAt,expiresAt:v.expiresAt,
  };
  if(!equalPhysical(raw,p)||p.chain.dataset!=='sqlite-db'||p.chain.sender!==p.chain.receiver||
    ![p.baselineManifestSHA256,p.recoveryFingerprint,p.baselineEnvelopeSHA256,p.deltaEnvelopeSHA256].every(x=>typeof x==='string'&&hash.test(x))||
    p.baselineEnvelopeSHA256===p.deltaEnvelopeSHA256||typeof p.baselineKeyId!=='string'||!id.test(p.baselineKeyId)||p.baselineKeyId===p.chain.keyId||
    !Number.isSafeInteger(p.baselineKeyEpoch)||p.baselineKeyEpoch<1||p.baselineKeyEpoch>0xffffffff||
    !Number.isSafeInteger(p.baselinePolicyEpoch)||p.baselinePolicyEpoch<1||
    !Number.isSafeInteger(p.maxCipherBytes)||p.maxCipherBytes<1024||p.maxCipherBytes>physicalCipherLimit||
    !Number.isSafeInteger(p.issuedAt)||p.issuedAt<1||!Number.isSafeInteger(p.expiresAt)||p.expiresAt<=p.issuedAt||
    p.expiresAt-p.issuedAt>30*24*60*60)throw deny();
  return p;
}
export async function importPhysicalPublic(raw:unknown):Promise<CryptoKey>{
  if(typeof raw!=='string'||raw.length>4096)throw deny();
  const p=JSON.parse(raw);
  if(Object.keys(p).length!==4||p.kty!=='EC'||p.crv!=='P-256'||![p.x,p.y].every(x=>typeof x==='string'&&/^[A-Za-z0-9_-]{43}$/u.test(x)))throw deny();
  return crypto.subtle.importKey('jwk',p,{name:'ECDSA',namedCurve:'P-256'},false,['verify']);
}
export function physicalSignature(raw:unknown){
  if(typeof raw!=='string'||!/^[A-Za-z0-9_-]{86}$/u.test(raw))throw deny();
  const b=Uint8Array.from(atob(raw.replace(/-/g,'+').replace(/_/g,'/')+'=='),c=>c.charCodeAt(0));
  if(b.length!==64||physicalSignatureText(b)!==raw)throw deny();
  return b;
}
export function physicalSignatureText(b:Uint8Array){
  return btoa(String.fromCharCode(...b)).replace(/\+/g,'-').replace(/\//g,'_').replace(/=+$/u,'');
}
export async function verifySignedPhysicalPolicy(raw:unknown,pin:unknown,now=Math.floor(Date.now()/1000)){
 if(!raw||typeof raw!=="object"||Array.isArray(raw)||Object.keys(raw).length!==2||!Object.hasOwn(raw,"policy")||!Object.hasOwn(raw,"signature"))throw deny();
 const r=raw as {policy:unknown,signature:unknown};
 const policy=parsePhysicalPolicy(r.policy),signature=physicalSignature(r.signature),key=await importPhysicalPublic(pin);
 if(now<policy.issuedAt||now>=policy.expiresAt||!await crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},key,signature,enc.encode(physicalPolicyDomain+JSON.stringify(policy))))throw deny();
 return policy;
}
