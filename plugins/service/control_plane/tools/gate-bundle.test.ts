import assert from "node:assert/strict";
import test from "node:test";
import {generateKeyPairSync,sign} from "node:crypto";
import {mkdir,mkdtemp,rm,writeFile} from "node:fs/promises";
import {tmpdir} from "node:os";
import {dirname,join} from "node:path";
import {fileURLToPath,pathToFileURL} from "node:url";
import {buildBundle} from "./worker-deploy.ts";
import {gateDashboardAssets} from "./gate-dashboard.ts";

const root=join(dirname(fileURLToPath(import.meta.url)),"..");
const html="<!doctype html><title>Gate fixture</title><script type=\"module\" src=\"/assets/app-1.js\"></script>";

async function fixtureDist(dir:string):Promise<string>{
  const dist=join(dir,"dist");
  await mkdir(join(dist,"assets"),{recursive:true});
  await writeFile(join(dist,"index.html"),html);
  await writeFile(join(dist,"assets","app-1.js"),"console.log(1)");
  await writeFile(join(dist,"assets","app-1.css"),"body{}");
  await writeFile(join(dist,"assets","app-1.js.map"),"{}");
  await writeFile(join(dist,"_headers"),"/*\n  X-Frame-Options: DENY\n");
  return dist;
}

test("dashboard assets: index served at / and /index.html, Pages files and maps skipped, stable revision",async()=>{
  const dir=await mkdtemp(join(tmpdir(),"cp-gate-assets-"));
  try{
    await assert.rejects(gateDashboardAssets(join(dir,"missing")),/gate_dashboard_not_built/);
    const dist=await fixtureDist(dir);
    const a=await gateDashboardAssets(dist);
    assert.deepEqual(Object.keys(a.assets),["/","/assets/app-1.css","/assets/app-1.js","/index.html"]);
    assert.deepEqual(a.assets["/"],["text/html; charset=utf-8",Buffer.from(html).toString("base64")]);
    assert.equal(a.assets["/assets/app-1.js"][0],"application/javascript; charset=utf-8");
    assert.match(a.revision,/^[0-9a-f]{8}$/);
    assert.equal((await gateDashboardAssets(dist)).revision,a.revision);
    await writeFile(join(dist,"assets","font.xyz"),"x");
    await assert.rejects(gateDashboardAssets(dist),/gate_dashboard_unknown_type:\/assets\/font\.xyz/);
  }finally{await rm(dir,{recursive:true,force:true});}
});

test("gate bundle exports the Gate entrypoints and serves the embedded dashboard at GET /",async(t)=>{
  const dir=await mkdtemp(join(tmpdir(),"cp-gate-bundle-"));
  try{
    const code=await buildBundle(root,"worker/src/gate.ts",await fixtureDist(dir));
    const exported=/export\s*\{([^}]*)\};?\s*$/u.exec(code)?.[1].split(",").map(s=>s.trim().split(/\s+as\s+/u).pop()).sort();
    assert.deepEqual(exported,["Registry","RegistryChunkIdentity","RegistryJoinIdentity","RegistrySyncIdentity","default","makeOwnerIngress"]);
    assert.doesNotMatch(code,/from\s*["'](?!cloudflare:workers["'])[^"']+["']/u,"only cloudflare:workers stays external");

    // Load the real bundle under node with a minimal cloudflare:workers stand-in.
    await writeFile(join(dir,"cf.mjs"),"export class WorkerEntrypoint{constructor(ctx,env){this.ctx=ctx;this.env=env}}\nexport class DurableObject extends WorkerEntrypoint{}\n");
    await writeFile(join(dir,"gate.mjs"),code.replace(/from\s*["']cloudflare:workers["']/gu,'from "./cf.mjs"'));
    const gate=(await import(pathToFileURL(join(dir,"gate.mjs")).href)).default as {fetch(r:Request,e:unknown,c:unknown):Promise<Response>};

    const owner="https://gate.example.test",machine="https://device.example.test",team="https://gate-fixture.cloudflareaccess.com";
    const key=generateKeyPairSync("rsa",{modulusLength:2048}),now=Math.floor(Date.now()/1000),enc=(v:unknown)=>Buffer.from(JSON.stringify(v)).toString("base64url");
    const token=(sub="owner")=>{const p=enc({alg:"RS256",kid:"fixture"})+"."+enc({iss:team,sub,email:"owner@example.test",type:"app",aud:["fixture"],iat:now,exp:now+900});
      return p+"."+sign("RSA-SHA256",Buffer.from(p),key.privateKey).toString("base64url");};
    t.mock.method(globalThis,"fetch",async(input:unknown)=>{assert.equal(input,team+"/cdn-cgi/access/certs");return Response.json({keys:[{...key.publicKey.export({format:"jwk"}),kid:"fixture"}]});});
    const env={DASHBOARD_ORIGIN:owner,GATE_MACHINE_ORIGIN:machine,WORKSPACE_ID:"lab",ACCESS_TEAM_URL:team,ACCESS_OWNER_SUB:"owner",ACCESS_AUDIENCE:"fixture"};
    const get=(path:string,jwt=token(),origin=owner)=>gate.fetch(new Request(origin+path,{headers:{"cf-access-jwt-assertion":jwt}}),env,{});

    const res=await get("/");
    assert.equal(res.status,200);
    assert.equal(res.headers.get("content-type"),"text/html; charset=utf-8");
    assert.equal(await res.text(),html);
    assert.match(res.headers.get("x-wick-dashboard-revision")??"",/^[0-9a-f]{8}$/);
    assert.match(res.headers.get("content-security-policy")??"",/frame-ancestors 'none'/);
    assert.equal((await get("/index.html")).headers.get("content-type"),"text/html; charset=utf-8");
    assert.equal((await get("/assets/app-1.js")).headers.get("content-type"),"application/javascript; charset=utf-8");
    assert.equal((await get("/_headers")).status,404);
    assert.equal((await get("/","")).status,403);
    assert.equal((await get("/",token("other"))).status,403);
    assert.equal((await get("/",token(),"https://other.example.test")).status,404);
  }finally{await rm(dir,{recursive:true,force:true});}
});
