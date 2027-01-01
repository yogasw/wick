import assert from "node:assert/strict";
import test from "node:test";
import {createRebaselineStaging,approvalWhenStaged,rebaselineStagingKey,stagingRetryMillis,stagingMaxAttempts,
  stagingStaleMillis,type StagingStore,type StagingAuthorities} from "./rebaseline-staging.ts";
import type {SignedRebaselineApproval} from "./rebaseline-approval.ts";

const H=(c:string)=>c.repeat(64);
const approval=(op="a")=>({proposal:{operationId:H(op),sourceNode:"node-a"},witness:{proposalSHA256:H("b"),
  intentDigest:H("c"),challengeDigest:H("d"),nonceDigest:H("e")},signature:"S".repeat(86)}) as unknown as SignedRebaselineApproval;
function memory():StagingStore{
  const m=new Map<string,string>();
  const s:StagingStore={get:k=>m.has(k)?JSON.parse(m.get(k)!):undefined,put:(k,v)=>{m.set(k,JSON.stringify(v));},atomic:fn=>fn(s)};
  return s;
}
// Counts every private DO RPC the request path and the alarm make.
function fake(){
  const calls={envelopeStaged:0,chunkStaged:0,stageEnvelope:0,stageChunk:0,enqueue:0};
  const state={envelope:false,chunk:false,failChunk:0,failEnvelope:0};
  const authorities:StagingAuthorities={
    envelopeStaged:async()=>{calls.envelopeStaged++;return state.envelope;},
    chunkStaged:async()=>{calls.chunkStaged++;return state.chunk;},
    stageEnvelope:async()=>{calls.stageEnvelope++;if(state.failEnvelope>0){state.failEnvelope--;throw Error("denied");}state.envelope=true;},
    stageChunk:async()=>{calls.stageChunk++;if(state.failChunk>0){state.failChunk--;throw Error("denied");}state.chunk=true;}};
  return {calls,state,authorities};
}
function setup(){
  let t=1_000_000;const alarms:number[]=[],records:string[]=[];
  const f=fake(),store=memory();
  const staging=createRebaselineStaging({store,authorities:f.authorities,now:()=>t,setAlarm:at=>{alarms.push(at);},
    record:(_n,_o,r)=>{records.push(r);}});
  const poll=(a=approval())=>approvalWhenStaged(a,{authorities:f.authorities,enqueue:async x=>{f.calls.enqueue++;
    return staging.request("node-a",x);}});
  return {f,store,staging,alarms,records,poll,advance:(ms:number)=>{t+=ms;},now:()=>t};
}
const pending={message:"rebaseline_staging_pending"},failed={message:"rebaseline_staging_failed"};

test("N approval polls never stage inline: two readback RPCs each, one alarm does the work once",async()=>{
  const {f,alarms,staging,poll}=setup(),N=50;
  for(let i=0;i<N;i++)await assert.rejects(poll(),pending);
  assert.deepEqual(f.calls,{envelopeStaged:N,chunkStaged:N,stageEnvelope:0,stageChunk:0,enqueue:N});
  assert.equal(alarms.length,1,"one idempotent job, one alarm");
  assert.equal(await staging.run(),"staged");
  assert.equal(f.calls.stageEnvelope,1);
  assert.equal(f.calls.stageChunk,1);
  const before={...f.calls};
  for(let i=0;i<N;i++)assert.deepEqual(await poll(),approval());
  assert.equal(f.calls.envelopeStaged-before.envelopeStaged,N);
  assert.equal(f.calls.chunkStaged-before.chunkStaged,N);
  assert.equal(f.calls.stageEnvelope+f.calls.stageChunk,2,"no staging repeated after completion");
  assert.equal(f.calls.enqueue,before.enqueue,"staged approvals do not touch the job");
  assert.equal(await staging.run(),"staged");
  assert.equal(f.calls.stageEnvelope+f.calls.stageChunk,2,"a stray alarm repeats nothing");
});

test("a failed chunk phase resumes without repeating the completed envelope phase",async()=>{
  const {f,staging,alarms,poll,records,now,store}=setup();
  f.state.failChunk=1;
  await assert.rejects(poll(),pending);
  assert.equal(await staging.run(),"envelope-staged");
  assert.equal(alarms.at(-1),now()+stagingRetryMillis);
  assert.equal(staging.status()?.reason,"rebaseline_staging_chunk_denied");
  assert.ok(records.includes("rebaseline_staging_chunk_denied-retrying"));
  await assert.rejects(poll(),pending);
  assert.equal(alarms.length,2,"a retrying job is not re-alarmed by polls");
  assert.equal(await staging.run(),"staged");
  assert.equal(f.calls.stageEnvelope,1,"envelope staged exactly once");
  assert.equal(f.calls.stageChunk,2);
  assert.equal(store.get<{phase:string}>(rebaselineStagingKey)?.phase,"staged");
  assert.deepEqual(await poll(),approval());
});

