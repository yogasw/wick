// Public pin bundle only. The owner-selected Gate token itself carries the
// exact signed decision and verification pins; it never carries private keys.
import type {DatabaseJoinDecision} from './database-join.ts';
import {bytes,encode} from './auth.ts';
const enc=new TextEncoder();
export type JoinBootstrapPins={joinPublicDER:string,ownerPublicDER:string,receiptPublicDER:string,remotePublicDER:string};
export type JoinBootstrapToken={decision:DatabaseJoinDecision,pins:JoinBootstrapPins};
const fields=(v:unknown,ks:string[])=>!!v&&typeof v==='object'&&!Array.isArray(v)&&Object.keys(v).length===ks.length&&ks.every(k=>Object.hasOwn(v,k));
export async function joinBootstrapToken(raw:string|undefined,decision:DatabaseJoinDecision):Promise<JoinBootstrapToken|null>{
 try{
  if(!raw||raw.length>2048||decision.strategy!=='logical-merge')return null;
  const p=JSON.parse(raw) as JoinBootstrapPins;
  if(!fields(p,['joinPublicDER','ownerPublicDER','receiptPublicDER','remotePublicDER']))return null;
  const values=[p.joinPublicDER,p.ownerPublicDER,p.receiptPublicDER,p.remotePublicDER];
  if(new Set(values).size!==4||values.some(x=>typeof x==='string'&&x.length>256))return null;
  const pins=await Promise.all(values.map(async x=>{if(typeof x!=='string'||!/^[A-Za-z0-9_-]+$/u.test(x))throw Error('pin');const b=bytes(x);if(encode(b)!==x)return Promise.reject(Error('pin'));return crypto.subtle.importKey('spki',b,{name:'ECDSA',namedCurve:'P-256'},false,['verify']);}));
  const input=enc.encode(JSON.stringify(['wick-database-join-v1',decision.workspace,decision.sourceNode,decision.dataset,decision.strategy,decision.graphId,decision.ticketHash,decision.expiresAt,decision.manifestDigest,decision.receiptDigest,decision.generation,decision.keyEpoch]));
  if(await crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},pins[0],bytes(decision.signature),input)!==true)return null;
  const canonical={workspace:decision.workspace,sourceNode:decision.sourceNode,dataset:decision.dataset,strategy:decision.strategy,manifestDigest:decision.manifestDigest,receiptDigest:decision.receiptDigest,generation:decision.generation,keyEpoch:decision.keyEpoch,graphId:decision.graphId,ticketHash:decision.ticketHash,expiresAt:decision.expiresAt,signature:decision.signature};
  return {decision:canonical,pins:{joinPublicDER:p.joinPublicDER,ownerPublicDER:p.ownerPublicDER,receiptPublicDER:p.receiptPublicDER,remotePublicDER:p.remotePublicDER}};
 }catch{return null;}
}

// Baseline-owner signed public delegation for an already trusted source.
export type SourceJoinResume={recipientNode:string,recipientFingerprint:string,recoveryFingerprint:string};
export type SourceJoinTrustClaims={decision:DatabaseJoinDecision,pins:JoinBootstrapPins,sourceRecoveryFingerprint:string,origin:string,issuedAt:number,expiresAt:number,resume?:SourceJoinResume};
export type SignedSourceJoinTrust={claims:SourceJoinTrustClaims,signature:string};
