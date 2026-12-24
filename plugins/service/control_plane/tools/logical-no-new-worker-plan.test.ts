import test from 'node:test';import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {noNewWorkerPlan} from './logical-no-new-worker-plan.ts';
test('consolidation adds logical classes to existing authority without creating/deleting Workers',()=>{
 const names={gate:'gate',authority:'control',storage:'storage',signer:'signer',baselineAuthority:'control',baselineOwner:'baseline-owner',ownerStepup:'stepup',chunkOwner:'chunk-owner',envelopeOwner:'envelope-owner',reader:'reader',metadata:'metadata',keyEnvelope:'envelope',kms:'kms',commandSigner:'command',legacyPasskey:'legacy'};
 // The baseline authority and consolidated control are intentionally same
 // Worker, unlike the initial one-new-Worker compact planner.
 const p=noNewWorkerPlan('0123456789abcdef'.repeat(4),'lab',names,'immutable','temporary','chunk-progress-prod-v1');
 assert.equal(p.workers.filter(w=>w.newWorker).length,0);assert.equal(p.workers[0].keepPhysicalClass,'ChunkProgressRegistry');
 assert.deepEqual(p.workers[0].additiveMigration.new_sqlite_classes.sort(),['JoinAuthorityRegistry','LogicalMappingRegistry','LogicalPolicyRegistry','LogicalSyncRegistry'].sort());
 assert.equal(p.workers[0].additiveMigration.old_tag,'chunk-progress-prod-v1');assert.equal(p.retireAfterVerification.length,4);assert.equal(p.retireAfterVerification.includes('control'),false);
 assert.equal(p.workers[0].r2.length,0);
 const control=p.workers[0],storage=p.workers[2];
 assert.deepEqual(control.durables.find(d=>d.name==='CHUNK_PROGRESS'),{name:'CHUNK_PROGRESS',class_name:'ChunkProgressRegistry'});
 assert.ok(!control.additiveMigration.new_sqlite_classes.includes('ChunkProgressRegistry'));
 const service=(worker,binding)=>worker.services.find(s=>s.binding===binding);
 for(const [binding,target,entrypoint] of [
  ['SYNC_NODE_IDENTITY','gate','RegistryChunkIdentity'],
  ['CHUNK_STORAGE','storage','PrivateChunkStorage'],
  ['CHUNK_READER','storage','PrivateChunkReader'],
  ['CHUNK_RECEIPT_SIGNER','signer','ChunkReceiptSigner'],
  ['KEY_ENVELOPE_READINESS','envelope','KeyEnvelopeReadiness'],
 ]) assert.deepEqual(service(control,binding),{binding,service:target,entrypoint});
 for(const [binding,entrypoint] of [['CHUNK_LEASE_VERIFIER','ChunkLeaseVerifier'],['CHUNK_READ_LEASE_VERIFIER','ChunkReadLeaseVerifier']]){
  assert.deepEqual(service(storage,binding),{binding,service:'control',entrypoint});
 }
 assert.equal(storage.r2.find(r=>r.binding==='STAGING')?.bucket_name,'temporary');
 assert.equal(storage.r2.find(r=>r.binding==='IMMUTABLE')?.bucket_name,'immutable');
 assert.ok(p.workers[1].secretNames.includes('CHUNK_RECEIPT_PRIVATE_JWK'));
 assert.ok(control.requiredVars.includes('SYNC_AUTHORITY_GRAPH_ID'));
 assert.equal(p.workers[2].secretNames.length,0);assert.deepEqual(new Set(p.workers[2].r2.map(x=>x.bucket_name)),new Set(['immutable','temporary']));
 assert.ok(Object.values(p.gateFlags).every(x=>x==='false'));assert.ok(p.remainingMigrationGates.some(x=>x.class==='GatePasskeys'));
 const src=readFileSync(new URL('../'+p.workers[0].main,import.meta.url),'utf8');
 assert.ok(src.includes('ChunkProgressRegistry'));assert.ok(src.includes('LogicalSyncRegistry'));assert.ok(!src.includes('export default'));
});
