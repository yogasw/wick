import assert from "node:assert/strict";
import test from "node:test";
import {chunkMachineFetch,withMachineIngress} from "../src/machine-ingress.ts";
const machine="https://devices.example.test",owner="https://gate.example.test",base="/v1/chunks";
function fixture(){
 const calls:string[]=[],rateKeys:string[]=[];
 const coordinator={async receipt(){calls.push("receipt");return null;},async begin(){calls.push("begin");},
 async status(){calls.push("status");return {phase:0};},async operation(phase:string){calls.push(phase);},async commit(){calls.push("commit");return {signature:"fixture"};}};
 const recipient={async renewReceipt(){calls.push("renew");return {signature:"fixture"};},async readChunk(){calls.push("read");return new Uint8Array([1]);}};
 const env={GATE_MACHINE_INGRESS_ENABLED:"true",GATE_CHUNK_INGRESS_ENABLED:"true",ENROLLED_SYNC_CHUNK_IDENTITY:"true",
 GATE_MACHINE_ORIGIN:machine,DASHBOARD_ORIGIN:owner,NODE_REQUEST_AUTH:"proof-v1",WORKSPACE_ID:"lab",
 CHUNK_COORDINATOR:coordinator,CHUNK_RECIPIENT_COORDINATOR:recipient,
 GATE_MACHINE_RATE_LIMITER:{async limit({key}:{key:string}){rateKeys.push(key);return {success:true};}}};
 return {env,calls,rateKeys};
}
const req=(path:string,method="POST",origin=machine,headers:Record<string,string>={})=>new Request(origin+path,{method,headers:{"cf-connecting-ip":"203.0.113.2",...headers}});
const b64=(o:unknown)=>Buffer.from(JSON.stringify(o)).toString("base64url");
function validStatus(){
 const digest="a".repeat(64);
 return req(base+"/status","POST",machine,{"Wick-Chunk-Intent":b64({action:"status",workspace:"lab",actor_node:"node",manifestSHA256:digest,index:0,chunkSHA256:digest}),"Wick-Chunk-Credential":b64({nodeId:"node",token:"fixture",sequence:1,proof:"A".repeat(86)})});
}
test("chunk ingress exact machine host/action/method, both feature flags and proof config",async()=>{
 const {env,calls,rateKeys}=fixture();
 for(const r of [req(base+"/status","GET"),req(base+"/status","OPTIONS"),req(base+"/stage"),req(base+"/status","PUT"),req(base+"/status","POST",owner),
 req(base+"/status","POST","http://devices.example.test"),req(base+"/status?"),req(base+"/status?foo=bar"),req(base+"/status/"),
 req(base+"/%73tatus"),req(base+"/storage"),req(base+"/grant"),req(base+"/../nodes"),req(base)])assert.equal((await chunkMachineFetch(r,env)).status,404,r.url);
 for(const overrides of [{GATE_CHUNK_INGRESS_ENABLED:undefined},{GATE_CHUNK_INGRESS_ENABLED:"false"},{GATE_MACHINE_INGRESS_ENABLED:undefined}])
 assert.equal((await chunkMachineFetch(validStatus(),{...env,...overrides})).status,404);
 for(const overrides of [{NODE_REQUEST_AUTH:"legacy"},{NODE_REQUEST_AUTH:undefined},{ENROLLED_SYNC_CHUNK_IDENTITY:undefined},{CHUNK_COORDINATOR:undefined},{CHUNK_RECIPIENT_COORDINATOR:undefined},{GATE_MACHINE_RATE_LIMITER:undefined}, {CHUNK_COORDINATOR:{}}])
 assert.equal((await chunkMachineFetch(validStatus(),{...env,...overrides} as any)).status,503);
 assert.deepEqual(calls,[]);assert.deepEqual(rateKeys,[]);
});
test("rate limiter failure denies before any private coordinator call; browser and alternate IP rejected",async()=>{
 const {env,calls,rateKeys}=fixture();
 for(const headers of [{origin:owner},{"cf-connecting-ip":"2a06:98c0:3600::103"},{"cf-connecting-ip":"","x-forwarded-for":"203.0.113.2"}]){
  assert.equal((await chunkMachineFetch(req(base+"/status","POST",machine,headers),env)).status,403);
 }
 for(const limit of [()=>null,()=>{throw Error("fixture");}]){
  assert.equal((await chunkMachineFetch(validStatus(),{...env,GATE_MACHINE_RATE_LIMITER:{limit}} as any)).status,503);
 }
 const limited=await chunkMachineFetch(validStatus(),{...env,GATE_MACHINE_RATE_LIMITER:{limit:async()=>({success:false})}});
 assert.equal(limited.status,429);assert.equal(limited.headers.get("retry-after"),"60");
 assert.deepEqual(calls,[]);assert.deepEqual(rateKeys,[]);
 // Header-less request fails proof envelope parsing; no downstream call.
 assert.equal((await chunkMachineFetch(req(base+"/status"),env)).status,403);
 assert.deepEqual(calls,[]);
 assert.equal((await chunkMachineFetch(validStatus(),env)).status,200);
 assert.deepEqual(calls,["status"]);assert.deepEqual(rateKeys,["lab:chunks:203.0.113.2","lab:chunks:203.0.113.2"]);
});
test("owner-origin chunk path never hits owner wrapper",async()=>{
 const {env,calls}=fixture();
 let ownerCalls=0;
 const gate=withMachineIngress({fetch(){ownerCalls++;return new Response(null,{status:401});}});
 const ctx={} as ExecutionContext;
 assert.equal((await gate.fetch(req(base+"/status","POST",owner),env,ctx)).status,404);
 assert.equal((await gate.fetch(req(base+"/anything","POST",owner),env,ctx)).status,404);
 assert.equal((await gate.fetch(req("/v1/nodes","GET",owner),env,ctx)).status,401);
 assert.equal(ownerCalls,1);
 assert.deepEqual(calls,[]);
});

