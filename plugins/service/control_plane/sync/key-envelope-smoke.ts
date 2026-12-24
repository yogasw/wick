// Actual local Workerd SQLite Durable Object + separated private named RPCs.
// Opaque bytes are synthetic; identity fixture simulates proof-aware RPC.
import assert from "node:assert/strict";
import {spawn} from "node:child_process";
import {once} from "node:events";
import {mkdtemp,mkdir,rm,writeFile} from "node:fs/promises";
import {tmpdir} from "node:os";
import {join} from "node:path";
import {writeModule} from "../tools/worker-module.ts";
const cwd=await mkdtemp(join(tmpdir(),"wick-key-envelope-"));
const port=Number(process.env.WORKERD_TEST_PORT??"19867");
let proc,closed;
try{
 await mkdir(join(cwd,"sync"));await mkdir(join(cwd,"worker/src"),{recursive:true});await mkdir(join(cwd,"state"));
 const names=["sync/key-envelope-entrypoint","sync/key-envelope-registry","worker/src/store","worker/src/database-join","worker/src/auth","sync/join-r2-restore-policy"];
 for(const n of names)await writeModule(new URL("../"+n+".ts",import.meta.url),join(cwd,n+".mjs"));
 await writeFile(join(cwd,"identity.mjs"),`
 import {WorkerEntrypoint} from "cloudflare:workers";
 export class Identity extends WorkerEntrypoint{
  async authenticateIntent(w,n,t,s,p,i){const v=JSON.parse(i);return w==="lab"&&n==="kilo"&&v.workspace===w&&v.actor_node===n&&t==="fixture"&&p==="A".repeat(86)?{workspace:w,nodeId:n}:null;}
  async isProofRegisteredAndNotRevoked(w,n){return w==="lab"&&n==="kilo";}
 }`);
 await writeFile(join(cwd,"front.mjs"),`
 export default {async fetch(req,env){
 const raw=crypto.getRandomValues(new Uint8Array(1300));
 const digest=Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",raw)),v=>v.toString(16).padStart(2,"0")).join("");
 const scope={purpose:"snapshot",workspace:"lab",dataset:"db",sender:"kilo",receiver:"kilo",keyId:"key",keyEpoch:1,recoveryFingerprint:"a".repeat(64),envelopeSHA256:digest};
 const query={purpose:scope.purpose,workspace:scope.workspace,dataset:scope.dataset,sender:scope.sender,receiver:scope.receiver,keyId:scope.keyId,keyEpoch:scope.keyEpoch};
 const credential={nodeId:"kilo",token:"fixture",sequence:1,proof:"A".repeat(86)};
 const expectReject=async fn=>{let failed=false;try{await fn();}catch{failed=true;}if(!failed)throw Error("expected rejection");};
 await expectReject(()=>env.PUBLISH.publish(scope,raw,credential));
 await env.POLICY.setPolicy(scope,true,0);
 if(await env.READY.resolveCommitted(query)!==null)throw Error("premature ready");
 if(await env.READ.read(scope,credential)!==null)throw Error("authorized absent not null");
 await expectReject(()=>env.PUBLISH.publish(scope,raw,{...credential,nodeId:"other"}));
 if(!(await env.PUBLISH.publish(scope,raw,credential)).created)throw Error("missing create");
 if((await env.PUBLISH.publish(scope,raw,credential)).created)throw Error("duplicate create");
 const exact=await env.READY.resolveCommitted(query);
 if(exact.envelopeSHA256!==digest||exact.recoveryFingerprint!==scope.recoveryFingerprint)throw Error("wrong policy metadata");
 const received=await env.READ.read(scope,credential);
 if(received.length!==raw.length||received.some((v,i)=>v!==raw[i]))throw Error("wrong envelope");
 await expectReject(()=>env.READY.read(scope,credential)); // metadata-only RPC
 await expectReject(()=>env.PUBLISH.setPolicy(scope,false,1)); // publisher cannot mutate
 await env.POLICY.setPolicy(scope,false,1);
 await expectReject(()=>env.READ.read(scope,credential));
 await expectReject(()=>env.READY.resolveCommitted(query));
 return Response.json({passed:true});
 }}`);
 const mods=(ns:string[])=>ns.map(n=>`(name="${n}.mjs",esModule=embed "${n}.mjs")`).join(",");
 const bind=(n:string,s:string,e:string)=>`(name="${n}",service=(name="${s}",entrypoint="${e}"))`;
 const worker=(n:string,list:string[],b:string[],extra="")=>`(name="${n}",worker=(compatibilityDate="2026-12-17",modules=[${mods(list)}],bindings=[${b.join(",")}]${extra}))`;
 const services=[worker("registry",names,['(name="WORKSPACE_ID",text="lab")','(name="KEY_ENVELOPE_ENABLED",text="true")',
 '(name="KEY_ENVELOPE_REGISTRY",durableObjectNamespace=(className="KeyEnvelopeRegistry"))',bind("SYNC_NODE_IDENTITY","identity","Identity")],
 ',durableObjectNamespaces=[(className="KeyEnvelopeRegistry",uniqueKey="fixture-envelopes",enableSql=true)],durableObjectStorage=(localDisk="disk")'),
 worker("identity",["identity"],[]),worker("front",["front"],[bind("POLICY","registry","KeyEnvelopePolicyManager"),bind("PUBLISH","registry","KeyEnvelopePublisher"),bind("READ","registry","KeyEnvelopeRecipient"),bind("READY","registry","KeyEnvelopeReadiness")]),
 '(name="disk",disk=(path="state",writable=true))'];
 await writeFile(join(cwd,"config.capnp"),'using Workerd=import "/workerd/workerd.capnp";\nconst config:Workerd.Config=(services=['+services.join(",")+'],sockets=[(name="test",address="127.0.0.1:'+port+'",http=(),service="front")]);');
 proc=spawn(process.env.WORKERD_BIN??"workerd",["serve","config.capnp","config"],{cwd});closed=once(proc,"close");let output="",timer;
 const ready=new Promise(resolve=>{const f=buf=>{output+=buf;if(output.includes("Listening on"))resolve();};proc.stdout.on("data",f);proc.stderr.on("data",f);});
 try{await Promise.race([ready,closed.then(()=>{throw Error(output)}),new Promise((_,reject)=>{timer=setTimeout(()=>reject(Error(output)),10000)})]);}finally{clearTimeout(timer);}
 const r=await fetch("http://127.0.0.1:"+port,{signal:AbortSignal.timeout(30000)});
 assert.equal(r.status,200,output+"\n"+await r.clone().text());assert.deepEqual(await r.json(),{passed:true});
 console.log("PASS: actual Workerd private opaque envelope RPC + SQLite DO, single-device synthetic recovery, metadata-only readiness and revoke");
}finally{proc?.kill();await closed?.catch(()=>{});await rm(cwd,{recursive:true,force:true});}
