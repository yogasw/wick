// Rebaseline staging off the source request path.
//
// Staging a signed approval runs the full envelope and chunk staging
// authorities. Each one re-verifies the approval against a fresh
// rebaselineCurrent proof pass (dozens of sequential private RPCs), so doing
// it inline on read_rebaseline_approval outlived the node's request deadline
// and every retry started over. Here the request path only does two cheap
// local readbacks of already admitted stage rows; missing stages are queued
// as one durable job that an owner DO alarm runs phase by phase. Completed
// phases are persisted and skipped on retry. The staging authorities, and
// their checks, are unchanged: this module only decides when they run.
import type {SignedRebaselineApproval} from "./rebaseline-approval.ts";

export interface StagingStore {
  get<T=unknown>(key:string):T|undefined;
  put(key:string,value:unknown):void;
  atomic<T>(work:(tx:StagingStore)=>T):T;
}
export interface StagingAuthorities {
  // Cheap exact readbacks: local stage rows only, never authorization.
  envelopeStaged(a:SignedRebaselineApproval):Promise<boolean>;
  chunkStaged(a:SignedRebaselineApproval):Promise<boolean>;
  // Full, unchanged staging authorities (each independently verifies).
  stageEnvelope(a:SignedRebaselineApproval):Promise<unknown>;
  stageChunk(a:SignedRebaselineApproval):Promise<unknown>;
}
export type StagingPhase="queued"|"envelope"|"envelope-staged"|"chunk"|"staged"|"failed";
export interface StagingJob {
  operationId:string;
  proposalSHA256:string;
  node:string;
  approval:SignedRebaselineApproval;
  phase:StagingPhase;
  attempts:number;
  at:number;
  reason?:string;
}
export const rebaselineStagingKey="rebaseline:staging-job";
export const rebaselineStagingPending="rebaseline_staging_pending";
export const rebaselineStagingFailed="rebaseline_staging_failed";
export const stagingRetryMillis=30_000;
export const stagingMaxAttempts=5;
// A running phase older than this lost its alarm (eviction); run it again.
export const stagingStaleMillis=5*60_000;
const hash=/^[a-f0-9]{64}$/u;

// Request path: return the approval only when both stages already exist for
// this exact signed approval. Otherwise queue the job and name the state.
export async function approvalWhenStaged(a:SignedRebaselineApproval,d:{
  authorities:Pick<StagingAuthorities,"envelopeStaged"|"chunkStaged">;
  enqueue:(a:SignedRebaselineApproval)=>Promise<{phase:StagingPhase}|null>;
}):Promise<SignedRebaselineApproval>{
  const [envelope,chunk]=await Promise.all([
    d.authorities.envelopeStaged(a).catch(()=>false),d.authorities.chunkStaged(a).catch(()=>false)]);
  if(envelope===true&&chunk===true)return a;
  const job=await d.enqueue(a);
  throw Error(job?.phase==="failed"?rebaselineStagingFailed:rebaselineStagingPending);
}

