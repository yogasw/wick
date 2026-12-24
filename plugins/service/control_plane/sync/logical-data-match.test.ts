import test from 'node:test';
import assert from 'node:assert/strict';
import {compareVerifiedReplicaHeads} from './logical-data-match.ts';
import type {MatchScope,MatchEvidence,CurrentMatchHead} from './logical-data-match.ts';
const now=1_798_080_000_000;
const key={dataset:'connector' as const,id:'c'},setting={dataset:'connector-setting' as const,id:'s'};
const scope:MatchScope={workspace:'lab',graphId:'a'.repeat(64),epoch:1,mappingDigest:'b'.repeat(64),source:'kilo',recipient:'light',records:[key,setting]};
const heads=[{key,revision:'c'.repeat(64),deleted:false,commitment:'d'.repeat(64)},{key:setting,revision:'e'.repeat(64),deleted:true,commitment:'f'.repeat(64)}];
const evidence=(node:string):MatchEvidence=>({workspace:scope.workspace,graphId:scope.graphId,epoch:scope.epoch,mappingDigest:scope.mappingDigest,node,at:now,heads:structuredClone(heads),signature:'synthetic'});
const latest=():CurrentMatchHead[]=>heads.map(h=>({key:h.key,revisions:[h.revision]}));
const deps=()=>({scope,now:()=>now,verify:async()=>true,current:async()=>latest()});
test('current authenticated applied heads match per component, including deleted records',async()=>{
 const result=await compareVerifiedReplicaHeads(deps(),evidence('kilo'),evidence('light'));
 assert.equal(result.state,'match');assert.deepEqual(result.components.map(x=>[x.dataset,x.expected,x.matched]),[['connector',1,1],['connector-setting',1,1]]);
 assert.equal(JSON.stringify(result).includes('d'.repeat(64)),false);
});
test('missing, different values, competing heads and historical apply never imply match',async()=>{
 const b=evidence('light');b.heads.pop();
 assert.equal((await compareVerifiedReplicaHeads(deps(),evidence('kilo'),b)).state,'matching');
 b.heads=structuredClone(heads);b.heads[0].commitment='1'.repeat(64);
 assert.equal((await compareVerifiedReplicaHeads(deps(),evidence('kilo'),b)).state,'different');
 const conflict=deps();conflict.current=async()=>[{key,revisions:['c'.repeat(64),'1'.repeat(64)]},latest()[1]];
 assert.equal((await compareVerifiedReplicaHeads(conflict,evidence('kilo'),evidence('light'))).components[0].conflicts,1);
 const stale=deps();stale.current=async()=>[{key,revisions:['1'.repeat(64)]},latest()[1]];
 assert.equal((await compareVerifiedReplicaHeads(stale,evidence('kilo'),evidence('light'))).state,'matching');
});
test('wrong scope, stale, duplicate and unverified attestations fail closed',async()=>{
 for(const change of [(e:MatchEvidence)=>e.node='other',(e:MatchEvidence)=>e.epoch=2,(e:MatchEvidence)=>e.at=now-121_000,(e:MatchEvidence)=>e.heads.push(e.heads[0])]){
  const b=evidence('light');change(b);assert.equal((await compareVerifiedReplicaHeads(deps(),evidence('kilo'),b)).state,'not-verified');
 }
 assert.equal((await compareVerifiedReplicaHeads({...deps(),verify:async()=>false},evidence('kilo'),evidence('light'))).state,'not-verified');
 let calls=0;
 assert.equal((await compareVerifiedReplicaHeads({...deps(),current:async()=>++calls===1?latest():[{key,revisions:['1'.repeat(64)]},latest()[1]]},evidence('kilo'),evidence('light'))).state,'not-verified');
});
