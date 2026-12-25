import test from 'node:test';
import assert from 'node:assert/strict';
import type {Store} from '../worker/src/types.ts';
import type {DatabaseJoinDecision} from '../worker/src/database-join.ts';
import {goJSON} from './logical-apply-permit.ts';
import {createLogicalMappingRegistry} from './logical-mapping-registry.ts';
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

test('match summary waits for a fresh comparison when a node replaces its evidence mid-check',async()=>{
 const values=new Map<string,unknown>();
 const store:Store={
  atomic:work=>work(store),
  get:<T>(k:string)=>values.get(k) as T|undefined,
  put:(k,v)=>values.set(k,structuredClone(v)),
  remove:k=>values.delete(k),
  list:()=>[],
 };
 const {workspace,graphId,source,recipient,epoch}=scope;
 const records=[key];
 const nodes=[source,recipient].sort();
 const hash=async(text:string)=>Buffer.from(await crypto.subtle.digest('SHA-256',new TextEncoder().encode(text))).toString('hex');
 const mappingDigest=await hash(goJSON(['wick-replica-match-scope-v1',workspace,graphId,epoch,nodes,records]));
 const keys=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);
 const grantPublicDER=Buffer.from(await crypto.subtle.exportKey('spki',keys.publicKey)).toString('base64url');
 const recoveryFingerprint='a'.repeat(64);
 for(const node of nodes){
  store.put('mapping:approved:'+node,{
   approval:{node,epoch,recoveryFingerprint,recordKeys:records},
   recoveryPublic:'fixture',
   grantPublicDER,
  });
 }
 const pair={
  decision:{workspace,graphId,sourceNode:source,strategy:'logical-merge'} as DatabaseJoinDecision,
  recipient:{nodeId:recipient,fingerprint:'fixture',recoveryFingerprint,recoveryPublic:'fixture'},
 };
 const revision='c'.repeat(64);
 const commitment=await hash('wick/verified-record-revision/v1\0'+revision);
 const sign=async(node:string,at:number,includeHead:boolean):Promise<MatchEvidence>=>{
  const claims={workspace,graphId,epoch,mappingDigest,node,at,heads:includeHead?[{key,revision,deleted:false,commitment}]:[]};
  const signed=new TextEncoder().encode('wick/replica-match/v1\0'+goJSON(claims));
  const signature=await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},keys.privateKey,signed);
  return {...claims,signature:Buffer.from(signature).toString('base64url')};
 };
 let onRead:(()=>Promise<unknown>)|undefined;
 const registry=createLogicalMappingRegistry({
  store,workspace,graph:graphId,receiptFingerprint:'fixture',remoteFingerprint:'fixture',
  ownerPin:keys.publicKey,ownerFingerprint:'fixture',live:async()=>true,now:()=>now,
  currentMatchHeads:async()=>{
   await onRead?.();
   return [{key,revisions:[revision]}];
  },
 });
 await registry.attestMatch(pair,source,await sign(source,now-1,true));
 await registry.attestMatch(pair,recipient,await sign(recipient,now-1,true));
 assert.equal((await registry.matchSummary(pair)).state,'match');

 const replacement=await sign(recipient,now,false);
 let reads=0;
 onRead=async()=>{
  if(++reads===2)await registry.attestMatch(pair,recipient,replacement);
 };
 assert.equal((await registry.matchSummary(pair)).state,'not-verified');
 assert.equal((await registry.matchSummary(pair)).state,'matching');
});
