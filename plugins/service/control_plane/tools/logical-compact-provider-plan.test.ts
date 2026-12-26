import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {compactProviderPlan} from './logical-compact-provider-plan.ts';
test('compact graph has one new authority and separate reused signer/storage',()=>{
 const names={gate:'gate',baselineAuthority:'baseline-authority',baselineOwner:'baseline-owner',ownerStepup:'owner-stepup',authority:'logical-authority',signer:'private-signer',storage:'private-storage'};
 const plan=compactProviderPlan('0123456789abcdef'.repeat(4),'lab',names,'test-private');
 const [a,s,r]=plan.workers;
 assert.equal(plan.workers.filter(w=>w.newWorker).length,1);assert.equal(a.name,names.authority);
 assert.equal(a.durables.length,4);assert.equal(new Set(a.durables.map(x=>x.class_name)).size,4);
 assert.equal(a.r2.length+s.r2.length,0);assert.equal(r.r2[0].bucket_name,'test-private');
 assert.deepEqual(a.secretNames,['JOIN_SIGNING_JWK']);assert.equal(r.secretNames.length,0);
 assert.ok(s.secretNames.includes('LOGICAL_RECEIPT_SIGNING_JWK'));assert.ok(s.secretNames.includes('LOGICAL_REMOTE_APPLY_SIGNING_JWK'));
 assert.ok(plan.gateBindings.every(b=>b.service===names.authority));assert.ok(Object.values(plan.gateFlags).every(v=>v==='false'));
 for(const w of plan.workers){assert.equal(w.workers_dev,false);assert.equal(w.preview_urls,false);const src=readFileSync(new URL('../'+w.main,import.meta.url),'utf8');assert.ok(!src.includes('export default'));for(const entry of plan.workers.flatMap(x=>x.services).filter(x=>x.service===w.name)){assert.ok(src.includes(entry.entrypoint),entry.entrypoint);}}
 assert.throws(()=>compactProviderPlan(plan.graph,'lab',{...names,storage:names.authority},'test-private'));
});
