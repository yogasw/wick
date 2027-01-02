import test from "node:test";
import assert from "node:assert/strict";
import { handle, revoke } from "../src/index.ts";
import { alarmRun, pendingRevocationList } from "../src/revocation.ts";

const memoryStore = (rows) => ({get:(k)=>rows.get(k),put:(k,v)=>rows.set(k,v),remove:(k)=>rows.delete(k),
  list:(prefix,limit=Infinity)=>[...rows].filter(([k])=>k.startsWith(prefix)).sort(([a],[b])=>a<b?-1:1).slice(0,limit),
  atomic(fn){return fn(this);}});
const ack = (workspace,node) => ({workspace,node,revoked:true});
const owner = {owner:async()=>"owner"};

test("local revoke persists first and only KMS is retried until it acknowledges", async () => {
  const rows = new Map([["node:node-a",{id:"node-a",tokenHash:"secret",revokedAt:null}]]);
  const store = memoryStore(rows);
  let kms = 0;
  const env = {REVOCATION_FANOUT_ENABLED:"true",WORKSPACE_ID:"lab",
    SNAPSHOT_REVOKER:{async revokeNode() {assert.fail("removed service must not be called");}},
    KMS_REVOKER:{async apply(op,actor,input) {
      assert.equal(op,"revoke");
      assert.deepEqual(actor,{workspace:"lab",subject:"owner"});
      assert.deepEqual(input,{node:"node-a",permanent:true});
      assert.equal(rows.has("node:node-a"),false);
      assert.equal(rows.get("revoked-node:node-a").tokenHash,null);
      if (++kms <= 2) return {error:"unavailable"};
      return {result:ack("lab","node-a")};
    }},
  };
  const early = await revoke(store,env,"owner","node-a",100);
  assert.equal(early.status,503);
  assert.deepEqual((await early.json()).pending,["kms"]);
  assert.deepEqual(rows.get("revoke-job:node-a").lastErrors,[{target:"kms",code:"kms_unavailable"}]);
  const status = await handle(new Request("https://fixture.example/v1/nodes/node-a/revocation"),env,store,owner);
  assert.deepEqual((await status.json()).pending,["kms"]);
  const partial = await revoke(store,env,"owner","node-a",101);
  assert.equal(partial.status,503);
  const later = await revoke(store,env,"owner","node-a",102);
  assert.equal(later.status,200);
  const body = await later.json();
  assert.equal(body.propagation,"complete");
  assert.equal(body.node.revokedAt,100);
  assert.equal(kms,3);
  assert.equal(rows.has("revoke-job:node-a"),false);
  assert.equal(rows.get("revoke-receipt:node-a:kms").reason,undefined);
});

test("revoked devices are archived and no longer occupy active list slots", async () => {
  const rows = new Map(Array.from({length:200},(_,i)=>["node:old-"+i,{id:"old-"+i,revokedAt:10}]));
  const store = memoryStore(rows);
  const env = {WORKSPACE_ID:"lab"};
  const response = await handle(new Request("https://fixture.example/v1/nodes"),env,store,owner);
  assert.deepEqual(await response.json(),{nodes:[],mode:"manage"});
  assert.equal(store.list("revoked-node:").length,200);
  assert.equal(store.list("node:").length,0);
  // No KMS binding: nothing remote holds state, so revoke completes with a recorded reason.
  assert.equal((await revoke(store,env,"owner","old-0",20)).status,200);
  assert.deepEqual(rows.get("revoke-receipt:old-0:kms"),{workspace:"lab",node:"old-0",target:"kms",at:20,reason:"service_removed",detail:"binding_missing"});
  assert.equal(rows.has("revoke-job:old-0"),false);
});

