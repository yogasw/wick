import type {SignedRebaselineApproval} from "./rebaseline-approval.ts";

// Activation (staged evidence, detached proof, provisioning, freeze, CAS,
// settlement) can outlive one 90 s proof-pass memo scope; every check after
// that repeats a full physical proof pass, so a single source poll took
// minutes and the node hung up before the 200. The owner DO alarm runs it
// once (single flight) and the poll answers "activation_pending" until the
// committed receipt is retained; then the normal idempotent read returns it.
export const activationJobKey="rebaseline:activation-job";
// One Durable Object alarm may run up to 15 min wall; a running job older
// than that is treated as lost and requeued by the next poll.
export const activationJobStaleMillis=15*60_000;
export const activationJobRetryMillis=30_000;
export const activationJobMaxAttempts=3;
export const activationJobFailedCooldownMillis=5*60_000;
export type ActivationJob={proposalSHA256:string;approval:SignedRebaselineApproval;
  phase:"queued"|"running"|"done"|"failed";attempts:number;at:number;reason?:string};

const reasonPattern=/^activation_[a-z_]{1,64}$/u;

// What a source poll reports for an operation with no retained decision, and
// whether the poll must (re)queue the alarm job. Never a grant.
export function activationJobPoll(job:ActivationJob|undefined,id:string,t:number):{reason:string;queue:boolean}{
  const same=job?.proposalSHA256===id;
  if(same&&(job.phase==="queued"||job.phase==="running")&&t-job.at<activationJobStaleMillis)
    return {reason:"activation_pending",queue:false};
  if(same&&job.phase==="failed"&&t-job.at<activationJobFailedCooldownMillis)
    return {reason:job.reason&&reasonPattern.test(job.reason)?job.reason:"activation_job_failed",queue:false};
  return {reason:"activation_pending",queue:true};
}

// Next job row after one alarm run. reason null = committed and settled.
export function activationJobAfterRun(job:ActivationJob,reason:string|null,t:number):ActivationJob{
  if(reason===null)return {...job,phase:"done",attempts:0,at:t,reason:undefined};
  const attempts=job.attempts+1;
  return {...job,phase:attempts>=activationJobMaxAttempts?"failed":"queued",attempts,at:t,
    reason:reasonPattern.test(reason)?reason:"activation_job_failed"};
}
