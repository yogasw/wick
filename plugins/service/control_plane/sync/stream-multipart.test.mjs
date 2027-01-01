import test from "node:test";
import assert from "node:assert/strict";
import {createHash} from "node:crypto";
import {stageMultipart,STREAM_FORMAT,PROVIDER_STAGE_LIMIT} from "./stream-multipart.mjs";

const MiB=1024*1024;
function digestStream(){
  const h=createHash("sha256");
  let resolve;
  const stream=new WritableStream({write:x=>{h.update(x)},close(){resolve(h.digest())}});
  stream.digest=new Promise(r=>{resolve=r});
  return stream;
}
function fixture(n=134*MiB){
  const h=createHash("sha256");
  const block=new Uint8Array(MiB);
  for(let i=0;i<n;i+=block.length)h.update(block.subarray(0,Math.min(block.length,n-i)));
  return {
    format:STREAM_FORMAT,workspace:"lab",sender:"sender",receiver:"receiver",dataset:"all",
    snapshotId:"fixture-1",keyId:"key",keyEpoch:1,generation:1,plainBytes:n-10000,cipherBytes:n,cipherSHA256:h.digest("hex"),
  };
}
function source(n) {
  const block=new Uint8Array(MiB);
  return new ReadableStream({pull(c){
    if(n<=0)return c.close();
    const size=Math.min(n,block.length);
    n-=size;
    c.enqueue(block.subarray(0,size));
  }});
}
function mock({loseAck=false,failPart=false}={}){
  const state={created:0,aborted:0,completed:0,keys:[],sizes:[]};
  const bucket={
    async head(){return null},
    async createMultipartUpload(key){
      state.created++;state.keys.push(key);
      let size=0;
      return {
        uploadId:key,
        async uploadPart(partNumber,bytes){
          if(failPart)throw Error("part failure");
          state.sizes.push(bytes.byteLength);size+=bytes.byteLength;
          return {partNumber,etag:String(partNumber)};
        },
        async abort(){state.aborted++},
        async complete(parts){
          assert.deepEqual(parts.map(p=>p.partNumber),parts.map((_,i)=>i+1));
          state.completed++;
          if(loseAck&&state.completed===1)throw Error("ambiguous fixture response");
          return {key,size};
        }
      }
    }
  };
  return {bucket,state};
}

test("134 MiB private provider staging contract and bounded multipart parts",async()=>{
  const scope=fixture(), {bucket,state}=mock();
  const staged=await stageMultipart({bucket,authorize:async()=>scope,digest:digestStream},scope,source(scope.cipherBytes));
  assert.equal(state.completed,1);
  assert.equal(state.aborted,0);
  assert.equal(state.sizes.at(-1),6*MiB);
  assert.ok(state.sizes.slice(0,-1).every(x=>x===8*MiB));
  assert.equal(staged.scope.receiver,scope.receiver);
});

test("fail closed on byte mismatch, digest mismatch, revoked scope and part errors", async()=>{
  const scope=fixture(9*MiB);
  for(const config of ["truncated","digest","revoked","part","overlong"]){
    const {bucket,state}=mock({failPart:config==="part"});
    let calls=0;
    const requested=config==="digest"?{...scope,cipherSHA256:"a".repeat(64)}:scope;
    const authorize=async()=>{calls++;return config==="revoked"&&calls>1?null:requested};
    const n=scope.cipherBytes+(config==="truncated"?-1:config==="overlong"?1:0);
    await assert.rejects(stageMultipart({bucket,authorize,digest:digestStream},requested,source(n)),/stream_stage_|part failure/);
    assert.equal(state.completed,0);
    assert.equal(state.aborted,1);
  }
  const unauthorized=mock();
  await assert.rejects(stageMultipart({bucket:unauthorized.bucket,
    authorize:async()=>({...scope,receiver:"wrong"}),digest:digestStream},scope,source(scope.cipherBytes)),/not_authorized/);
  await assert.rejects(stageMultipart({bucket:unauthorized.bucket,authorize:async()=>scope,digest:digestStream},
    {...scope,cipherBytes:PROVIDER_STAGE_LIMIT+1},source(0)),/not_authorized/);
  assert.equal(unauthorized.state.created,0);
});

test("ambiguous complete never aborts or overwrites; retry uses a new unpublished key", async()=>{
  const scope=fixture(9*MiB), {bucket,state}=mock({loseAck:true});
  const deps={bucket,authorize:async()=>scope,digest:digestStream};
  await assert.rejects(stageMultipart(deps,scope,source(scope.cipherBytes)),/commit_uncertain/);
  const retry=await stageMultipart(deps,scope,source(scope.cipherBytes));
  assert.equal(state.aborted,0);
  assert.equal(state.completed,2);
  assert.notEqual(retry.key,state.keys[0]);
});
