import test from 'node:test';
import assert from 'node:assert/strict';
import {createHash} from 'node:crypto';
import {createR2SmokeBundle} from '../../tools/logical-r2-smoke-bundle.ts';
import {runIsolatedR2Smoke} from './isolated-r2-smoke.ts';
import type {SmokeConfig} from './isolated-r2-smoke.ts';
const now=1700000000000;
const sha=(b:Uint8Array)=>createHash('sha256').update(b).digest('hex');
function fixture(overwrite=false){
 const p=createR2SmokeBundle(now),m=p.modules.find(m=>m.name.endsWith('/fixture.mjs'))!;
 const c=JSON.parse(m.source.slice('export default '.length,-1)) as SmokeConfig;
 const objects=new Map<string,Uint8Array>();let writes=0;
 const bucket={async put(k:string,data:Uint8Array,opts:{onlyIf:Headers,sha256:string}){assert.equal(opts.onlyIf.get('If-None-Match'),'*');assert.equal(opts.sha256,sha(data));if(!objects.has(k)||overwrite){objects.set(k,data.slice());writes++;}return null;},async get(k:string){const b=objects.get(k);return b?{size:b.length,arrayBuffer:async()=>b.slice().buffer as ArrayBuffer}:null;}};
 return {p,c,objects,bucket,writes:()=>writes};
}
test('offline bundle: actual adapter conditional retry, collision, scope, lease, success marker',async()=>{
 const f=fixture(),p=f.p;
 assert.equal(p.config.workers_dev,false);assert.equal(p.config.preview_urls,false);assert.deepEqual(p.config.triggers.crons,[]);assert.equal(p.metadata.bindings.length,1);assert.equal(p.metadata.bindings[0].bucket_name,'wick-controlplane-immutable-staging');
 assert.ok(p.modules.every(m=>!m.source.includes('wick-agent-temporary')));assert.ok(p.modules[0].source.includes('scheduled('));assert.ok(!p.modules[0].source.includes('fetch('));
 assert.deepEqual(await runIsolatedR2Smoke(f.bucket,f.c,()=>now),{passed:true,repeated:false,objects:3});assert.equal(f.writes(),3);
 for(const x of p.review.expected){assert.equal(f.objects.get(x.key)?.length,x.size);assert.equal(sha(f.objects.get(x.key)!),x.sha256);}
 assert.deepEqual(await runIsolatedR2Smoke(f.bucket,f.c,()=>now),{passed:true,repeated:true,objects:3});assert.equal(f.writes(),3);
 await assert.rejects(runIsolatedR2Smoke(f.bucket,f.c,()=>f.c.expiresAt));
 f.objects.delete(p.review.expected[0].key);await assert.rejects(runIsolatedR2Smoke(f.bucket,f.c,()=>now));
});
test('provider that overwrites an immutable key fails and writes no success marker',async()=>{
 const f=fixture(true);await assert.rejects(runIsolatedR2Smoke(f.bucket,f.c,()=>now));assert.equal(f.objects.has(f.p.review.markerKey),false);
});
