import {canonicalBaselineProposal} from './baseline-policy-contract.ts';
import {parsePhysicalPolicy,physicalHex} from './physical-delta-policy.ts';
const deny=()=>Error('physical_owner_proposal_denied');
const hash=/^[a-f0-9]{64}$/u;
const path=/^\/(?:[A-Za-z0-9._-]+\/)*[A-Za-z0-9._-]+$/u;
const exact=(v:unknown,k:string[])=>!!v&&typeof v==='object'&&!Array.isArray(v)&&Object.keys(v).length===k.length&&k.every(x=>Object.hasOwn(v,x));
const bounded=(v:unknown,min:number,max:number)=>Number.isSafeInteger(v)&&Number(v)>=min&&Number(v)<=max;
export const physicalLocalDomain='wick/control-plane-physical-provisioning/v1\0';
export function physicalDER(raw:unknown){
 if(typeof raw!=='string'||raw.length>100||!/^[A-Za-z0-9+/]+={0,2}$/.test(raw))throw deny();
 const der=Uint8Array.from(atob(raw),c=>c.charCodeAt(0));
 if(btoa(String.fromCharCode(...der))!==raw||der.length<8||der.length>72||der[0]!==0x30||der[1]!==der.length-2)throw deny();
 let offset=2;const out=new Uint8Array(64);
 for(let part=0;part<2;part++){
  if(der[offset++]!==2)throw deny();const n=der[offset++];
  if(n<1||n>33||offset+n>der.length)throw deny();
  let b=der.subarray(offset,offset+n);offset+=n;
  if(b[0]&128)throw deny();
  if(b.length>1&&b[0]===0){if(!(b[1]&128))throw deny();b=b.subarray(1);}
  if(b.length>32||b.every(x=>x===0))throw deny();out.set(b,part*32+32-b.length);
 }
 if(offset!==der.length)throw deny();return out;
}
/** Exact per-device owner proposal, not a general-purpose signing API. Historical
 * source metadata is validated at its original issue time and signature is
 * independently verified by the signer. The fresh physical policy has its own
 * bounded window; it authorizes no initial full-backup action. */
export function canonicalPhysicalOwnerProposal(raw:unknown,workspace:string,now=Math.floor(Date.now()/1000)){
 if(!exact(raw,['trust','trust_signature','source_signature','policy']))throw deny();
 const root=raw as Record<string,any>,p=root.policy;
 if(!exact(p,['format','remote','source','receipt_public_path','local_wrapped_sha256','journal_dir','max_changed_bytes','request_interval_millis'])||p.format!=='wick-control-plane-physical-provisioning-v1')throw deny();
 const remote=parsePhysicalPolicy(p.remote),chain=remote.chain;
 if(!Number.isSafeInteger(p.source?.issued_at)||p.source.issued_at>now||remote.issuedAt>now||remote.expiresAt<=now)throw deny();
 const {trust,policy:source}=canonicalBaselineProposal({trust:root.trust,policy:p.source},workspace,p.source.issued_at);
 physicalDER(root.trust_signature);physicalDER(root.source_signature);
 if(trust.custody_mode!=='same-node-local'||trust.local_loss_accepted!==true||source.custody_mode!=='same-node-local'||source.local_loss_accepted!==true||
  chain.workspace!==workspace||chain.sender!==source.node_id||chain.receiver!==source.node_id||chain.graphId!==source.graph_id||
  remote.recoveryFingerprint!==source.recovery_fingerprint||remote.baselineEnvelopeSHA256!==source.envelope_sha256||remote.baselineKeyId!==source.capture.Scope.KeyID||
  remote.baselineKeyEpoch!==source.capture.KeyEpoch||remote.baselinePolicyEpoch!==source.remote_policy_epoch||source.capture.Generation!==1||
  p.receipt_public_path!==trust.receipt_public_path||typeof p.local_wrapped_sha256!=='string'||!hash.test(p.local_wrapped_sha256)||
  typeof p.journal_dir!=='string'||p.journal_dir.length>1024||!path.test(p.journal_dir)||!p.journal_dir.endsWith('/physical-chain')||p.journal_dir.split('/').some((x:string)=>x==='.'||x==='..')||
  !bounded(p.max_changed_bytes,512,Math.min(remote.maxCipherBytes/2,source.capture.MaxPlainBytes))||
  !bounded(p.request_interval_millis,4000,60000))throw deny();
 return {trust,trust_signature:root.trust_signature as string,source_signature:root.source_signature as string,
  policy:{format:p.format as string,remote,source,receipt_public_path:p.receipt_public_path as string,local_wrapped_sha256:p.local_wrapped_sha256 as string,journal_dir:p.journal_dir as string,max_changed_bytes:p.max_changed_bytes as number,request_interval_millis:p.request_interval_millis as number}};
}
export const physicalProposalDigest=(p:unknown)=>physicalHex('wick/physical-owner-proposal/v1\0'+JSON.stringify(p));
