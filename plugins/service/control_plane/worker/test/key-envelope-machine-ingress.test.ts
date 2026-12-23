import assert from "node:assert/strict";
import test from "node:test";
import {createHash} from "node:crypto";
import {keyEnvelopeMachineFetch,withMachineIngress} from "../src/machine-ingress.ts";
const machine="https://devices.example.test",owner="https://gate.example.test",base="/v1/key-envelopes";
const payload=new Uint8Array(1300).fill(3);
const envelopeSHA256=createHash("sha256").update(payload).digest("hex");
const scope={purpose:"snapshot",workspace:"lab",dataset:"db",sender:"kilo",receiver:"kilo",keyId:"key",keyEpoch:1,recoveryFingerprint:"a".repeat(64),envelopeSHA256};
const b64=(v:unknown)=>Buffer.from(JSON.stringify(v)).toString("base64url");
function fixture(){
 const calls:string[]=[],rateKeys:string[]=[];
 let stored=false,deny=false;
 const publisher={async publish(candidate,body,credential){
  assert.deepEqual(candidate,scope);assert.deepEqual(body,payload);assert.equal(credential.nodeId,"kilo");
  calls.push("publish");if(deny)throw Error("fixture denied");const created=!stored;stored=true;return {envelopeSHA256,stored:true,created};}};
 const recipient={async read(candidate,credential){assert.deepEqual(candidate,scope);assert.equal(credential.nodeId,"kilo");calls.push("read");if(deny)throw Error("fixture denied");return stored?payload:null;}};
 const env={GATE_MACHINE_INGRESS_ENABLED:"true",GATE_KEY_ENVELOPE_INGRESS_ENABLED:"true",ENROLLED_SYNC_CHUNK_IDENTITY:"true",
  GATE_MACHINE_ORIGIN:machine,DASHBOARD_ORIGIN:owner,NODE_REQUEST_AUTH:"proof-v1",WORKSPACE_ID:"lab",
  KEY_ENVELOPE_PUBLISHER:publisher,KEY_ENVELOPE_RECIPIENT:recipient,GATE_MACHINE_RATE_LIMITER:{async limit({key}){rateKeys.push(key);return {success:true};}}};
 return {env,calls,rateKeys,deny:()=>{deny=true;}};
}
function request(action="read_key_envelope",opts:{origin?:string,path?:string,method?:string,headers?:Record<string,string>,body?:Uint8Array,intent?:Record<string,unknown>,credential?:Record<string,unknown>}={}){
 const writing=action==="store_key_envelope",body=opts.body??(writing?payload:undefined);
 const intent={action,workspace:scope.workspace,actor_node:"kilo",purpose:scope.purpose,dataset:scope.dataset,sender:scope.sender,receiver:scope.receiver,keyId:scope.keyId,keyEpoch:scope.keyEpoch,recoveryFingerprint:scope.recoveryFingerprint,envelopeSHA256,...opts.intent};
 const headers={"cf-connecting-ip":"203.0.113.2","Wick-Key-Intent":b64(intent),"Wick-Key-Credential":b64({nodeId:"kilo",token:"fixture",sequence:1,proof:"A".repeat(86),...opts.credential}),...(body?{"content-type":"application/octet-stream","content-length":String(body.length)}:{}),...opts.headers};
 return new Request((opts.origin??machine)+(opts.path??base+"/"+action),{method:opts.method??(writing?"PUT":"POST"),headers,body});
}
test("key envelope edge exact paths methods origins feature and bindings; no owner fallback",async()=>{
 const {env,calls,rateKeys}=fixture();
 for(const opts of [{method:"GET"},{method:"OPTIONS"},{method:"PUT"},{origin:owner},{origin:"http://devices.example.test"},{path:base+"/read_key_envelope?"},{path:base+"/read_key_envelope?x=1"},{path:base+"/read_key_envelope/"},{path:base+"/policy"},{path:base+"/grant"}]){
   assert.equal((await keyEnvelopeMachineFetch(request("read_key_envelope",opts),env)).status,404);
 }
 for(const override of [{GATE_KEY_ENVELOPE_INGRESS_ENABLED:undefined},{GATE_KEY_ENVELOPE_INGRESS_ENABLED:"false"},{GATE_MACHINE_INGRESS_ENABLED:undefined}])assert.equal((await keyEnvelopeMachineFetch(request(),{...env,...override})).status,404);
 for(const override of [{ENROLLED_SYNC_CHUNK_IDENTITY:undefined},{NODE_REQUEST_AUTH:"legacy"},{KEY_ENVELOPE_PUBLISHER:undefined},{KEY_ENVELOPE_RECIPIENT:undefined},{GATE_MACHINE_RATE_LIMITER:undefined}])assert.equal((await keyEnvelopeMachineFetch(request(),{...env,...override})).status,503);
 let ownerCalls=0;
 const gate=withMachineIngress({fetch(){ownerCalls++;return new Response(null,{status:418});}});
 assert.equal((await gate.fetch(request("read_key_envelope",{origin:owner}),env,{} as ExecutionContext)).status,404);
 assert.equal(ownerCalls,0);assert.deepEqual(calls,[]);assert.deepEqual(rateKeys,[]);
});
test("envelope absence marker only from recipient RPC, exact publish/retry/read and shared rate limit",async()=>{
 const f=fixture();
 const rate=await keyEnvelopeMachineFetch(request(),{...f.env,GATE_MACHINE_RATE_LIMITER:{limit:async()=>({success:false})}});
 assert.equal(rate.status,429);assert.equal(rate.headers.get("retry-after"),"60");assert.deepEqual(f.calls,[]);
 const absent=await keyEnvelopeMachineFetch(request(),f.env);
 assert.equal(absent.status,404);assert.equal(absent.headers.get("Wick-Key-Status"),"absent");
 for(const opts of [{intent:{actor_node:"other"}},{credential:{nodeId:"other"}},{intent:{purpose:"baseline"}},{intent:{arbitrary:true}},
  {headers:{"Wick-Key-Credential":""}},{headers:{origin:owner}},{headers:{"cf-connecting-ip":"2a06:98c0:3600::103"}},
  {body:Uint8Array.of(1)}]){
  const denied=await keyEnvelopeMachineFetch(request("read_key_envelope",opts),f.env);
  assert.equal(denied.status,403);assert.equal(denied.headers.get("Wick-Key-Status"),null);
 }
 for(const body of [new Uint8Array(32),new Uint8Array(16385),new Uint8Array(1300)]){
  assert.equal((await keyEnvelopeMachineFetch(request("store_key_envelope",{body}),f.env)).status,403);
 }
 assert.deepEqual(f.calls,["read"]);
 const first=await keyEnvelopeMachineFetch(request("store_key_envelope"),f.env);
 assert.equal(first.status,200);assert.deepEqual(await first.json(),{envelopeSHA256,stored:true,created:true});
 const retry=await keyEnvelopeMachineFetch(request("store_key_envelope"),f.env);
 assert.deepEqual(await retry.json(),{envelopeSHA256,stored:true,created:false});
 const read=await keyEnvelopeMachineFetch(request(),f.env);
 assert.equal(read.status,200);assert.equal(read.headers.get("content-length"),String(payload.length));assert.deepEqual(new Uint8Array(await read.arrayBuffer()),payload);
 assert.ok(f.rateKeys.every(k=>k==="lab:chunks:203.0.113.2"));
 f.deny();const rejected=await keyEnvelopeMachineFetch(request(),f.env);assert.equal(rejected.status,403);assert.equal(rejected.headers.get("Wick-Key-Status"),null);
});
