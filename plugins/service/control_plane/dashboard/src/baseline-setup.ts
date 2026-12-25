const exact=(v: unknown,keys: readonly string[])=>v&&typeof v==='object'&&!Array.isArray(v)&&Object.keys(v).length===keys.length&&keys.every(k=>Object.hasOwn(v,k));
const id=(v: unknown): v is string=>typeof v==='string'&&/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/.test(v);
const hex=(v: unknown): v is string=>typeof v==='string'&&/^[a-f0-9]{64}$/.test(v);
const fp=(v: unknown): v is string=>typeof v==='string'&&/^[A-Za-z0-9_-]{43}$/.test(v);
const positive=(v: unknown): v is number=>typeof v==="number"&&Number.isSafeInteger(v)&&v>0;
const path=(v: unknown): v is string=>typeof v==='string'&&v.length<=512&&/^\/[A-Za-z0-9._/-]+$/.test(v)&&!v.endsWith('/')&&!v.includes('//')&&!v.split('/').some(x=>x==='.'||x==='..');
const trustKeys=['format','workspace','node_id','owner_fingerprint','graph_id','receipt_fingerprint','receipt_public_path','recovery_fingerprint','recovery_private_path','issued_at','expires_at','request_interval_millis'];
const policyKeys=['format','workspace','node_id','revision','issued_at','expires_at','allow_backup','allow_restore','capture','wrapped_key_ref','recovery_fingerprint','receipt_fingerprint','transport_endpoint','restore_cipher_dir','recovery_target','graph_id','remote_policy_epoch','envelope_sha256','source_device','source_inode'];
const captureKeys=['Source','Scratch','SpoolPath','Scope','Generation','KeyEpoch','GraphID','PolicyEpoch','ExpectedSchema','MaxPlainBytes','SpoolQuotaBytes','ScratchQuotaBytes'];
const scopeKeys=['Workspace','Sender','Receiver','SnapshotID','Dataset','KeyID','PlainBytes'];
export function prepareInitialBaselineProposal(text: string,{workspaceId,nodeId,deviceOrigin}: {workspaceId:string;nodeId:string;deviceOrigin:string}) {
 const deny=()=>{throw new Error('invalid_public_proposal')};
 if(typeof text!=='string'||new TextEncoder().encode(text).length>8192||!id(workspaceId)||!id(nodeId)||typeof deviceOrigin!=='string')deny();
 const input=JSON.parse(text),t=input?.trust,p=input?.policy,c=p?.capture,s=c?.Scope;
 if(!exact(input,['trust','policy'])||!exact(t,Object.hasOwn(t??{},'custody_mode')?[...trustKeys,'custody_mode','local_loss_accepted']:trustKeys)||!exact(p,[...policyKeys,...(Object.hasOwn(p??{},'source_uid')?['source_uid']:[]),...(Object.hasOwn(t??{},'custody_mode')?['custody_mode','local_loss_accepted']:[])])||!exact(c,captureKeys)||!exact(s,scopeKeys))deny();
 if(Object.hasOwn(t,'custody_mode')&&(t.custody_mode!=='same-node-local'||t.local_loss_accepted!==true||p.custody_mode!==t.custody_mode||p.local_loss_accepted!==true))deny();
 if(t.format!=='wick-control-plane-baseline-trust-v1'||p.format!=='wick-control-plane-local-baseline-policy-v1'||![t.workspace,p.workspace,s.Workspace].every(v=>v===workspaceId)||![t.node_id,p.node_id,s.Sender,s.Receiver].every(v=>v===nodeId)||s.Dataset!=='all'||s.PlainBytes!==0||p.allow_backup!==true||typeof p.allow_restore!=='boolean'||!id(p.revision)||!id(s.SnapshotID)||!id(s.KeyID)||!id(p.wrapped_key_ref))deny();
 if(![t.graph_id,p.graph_id,c.GraphID].every(v=>hex(v)&&v===t.graph_id)||!hex(p.envelope_sha256)||!hex(c.ExpectedSchema)||!hex(t.recovery_fingerprint)||p.recovery_fingerprint!==t.recovery_fingerprint||!fp(t.owner_fingerprint)||!fp(t.receipt_fingerprint)||p.receipt_fingerprint!==t.receipt_fingerprint||p.remote_policy_epoch!==1||c.PolicyEpoch!==1||c.Generation!==1||c.KeyEpoch!==1)deny();
 if(p.transport_endpoint!==deviceOrigin+'/v1/chunks'||![t.receipt_public_path,t.recovery_private_path,c.Source,c.Scratch,c.SpoolPath].every(path)||((p.allow_restore||p.restore_cipher_dir||p.recovery_target)&&![p.restore_cipher_dir,p.recovery_target].every(path))||!positive(p.source_device)||!positive(p.source_inode)||(Object.hasOwn(p,'source_uid')&&(!positive(p.source_uid)||p.source_uid>0xffffffff))||![c.MaxPlainBytes,c.SpoolQuotaBytes,c.ScratchQuotaBytes].every(positive)||c.MaxPlainBytes>=512*1024*1024)deny();
 if(![t.issued_at,t.expires_at,p.issued_at,p.expires_at,t.request_interval_millis].every(positive)||t.expires_at<=t.issued_at||p.expires_at<=p.issued_at||t.request_interval_millis<4000||t.request_interval_millis>60000)deny();
 const base={workspace:workspaceId,sender:nodeId,receiver:nodeId,dataset:'all',keyId:s.KeyID,keyEpoch:c.KeyEpoch};
 return {baseline:input,chunk:{policy:base,enabled:true,expectedEpoch:0},envelope:{scope:{purpose:'snapshot',...base,recoveryFingerprint:p.recovery_fingerprint,envelopeSHA256:p.envelope_sha256},enabled:true,expectedRevision:0}};
}
