import test from "node:test";
import assert from "node:assert/strict";
import {createHash} from "node:crypto";
import {CHUNK_BYTES,CHUNK_AGGREGATE_LIMIT,chunkCipherLimit,readImmutableChunk,stageChunk,promoteChunk,verifyChunk} from "./bounded-chunk.ts";
import {STREAM_FORMAT} from "./stream-multipart.ts";
const sha=(data:Uint8Array)=>createHash("sha256").update(data).digest("hex");
function fixture(){
 const first=new Uint8Array(CHUNK_BYTES).fill(4), last=new Uint8Array(1024).fill(7);
 const cipherBytes=first.length+last.length;
 const scope={format:STREAM_FORMAT,workspace:"lab",dataset:"all",sender:"a",receiver:"b",snapshotId:"s",keyId:"k",generation:1,keyEpoch:1,
  cipherBytes,plainBytes:cipherBytes-512,cipherSHA256:sha(Buffer.concat([first,last])),manifestSHA256:"a".repeat(64),index:0,chunkSHA256:sha(first)};
 let live=true;const allowed=new Map([[0,scope],[1,{...scope,index:1,chunkSHA256:sha(last)}]]);
 function mock(){
  const objects=new Map();const counts={get:0,put:0,head:0};let lose=false,corrupt=false;
  const record=(key,body=false)=>{const object=objects.get(key);if(!object)return null;
   const read=object.bytes.slice();if(corrupt)read[0]^=1;
   return {key,size:object.bytes.length,checksums:{sha256:Uint8Array.from(Buffer.from(object.digest,"hex")).buffer},customMetadata:object.metadata,
    ...(body?{body:new Blob([read]).stream()}:{} )}};
  return {objects,counts,setLost:()=>lose=true,setCorrupt:()=>corrupt=true,bucket:{
    async head(key){counts.head++;return record(key);},
    async get(key){counts.get++;return record(key,true);},
    async put(key,bytes,opts){counts.put++;assert.equal(opts.onlyIf.get("If-None-Match"),"*");
     if(objects.has(key))return null;
     assert.equal(sha(bytes),opts.sha256);objects.set(key,{bytes:bytes.slice(),digest:opts.sha256,metadata:opts.customMetadata});
     if(lose){lose=false;throw Error("lost ACK");}
     return record(key);
    }
  }};
 }
 const stage=mock(),dest=mock();
 const deps={staging:stage.bucket,immutable:dest.bucket,authorize:s=>live?allowed.get(s.index):null};
 return {first,last,scope,stage,dest,deps,allowed,revoke:()=>live=false};
}
test("bounded independent staged/promotion/readback phases; final short slice",async()=>{
 const f=fixture();
 for(const [index,bytes] of [[0,f.first],[1,f.last]] as const){
  const s=f.allowed.get(index);
  const a=await stageChunk(f.deps,s,bytes);assert.equal(a.scope.chunkBytes,bytes.length);
  assert.equal((await promoteChunk(f.deps,s)).created,true);
  assert.equal((await verifyChunk(f.deps,s)).verified,true);
 }
 assert.equal(f.stage.objects.size,2);assert.equal(f.dest.objects.size,2);
});
test("lost immutable ACK reconciles exact existing checksum without another write",async()=>{
 const f=fixture();await stageChunk(f.deps,f.scope,f.first);f.dest.setLost();
 await assert.rejects(promoteChunk(f.deps,f.scope),/lost ACK/);
 assert.equal((await promoteChunk(f.deps,f.scope)).created,false);
 assert.equal(f.dest.counts.put,1);assert.equal(f.stage.counts.get,1);
 assert.equal((await verifyChunk(f.deps,f.scope)).verified,true);
 f.dest.setCorrupt();await assert.rejects(verifyChunk(f.deps,f.scope),/digest_mismatch/);
});
test("reject wrong slice, malicious reference, size, digest and revoked lease",async()=>{
 const f=fixture();
 await assert.rejects(stageChunk(f.deps,{...f.scope,index:1},f.first),/not_authorized/);
 await assert.rejects(stageChunk(f.deps,{...f.scope,immutableRef:"victim"},f.first),/not_authorized/);
 await assert.rejects(stageChunk(f.deps,f.scope,new Uint8Array(CHUNK_BYTES+1)),/size/);
 await assert.rejects(stageChunk(f.deps,f.scope,new Uint8Array(CHUNK_BYTES)),/digest/);
 assert.equal(f.stage.counts.put,0);
 await stageChunk(f.deps,f.scope,f.first);f.revoke();
 await assert.rejects(promoteChunk(f.deps,f.scope),/not_authorized/);
 assert.equal(f.dest.counts.put,0);
});
test("policy rechecked after provider read and before write",async()=>{
 const f=fixture();await stageChunk(f.deps,f.scope,f.first);
 const get=f.deps.staging.get;f.deps.staging.get=async key=>{const r=await get(key);f.revoke();return r};
 await assert.rejects(promoteChunk(f.deps,f.scope),/not_authorized/);
 assert.equal(f.dest.counts.put,0);
});
test("400 MiB synthetic stream covered by independent 1 MiB operations; fixture retains one chunk at a time",async()=>{
 const f=fixture();
 const count=400, full=createHash("sha256");
 const deps={...f.deps,maxCipherBytes:CHUNK_AGGREGATE_LIMIT};
 for(let i=0;i<count;i++)full.update(f.first);
 const cipherBytes=count*CHUNK_BYTES;
 const base={...f.scope,cipherBytes,plainBytes:cipherBytes-CHUNK_BYTES,cipherSHA256:full.digest("hex")};
 f.allowed.clear();
 for(let i=0;i<count;i++)f.allowed.set(i,{...base,index:i});
 const verified=new Set();
 for(let i=0;i<count;i++){
  const entry=f.allowed.get(i);
  const stage=await stageChunk(deps,entry,f.first);
  const promoted=await promoteChunk(deps,entry);
  const result=await verifyChunk(deps,entry);
  assert.equal(stage.scope.chunkBytes,CHUNK_BYTES);
  assert.equal(promoted.scope.index,i);
  assert.equal(result.verified,true);verified.add(result.scope.immutableRef);
  // Mock fixture discards this exact test data to hold its memory bounded.
  // The production authority must retain immutable objects until retention
  // policy explicitly allows deletion.
  assert.equal(f.stage.objects.size,1);assert.equal(f.dest.objects.size,1);
  f.stage.objects.delete(stage.scope.stageRef);
  f.dest.objects.delete(promoted.scope.immutableRef);
 }
 assert.equal(f.stage.objects.size,0);assert.equal(f.dest.objects.size,0);
 assert.equal(verified.size,count);
 assert.equal(f.stage.counts.put,count);assert.equal(f.dest.counts.put,count);
 assert.equal(f.dest.counts.get,count);
});

test("chunk aggregate hard ceiling is independent of legacy multipart limit",async()=>{
 const f=fixture();
 assert.equal(chunkCipherLimit(),512*CHUNK_BYTES);
 assert.throws(()=>chunkCipherLimit(CHUNK_AGGREGATE_LIMIT+1),/invalid_cipher_limit/);
 await assert.rejects(stageChunk(f.deps,{...f.scope,cipherBytes:CHUNK_AGGREGATE_LIMIT+1,plainBytes:CHUNK_AGGREGATE_LIMIT},f.first),/not_authorized/);
 assert.equal(f.stage.counts.put,0);
});

test("recipient read helper verifies immutable bytes and rejects corrupt or revoked leases",async()=>{
 const f=fixture();await stageChunk(f.deps,f.scope,f.first);await promoteChunk(f.deps,f.scope);
 const deps={immutable:f.deps.immutable,authorize:f.deps.authorize};
 assert.deepEqual(await readImmutableChunk(deps,f.scope),f.first);
 f.dest.setCorrupt();await assert.rejects(readImmutableChunk(deps,f.scope),/digest_mismatch/);
 f.revoke();await assert.rejects(readImmutableChunk(deps,f.scope),/not_authorized/);
});
