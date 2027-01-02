import assert from "node:assert/strict";
import test from "node:test";
import {activationJobPoll,activationJobAfterRun,activationJobMaxAttempts,activationJobStaleMillis,
  activationJobFailedCooldownMillis,type ActivationJob} from "./rebaseline-activation-job.ts";
import type {SignedRebaselineApproval} from "./rebaseline-approval.ts";

const id="a".repeat(64),other="b".repeat(64),t=1_000_000_000;
const job=(phase:ActivationJob["phase"],at:number,extra:Partial<ActivationJob>={}):ActivationJob=>
  ({proposalSHA256:id,approval:{} as SignedRebaselineApproval,phase,attempts:0,at,...extra});

test("first poll queues the single activation job and reports pending",()=>{
  assert.deepEqual(activationJobPoll(undefined,id,t),{reason:"activation_pending",queue:true});
  // A job for another operation never answers for this one.
  assert.deepEqual(activationJobPoll(job("running",t,{proposalSHA256:other}),id,t),{reason:"activation_pending",queue:true});
});

test("queued or running job is single flight: polls do not start a second pass",()=>{
  for(const phase of ["queued","running"] as const)
    assert.deepEqual(activationJobPoll(job(phase,t),id,t+60_000),{reason:"activation_pending",queue:false});
  // Lost alarm (older than one alarm wall limit) is requeued.
  assert.deepEqual(activationJobPoll(job("running",t),id,t+activationJobStaleMillis),{reason:"activation_pending",queue:true});
});

test("failed job names its specific reason during the cooldown, then retries",()=>{
  const failed=job("failed",t,{reason:"activation_detached_evidence_missing"});
  assert.deepEqual(activationJobPoll(failed,id,t+1),{reason:"activation_detached_evidence_missing",queue:false});
  assert.deepEqual(activationJobPoll(failed,id,t+activationJobFailedCooldownMillis),{reason:"activation_pending",queue:true});
  assert.equal(activationJobPoll(job("failed",t,{reason:"Bad Reason"}),id,t+1).reason,"activation_job_failed");
});

test("run outcome: done on commit, bounded retries with a reason on refusal",()=>{
  assert.equal(activationJobAfterRun(job("running",t,{attempts:2,reason:"activation_commit_failed"}),null,t+5).phase,"done");
  let j=job("running",t);
  for(let i=1;i<activationJobMaxAttempts;i++){j=activationJobAfterRun(j,"activation_freeze_failed",t+i);
    assert.equal(j.phase,"queued");assert.equal(j.attempts,i);assert.equal(j.reason,"activation_freeze_failed");}
  j=activationJobAfterRun(j,"activation_freeze_failed",t+9);
  assert.equal(j.phase,"failed");
  assert.equal(activationJobAfterRun(job("running",t),"not a code",t).reason,"activation_job_failed");
});