test("an envelope stage that already exists is skipped even if the job row is new",async()=>{
  const {f,staging,poll}=setup();
  f.state.envelope=true;
  await assert.rejects(poll(),pending);
  assert.equal(await staging.run(),"staged");
  assert.equal(f.calls.stageEnvelope,0);
  assert.equal(f.calls.stageChunk,1);
});

test("bounded retries end in a named failed state and requeue only after the retry window",async()=>{
  const {f,staging,poll,advance}=setup();
  f.state.failEnvelope=stagingMaxAttempts;
  await assert.rejects(poll(),pending);
  for(let i=1;i<stagingMaxAttempts;i++)assert.equal(await staging.run(),"queued");
  assert.equal(await staging.run(),"failed");
  assert.equal(staging.status()?.reason,"rebaseline_staging_envelope_denied");
  await assert.rejects(poll(),failed);
  assert.equal(await staging.run(),"failed","failed job does not run by itself");
  advance(stagingRetryMillis);
  await assert.rejects(poll(),pending);
  assert.equal(await staging.run(),"staged");
  assert.equal(f.calls.stageEnvelope,stagingMaxAttempts+1);
});

test("a new approval replaces the job; a lost alarm is restarted after the stale window",async()=>{
  const {staging,alarms,poll,advance,store}=setup();
  await assert.rejects(poll(),pending);
  await assert.rejects(poll(approval("f")),pending);
  assert.equal(alarms.length,2);
  assert.equal(store.get<{operationId:string}>(rebaselineStagingKey)?.operationId,H("f"));
  store.put(rebaselineStagingKey,{...staging.status()!,phase:"chunk"});
  await assert.rejects(poll(approval("f")),pending);
  assert.equal(alarms.length,2,"a running job is left alone");
  advance(stagingStaleMillis);
  await assert.rejects(poll(approval("f")),pending);
  assert.equal(alarms.length,3,"stale running job is alarmed again");
});

test("staging requests are bound to the exact source and reference",async()=>{
  const {staging}=setup();
  await assert.rejects(staging.request("node-b",approval()),/^Error: rebaseline_staging_reference_invalid$/u);
  const bad={...approval(),witness:{...approval().witness,proposalSHA256:"x"}} as unknown as SignedRebaselineApproval;
  await assert.rejects(staging.request("node-a",bad),/rebaseline_staging_reference_invalid/u);
});

test("a readback RPC failure is treated as not staged, never as staged",async()=>{
  const {f,staging}=setup();
  f.authorities.chunkStaged=async()=>{throw Error("rpc");};
  f.state.envelope=true;
  await assert.rejects(approvalWhenStaged(approval(),{authorities:f.authorities,enqueue:x=>staging.request("node-a",x)}),pending);
});

test("request scope: opened once, closed after success and failure, and never blocks work when unavailable",async()=>{
  const {withRebaselineCurrentScope}=await import("./rebaseline-staging.ts");
  const events:string[]=[];
  const owner={openRebaselineCurrentScope:async()=>{events.push("open");return "id-1";},
    closeRebaselineCurrentScope:async(id:string)=>{events.push("close:"+id);}};
  assert.equal(await withRebaselineCurrentScope(owner,async()=>{events.push("work");return 7;}),7);
  await assert.rejects(withRebaselineCurrentScope(owner,async()=>{throw Error("denied");}),{message:"denied"});
  assert.deepEqual(events,["open","work","close:id-1","open","close:id-1"]);
  const broken={openRebaselineCurrentScope:async()=>{throw Error("rpc");},closeRebaselineCurrentScope:async()=>{throw Error("never");}};
  assert.equal(await withRebaselineCurrentScope(broken,async()=>1),1);
  assert.equal(await withRebaselineCurrentScope(null,async()=>2),2);
  const full={openRebaselineCurrentScope:async()=>"",closeRebaselineCurrentScope:async()=>{throw Error("not called");}};
  assert.equal(await withRebaselineCurrentScope(full,async()=>3),3);
});
