import {verifyOwner,sameOriginMutation,fetchAccessKeys,digest,bytes,encode} from '../worker/src/auth.ts';
import type {WorkerEnv} from '../worker/src/types.ts';
import type {FetchKeys} from '../worker/src/auth.ts';
import {canonicalBaselineProposal,baselineProposalDigest} from './baseline-policy-contract.ts';
export interface BaselineSignerEnv extends WorkerEnv {
 BASELINE_POLICY_SIGNER_ENABLED?:string; BASELINE_POLICY_SIGNING_PRIVATE_JWK?:string;
 BASELINE_POLICY_OWNER_FINGERPRINT?:string; BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT?:string;
 SYNC_AUTHORITY_STATUS_MODE?:string; SYNC_AUTHORITY_GRAPH_ID?:string;
 BASELINE_POLICY_DEVICE_PIN?:string;
 BASELINE_POLICY_ELIGIBILITY?:{eligible(probe:unknown):Promise<boolean>};
 BASELINE_POLICY_AUTHORIZATION?:{consume(nonce:string,proposalDigest:string,jwtDigest:string):Promise<boolean>};
}
const enc=new TextEncoder(),deny=()=>Error('baseline_policy_signer_denied');
const exact=(v:unknown,keys:string[])=>v!==null&&typeof v==='object'&&!Array.isArray(v)&&Object.keys(v).length===keys.length&&keys.every(k=>Object.hasOwn(v,k));
const canonical32=(s:unknown):s is string=>typeof s==='string'&&/^[A-Za-z0-9_-]{43}$/u.test(s)&&encode(bytes(s))===s&&bytes(s).length===32;
function base64(data:Uint8Array){return btoa(String.fromCharCode(...data));}
function derPart(b:Uint8Array){let i=0;while(i<b.length-1&&b[i]===0)i++;const m=b.subarray(i);return [2,m.length+((m[0]&128)?1:0),...((m[0]&128)?[0]:[]),...m];}
async function signed(key:CryptoKey,domain:string,obj:unknown){const raw=new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},key,enc.encode(domain+JSON.stringify(obj))));if(raw.length!==64)throw deny();const r=derPart(raw.subarray(0,32)),s=derPart(raw.subarray(32));return base64(Uint8Array.from([0x30,r.length+s.length,...r,...s]));}
export async function signBaselinePolicy(proposal:unknown,proof:unknown,nonce:unknown,env:BaselineSignerEnv,{now=Date.now,fetchKeys=fetchAccessKeys}:{now?:()=>number,fetchKeys?:FetchKeys}={}){
 try{
 if(env.BASELINE_POLICY_SIGNER_ENABLED!=='true'||env.SYNC_AUTHORITY_STATUS_MODE!=='production'||!env.WORKSPACE_ID||!env.BASELINE_POLICY_SIGNING_PRIVATE_JWK||!env.BASELINE_POLICY_DEVICE_PIN||!env.BASELINE_POLICY_ELIGIBILITY||!env.BASELINE_POLICY_AUTHORIZATION||!canonical32(nonce)||!exact(proof,['jwt','origin']))return null;
 const {jwt,origin}=proof as {jwt:string,origin:string};if(typeof jwt!=='string'||jwt.length>16384||typeof origin!=='string'||origin!==env.DASHBOARD_ORIGIN)return null;
 const req=new Request(origin,{headers:{'cf-access-jwt-assertion':jwt,origin}});const access=async()=>sameOriginMutation(req,env)&&await verifyOwner(req,env,{now,fetchKeys,maxTokenAgeSeconds:60})===env.ACCESS_OWNER_SUB;
 if(!await access())return null;
 const canonical=canonicalBaselineProposal(proposal,env.WORKSPACE_ID,Math.floor(now()/1000));const {trust:t,policy:p}=canonical;const c=p.capture,s=c.Scope;
 const pin=JSON.parse(env.BASELINE_POLICY_DEVICE_PIN);
 const actual={node_id:p.node_id,graph_id:p.graph_id,receipt_fingerprint:p.receipt_fingerprint,recovery_fingerprint:p.recovery_fingerprint,receipt_public_path:t.receipt_public_path,recovery_private_path:t.recovery_private_path,transport_endpoint:p.transport_endpoint,source_device:p.source_device,source_inode:p.source_inode,source_uid:p.source_uid??0,source:c.Source,scratch:c.Scratch,spool_path:c.SpoolPath,expected_schema:c.ExpectedSchema,key_id:s.KeyID,wrapped_key_ref:p.wrapped_key_ref,restore_cipher_dir:p.restore_cipher_dir,recovery_target:p.recovery_target,...(t.custody_mode==='same-node-local'?{custody_mode:t.custody_mode,local_loss_accepted:t.local_loss_accepted}:{})};
 if(!exact(pin,[...Object.keys(actual),'max_plain_bytes','max_spool_quota_bytes','max_scratch_quota_bytes'])||Object.entries(actual).some(([k,v])=>pin[k]!==v)||p.graph_id!==env.SYNC_AUTHORITY_GRAPH_ID||![pin.max_plain_bytes,pin.max_spool_quota_bytes,pin.max_scratch_quota_bytes].every(x=>Number.isSafeInteger(x)&&x>0)||c.MaxPlainBytes>pin.max_plain_bytes||c.SpoolQuotaBytes>pin.max_spool_quota_bytes||c.ScratchQuotaBytes>pin.max_scratch_quota_bytes)return null;
 const jwk=JSON.parse(env.BASELINE_POLICY_SIGNING_PRIVATE_JWK);if(!exact(jwk,['kty','crv','x','y','d'])||jwk.kty!=='EC'||jwk.crv!=='P-256'||![jwk.x,jwk.y,jwk.d].every(canonical32))return null;
 const publicJwk={crv:'P-256',kty:'EC',x:jwk.x,y:jwk.y};const ownerFingerprint=await digest(JSON.stringify(publicJwk));
 if(!canonical32(t.receipt_fingerprint)||!canonical32(t.owner_fingerprint)||ownerFingerprint!==env.BASELINE_POLICY_OWNER_FINGERPRINT||t.owner_fingerprint!==ownerFingerprint||t.receipt_fingerprint===ownerFingerprint||!canonical32(env.BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT)||env.BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT===ownerFingerprint)return null;
 const key=await crypto.subtle.importKey('jwk',jwk,{name:'ECDSA',namedCurve:'P-256'},false,['sign']);const pub=await crypto.subtle.importKey('jwk',publicJwk,{name:'ECDSA',namedCurve:'P-256'},true,['verify']);
 // An approved backup+detached-restore policy can sign against the first
 // authorized generation before commit. Restore still requires committed
 // exact head and a current recipient proof at runtime. Restore-only
 // policy must prove an existing committed head at signing.
 const mode=p.allow_backup?'backup':'restore';
 const probe={action:'verify_policy',workspace:p.workspace,actor_node:p.node_id,dataset:'all',sender:p.node_id,receiver:p.node_id,keyId:s.KeyID,keyEpoch:c.KeyEpoch,generation:c.Generation,recoveryFingerprint:p.recovery_fingerprint,envelopeSHA256:p.envelope_sha256,mode,graphId:p.graph_id,policyEpoch:p.remote_policy_epoch};
 if(await env.BASELINE_POLICY_ELIGIBILITY.eligible(probe)!==true)return null;
 if(!await access())return null;canonicalBaselineProposal(canonical,env.WORKSPACE_ID,Math.floor(now()/1000));
 if(await env.BASELINE_POLICY_AUTHORIZATION.consume(nonce,await baselineProposalDigest(canonical),await digest(jwt))!==true)return null;
 if(!await access())return null;canonicalBaselineProposal(canonical,env.WORKSPACE_ID,Math.floor(now()/1000));
 // Check eligibility again after one-time consumption before signing.
 if(await env.BASELINE_POLICY_ELIGIBILITY.eligible(probe)!==true)return null;
 const trust=JSON.stringify({trust:t,signature:await signed(key,'wick/control-plane/baseline-trust/v1\0',t)});const policy=JSON.stringify({policy:p,signature:await signed(key,'wick/control-plane-local-baseline-policy/v1\0',p)});
 const der=await crypto.subtle.exportKey('spki',pub);if(!(der instanceof ArrayBuffer))return null;
 const owner_public_der=base64(new Uint8Array(der));
 return {trust,policy,owner_public_der};
 }catch{return null;}
}
