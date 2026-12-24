// This signer never accepts an arbitrary digest/sign operation. Only a
// dedicated, exact, consumed owner passkey approval can sign/register mapping.
import {verifyOwner,sameOriginMutation,fetchAccessKeys,digest} from '../worker/src/auth.ts';
import type {FetchKeys} from '../worker/src/auth.ts';
import type {WorkerEnv} from '../worker/src/types.ts';
import {canonicalMappingProposal,mappingProposalDigest} from './logical-mapping-registry.ts';
import type {SignedMappingApproval} from './logical-mapping-registry.ts';
import {goJSON} from './logical-apply-permit.ts';
const enc=new TextEncoder();
interface Env extends WorkerEnv{
 LOGICAL_MAPPING_OWNER_SIGNER_ENABLED?:string;
 JOIN_PASSKEY_REQUIRED?:string;
 LOGICAL_SYNC_GRAPH_ID?:string;
 LOGICAL_OWNER_POLICY_SIGNING_JWK?:string;
 LOGICAL_RECEIPT_PUBLIC_JWK?:string;
 LOGICAL_REMOTE_APPLY_PUBLIC_JWK?:string;
 LOGICAL_MAPPING_MANAGER?:{register(approval:SignedMappingApproval):Promise<{node:string,status:string}>};
 LOGICAL_MAPPING_AUTHORIZATION?:{consume(nonce:string,proposalDigest:string,jwtDigest:string):Promise<boolean>};
 SYNC_NODE_IDENTITY?:{isProofRegisteredAndNotRevoked(workspace:string,node:string):Promise<boolean>};
}
const fields=(v:unknown,k:string[])=>!!v&&typeof v==='object'&&!Array.isArray(v)&&Object.keys(v).length===k.length&&k.every(x=>Object.hasOwn(v,x));
async function fingerprint(key:CryptoKey){const b=await crypto.subtle.exportKey('spki',key);if(!(b instanceof ArrayBuffer))throw Error('mapping_signer_denied');return Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',b)),x=>x.toString(16).padStart(2,'0')).join('');}
async function pin(raw:string){const j=JSON.parse(raw) as JsonWebKey;if(j.kty!=='EC'||j.crv!=='P-256'||!j.x||!j.y||j.d)throw Error('mapping_signer_denied');return crypto.subtle.importKey('jwk',{kty:j.kty,crv:j.crv,x:j.x,y:j.y},{name:'ECDSA',namedCurve:'P-256'},true,['verify']);}
export async function signMappingApproval(proposal:unknown,proof:unknown,nonce:unknown,env:Env,{now=Date.now,fetchKeys=fetchAccessKeys}:{now?:()=>number,fetchKeys?:FetchKeys}={}):Promise<SignedMappingApproval|null>{
 try{
  if(env.LOGICAL_MAPPING_OWNER_SIGNER_ENABLED!=='true'||!env.WORKSPACE_ID||!env.LOGICAL_SYNC_GRAPH_ID||!env.LOGICAL_OWNER_POLICY_SIGNING_JWK||!env.LOGICAL_RECEIPT_PUBLIC_JWK||!env.LOGICAL_REMOTE_APPLY_PUBLIC_JWK||!env.LOGICAL_MAPPING_MANAGER||!env.LOGICAL_MAPPING_AUTHORIZATION||!env.SYNC_NODE_IDENTITY||typeof nonce!=='string'||!/^[A-Za-z0-9_-]{43}$/u.test(nonce)||!fields(proof,['jwt','origin']))return null;
  const {jwt,origin}=proof as {jwt:string,origin:string};
  if(typeof jwt!=='string'||jwt.length>16384||origin!==env.DASHBOARD_ORIGIN)return null;
  const req=new Request(origin,{headers:{'cf-access-jwt-assertion':jwt,origin}});
  // In passkey Join mode, exact one-use mapping authorization below provides
  // freshness; valid Access signature, actor and expiry remain mandatory.
  const access=async()=>sameOriginMutation(req,env)&&await verifyOwner(req,env,{now,fetchKeys,...(env.JOIN_PASSKEY_REQUIRED==="true"?{}:{maxTokenAgeSeconds:60})})===env.ACCESS_OWNER_SUB;
  if(!await access())return null;
  const p=canonicalMappingProposal(proposal,env.WORKSPACE_ID),a=p.approval;
  if(a.graph!==env.LOGICAL_SYNC_GRAPH_ID||await env.SYNC_NODE_IDENTITY.isProofRegisteredAndNotRevoked(a.workspace,a.node)!==true)return null;
  const j=JSON.parse(env.LOGICAL_OWNER_POLICY_SIGNING_JWK) as JsonWebKey;
  if(j.kty!=='EC'||j.crv!=='P-256'||!j.x||!j.y||!j.d)return null;
  const pub=await pin(JSON.stringify({kty:j.kty,crv:j.crv,x:j.x,y:j.y}));
  const receipt=await pin(env.LOGICAL_RECEIPT_PUBLIC_JWK),remote=await pin(env.LOGICAL_REMOTE_APPLY_PUBLIC_JWK);
  if(a.receiptFingerprint!==await fingerprint(receipt)||a.remoteFingerprint!==await fingerprint(remote)||new Set([await fingerprint(pub),a.grantFingerprint,a.receiptFingerprint,a.remoteFingerprint]).size!==4)return null;
  if(!await access()||await env.LOGICAL_MAPPING_AUTHORIZATION.consume(nonce,await mappingProposalDigest(p),await digest(jwt))!==true)return null;
  if(!await access()||await env.SYNC_NODE_IDENTITY.isProofRegisteredAndNotRevoked(a.workspace,a.node)!==true)return null;
  const key=await crypto.subtle.importKey('jwk',j,{name:'ECDSA',namedCurve:'P-256'},false,['sign']);
  const raw=new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},key,enc.encode('wick/replica-owner-policy/v1\0'+goJSON(a))));
  if(raw.length!==64)return null;
  const signed={approval:a,signature:btoa(String.fromCharCode(...raw)).replace(/\+/g,'-').replace(/\//g,'_').replace(/=+$/,''),grantPublicDER:p.grantPublicDER,recoveryPublic:p.recoveryPublic};
  const saved=await env.LOGICAL_MAPPING_MANAGER.register(signed);
  if(saved?.node!==a.node||!['registered','already_registered'].includes(saved.status)||!await access())return null;
  return signed;
 }catch{return null;}
}
export type LogicalMappingSignerEnv=Env;
