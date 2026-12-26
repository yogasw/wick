import {digest} from '../worker/src/auth.ts';
const deny=()=>Error('baseline_policy_invalid');
const id=/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/u, hash=/^[0-9a-f]{64}$/u, fp=/^[A-Za-z0-9_-]{43}$/u;
const tkeys=['format','workspace','node_id','owner_fingerprint','graph_id','receipt_fingerprint','receipt_public_path','recovery_fingerprint','recovery_private_path','issued_at','expires_at','request_interval_millis'];
const pkeys=['format','workspace','node_id','revision','issued_at','expires_at','allow_backup','allow_restore','capture','wrapped_key_ref','recovery_fingerprint','receipt_fingerprint','transport_endpoint','restore_cipher_dir','recovery_target','graph_id','remote_policy_epoch','envelope_sha256','source_device','source_inode'];
const ckeys=['Source','Scratch','SpoolPath','Scope','Generation','KeyEpoch','GraphID','PolicyEpoch','ExpectedSchema','MaxPlainBytes','SpoolQuotaBytes','ScratchQuotaBytes'];
const skeys=['Workspace','Sender','Receiver','SnapshotID','Dataset','KeyID','PlainBytes'];
function ordered(raw:unknown,keys:string[]):Record<string,any>{if(!raw||typeof raw!=='object'||Array.isArray(raw)||Object.keys(raw).length!==keys.length||!keys.every(k=>Object.hasOwn(raw,k)))throw deny();return Object.fromEntries(keys.map(k=>[k,(raw as Record<string,unknown>)[k]]));}
const n=(v:unknown,min=1,max=Number.MAX_SAFE_INTEGER)=>Number.isSafeInteger(v)&&Number(v)>=min&&Number(v)<=max;
const match=(v:unknown,r:RegExp)=>typeof v==='string'&&r.test(v);
// Conservative ASCII canonical paths avoid Go JSON HTML escapes and ambiguous paths.
const path=(v:unknown)=>typeof v==='string'&&v.length<=1024&&/^\/(?:[A-Za-z0-9._-]+\/)*[A-Za-z0-9._-]+$/u.test(v)&&v.split('/').every(x=>x!=='.'&&x!=='..');
const dir=(v:string)=>v.slice(0,v.lastIndexOf('/'))||'/';
const disjoint=(a:string,b:string)=>a!==b&&!a.startsWith(b+'/')&&!b.startsWith(a+'/')&&a!=='/'&&b!=='/';
// Allow a bounded hour to complete the multi-step setup; the passkey nonce and Access freshness remain short-lived, and exact device pins/current authority are rechecked.
function window(v:Record<string,any>,max:number,now:number){return n(v.issued_at)&&n(v.expires_at)&&v.issued_at<=now&&v.issued_at>=now-3600&&v.expires_at>now&&v.expires_at-v.issued_at<=max;}
export function canonicalBaselineProposal(input:unknown,workspace:string,now=Math.floor(Date.now()/1000)){
 const root=ordered(input,['trust','policy']);const hasMode=root.trust&&Object.hasOwn(root.trust,'custody_mode');const t=ordered(root.trust,hasMode?[...tkeys,'custody_mode','local_loss_accepted']:tkeys);if(hasMode&&(t.custody_mode!=='same-node-local'||t.local_loss_accepted!==true))throw deny();const hasUID=root.policy&&Object.hasOwn(root.policy,'source_uid');const keys=[...pkeys,...(hasUID?['source_uid']:[]),...(hasMode?['custody_mode','local_loss_accepted']:[])];const p=ordered(root.policy,keys);if(hasMode&&(p.custody_mode!==t.custody_mode||p.local_loss_accepted!==true))throw deny();const c=ordered(p.capture,ckeys);const s=ordered(c.Scope,skeys);c.Scope=s;p.capture=c;
 if(t.format!=='wick-control-plane-baseline-trust-v1'||p.format!=='wick-control-plane-local-baseline-policy-v1'||t.workspace!==workspace||p.workspace!==workspace||!match(workspace,id)||!match(t.node_id,id)||p.node_id!==t.node_id||!match(p.revision,id)||!match(p.wrapped_key_ref,id)||!match(t.owner_fingerprint,fp)||!match(t.receipt_fingerprint,fp)||t.receipt_fingerprint!==p.receipt_fingerprint||!match(t.recovery_fingerprint,hash)||t.recovery_fingerprint!==p.recovery_fingerprint||!match(t.graph_id,hash)||t.graph_id!==p.graph_id||!match(p.envelope_sha256,hash)||!window(t,30*86400,now)||!window(p,86400,now)||p.issued_at<t.issued_at||p.expires_at>t.expires_at||!n(t.request_interval_millis,4000,60000)||typeof p.allow_backup!=='boolean'||typeof p.allow_restore!=='boolean'||(!p.allow_backup&&!p.allow_restore))throw deny();
 if(s.Workspace!==workspace||s.Sender!==t.node_id||s.Receiver!==t.node_id||s.Dataset!=='all'||s.PlainBytes!==0||!match(s.SnapshotID,id)||!match(s.KeyID,id)||!n(c.Generation)||!n(c.KeyEpoch,1,0xffffffff)||!n(p.remote_policy_epoch)||c.GraphID!==t.graph_id||c.PolicyEpoch!==p.remote_policy_epoch||!match(c.ExpectedSchema,hash)||!n(p.source_device)||!n(p.source_inode)||(hasUID&&!n(p.source_uid,1,0xffffffff)))throw deny();
 if(!n(c.MaxPlainBytes)||c.MaxPlainBytes+Math.floor(c.MaxPlainBytes/50)+1024>512*1024*1024||!n(c.SpoolQuotaBytes)||c.SpoolQuotaBytes<c.MaxPlainBytes+Math.floor(c.MaxPlainBytes/50)+1024+4096||!n(c.ScratchQuotaBytes)||c.ScratchQuotaBytes<c.MaxPlainBytes)throw deny();
 if(![t.receipt_public_path,t.recovery_private_path,c.Source,c.Scratch,c.SpoolPath].every(path)||t.receipt_public_path===t.recovery_private_path||typeof p.restore_cipher_dir!=='string'||typeof p.recovery_target!=='string')throw deny();
 const dirs=[dir(c.Source),dir(c.SpoolPath),c.Scratch];if(p.allow_restore||p.restore_cipher_dir!==''||p.recovery_target!==''){if(!path(p.restore_cipher_dir)||!path(p.recovery_target))throw deny();dirs.push(p.restore_cipher_dir,dir(p.recovery_target));}
 if(dirs.some((d,i)=>dirs.slice(0,i).some(x=>!disjoint(x,d))||!disjoint(t.recovery_private_path,d)))throw deny();
 const u=new URL(p.transport_endpoint);if(u.protocol!=='https:'||u.origin+'/v1/chunks'!==p.transport_endpoint||u.port||u.username||u.password||!u.hostname.includes('.'))throw deny();
 return {trust:t,policy:p};
}
export const baselineProposalDigest=(canonical:unknown)=>digest('wick:baseline-policy-proposal:v1\0'+JSON.stringify(canonical));

