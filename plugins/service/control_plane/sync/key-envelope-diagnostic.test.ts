import test from "node:test";
import assert from "node:assert/strict";
import {createPrivateEnvelopeReplica} from "./key-envelope-storage.ts";
import {envelopeReplicaRef} from "./key-envelope-registry.ts";
import {createEnvelopeReadiness,envelopeReplicaStages,selectLocalEnvelopeReadiness,verifyEnvelopeReplicaDiagnostic} from "./key-envelope-contract.ts";
import {isRebaselineBlockedStage,isRebaselineSourceStage} from "./rebaseline-owner-view.ts";
import {rebaselineBlockedLabel} from "../dashboard/src/rebaseline-status.ts";
import type {EnvelopeScope} from "./key-envelope-contract.ts";

const bytes=new Uint8Array(1269).fill(37);
const hex=(x:ArrayBuffer)=>Array.from(new Uint8Array(x),b=>b.toString(16).padStart(2,"0")).join("");
const scope:EnvelopeScope={purpose:"snapshot",workspace:"fixture",dataset:"all",sender:"source",receiver:"source",keyId:"baseline",keyEpoch:1,recoveryFingerprint:"a".repeat(64),envelopeSHA256:hex(await crypto.subtle.digest("SHA-256",bytes))};
const ref=await envelopeReplicaRef(scope);
const secret="synthetic provider detail never public";
function provider(mode:string,events:string[]){
 return {
  async get(key:string){
   events.push("get");assert.equal(key,ref);
   if(mode==="get")throw Error(secret);
   if(mode==="missing")return null;
   return {
    key:ref,size:bytes.length,
    customMetadata:{format:"wick-key-envelope-v1",digest:mode==="metadata"?"b".repeat(64):scope.envelopeSHA256},
    body:new ReadableStream({start(c){if(mode==="body-throw"){c.error(Error(secret));return;}c.enqueue(mode==="body"?new Uint8Array(bytes.length):bytes);c.close();}})
   };
  },
  async put(){assert.fail("diagnostic must never write");}
 } as unknown as Pick<R2Bucket,"get"|"put">;
}
test("one actual bounded private Storage verification reports fixed stages only",async()=>{
 for(const [mode,stage,order] of [
  ["precommit","old-root-mirror-storage-precommit",["pre"]],
  ["get","old-root-mirror-provider-get",["pre","get"]],
  ["missing","old-root-mirror-provider-missing",["pre","get"]],
  ["metadata","old-root-mirror-provider-metadata",["pre","get"]],
  ["body","old-root-mirror-provider-body",["pre","get"]],
  ["body-throw","old-root-mirror-provider-body",["pre","get"]],
  ["postcommit","old-root-mirror-storage-postcommit",["pre","get","post"]]
 ] as const){
  const events:string[]=[];let n=0;
  const replica=createPrivateEnvelopeReplica(provider(mode,events),async s=>{
   assert.deepEqual(s,scope);events.push(++n===1?"pre":"post");
   return mode!=="precommit"&&!(mode==="postcommit"&&n===2);
  },async()=>{assert.fail("read-only never checks write");});
  const result=await replica.verifyDiagnostic(scope);
  assert.deepEqual(result,{verified:false,stage});assert.deepEqual(events,order);
  assert(!JSON.stringify(result).includes(secret));
 }
 const events:string[]=[];
 const replica=createPrivateEnvelopeReplica(provider("ok",events),async()=>{events.push("commit");return true;},async()=>false);
 assert.deepEqual(await replica.verifyDiagnostic({...scope,extra:secret}),{verified:false,stage:"old-root-mirror-storage-scope"});
 assert.deepEqual(events,[]);
 assert.deepEqual(await replica.verifyDiagnostic(scope),{verified:true});
 assert.deepEqual(events,["commit","get","commit"]);
});
test("readiness outer fences preserve Storage exact status and reject raw/malformed failures",async()=>{
 const events:string[]=[];let n=0;
 const commit=async(s:EnvelopeScope)=>{assert.deepEqual(s,scope);events.push(++n===1?"before":"after");return true;};
 const mirror={verify:async()=>{assert.fail("no retry on diagnostic");},verifyDiagnostic:async(s:EnvelopeScope)=>{assert.deepEqual(s,scope);events.push("storage");return {verified:true as const};}};
 assert.deepEqual(await verifyEnvelopeReplicaDiagnostic(scope,commit,mirror),{verified:true});
 assert.deepEqual(events,["before","storage","after"]);
 assert.deepEqual(await verifyEnvelopeReplicaDiagnostic(scope,async()=>false,mirror),{verified:false,stage:"old-root-mirror-registry-precommit"});
 assert.deepEqual(await verifyEnvelopeReplicaDiagnostic(scope,async()=>{throw Error(secret);},mirror),{verified:false,stage:"old-root-mirror-registry-precommit"});
 n=0;assert.deepEqual(await verifyEnvelopeReplicaDiagnostic(scope,async()=>++n===1,mirror),{verified:false,stage:"old-root-mirror-registry-postcommit"});
 const legacy={verify:async(s:EnvelopeScope)=>{assert.deepEqual(s,scope);return true;}};
 assert.deepEqual(await verifyEnvelopeReplicaDiagnostic(scope,async()=>true,legacy),{verified:true});
 for(const [result,wanted] of [
  [{verified:false,stage:"old-root-mirror-provider-body"},"old-root-mirror-provider-body"],
  [{verified:false,stage:secret},"old-root-mirror-storage-rpc"],
  [{verified:true,extra:secret},"old-root-mirror-storage-rpc"],
  [null,"old-root-mirror-storage-rpc"]
 ] as const){
  assert.deepEqual(await verifyEnvelopeReplicaDiagnostic(scope,async()=>true,{...mirror,verifyDiagnostic:async()=>result as any}),{verified:false,stage:wanted});
 }
 assert.deepEqual(await verifyEnvelopeReplicaDiagnostic(scope,async()=>true,{...mirror,verifyDiagnostic:async()=>{throw Error(secret);}}),{verified:false,stage:"old-root-mirror-storage-rpc"});
});
test("all exact stages are owner-safe fixed labels and no raw provider error is allowed",()=>{
 const labels=envelopeReplicaStages.map(s=>{assert(isRebaselineBlockedStage(s));assert(isRebaselineSourceStage(s));return rebaselineBlockedLabel(s);});
 assert.equal(new Set(labels).size,envelopeReplicaStages.length);
 assert.equal(isRebaselineBlockedStage(secret),false);
});


