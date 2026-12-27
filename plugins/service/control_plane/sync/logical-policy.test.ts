import test from 'node:test';import assert from 'node:assert/strict';import {DatabaseSync} from 'node:sqlite';import {createLogicalPolicy} from './logical-policy.ts';import type {LogicalJoinGrant,LogicalPolicyDeps} from './logical-policy.ts';
const graphId='a'.repeat(64),workspace='lab',receiptDigest='b'.repeat(64),manifestDigest='c'.repeat(64),sourceFP='d'.repeat(64),targetFP='e'.repeat(64);
function fixture(){const db=new DatabaseSync(':memory:');db.exec('CREATE TABLE state(k TEXT PRIMARY KEY,v TEXT)');const store:any={atomic(fn:any){db.exec('BEGIN IMMEDIATE');try{const v=fn(store);db.exec('COMMIT');return v;}catch(e){db.exec('ROLLBACK');throw e;}},get(k:string){const r=db.prepare('SELECT v FROM state WHERE k=?').get(k) as any;return r?JSON.parse(r.v):undefined;},put(k:string,v:any){db.prepare('INSERT OR REPLACE INTO state VALUES(?,?)').run(k,JSON.stringify(v));},list(prefix:string,limit:number){return db.prepare('SELECT k,v FROM state WHERE substr(k,1,?)=? LIMIT ?').all(prefix.length,prefix,limit).map((v:any)=>[v.k,JSON.parse(v.v)])}};
 let possession=true,approved=true,live=true;const g:LogicalJoinGrant={decision:{workspace,graphId,sourceNode:'kilo',dataset:'all',strategy:'logical-merge',ticketHash:'opaque-fixture',manifestDigest,receiptDigest,generation:1,keyEpoch:1,expiresAt:1000,signature:'fixture'},recipient:{nodeId:'termux',fingerprint:'fixture',recoveryPublic:'fixture',recoveryFingerprint:targetFP},sourceRecoveryFingerprint:sourceFP,epoch:1,records:[{dataset:'connector',id:'approved-connector'},{dataset:'shared-setting',id:'config_groups_collapsed'}]};const d:LogicalPolicyDeps={store,workspace,graphId,verifiedPossession:async()=>possession,sourceEvidence:async()=>({workspace,graphId,sourceNode:'kilo',dataset:'all',manifestDigest,receiptDigest,generation:1,keyEpoch:1,recoveryFingerprint:sourceFP,policyEpoch:1}),authorizeMappings:async()=>approved,live:async()=>live};return{db,d,g,api:createLogicalPolicy(d),possession:(v:boolean)=>possession=v,approved:(v:boolean)=>approved=v,live:(v:boolean)=>live=v};}
const p=(actor:string,id='approved-connector')=>({graphId,revision:{workspace,key:{dataset:'connector',id},actor,seq:1,epoch:1,parents:null,deleted:false,blob_sha:receiptDigest},revisionId:manifestDigest,cipherBytes:100,recipients:[r('kilo'),r('termux')]});const r=(node:string)=>({node,recoveryFingerprint:node==='kilo'?sourceFP:targetFP,grantEpoch:1,envelopeSHA256:manifestDigest,envelopeBytes:100});
test('exact joined stable-record grants, both directions and self, immutable retry and revocation',async()=>{const f=fixture();assert.equal(await f.api.authorize(p('kilo'),r('termux'),'publish'),false);f.possession(false);await assert.rejects(f.api.grantJoin(f.g));f.possession(true);f.approved(false);await assert.rejects(f.api.grantJoin(f.g));f.approved(true);assert.equal((await f.api.grantJoin(f.g)).status,'granted');const restarted=createLogicalPolicy(f.d);assert.equal((await restarted.grantJoin(f.g)).status,'already_granted');for(const actor of ['kilo','termux'])for(const node of ['kilo','termux'])assert.equal(await restarted.authorize(p(actor),r(node),'publish'),true);assert.equal(await restarted.authorize(p('kilo','unapproved'),r('termux'),'read'),false);assert.equal(await restarted.authorize(p('kilo'),{...r('termux'),grantEpoch:2},'read'),false);assert.equal(await restarted.authorize(p('kilo'),{...r('termux'),recoveryFingerprint:'f'.repeat(64)},'read'),false);await assert.rejects(restarted.grantJoin({...f.g,records:[{dataset:'connector',id:'changed'}]}));f.live(false);assert.equal(await restarted.authorize(p('kilo'),r('termux'),'read'),false);f.live(true);restarted.revokeNode(workspace,'termux');assert.equal(await restarted.authorize(p('termux'),r('kilo'),'publish'),false);await assert.rejects(restarted.grantJoin(f.g));f.db.close();});
test('wrong source evidence and nonlogical decision do not create grants',async()=>{const f=fixture();await assert.rejects(f.api.grantJoin({...f.g,sourceRecoveryFingerprint:'f'.repeat(64)}));await assert.rejects(f.api.grantJoin({...f.g,decision:{...f.g.decision,strategy:'empty-bootstrap'}}));assert.equal(await f.api.authorize(p('kilo'),r('termux'),'publish'),false);f.db.close();});

test('cannot conceal a causal head by publishing to a subset of approved members',async()=>{
 const f=fixture();await f.api.grantJoin(f.g);const full=p('kilo');
 assert.equal(await f.api.authorize(full,r('kilo'),'publish'),true);
 assert.equal(await f.api.authorize({...full,recipients:[r('kilo')]},r('kilo'),'publish'),false);
 assert.equal(await f.api.authorize({...full,recipients:[r('kilo'),r('kilo')]},r('kilo'),'publish'),false);
 assert.equal(await f.api.authorize({...full,recipients:[r('kilo'),{...r('termux'),recoveryFingerprint:'f'.repeat(64)}]},r('kilo'),'publish'),false);
 f.api.revokeNode(workspace,'termux');assert.equal(await f.api.authorize(full,r('kilo'),'read'),false);f.db.close();
});

test('configured successor epoch never replaces an existing old approved policy', async()=>{
 const f=fixture();
 try{
  await f.api.grantJoin(f.g);
  const next={...f.g,epoch:2,decision:{...f.g.decision,ticketHash:'new-ticket'}};
  const updated=createLogicalPolicy({...f.d,successorScope:g=>g.decision.ticketHash==='new-ticket'});
  await assert.rejects(updated.grantJoin(next));
  assert.equal((await f.api.grantJoin(f.g)).status,'already_granted');
  assert.equal(await f.api.authorize(p('kilo'),r('termux'),'publish'),true);
 }finally{f.db.close();}
});