// The initial signer and private rebaseline verifier must enforce the same
// exact independent source pin. A fresh lineage may not widen these bounds.
export function baselineSourcePinMatches(proposal:ReturnType<typeof canonicalBaselineProposal>,pin:unknown):pin is Record<string,any>{
 const {trust:t,policy:p}=proposal,c=p.capture,s=c.Scope;
 const actual={node_id:p.node_id,graph_id:p.graph_id,receipt_fingerprint:p.receipt_fingerprint,
     recovery_fingerprint:p.recovery_fingerprint,receipt_public_path:t.receipt_public_path,recovery_private_path:
     t.recovery_private_path,transport_endpoint:p.transport_endpoint,source_device:p.source_device,source_inode:
     p.source_inode,source_uid:p.source_uid??0,source:c.Source,scratch:c.Scratch,spool_path:c.SpoolPath,expected_schema:
     c.ExpectedSchema,key_id:s.KeyID,wrapped_key_ref:p.wrapped_key_ref,restore_cipher_dir:p.restore_cipher_dir,
     recovery_target:p.recovery_target,...(t.custody_mode==='same-node-local'?{custody_mode:t.custody_mode,
       local_loss_accepted:t.local_loss_accepted}:{})};
 const fields=[...Object.keys(actual),'max_plain_bytes','max_spool_quota_bytes','max_scratch_quota_bytes'];
 if(!pin||typeof pin!=='object'||Array.isArray(pin)||Object.keys(pin).length!==fields.length||!fields.every(k=>
   Object.hasOwn(pin,k)))return false;
 const x=pin as Record<string,any>;
 return Object.entries(actual).every(([k,v])=>x[k]===v)&&[x.max_plain_bytes,x.max_spool_quota_bytes,
   x.max_scratch_quota_bytes].every(v=>Number.isSafeInteger(v)&&v>0)&&c.MaxPlainBytes<=x.max_plain_bytes&&
   c.SpoolQuotaBytes<=x.max_spool_quota_bytes&&c.ScratchQuotaBytes<=x.max_scratch_quota_bytes;
}