test("network empty-body stream is accepted only at EOF; injected body denied",async()=>{
 const {env,calls}=fixture();
 const good=validStatus();
 const empty=new ReadableStream({start(c){c.close();}});
 const withStream=new Request(good.url,{method:"POST",headers:good.headers,body:empty,duplex:"half"} as RequestInit);
 assert.equal((await chunkMachineFetch(withStream,env)).status,200);
 const injected=new ReadableStream({start(c){c.enqueue(Uint8Array.of(1));c.close();}});
 const bad=new Request(good.url,{method:"POST",headers:good.headers,body:injected,duplex:"half"} as RequestInit);
 assert.equal((await chunkMachineFetch(bad,env)).status,403);
 assert.deepEqual(calls,["status"]);
});

test("compact range admits only bounded machine requests and charges shared limiter per chunk",async()=>{
 const {env,calls,rateKeys}=fixture();
 const d="a".repeat(64);
 const coordinator={...env.CHUNK_COORDINATOR,
  async begin(){calls.push("begin");return {manifestSHA256:d,ensureProtocol:2,progress:"0000"};},
  async ensure(){calls.push("ensure");},
  async ensureRange(digest:string,index:number,rangeHash:string,count:number,credential:unknown,body:Uint8Array){
   assert.equal(digest,d);assert.equal(index,0);assert.equal(rangeHash,d);
   assert.equal(count,2);assert.equal(body.length,2);calls.push("ensure_range");
  }};
 const configured={...env,CHUNK_COORDINATOR:coordinator};
 function range(count:number,origin=machine,extra:Record<string,string>={}){
  const intent={action:"ensure_range",workspace:"lab",actor_node:"node",manifestSHA256:d,index:0,chunkSHA256:d,count};
  const credential={nodeId:"node",token:"fixture",sequence:1,proof:"A".repeat(86)};
  return new Request(origin+base+"/ensure_range",{method:"PUT",headers:{"cf-connecting-ip":"203.0.113.2","Wick-Chunk-Intent":b64(intent),"Wick-Chunk-Credential":b64(credential),"content-type":"application/octet-stream","content-length":"2",...extra},body:new Uint8Array([1,2])});
 }
 assert.equal((await chunkMachineFetch(range(5),configured)).status,403);
 assert.equal((await chunkMachineFetch(range(2,owner),configured)).status,404);
 assert.equal((await chunkMachineFetch(range(2,machine,{origin:owner}),configured)).status,403);
 let attempts=0;
 const budget={...configured,GATE_MACHINE_RATE_LIMITER:{limit:async()=>({success:++attempts<2})}};
 assert.equal((await chunkMachineFetch(range(2),budget)).status,429);
 assert.deepEqual(calls,[]);
 assert.equal((await chunkMachineFetch(range(2),configured)).status,204);
 assert.deepEqual(rateKeys,["lab:chunks:203.0.113.2","lab:chunks:203.0.113.2"]);
 assert.deepEqual(calls,["ensure_range"]);
});