export function createRebaselineStaging(d:{
  store:StagingStore;
  authorities:StagingAuthorities;
  setAlarm:(at:number)=>Promise<void>|void;
  now?:()=>number;
  record?:(node:string,operationId:string,reason:string)=>void;
}){
  const now=d.now??Date.now,record=d.record??(()=>{});
  // Idempotent: the same exact reference never resets a persisted phase.
  async function request(node:string,a:SignedRebaselineApproval):Promise<{phase:StagingPhase;reason?:string}>{
    const operationId=a?.proposal?.operationId,proposalSHA256=a?.witness?.proposalSHA256;
    if(typeof node!=="string"||!node||a?.proposal?.sourceNode!==node||typeof operationId!=="string"||
      !hash.test(operationId)||typeof proposalSHA256!=="string"||!hash.test(proposalSHA256))
      throw Error("rebaseline_staging_reference_invalid");
    const t=now();
    const out=d.store.atomic(tx=>{
      const job=tx.get<StagingJob>(rebaselineStagingKey);
      const same=!!job&&job.operationId===operationId&&job.proposalSHA256===proposalSHA256&&job.node===node&&
        JSON.stringify(job.approval)===JSON.stringify(a);
      if(!same){
        tx.put(rebaselineStagingKey,{operationId,proposalSHA256,node,approval:a,phase:"queued",attempts:0,at:t} satisfies StagingJob);
        return {phase:"queued" as StagingPhase,alarm:true};
      }
      // Caller saw a missing stage although the job finished: run it again.
      // The staging authorities are idempotent and deny a changed world.
      if(job.phase==="staged"){
        tx.put(rebaselineStagingKey,{...job,phase:"queued",attempts:0,at:t,reason:undefined});
        return {phase:"queued" as StagingPhase,alarm:true};
      }
      if(job.phase==="failed"){
        if(t-job.at<stagingRetryMillis)return {phase:job.phase,reason:job.reason,alarm:false};
        tx.put(rebaselineStagingKey,{...job,phase:"queued",attempts:0,at:t});
        return {phase:"queued" as StagingPhase,alarm:true};
      }
      // A queued/retrying job waits for its alarm; a job whose alarm was
      // lost (eviction mid-run) is started again after the stale window.
      return {phase:job.phase,reason:job.reason,alarm:t-job.at>=stagingStaleMillis};
    });
    if(out.alarm){await d.setAlarm(t);
        record(node,operationId,"staging-"+out.phase);}
    return out.reason?{phase:out.phase,reason:out.reason}:{phase:out.phase};
  }
  function save(job:StagingJob,patch:Partial<StagingJob>){
    const next={...job,...patch,at:now()};
    d.store.put(rebaselineStagingKey,next);
    return next;
  }
  // Alarm body. Each phase is skipped when its stage row already matches.
  async function run():Promise<StagingPhase|null>{
    let job=d.store.get<StagingJob>(rebaselineStagingKey);
    if(!job||job.phase==="staged"||job.phase==="failed")return job?.phase??null;
    const a=job.approval;
    let step:"envelope"|"chunk"="envelope";
    try{
      if(job.phase!=="envelope-staged"&&job.phase!=="chunk"){
        job=save(job,{phase:"envelope"});
        if(await d.authorities.envelopeStaged(a).catch(()=>false)!==true)await d.authorities.stageEnvelope(a);
        if(await d.authorities.envelopeStaged(a)!==true)throw Error("rebaseline_staging_envelope_not_readable");
        job=save(job,{phase:"envelope-staged"});
      }
      step="chunk";
      job=save(job,{phase:"chunk"});
      if(await d.authorities.chunkStaged(a).catch(()=>false)!==true)await d.authorities.stageChunk(a);
      if(await d.authorities.chunkStaged(a)!==true)throw Error("rebaseline_staging_chunk_not_readable");
      job=save(job,{phase:"staged",attempts:0,reason:undefined});
      record(job.node,job.operationId,"staged");
      return "staged";
    }catch{
      const attempts=job.attempts+1,reason="rebaseline_staging_"+step+"_denied";
      // Resume at the failed phase; a completed envelope phase is kept.
      const resume:StagingPhase=step==="chunk"?"envelope-staged":"queued";
      if(attempts>=stagingMaxAttempts){
        save(job,{phase:"failed",attempts,reason});
        record(job.node,job.operationId,reason);
        return "failed";
      }
      save(job,{phase:resume,attempts,reason});
      record(job.node,job.operationId,reason+"-retrying");
      await d.setAlarm(now()+stagingRetryMillis*attempts);
      return resume;
    }
  }
  function status(){return d.store.get<StagingJob>(rebaselineStagingKey)??null;}
  return {request,run,status};
}

// Holds one owner proof scope around a private request that fans out.
export async function withRebaselineCurrentScope<T>(owner:{openRebaselineCurrentScope():Promise<string>|string;
  closeRebaselineCurrentScope(id:string):Promise<void>|void}|null|undefined,work:()=>Promise<T>):Promise<T>{
  let id="";
  try{if(owner)id=await owner.openRebaselineCurrentScope();}catch{id="";}
  try{return await work();}
  finally{if(id&&owner)try{await owner.closeRebaselineCurrentScope(id);}catch{}}
}
