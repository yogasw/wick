import test from "node:test";
import assert from "node:assert/strict";
import {createHash} from "node:crypto";
import {privateBaselineHandler} from "./stream-baseline-http.mjs";
import {STREAM_FORMAT} from "./stream-multipart.mjs";

function digester() {
  const hash=createHash("sha256");
  let resolve;
  const s=new WritableStream({write(v){hash.update(v)},close(){resolve(hash.digest())}});
  s.digest=new Promise(r=>{resolve=r});
  return s;
}

function fixture() {
  const endpoint="https://private.invalid/wick/baseline";
  const bytes=new Uint8Array(9*1024*1024).fill(21);
  const sha=createHash("sha256").update(bytes).digest("hex");
  const scope={format:STREAM_FORMAT,workspace:"lab",sender:"node-a",receiver:"node-b",
    dataset:"notes",snapshotId:"s01",keyId:"key1",keyEpoch:1,generation:1,expectedGeneration:0,
    plainBytes:bytes.length-16384,cipherBytes:bytes.length,cipherSHA256:sha};
  const encoded=Buffer.from(JSON.stringify(scope)).toString("base64url");
  const ref="wick-snapshot-stream-immutable/v2/lab/notes/node-a/node-b/1/1/"+sha;
  const state={multipart:0,puts:0,commits:0,reads:0,mode:"live",revoked:false,receipt:null};
  const used=new Set();
  let nextProof=0;
  let stagedKey, immutableMeta, stagedMeta;
  const body=()=>{
    let i=0;
    return new ReadableStream({pull(c) {
      if(i===bytes.length) return c.close();
      const end=Math.min(bytes.length,i+1024*1024);
      c.enqueue(bytes.subarray(i,end));
      i=end;
    }});
  };
  const record=(key,metadata)=>({key,size:bytes.length,customMetadata:metadata,body:body(),
    checksums:{sha256:Uint8Array.from(Buffer.from(sha,"hex")).buffer}});
  const staging={
    async head(){return null},
    async createMultipartUpload(key,{customMetadata}) {
      state.multipart++;
      if(state.mode==="revoke-after-create") state.revoked=true;
      const hash=createHash("sha256");
      return {uploadId:"test",
        async uploadPart(partNumber,arr){
          hash.update(arr);
          return {partNumber,etag:String(partNumber)};
        },
        async complete(parts){
          assert.equal(parts.length,2);
          assert.equal(hash.digest("hex"),sha);
          stagedKey=key;
          stagedMeta=customMetadata;
          return {key,size:bytes.length};
        },
        async abort(){}
      };
    },
    async get(key) {assert.equal(key,stagedKey);return record(key,stagedMeta)}
  };
  const immutable={
    async put(key,input,opts){
      state.puts++;
      assert.equal(key,ref);
      assert.equal(opts.onlyIf.get("If-None-Match"),"*");
      const d=digester();
      await input.pipeTo(d);
      assert.equal(Buffer.from(await d.digest).toString("hex"),sha);
      immutableMeta=opts.customMetadata;
      return record(key,immutableMeta);
    },
    async get(key){state.reads++;assert.equal(key,ref);return record(key,immutableMeta)}
  };
  const handle=privateBaselineHandler({endpoint,staging,immutable,digest:digester,
    fixedLength:n=>{assert.equal(n,bytes.length);return new TransformStream()},
    async authenticate({method,url,metadata,proof,scope:current}) {
      if(!proof.startsWith(method+";"+url+";"+metadata+";")||used.has(proof)) return null;
      used.add(proof);
      assert.deepEqual(current,scope);
      return {async requireCurrent(candidate) {
        assert.deepEqual(candidate,scope);
        return !state.revoked;
      }};
    },
    async findReceipt(){
      if(state.mode==="outage") throw Error("synthetic secret should not leave response");
      if(state.mode==="bad-receipt") return {grant:{format:STREAM_FORMAT},signature:"c3ludGhldGlj"};
      return state.receipt;
    },
    async commitReceipt(m,verified,lease){
      state.commits++;
      assert.deepEqual(m,scope);
      assert.equal(verified.immutableRef,ref);
      assert.equal(await lease.requireCurrent(m),true);
      const now=Math.floor(Date.now()/1000);
      state.receipt={grant:{format:scope.format,storage_ref:ref,generation:1,expected_generation:0,key_epoch:1,
        issued_at_unix:now,expires_at_unix:now+60,
        cipher_bytes:bytes.length,cipher_sha256:sha,
        scope:{Workspace:"lab",Sender:"node-a",Receiver:"node-b",Dataset:"notes",SnapshotID:"s01",KeyID:"key1",
          PlainBytes:scope.plainBytes}},signature:"c3ludGhldGlj"};
      return state.receipt;
    }});
  const request=(method,suffix,opts={})=>{
    const url=endpoint+"/"+suffix;
    const proof=opts.proof??method+";"+url+";"+encoded+";"+(++nextProof);
    return new Request(url,{method,headers:{"Wick-Baseline-Metadata":opts.metadata??encoded,
      "Wick-Baseline-Proof":proof,...(method==="PUT"?{"Content-Type":"application/octet-stream",
        "Content-Length":String(bytes.length)}:{})},...(method==="PUT"?{body:body(),duplex:"half"}:{})});
  };
  return {handle,request,state,scope};
}

test("authenticated absence permits streaming multipart then conditional immutable promotion",async()=>{
  const {handle,request,state}=fixture();
  const absent=await handle(request("POST","receipt"));
  assert.equal(absent.status,404);
  assert.equal(absent.headers.get("Wick-Baseline-Status"),"absent");
  const upload=await handle(request("PUT","ciphertext"));
  assert.equal(upload.status,200);
  const receipt=await upload.json();
  const retry=await handle(request("POST","receipt"));
  assert.deepEqual(await retry.json(),receipt);
  assert.deepEqual([state.multipart,state.puts,state.commits,state.reads],[1,1,1,1]);
});

test("unauthorized, invalid, unrelated or uncertain requests never look like authenticated absence",async()=>{
  const {handle,request,state,scope}=fixture();
  const invalid=[
    [request("POST","receipt",{proof:"wrong"}),403],
    [request("POST","unknown"),404],
    [request("POST","receipt",{metadata:Buffer.from(JSON.stringify({...scope,extra:true})).toString("base64url")}),403],
  ];
  for(const [req,status] of invalid) {
    const result=await handle(req);
    assert.equal(result.status,status);
    assert.equal(result.headers.get("Wick-Baseline-Status"),null);
  }
  state.mode="outage";
  const outage=await handle(request("POST","receipt"));
  assert.equal(outage.status,503);
  assert.equal(outage.headers.get("Wick-Baseline-Status"),null);
  assert.equal((await outage.text()).includes("synthetic secret"),false);
  state.mode="live";
  state.revoked=true;
  assert.equal((await handle(request("PUT","ciphertext"))).status,403);
  assert.equal(state.multipart,0);
});

test("late revocation and a malformed stored grant never yield publication",async()=>{
  const {handle,request,state}=fixture();
  state.mode="bad-receipt";
  const invalid=await handle(request("POST","receipt"));
  assert.equal(invalid.status,503);
  assert.equal(invalid.headers.get("Wick-Baseline-Status"),null);
  state.mode="revoke-after-create";
  assert.equal((await handle(request("PUT","ciphertext"))).status,503);
  assert.deepEqual([state.multipart,state.puts,state.commits],[1,0,0]);
});
