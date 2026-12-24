import {test} from 'node:test';
import assert from 'node:assert/strict';
import {threeWorkerPlan,type LiveWorker} from './three-worker-plan.ts';
const n={gate:'gate',security:'security',storage:'storage'};
const live:LiveWorker[]=[
 {name:'gate',publicRoutes:true,bindings:[{name:'REGISTRY',type:'durable_object_namespace',namespace_id:'registry',class_name:'Registry'},{name:'SIGN',type:'service',service:'signer',entrypoint:'Signer'}]},
 {name:'security',bindings:[{name:'CHUNK',type:'durable_object_namespace',namespace_id:'chunk',class_name:'ChunkProgressRegistry'},{name:'JOIN_KEY',type:'secret_text'},{name:'SIGN',type:'service',service:'signer',entrypoint:'Signer'}]},
 {name:'signer',bindings:[{name:'RECEIPT_KEY',type:'secret_text'}]},
 {name:'kms',bindings:[{name:'APPROVAL',type:'durable_object_namespace',namespace_id:'approval',class_name:'ApprovalState'}]},
 {name:'storage',bindings:[{name:'BUCKET',type:'r2_bucket',bucket_name:'private'},{name:'LEASE',type:'service',service:'security',entrypoint:'Verifier'}]},
 {name:'reader',bindings:[{name:'BUCKET',type:'r2_bucket',bucket_name:'private'}]}
];
test('three physical roles, existing namespace IDs, scoped service names and secrets move requirements',()=>{
 const p=threeWorkerPlan(n,live,['signer','kms'],['reader']);
 assert.deepEqual(p.workers.map(w=>w.name),['gate','security','storage']);
 assert.deepEqual(p.moves,[{from:'kms',to:'security',className:'ApprovalState',namespaceId:'approval',binding:'APPROVAL'}]);
 assert.deepEqual(p.secretMoves,[{from:'signer',to:'security',name:'RECEIPT_KEY'}]);
 assert.equal(p.workers[0].bindings[1].service,'security');
 assert.equal(p.workers[1].bindings.find(b=>b.name==='SIGN')?.entrypoint,'Signer');
 assert.equal(p.workers[2].bindings.find(b=>b.name==='BUCKET')?.bucket_name,'private');
 assert.equal(p.status,'review-required');
});
test('reject raw secret, lost namespace and unknown inbound reference',()=>{
 assert.throws(()=>threeWorkerPlan(n,live.map(w=>w.name==='signer'?{...w,bindings:[{name:'KEY',type:'secret_text',text:'synthetic'}]}:w),['signer','kms'],['reader']),/secret values/);
 assert.throws(()=>threeWorkerPlan(n,live.map(w=>w.name==='kms'?{...w,bindings:[{name:'DO',type:'durable_object_namespace',class_name:'Lost'}]}:w),['signer','kms'],['reader']),/unknown/);
 assert.throws(()=>threeWorkerPlan(n,[...live,{name:'other',bindings:[{name:'READER',type:'service',service:'reader'}]}],['signer','kms'],['reader']),/unresolved/);
});
test('reject storage signing key and retiring live state',()=>{
 assert.throws(()=>threeWorkerPlan(n,live.map(w=>w.name==='storage'?{...w,bindings:[...w.bindings,{name:'KEY',type:'secret_text'}]}:w),['signer','kms'],['reader']),/storage privilege/);
 assert.throws(()=>threeWorkerPlan(n,live,['signer'],['reader','kms']),/stateful/);
});