test("same-workspace local readiness elides only named self-service hop and preserves all exact fences",async()=>{
 const events:string[]=[];let outerNamedCalls=0,rejected=false;
 const registry={
  committed:async(raw:unknown)=>{assert.deepEqual(raw,scope);events.push("outer");return !rejected;},
  resolveCommitted:async(raw:unknown)=>{events.push("resolve");assert.equal((raw as EnvelopeScope).workspace,scope.workspace);return scope;}
 };
 const replica=createPrivateEnvelopeReplica(provider("ok",events),async raw=>{
  assert.deepEqual(raw,scope);events.push("storage-authority");return true;
 },async()=>false);
 const mirror={verify:replica.verify,verifyDiagnostic:replica.verifyDiagnostic};
 const remote=createEnvelopeReadiness(()=>registry,mirror);
 const fallback={
  resolveCommitted:async(raw:Omit<EnvelopeScope,"recoveryFingerprint"|"envelopeSHA256">)=>{outerNamedCalls++;return remote.resolveCommitted(raw);},
  verifyReplica:async(raw:EnvelopeScope)=>{outerNamedCalls++;return remote.verifyReplica(raw);},
  verifyReplicaDiagnostic:async(raw:EnvelopeScope)=>{outerNamedCalls++;return remote.verifyReplicaDiagnostic(raw);}
 };
 const config={enabled:"true",production:true,workspace:scope.workspace,objectName:scope.workspace,
  registry:{getByName:(name:string)=>{assert.equal(name,scope.workspace);return registry;}},mirror};
 const expected=["outer","storage-authority","get","storage-authority","outer"];
 assert.equal(await fallback.verifyReplica(scope),true);
 assert.deepEqual(events.splice(0),expected);assert.equal(outerNamedCalls,1);
 const local=selectLocalEnvelopeReadiness(config,fallback)!;
 assert.notEqual(local,fallback);
 assert.equal(await local.verifyReplica!(scope),true);
 assert.deepEqual(events.splice(0),expected);assert.equal(outerNamedCalls,1);
 assert.deepEqual(await local.verifyReplicaDiagnostic!(scope),{verified:true});
 assert.deepEqual(events.splice(0),expected);assert.equal(outerNamedCalls,1);
 const {recoveryFingerprint,envelopeSHA256,...query}=scope;
 assert.deepEqual(await local.resolveCommitted(query),scope);assert.deepEqual(events.splice(0),["resolve"]);
 rejected=true;
 assert.equal(await local.verifyReplica!(scope),false);
 assert.deepEqual(events.splice(0),["outer"]);
 assert.deepEqual(await local.verifyReplicaDiagnostic!(scope),{verified:false,stage:"old-root-mirror-registry-precommit"});
 assert.deepEqual(events.splice(0),["outer"]);assert.equal(outerNamedCalls,1,"local denial must never retry through service");
 for(const invalid of [{...config,enabled:"false"},{...config,production:false},{...config,objectName:"other"},{...config,registry:undefined},{...config,mirror:undefined}])
  assert.equal(selectLocalEnvelopeReadiness(invalid,fallback),fallback);
 assert.equal(selectLocalEnvelopeReadiness(config,undefined),undefined,"missing configured authority remains unavailable");
});
