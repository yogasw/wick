import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {logicalProviderPlan} from './logical-provider-plan.ts';
test('offline isolated logical provider configuration has private named capabilities and exact R2 pin',()=>{
 const graph='0123456789abcdef'.repeat(4),p=logicalProviderPlan(graph);
 assert.equal(p.status,'not-deployable-until-prerequisites-reviewed');assert.equal(p.roles.length,10);
 assert.equal(p.objectPrefix,'logical/v1/'+graph+'/');assert.equal(p.bucket,'wick-controlplane-immutable-staging');
 const names=new Set([...p.roles,...p.prerequisites].map(r=>r.name));
 assert.equal(names.size,p.roles.length+p.prerequisites.length);
 for(const r of p.roles){
  assert.equal(r.workers_dev,false);assert.equal(r.preview_urls,false);assert.equal(Object.hasOwn(r,'routes'),false);
  assert.ok(r.name.startsWith('wick-cp-logical-lab-'));
  const src=readFileSync(new URL('../'+r.main,import.meta.url),'utf8');
  assert.ok(!src.includes('export default'));
  for(const b of r.services){
   assert.ok(names.has(b.service));assert.ok((src+(r.name.endsWith('source-policy')?readFileSync(new URL('../sync/join-source-policy.ts',import.meta.url),'utf8'):r.name.endsWith('mapping-owner')?readFileSync(new URL('../sync/logical-mapping-owner-signer.ts',import.meta.url),'utf8'):'')).includes(b.binding),r.name+':'+b.binding);
   const target=p.roles.find(x=>x.name===b.service);
   if(target)assert.ok(readFileSync(new URL('../'+target.main,import.meta.url),'utf8').includes('export class '+b.entrypoint+' '),b.service+':'+b.entrypoint);
  }
  if(r.r2_buckets){assert.equal(r.name,'wick-cp-logical-lab-storage');assert.deepEqual(r.r2_buckets,[{binding:'LOGICAL_IMMUTABLE',bucket_name:p.bucket}]);assert.equal(r.vars.LOGICAL_SYNC_GRAPH_ID,graph);}
 }
 assert.equal(p.roles.filter(r=>r.r2_buckets).length,1);
 assert.equal(p.roles.filter(r=>r.durable_objects).length,4);
 for(const b of [...p.gateBindings,...p.stepupBindings])assert.ok(names.has(b.service));
 assert.ok(!JSON.stringify(p).includes('wick-agent-temporary'));
 assert.ok(!JSON.stringify(p).includes('gate.yogasw.my.id'));
 assert.throws(()=>logicalProviderPlan('a'.repeat(64)));assert.throws(()=>logicalProviderPlan('production'));
});
