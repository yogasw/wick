// Local Workerd validates exact generated module upload layout and scheduled
// handler, using a test-only in-memory bucket. Not provider R2 evidence.
import {createR2SmokeBundle} from './logical-r2-smoke-bundle.ts';
import {mkdtemp,mkdir,writeFile,rm} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import {join,dirname} from 'node:path';
import {spawn} from 'node:child_process';
import {once} from 'node:events';
import assert from 'node:assert/strict';
const p=createR2SmokeBundle(),dir=await mkdtemp(join(tmpdir(),'wick-logical-provider-bundle-')),port=Number(process.env.WORKERD_TEST_PORT??'19876');
let proc:ReturnType<typeof spawn>|undefined,closed:Promise<unknown>|undefined;
try {
 for(const m of p.modules){await mkdir(dirname(join(dir,m.name)),{recursive:true});await writeFile(join(dir,m.name),m.source);}
 await writeFile(join(dir,'front.mjs'),`import handler from './${p.metadata.main_module}';
 const data=new Map();let writes=0;
 const bucket={async put(k,b,o){if(o.onlyIf.get('If-None-Match')!=='*')throw Error('bad conditional');if(!data.has(k)){data.set(k,b.slice());writes++;}return null;},async get(k){const b=data.get(k);return b?{size:b.length,arrayBuffer:async()=>b.slice().buffer}:null;}};
 export default {async fetch(){if(handler.fetch||!handler.scheduled)throw Error('bad provider entrypoint');await handler.scheduled({}, {LOGICAL_IMMUTABLE:bucket});await handler.scheduled({}, {LOGICAL_IMMUTABLE:bucket});return Response.json({writes,objects:[...data].map(([key,b])=>({key,size:b.length}))});}};
 `);
 const modules=['front.mjs',...p.modules.map(m=>m.name)].map(n=>`(name="${n}",esModule=embed "${n}")`).join(',');
 await writeFile(join(dir,'config.capnp'),`using Workerd=import "/workerd/workerd.capnp";\nconst config:Workerd.Config=(services=[(name="test",worker=(compatibilityDate="2026-12-17",modules=[${modules}]))],sockets=[(name="test",address="127.0.0.1:${port}",http=(),service="test")]);`);
 proc=spawn(process.env.WORKERD_BIN??'workerd',['serve','config.capnp','config'],{cwd:dir});closed=once(proc,'close');let logs='',timer:ReturnType<typeof setTimeout>|undefined;
 const ready=new Promise<void>(resolve=>{const f=(b:Buffer)=>{logs+=b;if(logs.includes('Listening on'))resolve();};proc!.stdout?.on('data',f);proc!.stderr?.on('data',f);});
 try{await Promise.race([ready,closed.then(()=>{throw Error(logs)}),new Promise((_,reject)=>{timer=setTimeout(()=>reject(Error(logs)),10000)})]);}finally{clearTimeout(timer);}
 const r=await fetch('http://127.0.0.1:'+port,{signal:AbortSignal.timeout(20000)});assert.equal(r.status,200,logs);const result=await r.json() as {writes:number,objects:{key:string,size:number}[]};assert.equal(result.writes,3);assert.deepEqual(result.objects,p.review.expected.map(({key,size})=>({key,size})));console.log('PASS: exact private provider bundle modules loaded and scheduled smoke executed twice in Workerd; conditional synthetic bucket only.');
}finally{proc?.kill();await closed?.catch(()=>{});await rm(dir,{recursive:true,force:true});}
