// Embeds the built owner dashboard (dashboard/dist) into the Gate Worker bundle
// at build time. The Gate serves it through makeOwnerIngress from an in-memory
// asset map (path → [content-type, base64]); there is no Workers assets binding.
// worker/src/gate.ts imports the virtual module "wick:gate-dashboard".
import {createHash} from "node:crypto";
import {readdir,readFile,stat} from "node:fs/promises";
import {extname,join,relative,sep} from "node:path";

export const GATE_DASHBOARD_MODULE="wick:gate-dashboard";
export type GateDashboard={assets:Record<string,[string,string]>,revision:string};

const TYPES:Record<string,string>={
  ".html":"text/html; charset=utf-8",".js":"application/javascript; charset=utf-8",".css":"text/css; charset=utf-8",
  ".svg":"image/svg+xml",".png":"image/png",".ico":"image/x-icon",".webp":"image/webp",".json":"application/json; charset=utf-8",
  ".woff2":"font/woff2",".txt":"text/plain; charset=utf-8",
};
// Cloudflare Pages control files and source maps are never served by the Gate;
// the owner ingress sets its own security headers on every asset.
const skip=(path:string)=>path==="/_headers"||path==="/_redirects"||path.endsWith(".map");

async function files(dir:string):Promise<string[]>{
  const out:string[]=[];
  for(const e of await readdir(dir,{withFileTypes:true})){
    const p=join(dir,e.name);
    if(e.isDirectory())out.push(...await files(p));
    else if(e.isFile())out.push(p);
    else throw Error("gate_dashboard_unsupported_entry:"+e.name);
  }
  return out;
}

export async function gateDashboardAssets(dist:string):Promise<GateDashboard>{
  if(!(await stat(join(dist,"index.html")).catch(()=>null))?.isFile())
    throw Error(`gate_dashboard_not_built: ${join(dist,"index.html")} is missing (run \`bun install && bun run build\` in dashboard/)`);
  const assets:Record<string,[string,string]>={};
  for(const file of (await files(dist)).sort()){
    const path="/"+relative(dist,file).split(sep).join("/");
    if(skip(path))continue;
    const type=TYPES[extname(path).toLowerCase()];
    if(!type)throw Error("gate_dashboard_unknown_type:"+path);
    assets[path]=[type,(await readFile(file)).toString("base64")];
  }
  assets["/"]=assets["/index.html"];
  const sorted=Object.fromEntries(Object.entries(assets).sort(([a],[b])=>a<b?-1:a>b?1:0));
  const revision=createHash("sha256").update(JSON.stringify(sorted)).digest("hex").slice(0,8);
  return {assets:sorted,revision};
}

// esbuild plugin resolving the virtual module for entries that import it; other
// entries never read dashboard/dist.
export function gateDashboardPlugin(dist:string){
  return {name:"gate-dashboard",setup(b:import("esbuild").PluginBuild){
    b.onResolve({filter:/^wick:gate-dashboard$/},()=>({path:GATE_DASHBOARD_MODULE,namespace:"gate-dashboard"}));
    b.onLoad({filter:/.*/,namespace:"gate-dashboard"},async()=>({loader:"js",
      contents:"export default "+JSON.stringify(await gateDashboardAssets(dist))+";"}));
  }};
}
