// Local Workerd named-RPC test; the R2 service is synthetic and never
// contacts Cloudflare. WORKERD_BIN=/path/to/workerd node storage-metadata-smoke.ts
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { writeModule } from "../tools/worker-module.ts";

const port = Number(process.env.WORKERD_TEST_PORT ?? "18773");
assert.ok(Number.isInteger(port) && port > 1023 && port <= 65535);
const dir = await mkdtemp(join(tmpdir(),"wick-metadata-smoke-"));
let processHandle;
let stopped;
try {
  for (const name of ["storage-metadata","storage-metadata-entrypoint"]) {
    await writeModule(new URL(name+".ts",import.meta.url),join(dir,name+".mjs"));
  }
  await writeFile(join(dir,"bucket.mjs"),`
import { WorkerEntrypoint } from "cloudflare:workers";
export class FixtureBucket extends WorkerEntrypoint {
  async list(options) {
    if (options.limit !== 1000 || options.include.length !== 0) throw new Error("unbounded list");
    return options.cursor ? {objects:[{key:"private-fixture-b",size:37}],truncated:false} :
      {objects:[{key:"private-fixture-a",size:63}],truncated:true,cursor:"next-page"};
  }
}
export class TemporaryFixtureBucket extends WorkerEntrypoint {
  async list(options) {
    if (options.limit !== 1000 || options.include.length !== 0) throw new Error("unbounded list");
    return {objects:[{key:"private-temporary",size:42}],truncated:false};
  }
}
`);
  await writeFile(join(dir,"harness.mjs"),`
export default { async fetch(_request,env) {
  const result=await env.STORAGE_METADATA.usage();
  if (result.bucketName!=="fixture-bucket" || result.bytes!==100 || result.objects!==2 || !result.complete ||
      JSON.stringify(result).includes("private-fixture")) throw new Error("invalid aggregate");
  const temporary=await env.STORAGE_METADATA.temporaryUsage();
  if (temporary.bucketName!=="fixture-temporary" || temporary.bytes!==42 || temporary.objects!==1 || !temporary.complete || JSON.stringify(temporary).includes("private-temporary")) throw new Error("invalid temporary aggregate");
  for (const method of ["get","put","list","delete"]) {
    let denied=false;
    try { await env.STORAGE_METADATA[method]("fixture"); } catch { denied=true; }
    if(!denied) throw new Error("metadata exposed "+method);
  }
  return Response.json({passed:true});
}};
`);
  await writeFile(join(dir,"smoke.capnp"),[
    'using Workerd = import "/workerd/workerd.capnp";',
    'const config :Workerd.Config = (services = [',
    '(name="harness",worker=(compatibilityDate="2026-12-17",modules=[(name="harness.mjs",esModule=embed "harness.mjs")],bindings=[(name="STORAGE_METADATA",service=(name="storage",entrypoint="StorageMetadata"))])),',
    '(name="storage",worker=(compatibilityDate="2026-12-17",modules=[(name="storage-metadata-entrypoint.mjs",esModule=embed "storage-metadata-entrypoint.mjs"),(name="storage-metadata.mjs",esModule=embed "storage-metadata.mjs")],bindings=[(name="METADATA_BUCKET",service=(name="bucket",entrypoint="FixtureBucket")),(name="METADATA_BUCKET_NAME",text="fixture-bucket"),(name="TEMPORARY_METADATA_BUCKET",service=(name="bucket",entrypoint="TemporaryFixtureBucket")),(name="TEMPORARY_METADATA_BUCKET_NAME",text="fixture-temporary")])),',
    '(name="bucket",worker=(compatibilityDate="2026-12-17",modules=[(name="bucket.mjs",esModule=embed "bucket.mjs")]))],',
    'sockets=[(name="fixture",address="127.0.0.1:'+port+'",http=(),service="harness")]);',
  ].join("\n"));
  processHandle=spawn(process.env.WORKERD_BIN??"workerd",["serve","smoke.capnp","config"],{cwd:dir});
  stopped=once(processHandle,"close");
  let output="";
  const ready=new Promise<void>(resolve=>{
    const read=(chunk:Buffer)=>{output+=chunk.toString();if(output.includes("Listening on"))resolve();};
    processHandle!.stdout.on("data",read);processHandle!.stderr.on("data",read);
  });
  let timer;
  try {
    await Promise.race([ready,stopped.then(([code])=>{throw Error("Workerd stopped "+code+"\n"+output);}),new Promise((_,reject)=>{timer=setTimeout(()=>reject(Error("Workerd startup timeout\n"+output)),5000);})]);
  } finally {clearTimeout(timer);}
  const response=await fetch("http://127.0.0.1:"+port,{signal:AbortSignal.timeout(8000)});
  assert.equal(response.status,200,output);
  assert.deepEqual(await response.json(),{passed:true});
  console.log("PASS: real local Workerd named metadata RPC, aggregate-only result, read/write/list/delete methods denied (synthetic provider).");
} finally {
  processHandle?.kill();
  await stopped?.catch(()=>{});
  await rm(dir,{recursive:true,force:true});
}
