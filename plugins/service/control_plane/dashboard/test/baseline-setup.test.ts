import test from 'node:test';
import assert from 'node:assert/strict';
import {prepareInitialBaselineProposal} from '../src/baseline-setup.ts';
const id='node',workspace='lab',origin='https://device.example.test',graph='a'.repeat(64),recover='b'.repeat(64),receipt='A'.repeat(43),finger='B'.repeat(43)
const trust={format:'wick-control-plane-baseline-trust-v1',workspace,node_id:id,owner_fingerprint:finger,graph_id:graph,receipt_fingerprint:receipt,receipt_public_path:'/state/receipt.der',recovery_fingerprint:recover,recovery_private_path:'/offline/recovery.key',issued_at:100,expires_at:1000,request_interval_millis:4000}
const policy={format:'wick-control-plane-local-baseline-policy-v1',workspace,node_id:id,revision:'fixture',issued_at:100,expires_at:1000,allow_backup:true,allow_restore:false,capture:{Source:'/db/wick.sqlite',Scratch:'/scratch/baseline',SpoolPath:'/spool/first',Scope:{Workspace:workspace,Sender:id,Receiver:id,SnapshotID:'first',Dataset:'all',KeyID:'key',PlainBytes:0},Generation:1,KeyEpoch:1,GraphID:graph,PolicyEpoch:1,ExpectedSchema:'c'.repeat(64),MaxPlainBytes:8<<20,SpoolQuotaBytes:10<<20,ScratchQuotaBytes:16<<20},wrapped_key_ref:'key',recovery_fingerprint:recover,receipt_fingerprint:receipt,transport_endpoint:origin+'/v1/chunks',restore_cipher_dir:'',recovery_target:'',graph_id:graph,remote_policy_epoch:1,envelope_sha256:'d'.repeat(64),source_device:1,source_inode:2};
const opt={workspaceId:workspace,nodeId:id,deviceOrigin:origin};
const run=v=>prepareInitialBaselineProposal(JSON.stringify(v),opt);
test('public-only exact initial proposal; explicit CAS zero and graph',()=>{
 const v=run({trust,policy});assert.equal(v.chunk.expectedEpoch,0);assert.equal(v.envelope.expectedRevision,0);assert.equal(v.envelope.scope.envelopeSHA256,policy.envelope_sha256);assert.deepEqual(v.baseline,{trust,policy});
});
test('rejects hidden secret fields, cross scope, wrong origin, stale policy or malformed path',()=>{
 const variants=[{trust:{...trust,raw_key:'unsafe'},policy},{trust,policy:{...policy,remote_policy_epoch:2}},{trust,policy:{...policy,node_id:'other'}},{trust,policy:{...policy,transport_endpoint:'https://foreign.example/v1/chunks'}},{trust:{...trust,recovery_private_path:'secret bytes'},policy},{trust,policy:{...policy,source_uid:0}},{trust,policy:{...policy,graph_id:'f'.repeat(64)}},{trust,policy:{...policy,capture:{...policy.capture,Scope:{...policy.capture.Scope,raw_secret:'no'}}}}];
 for(const v of variants)assert.throws(()=>run(v));
});
test('same-node-only recovery has explicit matching local loss consent',()=>{
 const t={...trust,custody_mode:'same-node-local',local_loss_accepted:true};
 const p={...policy,custody_mode:'same-node-local',local_loss_accepted:true};
 assert.deepEqual(run({trust:t,policy:p}).baseline,{trust:t,policy:p});
 assert.throws(()=>run({trust:t,policy}));
 assert.throws(()=>run({trust:t,policy:{...p,local_loss_accepted:false}}));
 assert.throws(()=>run({trust,policy:p}));
});
