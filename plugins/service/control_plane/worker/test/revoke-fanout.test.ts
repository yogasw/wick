import test from "node:test";
import assert from "node:assert/strict";
import { handle, revoke } from "../src/index.ts";

test("local revoke persists first and only unfinished sinks are retried", async () => {
  const rows = new Map([["node:node-a",{id:"node-a",tokenHash:"secret",revokedAt:null}]]);
  const store = { get:(key)=>rows.get(key), put:(key,value)=>rows.set(key,value),
    remove:(key)=>rows.delete(key), list:(prefix)=>[...rows].filter(([k])=>k.startsWith(prefix)),
    atomic(fn) {return fn(this);} };
  let kms = 0;
  let sync = 0;
  const env = {REVOCATION_FANOUT_ENABLED:"true",WORKSPACE_ID:"lab",
    SNAPSHOT_REVOKER:{async revokeNode(workspace,node) {
      assert.equal(workspace,"lab");
      assert.equal(node,"node-a");
      assert.equal(rows.has("node:node-a"),false);
      assert.equal(rows.get("revoked-node:node-a").tokenHash,null);
      sync++;
      return {workspace,node:sync === 1 ? "wrong" : node,revoked:true};
    }},
    KMS_REVOKER:{async apply(op,actor,input) {
      assert.equal(op,"revoke");
      assert.deepEqual(actor,{workspace:"lab",subject:"owner"});
      assert.deepEqual(input,{node:"node-a",permanent:true});
      if (++kms <= 2) return {error:"unavailable"};
      return {result:{workspace:"lab",node:"node-a",revoked:true}};
    }},
  };
  const early = await revoke(store,env,"owner","node-a",100);
  assert.equal(early.status,503);
  assert.deepEqual((await early.json()).pending,["snapshot","kms"]);
  const status = await handle(new Request("https://fixture.example/v1/nodes/node-a/revocation"),env,store,{owner:async()=>"owner"});
  assert.deepEqual((await status.json()).pending,["snapshot","kms"]);
  const partial = await revoke(store,env,"owner","node-a",101);
  assert.equal(partial.status,503);
  assert.deepEqual((await partial.json()).pending,["kms"]);
  const later = await revoke(store,env,"owner","node-a",102);
  assert.equal(later.status,200);
  const body = await later.json();
  assert.equal(body.propagation,"complete");
  assert.equal(body.node.revokedAt,100);
  assert.equal(sync,2);
  assert.equal(kms,3);
});

test("legacy revocations are archived and no longer occupy active list slots", async () => {
  const rows = new Map(Array.from({length:200},(_,i)=>["node:legacy-"+i,{id:"legacy-"+i,revokedAt:10}]));
  const store = {get:(k)=>rows.get(k),put:(k,v)=>rows.set(k,v),remove:(k)=>rows.delete(k),
    list:(prefix)=>[...rows].filter(([k])=>k.startsWith(prefix)),atomic(fn){return fn(this);}};
  const env = {WORKSPACE_ID:"lab"};
  const opts = {owner:async()=>"owner"};
  const response = await handle(new Request("https://fixture.example/v1/nodes"),env,store,opts);
  assert.deepEqual(await response.json(),{nodes:[],mode:"manage"});
  assert.equal(store.list("revoked-node:").length,200);
  assert.equal(store.list("node:").length,0);
  assert.equal((await revoke(store,env,"owner","legacy-0",20)).status,503);
});

test("disabled or malformed fanout configuration cannot acknowledge local success", async () => {
  for (const configured of [undefined,"false","invalid"]) {
    const rows = new Map([["node:node-a",{id:"node-a",tokenHash:"secret",revokedAt:null}]]);
    const store = {get:(k)=>rows.get(k),put:(k,v)=>rows.set(k,v),remove:(k)=>rows.delete(k),
      list:(prefix)=>[...rows].filter(([k])=>k.startsWith(prefix)),atomic(fn){return fn(this);}};
    const env = {WORKSPACE_ID:"lab",REVOCATION_FANOUT_ENABLED:configured};
    const response = await revoke(store,env,"owner","node-a",100);
    assert.equal(response.status,503);
    assert.deepEqual((await response.json()).pending,["snapshot","kms"]);
    assert.equal(rows.get("revoked-node:node-a").tokenHash,null);
    assert.ok(rows.has("revoke-job:node-a"));
  }
});

test("an early alarm arms the exact due time and performs no retry", async () => {
  const {alarmRun} = await import("../src/revocation.ts");
  const schedule = [];
  const store = {list: () => [["due",{node:"node-a",due:90_000}]]};
  await alarmRun(store,{},{
    getAlarm:async()=>null,
    setAlarm:async(time)=>schedule.push(time),
  },()=>5_000,()=>assert.fail("no completion"));
  assert.deepEqual(schedule,[90_000]);
});

test('join and logical fences remain durable after graph flags are removed',async()=>{
 const rows=new Map([["node:node-a",{id:"node-a",tokenHash:"fixture",revokedAt:null}]]);const store={get:k=>rows.get(k),put:(k,v)=>rows.set(k,v),remove:k=>rows.delete(k),list:p=>[...rows].filter(([k])=>k.startsWith(p)),atomic(fn){return fn(this)}};
 const ack=(workspace,node)=>({workspace,node,revoked:true});const env:any={WORKSPACE_ID:'lab',GATE_DATABASE_JOIN_ENABLED:'true',GATE_LOGICAL_SYNC_INGRESS_ENABLED:'true',SNAPSHOT_REVOKER:{revokeNode:async(w,n)=>ack(w,n)},KMS_REVOKER:{apply:async(_op,a,i)=>({result:ack(a.workspace,i.node)})}};
 const first=await revoke(store,env,'owner','node-a',100);assert.equal(first.status,503);assert.deepEqual((await first.json()).pending,['join','logical']);assert.equal(rows.has('node:node-a'),false);
 delete env.GATE_DATABASE_JOIN_ENABLED;delete env.GATE_LOGICAL_SYNC_INGRESS_ENABLED;let joins=0,logical=0;env.JOIN_REVOKER={revokeNode:async(w,n)=>{joins++;return ack(w,n)}};const second=await revoke(store,env,'owner','node-a',101);assert.equal(second.status,503);assert.deepEqual((await second.json()).pending,['logical']);env.LOGICAL_REVOKER={revokeNode:async(w,n)=>{logical++;return ack(w,n)}};const third=await revoke(store,env,'owner','node-a',102);assert.equal(third.status,200);assert.equal(joins,1);assert.equal(logical,1);
});
