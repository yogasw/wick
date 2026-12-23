// Local Workerd's native DigestStream, FixedLengthStream and actual scheduling
// guard are tested against bounded synthetic mock storage, not Cloudflare R2.
import assert from "node:assert/strict";
import {spawn} from "node:child_process";
import {once} from "node:events";
import {mkdtemp,rm,writeFile} from "node:fs/promises";
import {tmpdir} from "node:os";
import {join} from "node:path";
import {writeModule} from "../tools/worker-module.ts";
const port = Number(process.env.WORKERD_TEST_PORT ?? "19766");
assert.ok(Number.isSafeInteger(port)&&port>1023&&port<65536);
const cwd = await mkdtemp(join(tmpdir(),"wick-r2-canary-smoke-"));
let proc, closed;
try {
  const names = ["provider-canary","provider-canary-fixture","provider-canary-worker","stream-multipart","stream-promotion"];
  for (const name of names) await writeModule(new URL(name+".ts",import.meta.url),join(cwd,name+".mjs"));
  await writeFile(join(cwd,"harness.mjs"),`
    import {runProviderCanary} from "./provider-canary.mjs";
    import {fixture} from "./provider-canary-fixture.mjs";
    import canary from "./provider-canary-worker.mjs";
    export default { async fetch() {
      const runId="a2345678-1234-4234-8234-123456789abc";
      const f=fixture(()=>new crypto.DigestStream("SHA-256"));
      const publicResponse=canary.fetch();
      if(publicResponse.status!==404)throw Error("public route exposed");
      await canary.scheduled({scheduledTime:Date.now()},f.env);
      if(f.counters.create!==0)throw Error("disabled canary not inert");
      const minute=Math.floor(Date.now()/60000)*60000;
      const env={...f.env,CANARY_RUN_ID:runId,CANARY_SCHEDULED_MINUTE:String(minute)};
      await canary.scheduled({scheduledTime:minute-60000},env);
      if(f.counters.create!==0)throw Error("wrong minute not inert");
      await canary.scheduled({scheduledTime:minute},env);
      const result=f.markerWrites.at(-1);
      if(result.status!=="passed"||f.counters.parts!==24||f.counters.tries!==2||f.counters.reads!==1||f.counters.deletes!==2) {
        throw Error(JSON.stringify({result,counters:f.counters}));
      }
      if((await runProviderCanary(f.env,runId)).status!=="already_claimed")throw Error("duplicate run");
      return Response.json({passed:true});
    }};
  `);
  const modules=["harness",...names].map(name=>`(name="${name}.mjs",esModule=embed "${name}.mjs")`).join(",");
  await writeFile(join(cwd,"config.capnp"),`using Workerd=import "/workerd/workerd.capnp";\nconst config:Workerd.Config=(services=[(name="harness",worker=(compatibilityDate="2026-12-17",modules=[${modules}]))],sockets=[(name="test",address="127.0.0.1:${port}",http=(),service="harness")]);`);
  proc=spawn(process.env.WORKERD_BIN??"workerd",["serve","config.capnp","config"],{cwd});
  closed=once(proc,"close");
  let output="",timeout;
  const ready=new Promise(resolve=>{const log=chunk=>{output+=chunk;if(output.includes("Listening on"))resolve();};proc.stdout.on("data",log);proc.stderr.on("data",log);});
  try {await Promise.race([ready,closed.then(()=>{throw Error(output)}),new Promise((_,reject)=>{timeout=setTimeout(()=>reject(Error(output)),5000)})]);} finally {clearTimeout(timeout);}
  const result=await fetch(`http://127.0.0.1:${port}`,{signal:AbortSignal.timeout(120000)});
  assert.equal(result.status,200,output+"\n"+await result.clone().text());
  assert.deepEqual(await result.json(),{passed:true});
  console.log("PASS: local Workerd native digest/fixed-length 185 MiB + mock provider retry, exact cleanup, private scheduled guard");
} finally {proc?.kill();await closed?.catch(()=>{});await rm(cwd,{recursive:true,force:true});}
