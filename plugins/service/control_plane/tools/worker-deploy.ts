// One deploy path for the control-plane Workers, called by the generic
// `deploy-from-source.sh --with-service control_plane` hook (deploy-hook.sh).
// Builds each declared Worker bundle, uploads only changed bundles as a
// content-only upload (bindings, secrets and DO namespaces stay as they are),
// then applies declared plain-text settings that differ from the live ones.
// Credentials come only from CLOUDFLARE_API_TOKEN / CLOUDFLARE_ACCOUNT_ID.
import {createHash} from "node:crypto";
import {mkdir,readFile,writeFile} from "node:fs/promises";
import {dirname,join,resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {gateDashboardPlugin} from "./gate-dashboard.ts";

export type WorkerDecl={name:string,entry:string};
export type DeployFile={workers:WorkerDecl[],settings?:Record<string,Record<string,string>>};
export type DeployState={workers:Record<string,{bundleSHA256:string}>};
export type Binding={name:string,type:string,[k:string]:unknown};
type Fetch=(url:string,init?:RequestInit)=>Promise<Response>;

const NAME=/^[a-z0-9][a-z0-9-]{0,62}$/u, KEY=/^[A-Z][A-Z0-9_]{0,127}$/u;
export const sha256=(b:Uint8Array|string)=>createHash("sha256").update(b).digest("hex");

export function parseDeployFile(raw:string):DeployFile{
  const v=JSON.parse(raw) as DeployFile;
  if(!Array.isArray(v.workers)||v.workers.length===0)throw Error("deploy_file_no_workers");
  const names=new Set<string>();
  for(const w of v.workers){
    if(!NAME.test(w?.name)||typeof w.entry!=="string"||!/^[a-z0-9/_.-]+\.ts$/u.test(w.entry)||w.entry.includes(".."))throw Error("deploy_file_worker_invalid");
    if(names.has(w.name))throw Error("deploy_file_worker_duplicate");names.add(w.name);
  }
  for(const [name,vars] of Object.entries(v.settings??{})){
    if(!names.has(name))throw Error("deploy_file_settings_unknown_worker");
    for(const [k,val] of Object.entries(vars))if(!KEY.test(k)||typeof val!=="string")throw Error("deploy_file_setting_invalid");
  }
  return v;
}

// Change detection: a bundle is uploaded when it differs from the last
// successful upload recorded for that Worker (or with force).
export function changedBundles(built:Record<string,string>,state:DeployState,force=false):string[]{
  return Object.keys(built).filter(n=>force||state.workers[n]?.bundleSHA256!==built[n]);
}

// Settings differing from the live plain-text bindings of that Worker.
export function settingsDelta(declared:Record<string,string>,live:Binding[]):Record<string,string>{
  const cur=new Map(live.filter(b=>b.type==="plain_text").map(b=>[b.name,b.text]));
  return Object.fromEntries(Object.entries(declared).filter(([k,v])=>cur.get(k)!==v));
}

// Merged binding list for a settings PATCH: every existing binding kept,
// secrets inherited (never resent), declared plain-text values set.
export function mergeBindings(live:Binding[],delta:Record<string,string>):Binding[]{
  const out=live.filter(b=>!(b.type==="plain_text"&&b.name in delta)).map(b=>b.type==="secret_text"?{name:b.name,type:"inherit"}:b);
  for(const [name,text] of Object.entries(delta)){
    if(live.some(b=>b.name===name&&b.type!=="plain_text"))throw Error("deploy_setting_shadows_binding:"+name);
    out.push({name,type:"plain_text",text});
  }
  return out;
}

// The Gate entry (worker/src/gate.ts) inlines the built dashboard from
// dashboardDist (default dashboard/dist, or CONTROL_PLANE_DASHBOARD_DIST).
export async function buildBundle(root:string,entry:string,
  dashboardDist=process.env.CONTROL_PLANE_DASHBOARD_DIST||join(root,"dashboard","dist")):Promise<string>{
  const {build}=await import("esbuild");
  const b=await build({entryPoints:[join(root,entry)],bundle:true,format:"esm",platform:"browser",target:"es2024",
    external:["cloudflare:workers","node:*"],write:false,legalComments:"none",plugins:[gateDashboardPlugin(dashboardDist)]});
  return b.outputFiles[0].text;
}

function api(token:string,account:string,f:Fetch){
  const base=`https://api.cloudflare.com/client/v4/accounts/${account}/workers/scripts/`;
  const call=async(path:string,init:RequestInit)=>{
    const r=await f(base+path,{...init,headers:{authorization:`Bearer ${token}`,...(init.headers??{})}});
    const j=await r.json().catch(()=>null) as {success?:boolean,result?:unknown,errors?:{code:number,message:string}[]}|null;
    if(!r.ok||!j?.success)throw Error(`cloudflare_${r.status}:${(j?.errors??[]).map(e=>e.code).join(",")||"no_detail"}`);
    return j.result;
  };
  return {
    // Content-only upload: keeps bindings, secrets, DO namespaces and settings.
    uploadContent:(name:string,code:string)=>{
      const form=new FormData();
      form.set("metadata",new Blob([JSON.stringify({main_module:"worker.mjs"})],{type:"application/json"}));
      form.set("worker.mjs",new Blob([code],{type:"application/javascript+module"}),"worker.mjs");
      return call(encodeURIComponent(name)+"/content",{method:"PUT",body:form});
    },
    settings:async(name:string)=>((await call(encodeURIComponent(name)+"/settings",{method:"GET"})) as {bindings?:Binding[]}).bindings??[],
    patchBindings:(name:string,bindings:Binding[])=>{
      const form=new FormData();
      form.set("settings",new Blob([JSON.stringify({bindings})],{type:"application/json"}));
      return call(encodeURIComponent(name)+"/settings",{method:"PATCH",body:form});
    },
  };
}

export type RunOptions={root:string,file:string,statePath:string,dryRun:boolean,force:boolean,env:Record<string,string|undefined>,
  fetch?:Fetch,build?:(entry:string)=>Promise<string>,log?:(s:string)=>void};

export async function runWorkerDeploy(o:RunOptions):Promise<"skipped"|"dry-run"|"deployed"|"unchanged">{
  const log=o.log??console.log;
  let raw:string;
  try{raw=await readFile(o.file,"utf8");}catch{log(`control plane Workers: skipped, no declared file ${o.file} (copy deploy.workers.example.json)`);return "skipped";}
  const decl=parseDeployFile(raw);
  const token=o.env.CLOUDFLARE_API_TOKEN, account=o.env.CLOUDFLARE_ACCOUNT_ID;
  if(!o.dryRun&&(!token||!account||!/^[a-f0-9]{32}$/u.test(account))){
    log("control plane Workers: skipped, CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID are not both set in the environment");return "skipped";
  }
  let state:DeployState={workers:{}};
  try{state=JSON.parse(await readFile(o.statePath,"utf8")) as DeployState;state.workers??={};}catch{/* first deploy */}
  const build=o.build??(e=>buildBundle(o.root,e)), code:Record<string,string>={}, built:Record<string,string>={};
  for(const w of decl.workers){code[w.name]=await build(w.entry);built[w.name]=sha256(code[w.name]);}
  const changed=changedBundles(built,state,o.force);
  if(o.dryRun){
    for(const w of decl.workers)log(`${changed.includes(w.name)?"would upload":"unchanged   "} ${w.name} (${w.entry}, sha256 ${built[w.name].slice(0,12)}, ${code[w.name].length} bytes)`);
    for(const [name,vars] of Object.entries(decl.settings??{}))log(`would apply settings to ${name} where different: ${Object.keys(vars).join(", ")}`);
    return "dry-run";
  }
  const cf=api(token!,account!,o.fetch??fetch);
  let did=false;
  for(const name of changed){
    await cf.uploadContent(name,code[name]);did=true;
    state.workers[name]={bundleSHA256:built[name]};
    await mkdir(dirname(o.statePath),{recursive:true});
    await writeFile(o.statePath,JSON.stringify(state,null,1)); // record each success at once
    log(`uploaded ${name} (sha256 ${built[name].slice(0,12)})`);
  }
  for(const [name,vars] of Object.entries(decl.settings??{})){
    const live=await cf.settings(name),delta=settingsDelta(vars,live);
    if(Object.keys(delta).length===0)continue;
    await cf.patchBindings(name,mergeBindings(live,delta));did=true;
    log(`settings ${name}: ${Object.keys(delta).join(", ")}`);
  }
  if(!did)log("control plane Workers: everything up to date");
  return did?"deployed":"unchanged";
}

if(process.argv[1]&&resolve(process.argv[1])===fileURLToPath(import.meta.url)){
  const args=process.argv.slice(2),root=resolve(dirname(fileURLToPath(import.meta.url)),"..");
  const stateHome=process.env.XDG_STATE_HOME||join(process.env.HOME??"/root",".local/state");
  runWorkerDeploy({root,dryRun:args.includes("--dry-run"),force:args.includes("--force"),env:process.env,
    file:process.env.CONTROL_PLANE_WORKERS_FILE||join(root,"deploy.workers.json"),
    statePath:process.env.CONTROL_PLANE_WORKERS_STATE||join(stateHome,"wick-control-plane","worker-deploy.json")})
    .catch(e=>{console.error("control plane Workers:",e instanceof Error?e.message:e);process.exit(1);});
}
