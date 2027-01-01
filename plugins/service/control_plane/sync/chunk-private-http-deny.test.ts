import assert from "node:assert/strict";
import test from "node:test";
import {privateChunkHTTP} from "./chunk-private-http.ts";

test("chunk receipt refusals pass a fixed denial code through; other errors stay opaque",async()=>{
  const endpoint="https://machine.example.test/v1/chunks",H="a".repeat(64);
  let thrown="chunk_denied:stage_prior_fence_changed";
  const coordinator:any={receipt:async()=>{throw Error(thrown);},begin:async()=>null,status:async()=>null,operation:async()=>null,commit:async()=>null};
  const handler=privateChunkHTTP(endpoint,coordinator);
  const intent={action:"receipt",workspace:"ws-a",actor_node:"node-a",manifestSHA256:H},
    cred={nodeId:"node-a",token:"A".repeat(43),sequence:1,proof:"B".repeat(86)};
  const req=()=>new Request(endpoint+"/receipt",{method:"POST",body:"{}",headers:{"content-type":"application/json","content-length":"2",
    "Wick-Chunk-Intent":Buffer.from(JSON.stringify(intent)).toString("base64url"),
    "Wick-Chunk-Credential":Buffer.from(JSON.stringify(cred)).toString("base64url")}});
  let r=await handler(req());
  assert.equal(r.status,403);
  assert.deepEqual(await r.json(),{error:thrown});
  for(const other of ["chunk_progress_not_authorized","chunk_denied:Bad Text","boom"]){
    thrown=other;
    r=await handler(req());
    assert.equal(r.status,403);
    assert.deepEqual(await r.json(),{error:"chunk_operation_unavailable"});
  }
});
