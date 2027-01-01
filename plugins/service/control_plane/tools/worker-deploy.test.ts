import assert from "node:assert/strict";
import test from "node:test";
import {mkdtemp,readFile,writeFile,rm} from "node:fs/promises";
import {tmpdir} from "node:os";
import {join} from "node:path";
import {changedBundles,mergeBindings,parseDeployFile,runWorkerDeploy,settingsDelta,sha256} from "./worker-deploy.ts";

test("change detection uploads only bundles that differ from the last successful upload",()=>{
  const state={workers:{a:{bundleSHA256:"1"},b:{bundleSHA256:"2"}}};
  assert.deepEqual(changedBundles({a:"1",b:"3",c:"4"},state),["b","c"]);
  assert.deepEqual(changedBundles({a:"1"},state),[]);
  assert.deepEqual(changedBundles({a:"1"},state,true),["a"]);
});

test("settings merge keeps every binding, inherits secrets and only sets declared values",()=>{
  const live=[{name:"DO",type:"durable_object_namespace",class_name:"X"},{name:"KEY",type:"secret_text"},{name:"MODE",type:"plain_text",text:"a"},{name:"KEEP",type:"plain_text",text:"k"}];
  assert.deepEqual(settingsDelta({MODE:"a",NEW:"1"},live),{NEW:"1"});
  assert.deepEqual(settingsDelta({MODE:"b"},live),{MODE:"b"});
  assert.deepEqual(mergeBindings(live,{MODE:"b",NEW:"1"}),[live[0],{name:"KEY",type:"inherit"},live[3],{name:"MODE",type:"plain_text",text:"b"},{name:"NEW",type:"plain_text",text:"1"}]);
  assert.throws(()=>mergeBindings(live,{DO:"x"}),/deploy_setting_shadows_binding/);
  assert.throws(()=>parseDeployFile(JSON.stringify({workers:[{name:"a",entry:"../x.ts"}]})),/deploy_file_worker_invalid/);
  assert.throws(()=>parseDeployFile(JSON.stringify({workers:[{name:"a",entry:"a.ts"}],settings:{b:{X:"1"}}})),/unknown_worker/);
});

test("deploy: skip without credentials, dry-run without network, then upload only changed Workers",async()=>{
  const dir=await mkdtemp(join(tmpdir(),"cp-deploy-")),file=join(dir,"workers.json"),statePath=join(dir,"state","s.json");
  await writeFile(file,JSON.stringify({workers:[{name:"wick-cp-gate",entry:"g.ts"},{name:"wick-cp-authority",entry:"a.ts"}],settings:{"wick-cp-authority":{REBASELINE_AUTO_APPROVE:"true"}}}));
  let code:Record<string,string>={"g.ts":"gate v1","a.ts":"authority v1"};
  const calls:string[]=[],logs:string[]=[];
  let live=[{name:"REBASELINE_AUTO_APPROVE",type:"plain_text",text:"false"},{name:"SIGNING",type:"secret_text"}];
  const fetch=async(url:string,init?:RequestInit)=>{
    const m=(init?.method??"GET")+" "+url.replace(/^.*\/workers\/scripts\//u,"");calls.push(m);
    if(m.endsWith("/settings")&&init?.method==="PATCH"){const s=JSON.parse(await ((init.body as FormData).get("settings") as Blob).text());live=s.bindings.map((b:any)=>b.type==="inherit"?{name:b.name,type:"secret_text"}:b);}
    return new Response(JSON.stringify({success:true,result:m.startsWith("GET")?{bindings:live}:{}}),{status:200});
  };
  const base={root:dir,file,statePath,force:false,fetch,build:async(e:string)=>code[e],log:(s:string)=>logs.push(s)};
  const acct="0123456789abcdef0123456789abcdef";
  assert.equal(await runWorkerDeploy({...base,dryRun:false,env:{}}),"skipped");
  assert.equal(await runWorkerDeploy({...base,dryRun:true,env:{}}),"dry-run");
  assert.equal(calls.length,0);
  assert.ok(logs.some(l=>l.startsWith("would upload wick-cp-gate")));
  const env={CLOUDFLARE_API_TOKEN:"t",CLOUDFLARE_ACCOUNT_ID:acct};
  assert.equal(await runWorkerDeploy({...base,dryRun:false,env}),"deployed");
  assert.deepEqual(calls,["PUT wick-cp-gate/content","PUT wick-cp-authority/content","GET wick-cp-authority/settings","PATCH wick-cp-authority/settings"]);
  assert.deepEqual(live,[{name:"SIGNING",type:"secret_text"},{name:"REBASELINE_AUTO_APPROVE",type:"plain_text",text:"true"}]);
  assert.equal(JSON.parse(await readFile(statePath,"utf8")).workers["wick-cp-gate"].bundleSHA256,sha256("gate v1"));
  calls.length=0;code={...code,"a.ts":"authority v2"};
  assert.equal(await runWorkerDeploy({...base,dryRun:false,env}),"deployed");
  assert.deepEqual(calls,["PUT wick-cp-authority/content","GET wick-cp-authority/settings"]);
  calls.length=0;
  assert.equal(await runWorkerDeploy({...base,dryRun:false,env}),"unchanged");
  assert.deepEqual(calls,["GET wick-cp-authority/settings"]);
  // A failed upload is reported and not recorded as deployed.
  code={...code,"g.ts":"gate v2"};
  const failing=async()=>new Response(JSON.stringify({success:false,errors:[{code:10007,message:"x"}]}),{status:404});
  await assert.rejects(runWorkerDeploy({...base,fetch:failing,dryRun:false,env}),/cloudflare_404:10007/);
  assert.equal(JSON.parse(await readFile(statePath,"utf8")).workers["wick-cp-gate"].bundleSHA256,sha256("gate v1"));
  await rm(dir,{recursive:true,force:true});
});
