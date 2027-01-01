import test from "node:test";
import assert from "node:assert/strict";
import {createHash} from "node:crypto";
import {promoteV2} from "./stream-promotion.mjs";
import {STREAM_FORMAT} from "./stream-multipart.mjs";

function mock({ambiguous=false,corrupt=false}={}){
 const bytes=new Uint8Array(4096);
 const cipherSHA256=createHash("sha256").update(bytes).digest("hex");
 const scope={format:STREAM_FORMAT,workspace:"lab",dataset:"all",sender:"a",receiver:"b",
  keyId:"k",snapshotId:"s",keyEpoch:2,generation:1,expectedGeneration:0,plainBytes:4000,cipherBytes:bytes.length,cipherSHA256,
  stageRef:"wick-snapshot-stream-stage/v2/lab/a/b/01234567-89ab-4cde-8fab-0123456789ab"};
 const ref="wick-snapshot-stream-immutable/v2/lab/all/a/b/1/2/"+cipherSHA256;
 const state={stageReads:0,puts:0,readbacks:0,present:false};
 let stored;
 const rec=(key,contents, metadata)=>({key,size:contents.length,customMetadata:metadata,
   checksums:{sha256:Uint8Array.from(Buffer.from(cipherSHA256,"hex")).buffer},
   body:new Blob([contents]).stream()});
 const staging={async get(key){
   state.stageReads++;assert.equal(key,scope.stageRef);
   return rec(key,bytes,{format:scope.format,digest:cipherSHA256});
 }};
 const dest={
   async put(key,body,opts){
     state.puts++;assert.equal(key,ref);
     assert.equal(opts.onlyIf.get("If-None-Match"),"*");
     assert.equal(opts.sha256,cipherSHA256);
     if(state.present)return null;
     const sent=new Uint8Array(await new Response(body).arrayBuffer());
     assert.deepEqual(sent,bytes);
     stored=opts.customMetadata;
     state.present=true;
     if(ambiguous)throw Error("lost ACK");
     return rec(key,bytes,stored);
   },
   async get(key){
     state.readbacks++;
     assert.equal(key,ref);
     const read=bytes.slice();
     if(corrupt)read[0]=1;
     return rec(key,read,stored);
   }
 };
 function newDigest(){
   const h=createHash("sha256");let resolve;
   const d=new WritableStream({write(x){h.update(x)},close(){resolve(h.digest())}});
   d.digest=new Promise(r=>{resolve=r});return d;
 }
 const deps={staging,dest,fixedLength:n=>{assert.equal(n,bytes.length);return new TransformStream()},newDigest,
  authorize:async approved=>({...scope,immutableRef:ref})};
 return {deps,scope,state,ref};
}

test("conditionally promotes exact v2 scope, verifies full readback, then returns receipt",async()=>{
 const {deps,scope,state,ref}=mock();
 const receipt=await promoteV2(deps,scope);
 assert.equal(receipt.immutableRef,ref);
 assert.equal(receipt.created,true);
 assert.deepEqual(state,{stageReads:1,puts:1,readbacks:1,present:true});
 const replay=await promoteV2(deps,scope);
 assert.equal(replay.created,false);
 assert.equal(state.readbacks,2);
});

test("ambiguous ACK fails closed; conditional retry reconciles the actual bytes",async()=>{
 const {deps,scope,state}=mock({ambiguous:true});
 await assert.rejects(promoteV2(deps,scope),/commit_uncertain/);
 assert.equal(state.readbacks,0);
 assert.equal((await promoteV2(deps,scope)).created,false);
 assert.equal(state.readbacks,1);
});

test("reject mutated refs or scope before touching storage and deny revocation",async()=>{
 const {deps,scope,state}=mock();
 await assert.rejects(promoteV2(deps,{...scope,stageRef:scope.stageRef.replace("/a/b/","/a/other/")}),/not_authorized/);
 await assert.rejects(promoteV2(deps,{...scope,immutableRef:scope.stageRef}),/not_authorized/);
 await assert.rejects(promoteV2(deps,{...scope,keyEpoch:1}),/not_authorized/);
 assert.equal(state.stageReads,0);
 const good=deps.authorize;
 let calls=0;
 deps.authorize=async scope=>++calls===2?null:good(scope);
 await assert.rejects(promoteV2(deps,scope),/not_authorized/);
 assert.equal(state.puts,0);
});

test("provider metadata cannot substitute for a digest of the entire readback",async()=>{
 const {deps,scope,state}=mock({corrupt:true});
 await assert.rejects(promoteV2(deps,scope),/readback_mismatch/);
 assert.equal(state.readbacks,1);
});
