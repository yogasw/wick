import test from 'node:test';import assert from 'node:assert/strict';
import {r2JoinExistingWorkers} from './r2-join-existing-workers.ts';
const names={gate:'gate',security:'security',storage:'storage'};
test('R2 Join adds private bindings default off, no workers, namespaces or bucket changes',()=>{
 const workers=[{name:'gate',bindings:[]},{name:'security',bindings:[{name:'JOIN_REGISTRY',type:'durable_object_namespace',namespace_id:'original',class_name:'JoinAuthorityRegistry'}]},{name:'storage',bindings:[{name:'IMMUTABLE',type:'r2_bucket',bucket_name:'existing'}]}];
 const result=r2JoinExistingWorkers(names,workers);assert.equal(result.workers.length,3);assert.deepEqual(result.workers[2],workers[2]);assert.equal(result.workers[1].bindings[0].namespace_id,'original');
 assert.equal(result.workers[0].bindings.find(b=>b.name==='GATE_JOIN_R2_RESTORE_ENABLED')?.text,'false');
 assert.equal(result.ready,false);assert.deepEqual(r2JoinExistingWorkers(names,result.workers).workers,result.workers);
 assert.throws(()=>r2JoinExistingWorkers(names,[{name:'gate',bindings:[{name:'GATE_JOIN_R2_RESTORE_ENABLED',type:'plain_text',text:'true'}]},workers[1],workers[2]]));
});
