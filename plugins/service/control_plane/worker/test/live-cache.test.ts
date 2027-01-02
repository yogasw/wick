import assert from "node:assert/strict";
import test from "node:test";
import {memoizedLiveness,clearMemoizedLiveness,LIVE_CACHE_MS} from "../src/live-cache.ts";

test("memoized liveness: one identity RPC per TTL for a live node, denials and errors never cached",async()=>{
  clearMemoizedLiveness();
  let t=1_000,calls=0,answer:boolean|Error=true;
  const identity={tag:"id",async isProofRegisteredAndNotRevoked(_w:string,_n:string){calls++;
      if(answer instanceof Error)throw answer;return answer;},
    other(this:{tag:string}){return this.tag;}};
  const live=memoizedLiveness(identity,()=>t)!;
  const many=await Promise.all(Array.from({length:40},()=>live.isProofRegisteredAndNotRevoked("ws","node-a")));
  assert.ok(many.every(v=>v===true));
  assert.equal(calls,1,"40 concurrent checks share one RPC");
  t+=LIVE_CACHE_MS-1;assert.equal(await live.isProofRegisteredAndNotRevoked("ws","node-a"),true);assert.equal(calls,1);
  t+=1;assert.equal(await live.isProofRegisteredAndNotRevoked("ws","node-a"),true);assert.equal(calls,2,"expires after TTL");
  assert.equal(await live.isProofRegisteredAndNotRevoked("ws","node-b"),true);assert.equal(calls,3,"keyed per node");
  answer=false;t+=LIVE_CACHE_MS;
  assert.equal(await live.isProofRegisteredAndNotRevoked("ws","node-c"),false);
  assert.equal(await live.isProofRegisteredAndNotRevoked("ws","node-c"),false);
  assert.equal(calls,5,"a denial is asked again every time");
  answer=Error("rpc");
  await assert.rejects(live.isProofRegisteredAndNotRevoked("ws","node-d"),/rpc/u);
  answer=true;
  assert.equal(await live.isProofRegisteredAndNotRevoked("ws","node-d"),true,"an error is not cached");
  assert.equal(live.other(),"id","other methods pass through bound to the binding");
  assert.equal(memoizedLiveness(undefined),undefined);
});