test("disabled or malformed fanout configuration cannot acknowledge KMS", async () => {
  for (const configured of ["false","invalid"]) {
    const rows = new Map([["node:node-a",{id:"node-a",tokenHash:"secret",revokedAt:null}]]);
    const store = memoryStore(rows);
    const env = {WORKSPACE_ID:"lab",REVOCATION_FANOUT_ENABLED:configured,
      KMS_REVOKER:{async apply(){assert.fail("fanout is disabled");}}};
    for (const bound of [true,false]) {
      if (!bound) delete env.KMS_REVOKER;
      const response = await revoke(store,env,"owner","node-a",100);
      assert.equal(response.status,503);
      assert.deepEqual((await response.json()).pending,["kms"]);
    }
    assert.equal(rows.get("revoked-node:node-a").tokenHash,null);
    assert.deepEqual(rows.get("revoke-job:node-a").lastErrors,[{target:"kms",code:"fanout_disabled"}]);
  }
});

test("an early alarm arms the exact due time and performs no retry", async () => {
  const schedule = [];
  const store = {list: () => [["due",{node:"node-a",due:90_000}]]};
  await alarmRun(store,{},{
    getAlarm:async()=>null,
    setAlarm:async(time)=>schedule.push(time),
  },()=>5_000,()=>assert.fail("no completion"));
  assert.deepEqual(schedule,[90_000]);
});

// A job enqueued while snapshot/join/logical existed, with KMS already confirmed.
function openJob(rows,node,{kmsDone}) {
  const job = {workspace:"lab",actor:"owner",node,due:100,attempt:6};
  rows.set("revoked-node:"+node,{id:node,tokenHash:null,revokedAt:50});
  rows.set("revoke-job:"+node,job);
  rows.set("revoke-due:"+String(100).padStart(16,"0")+":"+node,job);
  rows.set("revoke-required:"+node,["join","logical"]);
  if (kmsDone) rows.set("revoke-receipt:"+node+":kms",{workspace:"lab",node,target:"kms"});
}

test("jobs waiting only on removed services complete on the next alarm with service_removed receipts", async () => {
  const rows = new Map();
  openJob(rows,"node-a",{kmsDone:true});
  const store = memoryStore(rows);
  const env = {WORKSPACE_ID:"lab",KMS_REVOKER:{async apply(){assert.fail("KMS already confirmed");}}};
  // Before the alarm runs, the owner view no longer lists the job.
  assert.deepEqual(pendingRevocationList(store,env),{count:0,items:[]});
  const status = await handle(new Request("https://fixture.example/v1/nodes/node-a/revocation"),env,store,owner);
  const view = await status.json();
  assert.equal(view.propagation,"complete");
  assert.deepEqual(view.pending,[]);
  const completed = [];
  await alarmRun(store,env,{getAlarm:async()=>null,setAlarm:async()=>{}},()=>200,(_tx,node)=>completed.push(node));
  assert.deepEqual(completed,["node-a"]);
  assert.equal(rows.has("revoke-job:node-a"),false);
  assert.equal(store.list("revoke-due:").length,0);
  for (const target of ["snapshot","join","logical"]) {
    assert.deepEqual(rows.get("revoke-receipt:node-a:"+target),{workspace:"lab",node:"node-a",target,at:200,reason:"service_removed",detail:"target_removed"});
  }
});

test("owner overview lists each pending revocation with targets, attempts, retry time and last error", async () => {
  const rows = new Map();
  openJob(rows,"node-b",{kmsDone:false});
  const store = memoryStore(rows);
  const env = {WORKSPACE_ID:"lab",REVOCATION_FANOUT_ENABLED:"true",KMS_REVOKER:{async apply(){return {error:"unavailable"};}}};
  await alarmRun(store,env,{getAlarm:async()=>null,setAlarm:async()=>{}},()=>200,()=>assert.fail("KMS still pending"));
  assert.equal(rows.has("revoke-receipt:node-b:join"),true);
  const overview = await (await handle(new Request("https://fixture.example/v1/nodes"),env,store,owner)).json();
  assert.equal(overview.pendingRevocations,1);
  assert.deepEqual(overview.pendingRevocationDetails,[{node:"node-b",targets:["kms"],attempt:7,due:200+64_000,
    lastAttemptAt:200,lastErrors:[{target:"kms",code:"kms_unavailable"}]}]);
});
