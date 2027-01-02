import {validatorModeMatches} from "./rebaseline-same-node.ts";
import {isEnvelopeReplicaStage} from "./key-envelope-contract.ts";
import type {EnvelopeReplicaDiagnostic} from "./key-envelope-contract.ts";
import type {RebaselineBlockedStage} from "./rebaseline-owner-view.ts";
import type {ActiveRebaselineJoinScope} from "./rebaseline-source-provisioning.ts";
import type {SignedRebaselineValidationPermit} from "./rebaseline-validation.ts";
// Private coordinator state machine. The only caller is trusted Worker RPC;
// authentication, policy administration, storage evidence and signing are
// separate capabilities. No public routes or fallback to v3 receipts.
import type {PhysicalDeltaPolicy} from "./physical-delta-policy.ts";
import {parsePhysicalPolicy,physicalPolicyDomain,physicalSignature} from "./physical-delta-policy.ts";
import {readPhysicalRebaselineFence,applyPhysicalRebaselineCAS,finalizePhysicalRebaselineCAS,
    freezePhysicalRebaseline,releasePhysicalRebaselineFreeze} from "./physical-delta-authority.ts";
import {verifyCurrentRebaselineApproval} from "./rebaseline-approval.ts";
import type {SignedRebaselineApproval,RebaselineCurrentReader,RebaselineProposal} from "./rebaseline-approval.ts";
import {rebaselineActivationAudience,verifyReservedRebaselineActivation,verifyRebaselineActivation,
    rebaselineActivationSHA256} from "./rebaseline-activation.ts";
import type {RebaselineActivationBody,SignedRebaselineActivation} from "./rebaseline-activation.ts";
import type {JoinRestoreIntent} from "./join-r2-restore-policy.ts";
import type {BackupProgress} from "./backup-progress.ts";
import {CHUNK_BYTES,CHUNK_AGGREGATE_LIMIT,CHUNK_MANIFEST_LIMIT} from "./bounded-chunk.ts";
import {STREAM_FORMAT} from "./stream-multipart.ts";
import type {Store} from "../worker/src/types.ts";
import {parseEnvelopeScope,WORKSPACE_RECOVERY_RECIPIENT} from "./key-envelope-registry.ts";
import type {EnvelopeScope} from "./key-envelope-registry.ts";
import {parseChunkPolicyProbe} from "./chunk-policy-probe.ts";
import type {ChunkPolicyProbe} from "./chunk-policy-probe.ts";
import type {JoinRestoreAccess,JoinRestoreProof} from "./join-r2-restore-policy.ts";

const id=/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/u;
const hash=/^[0-9a-f]{64}$/u;
const deny=()=>Error("chunk_progress_not_authorized");
// Named refusal for the staged-rebaseline delivery path: a fixed code (no
// request data) in the error and in a console.warn so live logs name it.
const denyAt=(code:string)=>{console.warn(JSON.stringify({event:"chunk_progress_denied",code}));
    return Error("chunk_denied:"+code);};
async function at<T>(code:string,work:()=>T|Promise<T>):Promise<T>{
  try{return await work();}
  catch(e){if(e instanceof Error&&e.message.startsWith("chunk_denied:"))throw e;
    throw denyAt(code);}
}
const enc=new TextEncoder();
const sha=async (text:string)=>Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",enc.encode(text))),b=>b.toString(16).padStart(2,"0")).join("");
type Manifest={format:string,workspace:string,sender:string,receiver:string,dataset:string,snapshotId:string,keyId:string,keyEpoch:number,generation:number,plainBytes:number,cipherBytes:number,cipherSHA256:string,chunkSHA256s:string[],graphId?:string,policyEpoch?:number};
type Policy={workspace:string,sender:string,receiver:string,dataset:string,keyId:string,keyEpoch:number};
type Phase="stage"|"promote"|"verify";
type LeasePhase=Phase|"read";
export type RebaselineValidationAccess={approval:SignedRebaselineApproval;
    permit:SignedRebaselineValidationPermit};
type Lease={digest:string,index:number,phase:LeasePhase,expires:number,join?:JoinRestoreAccess,validation?:RebaselineValidationAccess};
type EnvelopeQuery=Omit<EnvelopeScope,"recoveryFingerprint"|"envelopeSHA256">;
type Row={manifest:Manifest,epoch:number,envelope:EnvelopeScope,lineage?:string,progress:number[],receipt?:Receipt,
    historicalReceipt?:Receipt,startedAt?:number,updatedAt?:number};
type Rule={policy:Policy,epoch:number,enabled:boolean};
type Receipt={claims:(string|number)[],signature:string};
const key=(p:Policy)=>JSON.stringify([p.workspace,p.dataset,p.sender,p.receiver]);
const namespace=(lineage?:string)=>lineage?"chunk:lineage:"+lineage+":":"chunk:";
const ruleKey=(p:Policy,lineage?:string)=>namespace(lineage)+"rule:"+key(p);
const headKey=(p:Policy,lineage?:string)=>namespace(lineage)+"head:"+key(p);
const pendingKey=(p:Policy,lineage?:string)=>namespace(lineage)+"pending:"+key(p);
const manifestKey=(digest:string)=>"chunk:manifest:"+digest;
const verifiedHeadKey=(p:Policy,lineage?:string)=>namespace(lineage)+"verified-head:"+key(p);
const stageKey=(id:string)=>"chunk:rebaseline:stage:"+id;
const stageTargetKey=(p:Policy)=>"chunk:rebaseline:target:"+JSON.stringify([p.workspace,p.dataset,p.sender,p.receiver,p.keyId,p.keyEpoch]);
const stageSlotKey=(p:Policy)=>"chunk:rebaseline:slot:"+key(p);
const activeSlotKey=(p:Policy)=>"chunk:rebaseline:active:"+key(p);
const decisionKey=(id:string)=>"chunk:rebaseline:decision:"+id;
const chunkFreezeKey=(p:Policy)=>"chunk:rebaseline:freeze:"+key(p);
const archiveKey=(digest:string)=>"chunk:rebaseline:archive:"+digest;
const targetPolicy=(p:RebaselineProposal):Policy=>({workspace:p.workspace,sender:p.sender,receiver:p.receiver,
    dataset:p.dataset,keyId:p.target.keyId,keyEpoch:p.target.keyEpoch});
type LocalFence={receipt:Receipt;
    historicalReceipt:Receipt;
    envelope:EnvelopeScope;
    rule:Rule;
    physical:ReturnType<typeof readPhysicalRebaselineFence>};
type Stage={approval:SignedRebaselineApproval;
    fence:LocalFence};
type ActiveLineage={id:string;
    manifestDigest:string;
    receiptSHA256:string;
    operationId:string;
    finalized:boolean};
type ArchivedBaseline={id:string;
    manifestDigest:string;
    row:Row;
    rule:Rule;
    receipt:Receipt;
    activation:SignedRebaselineActivation};
// Exact metadata from a separate verified validator grant/result and the
// independently signed native physical provisioning verifier. The latter
// verifies source pin, canonical signed local package, custody and new paths.
type DetachedEvidence={proofSHA256:string;
    manifestSHA256:string;
    receiptSHA256:string;
    validatorNode:string;
    validatorProofFingerprint:string;
    validatorRecoveryFingerprint:string};
type NewProvisionEvidence={localProvisionSHA256:string;
    policy:PhysicalDeltaPolicy;
    signature:string;
    maxChangedBytes:number;
    requestIntervalMillis:number};
type PreparedDecision={approval:SignedRebaselineApproval;
    body:RebaselineActivationBody;
    phase:"prepared"|"signing"|"signed"|"committed"|"aborted";
    newProvision?:NewProvisionEvidence;
    provisioning?:string;
    receipt?:SignedRebaselineActivation;
    settledAt?:number};
type VerifiedHead={digest:string,graphId:string};
// Unique operator-provisioned identity for a single approved production graph.
// Never reuse on an isolated/dev graph; no default or name heuristic.
export function productionGraphId(mode:unknown,value:unknown):string|null {
  return mode==="production"&&typeof value==="string"&&/^[0-9a-f]{64}$/u.test(value)?value:null;
}
function policyOf(m:Policy):Policy {
  const {workspace,sender,receiver,dataset,keyId,keyEpoch}=m;
  return {workspace,sender,receiver,dataset,keyId,keyEpoch};
}
function validPolicy(p:Policy){
  return p&&[p.workspace,p.sender,p.receiver,p.dataset,p.keyId].every(x=>typeof x==="string"&&id.test(x))&&Number.isSafeInteger(p.keyEpoch)&&p.keyEpoch>0&&p.keyEpoch<=0xffffffff;
}
export function parseManifest(raw:string):Manifest {
  if(typeof raw!=="string"||raw.length>CHUNK_MANIFEST_LIMIT||enc.encode(raw).byteLength>CHUNK_MANIFEST_LIMIT) throw deny();
  const m=JSON.parse(raw);
  const {format,workspace,sender,receiver,dataset,snapshotId,keyId,keyEpoch,generation,plainBytes,cipherBytes,cipherSHA256,chunkSHA256s,graphId,policyEpoch}=m;
  const pinned=graphId!==undefined||policyEpoch!==undefined;
  if(pinned&&(typeof graphId!=="string"||!hash.test(graphId)||!Number.isSafeInteger(policyEpoch)||policyEpoch<1))throw deny();
  const canonical={format,workspace,sender,receiver,dataset,snapshotId,keyId,keyEpoch,generation,plainBytes,cipherBytes,cipherSHA256,chunkSHA256s,...(pinned?{graphId,policyEpoch}:{})};
  if(JSON.stringify(canonical)!==raw||format!==STREAM_FORMAT||!validPolicy(canonical)||typeof snapshotId!=="string"||!id.test(snapshotId)||
     ![generation,plainBytes,cipherBytes].every(x=>Number.isSafeInteger(x)&&x>0)||cipherBytes<=plainBytes||
     cipherBytes>CHUNK_AGGREGATE_LIMIT||cipherBytes>plainBytes+Math.floor(plainBytes/50)+1024||
     typeof cipherSHA256!=="string"||!hash.test(cipherSHA256)||!Array.isArray(chunkSHA256s)||
     chunkSHA256s.length!==Math.ceil(cipherBytes/CHUNK_BYTES)||!chunkSHA256s.every(x=>typeof x==="string"&&hash.test(x)))throw deny();
  return canonical;
}
export interface ProgressDeps {
  store:Store;
  // Public node authentication must occur at the enrolled identity service,
  // consuming a fresh exact operation proof; no bearer is stored here.
  authenticate:(workspace:string,sender:string,intent:string,credential:unknown)=>Promise<boolean>;
  live:(workspace:string,node:string)=>Promise<boolean>;
  // Storage worker alone holds buckets and independently checks this
  // coordinator's lease before and after each storage operation.
  transfer:(phase:Phase,entry:Readonly<Record<string,unknown>>,lease:string,body?:Uint8Array)=>Promise<unknown>;
  resolveEnvelope:(scope:EnvelopeQuery)=>Promise<EnvelopeScope|null>;
  // Optional required R2 envelope check in the reviewed graph. Deliberately
  // at baseline reservation and receipt only, never at each chunk phase.
  verifyEnvelopeReplica?:(scope:EnvelopeScope)=>Promise<boolean>;
  verifyPhysicalReplica?:(scope:EnvelopeScope)=>Promise<boolean>;
  verifyPhysicalReplicaDiagnostic?:(scope:EnvelopeScope)=>Promise<EnvelopeReplicaDiagnostic|null>;
  workspaceRecoveryEnabled?:boolean;
  workspaceRecoveryRequired?:boolean;
  verifyWorkspaceReplica?:(scope:EnvelopeScope)=>Promise<boolean>;
  read?:(entry:Readonly<Record<string,unknown>>,lease:string)=>Promise<Uint8Array>;
  sign:(claims:readonly (string|number)[])=>Promise<string>;
  now?:()=>number;
  productionGraphId?:string|null;
  // Private trusted staging capability, disabled unless the independently
  // pinned owner signer and enrolled candidate reader are provided. Staged
  // envelope resolver/replica verification is separate from legacy lookup.
  rebaseline?:{
    workspace:string;
      ownerPin:CryptoKey|Promise<CryptoKey>;
      current:RebaselineCurrentReader;
    resolveCommitted:(approval:SignedRebaselineApproval,query:EnvelopeQuery)=>Promise<EnvelopeScope|null>;
    verifyReplica:(approval:SignedRebaselineApproval,scope:EnvelopeScope)=>Promise<boolean>;
    // One lightweight private envelope-DO check for old+staged pinned policy
    // revisions/rows, never the full owner verifier or provider read.
    checkEnvelopeFence:(approval:SignedRebaselineApproval)=>Promise<boolean>;
    readiness?:()=>Promise<boolean>;
    readinessStage?:()=>Promise<RebaselineBlockedStage|null>;
    verifyHistoricalReceipt?:(receipt:Receipt)=>Promise<boolean>;
    verifySourceCustody?:(approval:SignedRebaselineApproval)=>Promise<boolean>;
    validation?:{revalidate:(access:RebaselineValidationAccess)=>Promise<boolean>};
    // Full private activation composition is optional and requires exact
    // verified graph readiness, including validator and envelope settlement.
    activation?:{
      receiptPin:CryptoKey|Promise<CryptoKey>;
      verifyFreeze:(approval:SignedRebaselineApproval,freezeSHA256:string)=>Promise<boolean>;
      freezeRecorded:(approval:SignedRebaselineApproval,freezeSHA256:string)=>Promise<boolean>;
      readDetached:(approval:SignedRebaselineApproval,manifestSHA256:string,receiptSHA256:string)=>Promise<DetachedEvidence|null>;
      verifyProvision:(approval:SignedRebaselineApproval,manifest:Manifest,receipt:Receipt,detached:
        DetachedEvidence,raw:unknown)=>Promise<NewProvisionEvidence|null>;
      signReserved:(body:RebaselineActivationBody,approval:SignedRebaselineApproval)=>Promise<SignedRebaselineActivation>;
      recoverSignature:(body:RebaselineActivationBody,approval:SignedRebaselineApproval)=>Promise<SignedRebaselineActivation|null>;
      envelopesSettled:(approval:SignedRebaselineApproval,receipt:SignedRebaselineActivation)=>Promise<boolean>;
      validatorLive:(approval:SignedRebaselineApproval)=>Promise<boolean>;
      archivedEnvelopeEvidence:(intent:JoinRestoreIntent,scope:EnvelopeScope,permitSignature:string,activation:
        SignedRebaselineActivation)=>Promise<boolean>;
    };
  };
  // Optional reviewed, private cross-device restore authority. Absent by
  // default. Does not reuse source credentials or a same-node read grant.
  joinRestore?:{
    authorize:(proof:JoinRestoreProof,credential:unknown)=>Promise<JoinRestoreAccess>;
    revalidate:(access:JoinRestoreAccess)=>Promise<boolean>;
  };
}
export function createChunkProgress({store,authenticate,live,transfer,resolveEnvelope,verifyEnvelopeReplica,
    verifyPhysicalReplica,verifyPhysicalReplicaDiagnostic,workspaceRecoveryEnabled=false,workspaceRecoveryRequired=false,verifyWorkspaceReplica,read,
    sign,now=Date.now,productionGraphId:graphId=null,joinRestore,rebaseline}:ProgressDeps) {
  function localFence(tx:Store,p:RebaselineProposal):LocalFence{
    const old:Policy={workspace:p.workspace,sender:p.sender,receiver:p.receiver,dataset:p.dataset,keyId:
        p.prior.baselineKeyId,keyEpoch:p.prior.baselineKeyEpoch};
    const active=tx.get<ActiveLineage>(activeSlotKey(old)),priorLineage=active?.id;
    if(active&&(!active.finalized||active.manifestDigest!==p.prior.baselineManifestSHA256))throw deny();
    const baseline=tx.get<Row>(manifestKey(p.prior.baselineManifestSHA256)),rule=tx.get<Rule>(ruleKey(old,
      priorLineage)),verified=tx.get<VerifiedHead>(verifiedHeadKey(old,priorLineage));
    const m=baseline?.manifest;
    if(!baseline||baseline.lineage!==priorLineage||!m||JSON.stringify(policyOf(m))!==JSON.stringify(old)||
      m.generation!==1||m.graphId!==p.graphId||m.policyEpoch!==p.prior.baselinePolicyEpoch||!baseline.receipt||
      baseline.receipt.claims[1]!==p.prior.baselineManifestSHA256||baseline.progress.some(x=>x!==3)||!rule?.enabled||
      rule.epoch!==baseline.epoch||rule.epoch!==p.prior.baselinePolicyEpoch||
      JSON.stringify(rule.policy)!==JSON.stringify(old)||tx.get<number>(headKey(old,priorLineage))!==1||
      tx.get(pendingKey(old,priorLineage))!==undefined||verified?.digest!==p.prior.baselineManifestSHA256||
      verified.graphId!==p.graphId)throw deny();
    const physical=readPhysicalRebaselineFence(tx,p.prior.physicalChain);
    if(physical.generation!==p.prior.headGeneration||physical.receiptSHA256!==p.prior.headReceiptSHA256)throw deny();
    const signed=physical.policy as {policy:unknown},remote=parsePhysicalPolicy(signed.policy);
    if(JSON.stringify(remote.chain)!==JSON.stringify(p.prior.physicalChain)||
      remote.baselineManifestSHA256!==p.prior.baselineManifestSHA256||remote.baselineKeyId!==p.prior.baselineKeyId||
      remote.baselineKeyEpoch!==p.prior.baselineKeyEpoch||remote.baselinePolicyEpoch!==p.prior.baselinePolicyEpoch||
      remote.expiresAt<p.expiresAt)throw deny();
    return {receipt:baseline.receipt,historicalReceipt:baseline.historicalReceipt??baseline.receipt,envelope:
        baseline.envelope,rule,physical};
  }
  function activeLineage(tx:Store,m:Policy){
    const active=tx.get<ActiveLineage>(activeSlotKey(m));
      if(!active)return undefined;
    const stage=tx.get<Stage>(stageKey(active.id));
    if(!stage||!active.finalized||JSON.stringify(policyOf(m))!==JSON.stringify(targetPolicy(stage.approval.proposal)))throw deny();
    return active.id;
  }
  function lineage(tx:Store,m:Policy & {policyEpoch?:number;
      snapshotId?:string;
      generation?:number;
      graphId?:string;
      plainBytes?:number}){
    const active=tx.get<ActiveLineage>(activeSlotKey(m));
    if(active){const s=tx.get<Stage>(stageKey(active.id));
        if(!s)throw deny();
      if(JSON.stringify(policyOf(m))===JSON.stringify(targetPolicy(s.approval.proposal))){if(!active.finalized||
          (m.policyEpoch!==undefined&&m.policyEpoch!==s.approval.proposal.target.policyEpoch)||(m.snapshotId!==undefined&&
          m.snapshotId!==s.approval.proposal.target.snapshotId)||(m.generation!==undefined&&m.generation!==1))throw deny();
          return active.id;}
      // A staged future root must be exact; retired/legacy ordinary requests
      // are denied once the active pointer changes.
      if(!/^rb-data-[a-f0-9]{64}$/u.test(m.keyId)||tx.get<string>(stageTargetKey(m))===undefined||
        tx.get<string>(stageSlotKey(m))!==tx.get<string>(stageTargetKey(m)))throw deny();
    }
    if(!/^rb-data-[a-f0-9]{64}$/u.test(m.keyId))return undefined;
    const id=tx.get<string>(stageTargetKey(m));
      if(id===undefined)return undefined;
    const s=tx.get<Stage>(stageKey(id)),p=s?.approval.proposal;
    if(!rebaseline||!hash.test(id)||!s||!p)throw denyAt("stage_missing");
    if(tx.get<PreparedDecision>(decisionKey(id))?.phase==="aborted")throw denyAt("stage_aborted");
    if(s.approval.witness.proposalSHA256!==id||p.workspace!==rebaseline.workspace||p.graphId!==graphId)throw denyAt("stage_scope_mismatch");
    if(p.expiresAt<=Math.floor(now()/1000))throw denyAt("stage_expired");
    if(tx.get<string>(stageSlotKey(m))!==id||JSON.stringify(policyOf(m))!==JSON.stringify(targetPolicy(p)))throw denyAt("stage_policy_mismatch");
    if((m.policyEpoch!==undefined&&m.policyEpoch!==p.target.policyEpoch)||(m.snapshotId!==undefined&&
        m.snapshotId!==p.target.snapshotId)||(m.generation!==undefined&&m.generation!==1)||(m.graphId!==undefined&&
        m.graphId!==p.graphId))throw denyAt("stage_manifest_mismatch");
    if(m.plainBytes!==undefined&&m.plainBytes>p.target.maxPlainBytes)throw denyAt("stage_plain_bytes_exceeded");
    let fence:LocalFence;
    try{fence=localFence(tx,p);}catch{throw denyAt("stage_prior_fence_changed");}
    if(JSON.stringify(fence)!==JSON.stringify(s.fence))throw denyAt("stage_prior_fence_changed");
    return id;
  }
  function requireRule(tx:Store,m:Policy & {policyEpoch?:number},epoch?:number) {
    const p=policyOf(m),id=lineage(tx,m),r=tx.get<Rule>(ruleKey(p,id));
    if(!r?.enabled||JSON.stringify(r.policy)!==JSON.stringify(p)||(epoch!==undefined&&r.epoch!==epoch)||(m.policyEpoch!==undefined&&r.epoch!==m.policyEpoch))throw deny();
    return {...r,lineage:id};
  }
  // A slot still held by an earlier stage whose signed approval expired
  // before any activation decision (no decision row, not active, no chunk
  // freeze) is a released attempt: every use of that stage re-checks expiry,
  // so it can never begin, commit or activate again. Only the slot pointer
  // is freed for the linked retry; the old stage row, its target mapping and
  // lineage rule stay as evidence, and the release is recorded.
  function expiredUndecidedSlot(tx:Store,heldId:string,target:Policy):boolean{
    if(!hash.test(heldId))return false;
    const held=tx.get<Stage>(stageKey(heldId)),hp=held?.approval?.proposal;
    return !!held&&!!hp&&held.approval.witness?.proposalSHA256===heldId&&hp.expiresAt<=Math.floor(now()/1000)&&
      key(targetPolicy(hp))===key(target)&&tx.get<PreparedDecision>(decisionKey(heldId))===undefined&&
      tx.get<ActiveLineage>(activeSlotKey(target))?.id!==heldId&&tx.get<string>(chunkFreezeKey(target))!==heldId;
  }
  async function stageRebaseline(raw:unknown){
    if(!rebaseline||!graphId)throw denyAt("stage_unconfigured");
    const verify=async()=>verifyCurrentRebaselineApproval(raw,rebaseline.workspace,await rebaseline.ownerPin,
      Math.floor(now()/1000),rebaseline.current);
    const approval=await at("stage_approval_not_current",verify),p=approval.proposal,id=approval.witness.proposalSHA256,
      target=targetPolicy(p);
    if(p.graphId!==graphId)throw denyAt("stage_graph_mismatch");
    const fence=await at("stage_prior_fence",()=>store.atomic(tx=>localFence(tx,p)));
    if(await sha(JSON.stringify(fence.receipt))!==p.prior.baselineCurrentReceiptSHA256||
      await sha(JSON.stringify(fence.historicalReceipt))!==p.prior.baselineRootReceiptSHA256)throw denyAt("stage_prior_receipt_mismatch");
    if(JSON.stringify(await at("stage_approval_not_current",verify))!==JSON.stringify(approval))throw denyAt("stage_approval_changed");
    await at("stage_target_not_live",()=>checkLive(target));
    return store.atomic(tx=>{
      if(p.expiresAt<=Math.floor(now()/1000))throw denyAt("stage_expired");
      let current:LocalFence;
      try{current=localFence(tx,p);}catch{throw denyAt("stage_prior_fence_changed");}
      if(JSON.stringify(current)!==JSON.stringify(fence))throw denyAt("stage_prior_fence_changed");
      const saved=tx.get<Stage>(stageKey(id)),mapping=tx.get<string>(stageTargetKey(target));
      let slot=tx.get<string>(stageSlotKey(target));
      const record={approval,fence};
      if(saved){if(tx.get<PreparedDecision>(decisionKey(id))?.phase==="aborted")throw denyAt("stage_aborted");
          if(slot!==id||mapping!==id)throw denyAt("stage_slot_mismatch");
          if(JSON.stringify(saved)!==JSON.stringify(record))throw denyAt("stage_record_mismatch");
          if(tx.get<Rule>(ruleKey(target,id))?.epoch!==p.target.policyEpoch)throw denyAt("stage_rule_mismatch");
          return {lineage:id,status:"staged" as const};}
      if(slot!==undefined&&slot!==id&&expiredUndecidedSlot(tx,slot,target)){
        tx.remove(stageSlotKey(target));
        tx.put("chunk:rebaseline:slot-released:"+slot,{releasedFor:id,at:Math.floor(now()/1000)});
        console.log(JSON.stringify({event:"chunk_rebaseline_expired_slot_released"}));
        slot=undefined;
      }
      if(slot!==undefined)throw denyAt("stage_slot_held");
      if(mapping!==undefined)throw denyAt("stage_target_mapped");
      if(tx.get<Rule>(ruleKey(target,id))!==undefined)throw denyAt("stage_rule_exists");
      tx.put(stageKey(id),record);
        tx.put(stageSlotKey(target),id);
        tx.put(stageTargetKey(target),id);
      tx.put(ruleKey(target,id),{policy:target,epoch:p.target.policyEpoch,enabled:true} satisfies Rule);
      return {lineage:id,status:"staged" as const};
    });
  }
  // Cheap exact readback of an already admitted stage (the same rows the
  // idempotent branch of stageRebaseline compares), local store only. Never
  // an authorization; begin/commit/activation re-verify the approval in full.
  function rebaselineStaged(raw:unknown):boolean{
    try{
      if(!rebaseline||!graphId||!raw||typeof raw!=="object"||Array.isArray(raw))return false;
      const approval=raw as SignedRebaselineApproval,p=approval.proposal,id=approval.witness?.proposalSHA256;
      if(!p||typeof id!=="string"||!hash.test(id)||p.graphId!==graphId||p.expiresAt<=Math.floor(now()/1000))return false;
      const target=targetPolicy(p);
      return store.atomic(tx=>{
        const saved=tx.get<Stage>(stageKey(id));
        return !!saved&&JSON.stringify(saved.approval)===JSON.stringify(approval)&&
          tx.get<PreparedDecision>(decisionKey(id))?.phase!=="aborted"&&tx.get<string>(stageSlotKey(target))===id&&
          tx.get<string>(stageTargetKey(target))===id&&tx.get<Rule>(ruleKey(target,id))?.epoch===p.target.policyEpoch&&
          JSON.stringify(localFence(tx,p))===JSON.stringify(saved.fence);
      });
    }catch{return false;}
  }
  async function stagedEnvelopes(m:Policy & {policyEpoch?:number;
      generation?:number;
      snapshotId?:string;
      graphId?:string;
      plainBytes?:number}){
    const id=lineage(store,m);
      if(id===undefined||store.get<ActiveLineage>(activeSlotKey(m))?.id===id)return null;
    if(!rebaseline)throw deny();
    const stage=store.get<Stage>(stageKey(id))!,approval=await at("staged_approval_not_current",async()=>
      verifyCurrentRebaselineApproval(stage.approval,rebaseline.workspace,await rebaseline.ownerPin,Math.floor(now()/1000),
        rebaseline.current)),p=approval.proposal;
    const localQuery:EnvelopeQuery={purpose:"snapshot",...policyOf(m)},workspaceQuery:EnvelopeQuery={purpose:
        "workspace-recovery",...policyOf(m),receiver:WORKSPACE_RECOVERY_RECIPIENT},deltaQuery:EnvelopeQuery={purpose:
        "delta",...policyOf(m),dataset:"sqlite-db",keyId:p.target.deltaKeyId,keyEpoch:p.target.deltaKeyEpoch};
    const resolve=(code:string,q:EnvelopeQuery)=>at(code,async()=>parseEnvelopeScope(await rebaseline.resolveCommitted(approval,q)));
    const local=await resolve("staged_local_envelope_unresolved",localQuery),workspace=
      await resolve("staged_workspace_envelope_unresolved",workspaceQuery),delta=
      await resolve("staged_delta_envelope_unresolved",deltaQuery);
    const match=(scope:EnvelopeScope,query:EnvelopeQuery)=>Object.entries(query).every(([k,v])=>scope[k as keyof EnvelopeScope]===v);
    if(!match(local,localQuery)||local.recoveryFingerprint!==p.target.sourceRecoveryFingerprint||
      local.envelopeSHA256!==p.target.envelopeSHA256||!match(workspace,workspaceQuery)||
      workspace.recoveryFingerprint!==p.workspaceRecoveryFingerprint||
      workspace.envelopeSHA256!==p.target.workspaceEnvelopeSHA256||!match(delta,deltaQuery)||
      delta.recoveryFingerprint!==p.target.sourceRecoveryFingerprint||
      delta.envelopeSHA256!==p.target.deltaEnvelopeSHA256)throw denyAt("staged_envelope_scope_mismatch");
    for(const [code,scope] of [["staged_local_replica_unverified",local],["staged_workspace_replica_unverified",workspace],
      ["staged_delta_replica_unverified",delta]] as const)
      if(await at(code,()=>rebaseline.verifyReplica(approval,scope))!==true)throw denyAt(code);
    if(lineage(store,m)!==id)throw denyAt("staged_lineage_changed");
    await at("staged_source_not_live",()=>checkLive(m));
    if(lineage(store,m)!==id)throw denyAt("staged_lineage_changed");
    return {id,local,workspace,delta};
  }
  async function stagedEnvelopeFence(r:Row){
    if(!r.lineage||store.get<ActiveLineage>(activeSlotKey(r.manifest))?.id===r.lineage)return;
    if(!rebaseline||lineage(store,r.manifest)!==r.lineage)throw deny();
    const approval=store.get<Stage>(stageKey(r.lineage))?.approval;
    if(!approval||await rebaseline.checkEnvelopeFence(approval)!==true||lineage(store,r.manifest)!==r.lineage)throw deny();
  }
  // Private same-DO settlement state machine. No caller-chosen source head,
  // manifest or policy is accepted without the independent stage proof.
  async function activationEvidence(approval:SignedRebaselineApproval,freezeSHA256:string,provisioning:string){
    if(!rebaseline?.activation||!hash.test(freezeSHA256)||typeof provisioning!=="string"||provisioning.length>65536)throw deny();
    const a=rebaseline.activation,p=approval.proposal,id=approval.witness.proposalSHA256,target=targetPolicy(p);
    if(JSON.stringify(await verifyCurrentRebaselineApproval(approval,rebaseline.workspace,
      await rebaseline.ownerPin,Math.floor(now()/1000),rebaseline.current))!==JSON.stringify(approval)||
      await a.verifyFreeze(approval,freezeSHA256)!==true||await a.validatorLive(approval)!==true)throw deny();
    const stage=store.get<Stage>(stageKey(id)),head=store.get<VerifiedHead>(verifiedHeadKey(target,id));
    if(!stage||JSON.stringify(stage.approval)!==JSON.stringify(approval)||!head||head.graphId!==p.graphId||
      !hash.test(head.digest))throw deny();
    const r=row(head.digest),manifest=r.manifest;
    if(r.lineage!==id||manifest.generation!==1||manifest.snapshotId!==p.target.snapshotId)throw deny();
    const receipt=exactStagedReceipt(store,r,head.digest),receiptSHA256=await sha(JSON.stringify(receipt));
    if(!await stagedEnvelopes(manifest))throw deny();
    if(await rebaseline.verifyHistoricalReceipt?.(receipt)!==true)throw deny();
    const detached=await a.readDetached(approval,head.digest,receiptSHA256);
    if(!detached||!hash.test(detached.proofSHA256)||detached.manifestSHA256!==head.digest||
      detached.receiptSHA256!==receiptSHA256||detached.validatorNode!==p.validator.nodeId||
      detached.validatorProofFingerprint!==p.validator.proofFingerprint||
      detached.validatorRecoveryFingerprint!==p.validator.recoveryFingerprint)throw deny();
    const newProvision=await a.verifyProvision(approval,manifest,receipt,detached,provisioning);
    if(!newProvision||await sha(provisioning)!==newProvision.localProvisionSHA256)throw deny();
    const remote=parsePhysicalPolicy(newProvision.policy),c=remote.chain;
    if(c.workspace!==p.workspace||c.sender!==p.sourceNode||c.receiver!==p.sourceNode||c.dataset!=="sqlite-db"||
      c.graphId!==p.graphId||c.keyId!==p.target.deltaKeyId||c.keyEpoch!==p.target.deltaKeyEpoch||
      c.policyEpoch!==p.target.policyEpoch||c.rootReceiptSHA256!==receiptSHA256||
      remote.baselineManifestSHA256!==head.digest||remote.baselineKeyId!==p.target.keyId||
      remote.baselineKeyEpoch!==p.target.keyEpoch||remote.baselinePolicyEpoch!==p.target.policyEpoch||
      remote.recoveryFingerprint!==p.target.sourceRecoveryFingerprint||
      remote.baselineEnvelopeSHA256!==p.target.envelopeSHA256||
      remote.deltaEnvelopeSHA256!==p.target.deltaEnvelopeSHA256||remote.maxCipherBytes!==p.target.maxCipherBytes||
      newProvision.maxChangedBytes!==p.target.maxChangedBytes||
      newProvision.requestIntervalMillis!==p.target.requestIntervalMillis||remote.issuedAt>Math.floor(now()/1000)||
      remote.expiresAt<=Math.floor(now()/1000)||!await crypto.subtle.verify({name:"ECDSA",hash:"SHA-256"},
      await rebaseline.ownerPin,physicalSignature(newProvision.signature),enc.encode(physicalPolicyDomain+JSON.stringify(remote))))throw deny();
    if(await a.verifyFreeze(approval,freezeSHA256)!==true||await a.validatorLive(approval)!==true||
      await live(p.workspace,p.sourceNode)!==true||await live(p.workspace,p.validator.nodeId)!==true||
      JSON.stringify(localFence(store,p))!==JSON.stringify(stage.fence)||JSON.stringify(exactStagedReceipt(store,
      row(head.digest),head.digest))!==JSON.stringify(receipt))throw deny();
    return {stage,manifestDigest:head.digest,receiptSHA256,receipt,newProvision,detachedProofSHA256:detached.proofSHA256};
  }
  // Metadata only: whether any activation decision row exists for an
  // operation (prepared/signing/signed/committed/aborted). Never a grant.
  function decisionPhase(id:string):string|null{
    if(typeof id!=="string"||!hash.test(id))return null;
    const phase=store.get<PreparedDecision>(decisionKey(id))?.phase;
    return typeof phase==="string"?phase:null;
  }
  function preparedMatches(body:RebaselineActivationBody){const r=
      store.get<PreparedDecision>(decisionKey(body.proposalSHA256));
      return !!r&&(r.phase==="prepared"||r.phase==="signing"||r.phase==="signed")&&JSON.stringify(r.body)===JSON.stringify(body);}
  function durableActivation(receipt:SignedRebaselineActivation){
    const r=store.get<PreparedDecision>(decisionKey(receipt.body.proposalSHA256));
    return !!r&&r.phase===(receipt.body.decision==="commit"?"committed":"aborted")&&
      JSON.stringify(r.receipt)===JSON.stringify(receipt)&&Number.isSafeInteger(r.settledAt)&&
      r.settledAt!>=receipt.body.decidedAt&&(receipt.body.decision==="abort"||r.settledAt!<r.approval.proposal.expiresAt);
  }
  async function retainedDecision(rawApproval:unknown){
    if(!rebaseline?.activation||!rawApproval||typeof rawApproval!=="object")throw deny();
    const approval=rawApproval as SignedRebaselineApproval,id=approval.witness?.proposalSHA256;
    if(!hash.test(id??""))throw deny();
    const r=store.get<PreparedDecision>(decisionKey(id));
      if(!r||JSON.stringify(r.approval)!==JSON.stringify(approval)||!r.receipt||!durableActivation(r.receipt))return null;
    return verifyRebaselineActivation(r.receipt,approval,await rebaseline.activation.receiptPin,
      Math.floor(now()/1000),async x=>durableActivation(x));
  }
  async function signPrepared(approval:SignedRebaselineApproval){
    if(!rebaseline?.activation)throw deny();
    const a=rebaseline.activation,k=decisionKey(approval.witness.proposalSHA256);
    const before=store.atomic(tx=>{const r=tx.get<PreparedDecision>(k);
        if(!r||JSON.stringify(r.approval)!==JSON.stringify(approval)||!["prepared","signing",
        "signed"].includes(r.phase))throw deny();
        if(r.phase==="prepared")tx.put(k,{...r,phase:"signing"});
        return r;
        });
    // Never re-sign after a lost response. The independent signer retains
    // the first exact result, and resume fetches that result or fails closed.
    const raw=before.receipt??(before.phase==="prepared"?await a.signReserved(before.body,approval):
      await a.recoverSignature(before.body,approval));
    const receipt=await verifyReservedRebaselineActivation(raw,approval,await a.receiptPin,Math.floor(now()/1000),
      async b=>preparedMatches(b));
    return store.atomic(tx=>{const r=tx.get<PreparedDecision>(k);
        if(!r||JSON.stringify(r.body)!==JSON.stringify(receipt.body)||!["signing","signed"].includes(r.phase)||r.receipt&&
        JSON.stringify(r.receipt)!==JSON.stringify(receipt))throw deny();
        if(!r.receipt)tx.put(k,{...r,phase:"signed",receipt});
        return receipt;
        });
  }
  async function activateRebaseline(rawApproval:unknown,freezeSHA256:string,provisioning:string){
    if(!rebaseline?.activation)throw deny();
    const existing=await retainedDecision(rawApproval);
      if(existing){if(existing.body.decision!=="commit"||existing.body.freezeSHA256!==freezeSHA256)throw deny();
        return existing;}
    const approval=await verifyCurrentRebaselineApproval(rawApproval,rebaseline.workspace,
      await rebaseline.ownerPin,Math.floor(now()/1000),rebaseline.current),p=approval.proposal,id=
      approval.witness.proposalSHA256,k=decisionKey(id),target=targetPolicy(p);
    const evidence=await activationEvidence(approval,freezeSHA256,provisioning);
    const body:RebaselineActivationBody={version:1,audience:rebaselineActivationAudience,operationId:p.operationId,
        proposalSHA256:id,workspace:p.workspace,sourceNode:p.sourceNode,graphId:p.graphId,decision:"commit",freezeSHA256,
        prior:p.prior,target:{baselineManifestSHA256:evidence.manifestDigest,baselineReceiptSHA256:evidence.receiptSHA256,
          physicalPolicySHA256:evidence.newProvision.localProvisionSHA256,physicalChain:evidence.newProvision.policy.chain,
          detachedProofSHA256:evidence.detachedProofSHA256},decidedAt:Math.floor(now()/1000)};
    store.atomic(tx=>{
      if(JSON.stringify(localFence(tx,p))!==JSON.stringify(evidence.stage.fence)||
        tx.get<VerifiedHead>(verifiedHeadKey(target,id))?.digest!==evidence.manifestDigest||p.expiresAt<=Math.floor(now()/1000))throw deny();
      const prior=tx.get<PreparedDecision>(k);
        if(prior){if(prior.body.decision!=="commit"||JSON.stringify(prior.body)!==JSON.stringify({...body,decidedAt:
            prior.body.decidedAt})||JSON.stringify(prior.approval)!==JSON.stringify(approval)||
          JSON.stringify(prior.newProvision)!==JSON.stringify(evidence.newProvision)||prior.provisioning!==provisioning)throw deny();}
      else tx.put(k,{approval,body,phase:"prepared",newProvision:evidence.newProvision,provisioning} satisfies PreparedDecision);
      const priorFreeze=tx.get<string>(chunkFreezeKey(target));
        if(priorFreeze!==undefined&&priorFreeze!==id)throw deny();
      if(priorFreeze===undefined)tx.put(chunkFreezeKey(target),id);
      freezePhysicalRebaseline(tx,p.prior.physicalChain,p.operationId,evidence.stage.fence.physical);
    });
    const receipt=await signPrepared(approval),latest=await activationEvidence(approval,freezeSHA256,provisioning);
    const b=receipt.body,t=b.target!;
    if(t.baselineManifestSHA256!==latest.manifestDigest||t.baselineReceiptSHA256!==latest.receiptSHA256||
      t.detachedProofSHA256!==latest.detachedProofSHA256||
      t.physicalPolicySHA256!==latest.newProvision.localProvisionSHA256||
      JSON.stringify(t.physicalChain)!==JSON.stringify(latest.newProvision.policy.chain))throw deny();
    return store.atomic(tx=>{
      const r=tx.get<PreparedDecision>(k),clock=Math.floor(now()/1000),active=tx.get<ActiveLineage>(activeSlotKey(target));
      if(!r||r.phase!=="signed"||JSON.stringify(r.receipt)!==JSON.stringify(receipt)||
        tx.get<string>(chunkFreezeKey(target))!==id||clock>=p.expiresAt||clock<b.decidedAt||JSON.stringify(localFence(tx,
        p))!==JSON.stringify(latest.stage.fence)||tx.get<VerifiedHead>(verifiedHeadKey(target,
        id))?.digest!==t.baselineManifestSHA256||
        archiveKey(t.baselineManifestSHA256)===archiveKey(p.prior.baselineManifestSHA256)||
        tx.get(archiveKey(p.prior.baselineManifestSHA256))!==undefined)throw deny();
      const old=tx.get<Row>(manifestKey(p.prior.baselineManifestSHA256))!,newRow=tx.get<Row>(manifestKey(t.baselineManifestSHA256));
      if(!newRow||newRow.lineage!==id||JSON.stringify(exactStagedReceipt(tx,newRow,
        t.baselineManifestSHA256))!==JSON.stringify(latest.receipt))throw deny();
      tx.put(archiveKey(p.prior.baselineManifestSHA256),{id,manifestDigest:p.prior.baselineManifestSHA256,row:old,
          rule:latest.stage.fence.rule,receipt:latest.stage.fence.receipt,activation:receipt} satisfies ArchivedBaseline);
      applyPhysicalRebaselineCAS(tx,p.prior.physicalChain,latest.stage.fence.physical,t.physicalChain,{policy:
          latest.newProvision.policy,signature:latest.newProvision.signature},p.operationId);
      tx.put(activeSlotKey(target),{id,manifestDigest:t.baselineManifestSHA256,receiptSHA256:
          t.baselineReceiptSHA256,operationId:p.operationId,finalized:false} satisfies ActiveLineage);
      tx.put(k,{...r,phase:"committed",settledAt:clock});
        tx.remove(chunkFreezeKey(target));
        return receipt;
    });
  }
  async function abortRebaseline(rawApproval:unknown,freezeSHA256:string){
    if(!rebaseline?.activation||!hash.test(freezeSHA256))throw deny();
    const existing=await retainedDecision(rawApproval);
      if(existing){if(existing.body.decision!=="abort"||existing.body.freezeSHA256!==freezeSHA256)throw deny();
        return existing;}
    const approval=rawApproval as SignedRebaselineApproval,id=approval.witness?.proposalSHA256,p=approval.proposal,
      k=decisionKey(id),stage=store.get<Stage>(stageKey(id));
    if(!stage||JSON.stringify(stage.approval)!==JSON.stringify(approval)||
      await rebaseline.activation.freezeRecorded(approval,freezeSHA256)!==true)throw deny();
    const body:RebaselineActivationBody={version:1,audience:rebaselineActivationAudience,operationId:p.operationId,
        proposalSHA256:id,workspace:p.workspace,sourceNode:p.sourceNode,graphId:p.graphId,decision:"abort",freezeSHA256,
        prior:p.prior,target:null,decidedAt:Math.floor(now()/1000)};
    store.atomic(tx=>{const r=tx.get<PreparedDecision>(k);
        if(r?.phase==="committed"||r?.phase==="aborted"||r?.body.freezeSHA256!==undefined&&
        r.body.freezeSHA256!==freezeSHA256)throw deny();
        if(r?.body.decision==="abort")return;
        if(tx.get<ActiveLineage>(activeSlotKey(targetPolicy(p)))?.id===id)throw deny();
        tx.put(k,{approval,body,phase:"prepared"} satisfies PreparedDecision);
        });
    const receipt=await signPrepared(approval);
    if(receipt.body.decision!=="abort"||await rebaseline.activation.freezeRecorded(approval,freezeSHA256)!==true)throw deny();
    return store.atomic(tx=>{const r=tx.get<PreparedDecision>(k);
        if(!r||r.phase!=="signed"||JSON.stringify(r.receipt)!==JSON.stringify(receipt)||
        tx.get<ActiveLineage>(activeSlotKey(targetPolicy(p)))?.id===id)throw deny();
        tx.put(k,{...r,phase:"aborted",settledAt:Math.floor(now()/1000)});
        if(tx.get<string>(chunkFreezeKey(targetPolicy(p)))===id)tx.remove(chunkFreezeKey(targetPolicy(p)));
        if(tx.get<string>(stageSlotKey(targetPolicy(p)))===id)tx.remove(stageSlotKey(targetPolicy(p)));
        releasePhysicalRebaselineFreeze(tx,p.prior.physicalChain,p.operationId);
        return receipt;
        });
  }
  // Private current Join source after finalized rebaseline. A historical
  // approval/signature alone cannot create a fresh old-root invitation.
  async function activeRebaselineJoinEvidence(a:SignedRebaselineApproval,i:ActiveRebaselineJoinScope){
    if(!rebaseline?.activation||!i||i.workspace!==a.proposal.workspace||i.sourceNode!==a.proposal.sourceNode||
      i.graphId!==a.proposal.graphId||i.generation!==1||i.keyEpoch!==a.proposal.target.keyEpoch||
      i.policyEpoch!==a.proposal.target.policyEpoch||i.dataset!==a.proposal.dataset)throw deny();
    const decision=await retainedDecision(a),p=a.proposal;
      if(!decision||decision.body.decision!=="commit"||!decision.body.target)throw deny();
    const target=targetPolicy(p),active=store.get<ActiveLineage>(activeSlotKey(target));
    if(!active?.finalized||active.id!==a.witness.proposalSHA256||active.manifestDigest!==i.manifestDigest||
      active.manifestDigest!==decision.body.target.baselineManifestSHA256||
      active.receiptSHA256!==decision.body.target.baselineReceiptSHA256||!durableActivation(decision))throw deny();
    const e=await joinSourceEvidence(p.workspace,p.sourceNode,p.dataset,p.graphId);
    if(e.manifestDigest!==i.manifestDigest||e.receiptDigest!==i.receiptDigest||e.generation!==i.generation||
      e.keyEpoch!==i.keyEpoch||e.policyEpoch!==i.policyEpoch||e.recoveryFingerprint!==i.sourceRecoveryFingerprint||
      e.workspaceRecoveryFingerprint!==i.workspaceRecoveryFingerprint||
      e.workspaceRecoveryEnvelopeSHA256!==i.workspaceRecoveryEnvelopeSHA256||
      e.workspaceRecoveryKeyId!==i.workspaceRecoveryKeyId||e.workspaceRecoveryKeyId!==p.target.keyId||
      e.workspaceRecoveryFingerprint!==p.workspaceRecoveryFingerprint||
      e.workspaceRecoveryEnvelopeSHA256!==p.target.workspaceEnvelopeSHA256)throw deny();
    const r=row(e.manifestDigest);
    if(r.lineage!==active.id||r.manifest.keyId!==p.target.keyId||r.manifest.snapshotId!==p.target.snapshotId||
      await sha(JSON.stringify(r.historicalReceipt))!==active.receiptSHA256||
      await rebaseline.verifyHistoricalReceipt?.(r.historicalReceipt!)!==true||await live(p.workspace,
      p.sourceNode)!==true||JSON.stringify(store.get<ActiveLineage>(activeSlotKey(target)))!==JSON.stringify(active)||
      JSON.stringify(await joinSourceEvidence(p.workspace,p.sourceNode,p.dataset,p.graphId))!==JSON.stringify(e))throw deny();
    return {evidence:e,activation:decision};
  }
  async function rebaselineOwnerEvidence(a:SignedRebaselineApproval){
    if(!rebaseline?.activation)throw deny();
    const p=a.proposal,id=a.witness.proposalSHA256,target=targetPolicy(p),decision=await retainedDecision(a);
    if(decision?.body.decision==="abort")return {status:"blocked" as const,activation:decision};
    if(decision?.body.decision==="commit"&&decision.body.target){
      const row=store.get<ActiveLineage>(activeSlotKey(target));
      if(!row||row.id!==id||row.manifestDigest!==decision.body.target.baselineManifestSHA256||
        row.receiptSHA256!==decision.body.target.baselineReceiptSHA256)throw deny();
      let active=false;
      if(row.finalized){try{active=(await finalizedSourceActivation(a)).finalized;}catch{/* A revoked/mixed settlement cannot be green. */}}
      return {status:active?"active" as const:row.finalized?"blocked" as const:"activating" as const,committed:{
            manifestSHA256:row.manifestDigest,receiptSHA256:row.receiptSHA256},activation:decision};
    }
    const signed=await verifyCurrentRebaselineApproval(a,rebaseline.workspace,await rebaseline.ownerPin,
      Math.floor(now()/1000),rebaseline.current);
    if(JSON.stringify(a)!==JSON.stringify(signed))throw deny();
    const stage=store.get<Stage>(stageKey(id));
    if(!stage)return {status:"approved" as const};
    if(JSON.stringify(stage.approval)!==JSON.stringify(a)||lineage(store,target)!==id)throw deny();
    const pending=store.get<{digest:string,epoch:number}>(pendingKey(target,id)),head=
      store.get<VerifiedHead>(verifiedHeadKey(target,id)),digest=head?.digest??pending?.digest;
    if(!digest)return {status:"approved" as const};
    const r=row(digest),verifiedChunks=r.progress.filter(x=>x===3).length,verifiedBytes=r.progress.reduce((sum,n,
      i)=>sum+(n===3?Math.min(CHUNK_BYTES,r.manifest.cipherBytes-i*CHUNK_BYTES):0),0);
    const progress={verifiedChunks,totalChunks:r.progress.length,verifiedBytes,totalBytes:r.manifest.cipherBytes,
        checkedAt:Math.floor((r.updatedAt??now())/1000)};
    if(!head)return {status:"staging" as const,progress};
    const receipt=exactStagedReceipt(store,r,digest);
    return {status:"staged" as const,progress,committed:{manifestSHA256:digest,receiptSHA256:await sha(JSON.stringify(receipt))}};
  }
  async function finalizedSourceActivation(rawApproval:unknown){
    if(!rebaseline?.activation)throw deny();
    const approval=rawApproval as SignedRebaselineApproval,p=approval.proposal,id=approval.witness.proposalSHA256,
      receipt=await retainedDecision(approval);
    if(!receipt||receipt.body.decision!=="commit"||!receipt.body.target)throw deny();
    const check=()=>{
      const decision=store.get<PreparedDecision>(decisionKey(id)),active=store.get<ActiveLineage>(activeSlotKey(targetPolicy(p)));
      if(!decision||decision.phase!=="committed"||!decision.provisioning||!active?.finalized||active.id!==id||
        active.manifestDigest!==receipt.body.target!.baselineManifestSHA256||
        active.receiptSHA256!==receipt.body.target!.baselineReceiptSHA256||!durableActivation(receipt))throw deny();
      return decision.provisioning;
    };
    const provisioning=check();
    if(await sha(provisioning)!==receipt.body.target.physicalPolicySHA256||
      await rebaseline.activation.envelopesSettled(approval,receipt)!==true||
      await rebaseline.activation.validatorLive(approval)!==true||await live(p.workspace,p.sourceNode)!==true||
      check()!==provisioning)throw deny();
    return {approval,activation:receipt,provisioning,finalized:true as const};
  }
  async function finalizeRebaseline(rawApproval:unknown){
    if(!rebaseline?.activation)throw deny();
    const receipt=await retainedDecision(rawApproval);
      if(!receipt||receipt.body.decision!=="commit"||!receipt.body.target)throw deny();
    const approval=rawApproval as SignedRebaselineApproval,p=approval.proposal,target=targetPolicy(p);
    if(await rebaseline.activation.envelopesSettled(approval,receipt)!==true||
      await rebaseline.activation.validatorLive(approval)!==true||await live(p.workspace,p.sourceNode)!==true||
      await live(p.workspace,p.validator.nodeId)!==true||await rebaseline.activation.envelopesSettled(approval,receipt)!==true)throw deny();
    return store.atomic(tx=>{const active=tx.get<ActiveLineage>(activeSlotKey(target));
        if(!active||active.id!==receipt.body.proposalSHA256||
        active.manifestDigest!==receipt.body.target!.baselineManifestSHA256||
        active.receiptSHA256!==receipt.body.target!.baselineReceiptSHA256||!durableActivation(receipt))throw deny();
        if(!active.finalized){finalizePhysicalRebaselineCAS(tx,receipt.body.target!.physicalChain,p.operationId);
          tx.put(activeSlotKey(target),{...active,finalized:true});
          if(tx.get<string>(stageSlotKey(target))===active.id)tx.remove(stageSlotKey(target));
          }return receipt;
        });
  }
  function setRule(p:Policy,enabled:boolean,expectedEpoch:number) {
    if(!validPolicy(p)||typeof enabled!=="boolean")throw deny();
    // Separate trusted management capability. A policy change permanently
    // fences any previously reserved manifest, including after reenabling.
    const canonical={workspace:p.workspace,sender:p.sender,receiver:p.receiver,dataset:p.dataset,keyId:p.keyId,keyEpoch:p.keyEpoch};
    return store.atomic(tx=>{
      if(enabled&&tx.get<string>(chunkFreezeKey(canonical))!==undefined)throw deny();
      const active=tx.get<ActiveLineage>(activeSlotKey(canonical));
      if(active){if(enabled||activeLineage(tx,canonical)!==active.id)throw deny();}
      else if(enabled&&tx.get<string>(stageTargetKey(canonical))!==undefined)throw deny();
      const prior=tx.get<Rule>(ruleKey(canonical,active?.id));
      if(prior&&canonical.keyEpoch<prior.policy.keyEpoch)throw deny();
      if(!Number.isSafeInteger(expectedEpoch)||expectedEpoch<0||expectedEpoch>=Number.MAX_SAFE_INTEGER||(prior?.epoch??0)!==expectedEpoch)throw deny();
      const epoch=(prior?.epoch??0)+1;
      tx.put(ruleKey(canonical,active?.id),{policy:canonical,enabled,epoch});
      return epoch;
    });
  }
  function initialApproved(p:Policy){
    if(!validPolicy(p))return false;
    const prior=store.get<Rule>(ruleKey(p));
    return prior?.enabled===true&&prior.epoch===1&&JSON.stringify(prior.policy)===JSON.stringify(policyOf(p));
  }
  function sameEnvelope(a:EnvelopeScope|undefined,b:EnvelopeScope|undefined) {
    return !!a&&!!b&&JSON.stringify(a)===JSON.stringify(b);
  }
  async function envelopeFor(m:Policy,pinned?:EnvelopeScope) {
    const query:EnvelopeQuery={purpose:"snapshot",...policyOf(m)};
    // Fail closed: no old v3 or implicit same-device backup without an
    // independently owner-pinned, committed encrypted recovery envelope.
    if(typeof resolveEnvelope!=="function")throw deny();
    const resolved=await resolveEnvelope(query);
    if(!resolved)throw deny();
    const exact=parseEnvelopeScope(resolved);
    if(!Object.entries(query).every(([k,v])=>exact[k as keyof EnvelopeScope]===v)||
      (pinned!==undefined&&!sameEnvelope(exact,pinned)))throw deny();
    return exact;
  }
  async function resolveWorkspaceEnvelope(m:Policy) {
    const query:EnvelopeQuery={purpose:"workspace-recovery",...policyOf(m),receiver:WORKSPACE_RECOVERY_RECIPIENT};
    if(!workspaceRecoveryEnabled||!verifyWorkspaceReplica)throw deny();
    const resolved=await resolveEnvelope(query);
    if(!resolved)throw deny();
    const exact=parseEnvelopeScope(resolved);
    if(!Object.entries(query).every(([k,v])=>exact[k as keyof EnvelopeScope]===v))throw deny();
    return exact;
  }
  async function workspaceEnvelopeFor(m:Policy) {
    const exact=await resolveWorkspaceEnvelope(m);
    if(!verifyWorkspaceReplica||await verifyWorkspaceReplica(exact)!==true)throw deny();
    return exact;
  }
  async function pinnedEnvelope(r:Row) {
    if(!r.envelope)throw deny();
    const id=lineage(store,r.manifest);
      if(id!==r.lineage)throw deny();
    if(id&&store.get<ActiveLineage>(activeSlotKey(r.manifest))?.id!==id){const p=
        store.get<Stage>(stageKey(id))!.approval.proposal;
        if(r.envelope.purpose!=="snapshot"||JSON.stringify(policyOf(r.envelope))!==JSON.stringify(policyOf(r.manifest))||
        r.envelope.recoveryFingerprint!==p.target.sourceRecoveryFingerprint||
        r.envelope.envelopeSHA256!==p.target.envelopeSHA256)throw deny();
        return r.envelope;}
    return envelopeFor(r.manifest,r.envelope);
  }
  async function checkLive(m:Policy) {
    if(await live(m.workspace,m.sender)!==true||
      (m.receiver!==m.sender&&await live(m.workspace,m.receiver)!==true))throw deny();
  }
  async function proof(m:Manifest,intent:{action:string,manifestSHA256:string,index?:number,chunkSHA256?:string,count?:number},credential:unknown,actor=m.sender) {
    const canonical={action:intent.action,workspace:m.workspace,actor_node:actor,manifestSHA256:intent.manifestSHA256,
      ...(intent.index===undefined?{}:{index:intent.index,chunkSHA256:intent.chunkSHA256}),...(intent.count===undefined?{}:{count:intent.count})};
    if(await authenticate(m.workspace,actor,JSON.stringify(canonical),credential)!==true)throw deny();
    await checkLive(m);
  }
  function requireManifestGraph(m:Manifest){
    if(graphId!==null){if(m.graphId!==graphId||!Number.isSafeInteger(m.policyEpoch)||Number(m.policyEpoch)<1)throw deny();}
    else if(m.graphId!==undefined||m.policyEpoch!==undefined)throw deny();
    return m;
  }
  function row(digest:string) {
    if(typeof digest!=="string"||!hash.test(digest))throw deny();
    const r=store.get<Row>(manifestKey(digest));
      if(!r)throw deny();
      requireManifestGraph(r.manifest);
      if((r.manifest.policyEpoch!==undefined&&r.epoch!==r.manifest.policyEpoch)||lineage(store,r.manifest)!==r.lineage)throw deny();
      return r;
  }
  async function begin(raw:string,digest:string,credential:unknown) {
    const m=requireManifestGraph(parseManifest(raw));
    if(await sha(raw)!==digest)throw deny();
    await proof(m,{action:"begin",manifestSHA256:digest},credential);
    const staged=await stagedEnvelopes(m),envelope=staged?.local??await envelopeFor(m);
    if(staged){const a=store.get<Stage>(stageKey(staged.id))?.approval;
        if(!a||await rebaseline?.verifySourceCustody?.(a)!==true)throw deny();}
    if(!staged){if(verifyEnvelopeReplica&&await verifyEnvelopeReplica(envelope)!==true)throw deny();
        if(workspaceRecoveryRequired)await workspaceEnvelopeFor(m);}
    return store.atomic(tx=>{
      const r=requireRule(tx,m);
        if(r.lineage!==(staged?.id??store.get<ActiveLineage>(activeSlotKey(m))?.id))throw deny();
      const prior=tx.get<Row>(manifestKey(digest));
      if(prior){if(prior.epoch!==r.epoch||prior.lineage!==r.lineage||!sameEnvelope(prior.envelope,
          envelope))throw deny();
          return {manifestSHA256:digest,ensureProtocol:2,progress:prior.progress.join("")};}
      if(tx.get<string>(chunkFreezeKey(m))!==undefined)throw deny();
      const generation=tx.get<number>(headKey(m,r.lineage))??0;
      if(m.generation!==generation+1)throw deny();
      const pending=tx.get<{digest:string,epoch:number}>(pendingKey(m,r.lineage));
      if(pending?.epoch===r.epoch&&pending.digest!==digest)throw deny();
      tx.put(pendingKey(m,r.lineage),{digest,epoch:r.epoch});
      tx.put(manifestKey(digest),{manifest:m,epoch:r.epoch,envelope,...(r.lineage?{lineage:r.lineage}:{}),progress:
          m.chunkSHA256s.map(()=>0),startedAt:now(),updatedAt:now()});
      return {manifestSHA256:digest,ensureProtocol:2,progress:m.chunkSHA256s.map(()=>0).join("")};
    });
  }
  const ranks={stage:1,promote:2,verify:3};
  function entry(m:Manifest,digest:string,index:number) {
    const {chunkSHA256s,graphId: _graphId,policyEpoch: _policyEpoch,...scope}=m;
    if(!Number.isInteger(index)||index<0||index>=chunkSHA256s.length)throw deny();
    return {...scope,manifestSHA256:digest,index,chunkSHA256:chunkSHA256s[index]};
  }
  function requireCommitted(tx:Store,r:Row,digest:string,unexpired:boolean) {
    if(requireRule(tx,r.manifest,r.epoch).lineage!==r.lineage)throw deny();
    if(!r.receipt||r.receipt.claims[1]!==digest||r.progress.some(x=>x!==3)||
        (tx.get<number>(headKey(r.manifest,r.lineage))??0)!==r.manifest.generation||
        Number(r.receipt.claims[14])>Math.floor(now()/1000)||
        (unexpired&&Number(r.receipt.claims[15])<=Math.floor(now()/1000)))throw deny();
    return r.receipt;
  }
  function exactStagedReceipt(tx:Store,r:Row,digest:string){
    const current=requireCommitted(tx,r,digest,false),historical=r.historicalReceipt;
    // Once generation one commits, the approved validator must see the
    // original exact signed receipt, not a renewed substitute. Its short
    // ordinary receipt expiry is not the independently signed validation
    // permit's lifetime. Current owner/permit/stage checks remain mandatory.
    if(!historical||JSON.stringify(historical)!==JSON.stringify(current)||historical.claims[1]!==digest)throw deny();
    return historical;
  }
  function reserveLease(tx:Store,lease:string,digest:string,index:number,phase:LeasePhase,join?:JoinRestoreAccess,
    validation?:RebaselineValidationAccess){
    const leases=tx.list<{expires:number}>("chunk:lease:",1024);
    let active=0;
    for(const [key,record] of leases){
      if(record.expires<=now())tx.remove(key);else active++;
    }
    if(active>=128||leases.length>=1024)throw deny();
    if((join||validation)&&phase!=="read"||join&&validation)throw deny();
    tx.put("chunk:lease:"+lease,{digest,index,phase,expires:now()+30000,...(join?{join}:{}),...(validation?{validation}:{})});
  }
  function checkLease(lease:string,phase:LeasePhase) {
    const l=store.get<Lease>("chunk:lease:"+lease);
    if(!l||l.expires<=now()||l.phase!==phase)throw deny();
    const archived=l.join?archivedJoinRow(store,l.join.intent,l.digest):null,r=archived?.row??row(l.digest);
    if(!r.envelope)throw deny();
    if(phase==="read"){if(l.validation)exactStagedReceipt(store,r,l.digest);
        else if(!archived)requireCommitted(store,r,l.digest,!l.join);}
    else {
      requireRule(store,r.manifest,r.epoch);
      if(r.receipt||r.progress[l.index]<ranks[phase]-1||
        (store.get<number>(headKey(r.manifest,r.lineage))??0)!==r.manifest.generation-1)throw deny();
    }
    return {l,r,archived:!!archived};
  }
  async function authorizeLease(lease:string,submitted:any,phase:LeasePhase) {
    const {l,r,archived}=checkLease(lease,phase);
    if(l.join)await checkedJoin(l.join,l.digest);
    if(l.validation)await checkedStagedValidation(l.validation,l.digest);
    await checkLive(r.manifest);
    if(!archived){await pinnedEnvelope(r);
        await stagedEnvelopeFence(r);}
    const current=checkLease(lease,phase);
    if(archived!==current.archived||!sameEnvelope(r.envelope,current.r.envelope)||
      JSON.stringify(l.join)!==JSON.stringify(current.l.join)||JSON.stringify(l.validation)!==JSON.stringify(current.l.validation))throw deny();
    const trusted=entry(current.r.manifest,current.l.digest,current.l.index);
    if(!Object.entries(trusted).every(([k,v])=>submitted?.[k]===v))throw deny();
    return trusted;
  }
  async function operation(phase:Phase,digest:string,index:number,chunkSHA256:string,credential:unknown,body?:Uint8Array) {
    if(!Object.hasOwn(ranks,phase))throw deny();
    const r=row(digest),e=entry(r.manifest,digest,index);
    if(e.chunkSHA256!==chunkSHA256)throw deny();
    await proof(r.manifest,{action:phase,manifestSHA256:digest,index,chunkSHA256},credential);
    return applyPhase(phase,digest,index,chunkSHA256,r,e,body);
  }
  // An ensure proof authorizes only the exact immutable chunk, not arbitrary
  // storage or policy operations. Retain each phase's independent lease and
  // current policy/envelope/liveness checks, including after provider I/O.
  async function ensure(digest:string,index:number,chunkSHA256:string,credential:unknown,body:Uint8Array) {
    const r=row(digest),e=entry(r.manifest,digest,index);
    if(e.chunkSHA256!==chunkSHA256||!(body instanceof Uint8Array)||
      body.byteLength!==Math.min(CHUNK_BYTES,r.manifest.cipherBytes-index*CHUNK_BYTES))throw deny();
    await proof(r.manifest,{action:"ensure",manifestSHA256:digest,index,chunkSHA256},credential);
    await verifyBodyHash(body,chunkSHA256);
    await ensurePhases(digest,index,chunkSHA256,r,e,body);
    return {manifestSHA256:digest,index,phase:"verify",completed:true};
  }
  async function verifyBodyHash(body:Uint8Array,expected:string){
    const digestBytes=await crypto.subtle.digest("SHA-256",Uint8Array.from(body));
    if(Array.from(new Uint8Array(digestBytes),b=>b.toString(16).padStart(2,"0")).join("")!==expected)throw deny();
  }
  // The range proof binds the exact ordered hash vector of 2–4 existing
  // manifest chunks. Verify every byte before any storage side effect.
  async function ensureRange(digest:string,index:number,rangeHash:string,count:number,credential:unknown,body:Uint8Array){
    const r=row(digest);
    if(!Number.isSafeInteger(index)||index<0||!Number.isSafeInteger(count)||count<2||count>4||index+count>r.manifest.chunkSHA256s.length||!(body instanceof Uint8Array))throw deny();
    const hashes=r.manifest.chunkSHA256s.slice(index,index+count);
    if(await sha(hashes.join(""))!==rangeHash)throw deny();
    const expected=Math.min(count*CHUNK_BYTES,r.manifest.cipherBytes-index*CHUNK_BYTES);
    if(body.byteLength!==expected)throw deny();
    await proof(r.manifest,{action:"ensure_range",manifestSHA256:digest,index,chunkSHA256:rangeHash,count},credential);
    for(let offset=0;offset<count;offset++)await verifyBodyHash(body.subarray(offset*CHUNK_BYTES,Math.min((offset+1)*CHUNK_BYTES,expected)),hashes[offset]);
    for(let offset=0;offset<count;offset++){
      const at=index+offset;
      await ensurePhases(digest,at,hashes[offset],r,entry(r.manifest,digest,at),body.subarray(offset*CHUNK_BYTES,Math.min((offset+1)*CHUNK_BYTES,expected)));
    }
    return {manifestSHA256:digest,index,count,phase:"verify",completed:true};
  }
  async function ensurePhases(digest:string,index:number,chunkSHA256:string,r:Row,e:ReturnType<typeof entry>,body:Uint8Array){
    for(const phase of ["stage","promote","verify"] as const){
      await checkLive(r.manifest);
      await applyPhase(phase,digest,index,chunkSHA256,r,e,phase==="stage"?body:undefined);
    }
  }
  async function applyPhase(phase:Phase,digest:string,index:number,chunkSHA256:string,r:Row,e:ReturnType<typeof entry>,body?:Uint8Array) {
    await pinnedEnvelope(r);
    const rank=ranks[phase],lease=crypto.randomUUID();
    const skip=store.atomic(tx=>{
      const current=tx.get<Row>(manifestKey(digest))!;
      if(requireRule(tx,current.manifest,current.epoch).lineage!==current.lineage||current.lineage!==r.lineage)throw deny();
      if(!sameEnvelope(current.envelope,r.envelope))throw deny();
      if(current.progress[index]>=rank)return true;
      if(current.progress[index]!==rank-1||current.receipt||(tx.get<number>(headKey(current.manifest,
        current.lineage))??0)!==current.manifest.generation-1)throw deny();
      reserveLease(tx,lease,digest,index,phase);
      return false;
    });
    if(skip)return {manifestSHA256:digest,index,phase,completed:true};
    try{
      const result:any=await transfer(phase,e,lease,body);
      if(result?.scope?.index!==index||result.scope.manifestSHA256!==digest||result.scope.chunkSHA256!==chunkSHA256||
         (phase==="verify"&&result.verified!==true))throw deny();
      await authorizeLease(lease,e,phase);
      return store.atomic(tx=>{
        const current=tx.get<Row>(manifestKey(digest))!;
          if(requireRule(tx,current.manifest,current.epoch).lineage!==current.lineage||current.lineage!==r.lineage)throw deny();
        if(!sameEnvelope(current.envelope,r.envelope))throw deny();
        if(current.receipt||(tx.get<number>(headKey(current.manifest,current.lineage))??0)!==current.manifest.generation-1)throw deny();
        current.progress[index]=Math.max(current.progress[index],rank);
        current.updatedAt=now();
        tx.put(manifestKey(digest),current);return {manifestSHA256:digest,index,phase,completed:true};
      });
    }finally{store.remove("chunk:lease:"+lease);}
  }
  async function status(digest:string,index:number,chunkSHA256:string,credential:unknown) {
    const r=row(digest),e=entry(r.manifest,digest,index);
    if(e.chunkSHA256!==chunkSHA256)throw deny();
    await proof(r.manifest,{action:"status",manifestSHA256:digest,index,chunkSHA256},credential);
    await pinnedEnvelope(r);
    await stagedEnvelopeFence(r);
    const current=row(digest);requireRule(store,current.manifest,current.epoch);
    if(!sameEnvelope(current.envelope,r.envelope))throw deny();
    return {phase:current.progress[index]};
  }
  async function commit(digest:string,credential:unknown) {
    const r=row(digest),m=r.manifest;
    await proof(m,{action:"commit",manifestSHA256:digest},credential);
    const envelope=await pinnedEnvelope(r),staged=await stagedEnvelopes(m);
    if(staged){const a=store.get<Stage>(stageKey(staged.id))?.approval;
        if(staged.id!==r.lineage||!sameEnvelope(staged.local,envelope)||!a||await rebaseline?.verifySourceCustody?.(a)!==true)throw deny();}
    else {if((r.lineage&&store.get<ActiveLineage>(activeSlotKey(m))?.id!==r.lineage)||verifyEnvelopeReplica&&
        await verifyEnvelopeReplica(envelope)!==true)throw deny();
        if(workspaceRecoveryRequired)await workspaceEnvelopeFor(m);}
    if(requireRule(store,m,r.epoch).lineage!==r.lineage)throw deny();
    if(r.receipt){
      if(staged){const original=exactStagedReceipt(store,r,digest);
          if(await rebaseline?.verifyHistoricalReceipt?.(original)!==true)throw deny();
          return original;}
      if(Number(r.receipt.claims[15])<=Math.floor(now()/1000))throw deny();
        return r.receipt;
    }
    if(r.progress.some(x=>x!==3)||(store.get<number>(headKey(m,r.lineage))??0)!==m.generation-1)throw deny();
    const issued=Math.floor(now()/1000),claims=["wick-chunk-receipt-v1",digest,m.workspace,m.dataset,m.sender,m.receiver,m.snapshotId,m.keyId,m.keyEpoch,m.generation,m.generation-1,m.plainBytes,m.cipherBytes,m.cipherSHA256,issued,issued+900];
    const signature=await sign(claims);
    if(typeof signature!=="string"||!/^[A-Za-z0-9+/]{80,112}={0,2}$/u.test(signature))throw deny();
    await checkLive(m);
    await pinnedEnvelope(r);
    if(staged){const latest=await stagedEnvelopes(m);
        if(!latest||latest.id!==staged.id||!sameEnvelope(latest.local,staged.local)||!sameEnvelope(latest.workspace,
        staged.workspace)||!sameEnvelope(latest.delta,staged.delta))throw deny();
        const a=store.get<Stage>(stageKey(staged.id))?.approval;
        if(!a||await rebaseline?.verifySourceCustody?.(a)!==true)throw deny();}
    else {if(verifyEnvelopeReplica&&await verifyEnvelopeReplica(envelope)!==true)throw deny();
        if(workspaceRecoveryRequired)await workspaceEnvelopeFor(m);}
    return store.atomic(tx=>{
      const current=tx.get<Row>(manifestKey(digest))!;
        if(requireRule(tx,m,r.epoch).lineage!==r.lineage||current.lineage!==r.lineage)throw deny();
      if(!sameEnvelope(current.envelope,r.envelope))throw deny();
      if(current.receipt){if(staged)return exactStagedReceipt(tx,current,digest);
          if(Number(current.receipt.claims[15])<=Math.floor(now()/1000))throw deny();
          return current.receipt;}
      if(current.progress.some(x=>x!==3)||(tx.get<number>(headKey(m,r.lineage))??0)!==m.generation-1)throw deny();
      const receipt={claims,signature};
        current.receipt=receipt;
        current.historicalReceipt=receipt;
        current.updatedAt=now();
        tx.put(manifestKey(digest),current);
        tx.put(headKey(m,r.lineage),m.generation);
      // Mark only an authenticated new commit made in this approved graph.
      // Do not retrofit historical, synthetic, or foreign-graph receipts.
      if(graphId&&/^[0-9a-f]{64}$/u.test(graphId))tx.put(verifiedHeadKey(m,r.lineage),{digest,graphId});
      else tx.remove(verifiedHeadKey(m,r.lineage));
      tx.remove(pendingKey(m,r.lineage));
        return receipt;
    });
  }
  async function receipt(raw:string,digest:string,credential:unknown){
    const m=await at("receipt_manifest_invalid",()=>requireManifestGraph(parseManifest(raw)));
    if(await sha(raw)!==digest)throw denyAt("receipt_digest_mismatch");
    await at("receipt_proof_or_liveness",()=>proof(m,{action:"receipt",manifestSHA256:digest},credential));
    const r=store.get<Row>(manifestKey(digest)),rule=await at("receipt_rule_or_lineage",()=>requireRule(store,m,r?.epoch));
    const envelope=r?await at("receipt_pinned_envelope",()=>pinnedEnvelope(r)):
      (await at("receipt_staged_envelopes",()=>stagedEnvelopes(m)))?.local??await at("receipt_envelope",()=>envelopeFor(m));
    if(r)await at("receipt_staged_envelope_fence",()=>stagedEnvelopeFence(r));
    const current=store.get<Row>(manifestKey(digest));
      if((await at("receipt_rule_or_lineage",()=>requireRule(store,m,current?.epoch))).lineage!==rule.lineage||
        (current&&current.lineage!==rule.lineage))throw denyAt("receipt_lineage_changed");
    if(current&&!sameEnvelope(current.envelope,envelope))throw denyAt("receipt_envelope_changed");
    if(current?.receipt&&Number(current.receipt.claims[15])<=Math.floor(now()/1000)){
      // Lost source receipt ACK may recover only the immutable signed
      // metadata for the still-current staged operation. No ciphertext
      // historical read or ordinary baseline receipt rule is widened.
      const stage=await stagedEnvelopes(m);
      if(!stage||stage.id!==current.lineage)throw denyAt("receipt_expired_not_staged");
      const a=store.get<Stage>(stageKey(stage.id))?.approval,original=exactStagedReceipt(store,current,digest);
      if(!a||await rebaseline?.verifySourceCustody?.(a)!==true)throw denyAt("receipt_source_custody_unverified");
      if(await rebaseline?.verifyHistoricalReceipt?.(original)!==true||JSON.stringify(row(digest))!==JSON.stringify(current))
        throw denyAt("receipt_historical_unverified");
      return original;
    }
    if(!current&&(store.get<number>(headKey(m,rule.lineage))??0)!==m.generation-1)throw denyAt("receipt_generation_gap");
    return current?.receipt??null;
  }
  async function renewReceipt(raw:string,digest:string,credential:unknown) {
    const m=requireManifestGraph(parseManifest(raw));
    if(await sha(raw)!==digest)throw deny();
    await proof(m,{action:"renew_receipt",manifestSHA256:digest},credential,m.receiver);
    const r=row(digest);
    await pinnedEnvelope(r);
    const staged=await stagedEnvelopes(r.manifest);
      if(r.lineage!==(staged?.id??store.get<ActiveLineage>(activeSlotKey(m))?.id))throw deny();
    const prior=requireCommitted(store,r,digest,false);
    if(JSON.stringify(r.manifest)!==raw)throw deny();
    if(staged){
      // No silently renewed staged root can invalidate an exact approved
      // detached permit. The verifier uses historical receipt + live permit.
      if(Number(prior.claims[15])<=Math.floor(now()/1000))throw deny();
      return exactStagedReceipt(store,r,digest);
    }
    if(Number(prior.claims[15])>Math.floor(now()/1000))return prior;
    const issued=Math.floor(now()/1000);
    // Sign exactly the already committed claims, changing times only.
    const claims=[...prior.claims.slice(0,14),issued,issued+900];
    const signature=await sign(claims);
    if(typeof signature!=="string"||!/^[A-Za-z0-9+/]{80,112}={0,2}$/u.test(signature))throw deny();
    await checkLive(m);
    await pinnedEnvelope(r);
    return store.atomic(tx=>{
      const current=tx.get<Row>(manifestKey(digest))!;
      if(!sameEnvelope(current.envelope,r.envelope)||current.lineage!==r.lineage)throw deny();
      const receipt=requireCommitted(tx,current,digest,false);
      if(Number(receipt.claims[15])>Math.floor(now()/1000))return receipt;
      if(tx.get<string>(chunkFreezeKey(m))!==undefined)throw deny();
      if(JSON.stringify(receipt)!==JSON.stringify(prior)||Number(receipt.claims[14])>=issued)throw deny();
      const renewed={claims,signature};current.historicalReceipt??=prior;current.receipt=renewed;tx.put(manifestKey(digest),current);
      return renewed;
    });
  }
  // Exact approved staged generation one, never the legacy/current or
  // an archived lineage. For the full independent permit issuance boundary.
  async function readStagedRebaselineEvidence(raw:unknown){
    if(!rebaseline||!graphId)throw deny();
    const a=await verifyCurrentRebaselineApproval(raw,rebaseline.workspace,await rebaseline.ownerPin,
      Math.floor(now()/1000),rebaseline.current),p=a.proposal,id=a.witness.proposalSHA256,target=targetPolicy(p);
    const h=store.get<VerifiedHead>(verifiedHeadKey(target,id));
      if(!h||h.graphId!==graphId)throw deny();
    const r=row(h.digest),receipt=exactStagedReceipt(store,r,h.digest);
    if(await rebaseline.verifyHistoricalReceipt?.(receipt)!==true)throw deny();
    const envelopes=await stagedEnvelopes(r.manifest);
    if(r.lineage!==id||!envelopes||envelopes.id!==id||r.manifest.snapshotId!==p.target.snapshotId||
      r.manifest.generation!==1||r.manifest.graphId!==p.graphId||r.manifest.policyEpoch!==p.target.policyEpoch||
      !sameEnvelope(r.envelope,envelopes.local)||JSON.stringify(row(h.digest))!==JSON.stringify(r)||lineage(store,r.manifest)!==id)throw deny();
    return {manifest:r.manifest,receipt,manifestSHA256:h.digest,receiptSHA256:await sha(JSON.stringify(receipt)),
        workspaceScope:envelopes.workspace};
  }
  async function stagedValidationFence(a:SignedRebaselineApproval,manifestSHA256:string,receiptSHA256:string){
    try{
      if(!rebaseline||!graphId||!a?.proposal||!hash.test(manifestSHA256)||!hash.test(receiptSHA256))return false;
      const p=a.proposal,id=a.witness.proposalSHA256,r=row(manifestSHA256);
      if(p.graphId!==graphId||p.expiresAt<=Math.floor(now()/1000)||r.lineage!==id||lineage(store,r.manifest)!==id||
        store.get<ActiveLineage>(activeSlotKey(r.manifest))?.id===id||
        JSON.stringify(store.get<Stage>(stageKey(id))?.approval)!==JSON.stringify(a)||
        r.manifest.snapshotId!==p.target.snapshotId||r.manifest.generation!==1)return false;
      const receipt=exactStagedReceipt(store,r,manifestSHA256);
      return await sha(JSON.stringify(receipt))===receiptSHA256&&
        JSON.stringify(row(manifestSHA256))===JSON.stringify(r)&&lineage(store,r.manifest)===id;
    }catch{return false;}
  }
  // Fast staged read fence once a separately authenticated, durable permit
  // is issued. Provider reauthorizes the exact same lease before/after reads.
  async function checkedStagedValidation(access:RebaselineValidationAccess,digest:string){
    if(!rebaseline?.validation||!access?.approval||!access.permit||await rebaseline.validation.revalidate(access)!==true)throw deny();
    const a=access.approval,p=a.proposal,b=access.permit.body,id=a.witness.proposalSHA256,r=row(digest);
    if(b.operationId!==p.operationId||b.proposalSHA256!==id||b.manifestSHA256!==digest||b.workspace!==p.workspace||
      b.graphId!==graphId||b.validator.nodeId!==p.validator.nodeId||!validatorModeMatches(p.validator.mode,p.sourceNode,b.validator.nodeId)||
      b.expiresAt<=Math.floor(now()/1000)||r.lineage!==id||lineage(store,r.manifest)!==id||
      store.get<ActiveLineage>(activeSlotKey(r.manifest))?.id===id||r.manifest.snapshotId!==p.target.snapshotId||
      r.manifest.generation!==1||r.manifest.keyId!==p.target.keyId||r.manifest.keyEpoch!==p.target.keyEpoch||
      r.manifest.policyEpoch!==p.target.policyEpoch||JSON.stringify(store.get<Stage>(stageKey(id))?.approval)!==JSON.stringify(a))throw deny();
    const receipt=exactStagedReceipt(store,r,digest);
    if(await sha(JSON.stringify(receipt))!==b.receiptSHA256||await live(p.workspace,b.validator.nodeId)!==true||
      await rebaseline.checkEnvelopeFence(a)!==true||JSON.stringify(row(digest))!==JSON.stringify(r)||lineage(store,r.manifest)!==id)throw deny();
    return {r,receipt};
  }
  async function readStagedRebaselineChunk(access:RebaselineValidationAccess,index:number,chunkSHA256:string){
    if(typeof read!=="function"||!Number.isSafeInteger(index)||!hash.test(chunkSHA256))throw deny();
    const digest=access?.permit?.body?.manifestSHA256,{r}=await checkedStagedValidation(access,digest),e=entry(r.manifest,digest,index);
    if(e.chunkSHA256!==chunkSHA256)throw deny();
    const lease=crypto.randomUUID();
    store.atomic(tx=>{
      const current=tx.get<Row>(manifestKey(digest))!;
        exactStagedReceipt(tx,current,digest);
      if(JSON.stringify(current)!==JSON.stringify(r)||lineage(tx,current.manifest)!==r.lineage)throw deny();
      reserveLease(tx,lease,digest,index,"read",undefined,access);
    });
    try{
      const bytes=await read(e,lease);
      if(!(bytes instanceof Uint8Array)||bytes.byteLength!==Math.min(CHUNK_BYTES,r.manifest.cipherBytes-index*CHUNK_BYTES))throw deny();
      await verifyBodyHash(bytes,e.chunkSHA256);
      await authorizeLease(lease,e,"read");
        return bytes;
    }finally{store.remove("chunk:lease:"+lease);}
  }
  // Bulk validator range: one full staged fence before and after the batch
  // instead of two per chunk. Each read keeps its own lease, which the storage
  // Worker still authorizes per object; the lease itself is rechecked locally.
  async function readStagedRebaselineChunks(access:RebaselineValidationAccess,start:number,chunkSHA256s:string[]){
    if(typeof read!=="function"||!Number.isSafeInteger(start)||start<0||!Array.isArray(chunkSHA256s)||chunkSHA256s.length<1||
      chunkSHA256s.length>8||!chunkSHA256s.every(h=>typeof h==="string"&&hash.test(h)))throw deny();
    const digest=access?.permit?.body?.manifestSHA256,{r}=await checkedStagedValidation(access,digest),
      entries=chunkSHA256s.map((h,j)=>{const e=entry(r.manifest,digest,start+j);if(e.chunkSHA256!==h)throw deny();return e;}),
      leases=entries.map(()=>crypto.randomUUID());
    store.atomic(tx=>{
      const current=tx.get<Row>(manifestKey(digest))!;
        exactStagedReceipt(tx,current,digest);
      if(JSON.stringify(current)!==JSON.stringify(r)||lineage(tx,current.manifest)!==r.lineage)throw deny();
      entries.forEach((e,j)=>reserveLease(tx,leases[j],digest,start+j,"read",undefined,access));
    });
    try{
      const parts=await Promise.all(entries.map(async(e,j)=>{
        const bytes=await read(e,leases[j]);
        if(!(bytes instanceof Uint8Array)||bytes.byteLength!==Math.min(CHUNK_BYTES,r.manifest.cipherBytes-(start+j)*CHUNK_BYTES))throw deny();
        await verifyBodyHash(bytes,e.chunkSHA256);
        const {l}=checkLease(leases[j],"read");
        if(l.index!==start+j||l.digest!==digest)throw deny();
        return bytes;
      }));
      await checkedStagedValidation(access,digest);
      return parts;
    }finally{for(const l of leases)store.remove("chunk:lease:"+l);}
  }
  async function readChunk(digest:string,index:number,chunkSHA256:string,credential:unknown) {
    if(typeof read!=="function")throw deny();
    const r=row(digest),e=entry(r.manifest,digest,index);
    if(e.chunkSHA256!==chunkSHA256)throw deny();
    await proof(r.manifest,{action:"read_chunk",manifestSHA256:digest,index,chunkSHA256},credential,r.manifest.receiver);
    await pinnedEnvelope(r);
    const lease=crypto.randomUUID();
    store.atomic(tx=>{
      const current=tx.get<Row>(manifestKey(digest))!;
      requireCommitted(tx,current,digest,true);
      if(!sameEnvelope(current.envelope,r.envelope))throw deny();
      reserveLease(tx,lease,digest,index,"read");
    });
    try{
      const bytes=await read(e,lease);
      if(!(bytes instanceof Uint8Array)||bytes.byteLength!==Math.min(CHUNK_BYTES,r.manifest.cipherBytes-index*CHUNK_BYTES))throw deny();
      await authorizeLease(lease,e,"read");
      return bytes;
    }finally{store.remove("chunk:lease:"+lease);}
  }
  // Keep the original committed physical manifest and its historical
  // receipt intact. Fresh recipient authorization is separate; renewing the
  // original receipt would change the exact owner-approved receipt digest.
  function archivedJoinRow(tx:Store,i:JoinRestoreIntent,digest:string){
    const archived=tx.get<ArchivedBaseline>(archiveKey(digest));
      if(!archived)return null;
    const r=archived.row,m=r.manifest,b=archived.activation.body;
    if(!durableActivation(archived.activation)||b.decision!=="commit"||archived.manifestDigest!==digest||
      b.prior.baselineManifestSHA256!==digest||b.prior.baselineCurrentReceiptSHA256!==i.receiptDigest||
      m.workspace!==i.workspace||m.sender!==i.sourceNode||m.receiver!==i.sourceNode||m.dataset!==i.dataset||
      m.graphId!==i.graphId||m.generation!==i.generation||m.keyEpoch!==i.keyEpoch||r.epoch!==i.policyEpoch||
      r.envelope.recoveryFingerprint!==i.sourceRecoveryFingerprint||i.expiresAt<=now()||!archived.rule.enabled||
      JSON.stringify(r.receipt)!==JSON.stringify(archived.receipt)||
      JSON.stringify(tx.get<Row>(manifestKey(digest)))!==JSON.stringify(r))throw deny();
    return archived;
  }
  async function historicalSourceEvidence(i:JoinRestoreIntent,permitSignature:string){
    if(!rebaseline?.activation||!i||typeof permitSignature!=="string"||! /^[A-Za-z0-9_-]{86}$/.test(permitSignature))throw deny();
    const archived=archivedJoinRow(store,i,i.manifestDigest);
      if(!archived)throw deny();
    if(await rebaseline.activation.archivedEnvelopeEvidence(i,archived.row.envelope,permitSignature,
      archived.activation)!==true||await live(i.workspace,i.sourceNode)!==true||await live(i.workspace,
      i.recipientNode)!==true||JSON.stringify(archivedJoinRow(store,i,i.manifestDigest))!==JSON.stringify(archived))throw deny();
    return {workspace:i.workspace,sourceNode:i.sourceNode,dataset:i.dataset,graphId:i.graphId,manifestDigest:
        i.manifestDigest,receiptDigest:i.receiptDigest,generation:i.generation,keyEpoch:i.keyEpoch,recoveryFingerprint:
        i.sourceRecoveryFingerprint,policyEpoch:i.policyEpoch,...(i.workspaceRecoveryFingerprint?{
          workspaceRecoveryFingerprint:i.workspaceRecoveryFingerprint,workspaceRecoveryEnvelopeSHA256:
          i.workspaceRecoveryEnvelopeSHA256,workspaceRecoveryKeyId:i.workspaceRecoveryKeyId}:{})};
  }
  async function checkedJoin(access:JoinRestoreAccess,digest:string){
    const i=access?.intent;
    if(!joinRestore||!i||!graphId||i.graphId!==graphId||i.manifestDigest!==digest||i.expiresAt<=now()||!hash.test(access.envelopeDigest)||i.recipientNode===i.sourceNode||await joinRestore.revalidate(access)!==true)throw deny();
    const archived=archivedJoinRow(store,i,digest);
    if(archived){if(await sha(JSON.stringify(archived.receipt))!==i.receiptDigest||i.expiresAt<=now())throw deny();
        return {r:archived.row,receipt:archived.receipt};}
    const evidence=await joinSourceEvidence(i.workspace,i.sourceNode,i.dataset,i.graphId);
    if(evidence.manifestDigest!==digest||evidence.receiptDigest!==i.receiptDigest||evidence.generation!==i.generation||evidence.keyEpoch!==i.keyEpoch||evidence.policyEpoch!==i.policyEpoch||evidence.recoveryFingerprint!==i.sourceRecoveryFingerprint)throw deny();
    const r=row(digest);
    if(r.manifest.sender!==i.sourceNode||r.manifest.receiver!==i.sourceNode||r.manifest.workspace!==i.workspace||r.manifest.dataset!==i.dataset)throw deny();
    const receipt=requireCommitted(store,r,digest,false);
    if(await sha(JSON.stringify(receipt))!==i.receiptDigest||i.expiresAt<=now())throw deny();
    return {r,receipt};
  }
  async function joinAccess(proof:JoinRestoreProof,credential:unknown,action:"read-manifest"|"read-chunk"){
    if(!joinRestore||proof?.action!==action)throw deny();
    const access=await joinRestore.authorize(proof,credential);
    if(!access||access.intent.recipientNode!==proof.actor||access.intent.recipientNode!==proof.recipientNode||access.intent.ticketHash!==proof.ticketHash)throw deny();
    return access;
  }
  // Private metadata verifier for the Join policy; no ciphertext or lease.
  async function joinCommittedChunk(i:JoinRestoreAccess["intent"],index:number,digest:string){
    try{
      if(!i||!Number.isSafeInteger(index)||!hash.test(digest))return false;
      const archived=archivedJoinRow(store,i,i.manifestDigest);
        if(archived)return entry(archived.row.manifest,i.manifestDigest,index).chunkSHA256===digest;
      const e=await joinSourceEvidence(i.workspace,i.sourceNode,i.dataset,i.graphId);
      if(e.manifestDigest!==i.manifestDigest||e.receiptDigest!==i.receiptDigest||e.generation!==i.generation||e.keyEpoch!==i.keyEpoch||e.policyEpoch!==i.policyEpoch||e.recoveryFingerprint!==i.sourceRecoveryFingerprint)return false;
      const r=row(i.manifestDigest);
      return entry(r.manifest,i.manifestDigest,index).chunkSHA256===digest;
    }catch{return false;}
  }
  async function readJoinManifest(proof:JoinRestoreProof,credential:unknown){
    const access=await joinAccess(proof,credential,"read-manifest");
    const {r,receipt}=await checkedJoin(access,proof.manifestDigest);
    return {manifest:r.manifest,receipt,envelopeDigest:access.envelopeDigest};
  }
  async function readJoinChunk(proof:JoinRestoreProof,credential:unknown){
    if(typeof read!=="function"||!Number.isSafeInteger(proof.index)||!hash.test(proof.chunkDigest??""))throw deny();
    const access=await joinAccess(proof,credential,"read-chunk");
    const digest=proof.manifestDigest,index=proof.index!;
    const {r}=await checkedJoin(access,digest),e=entry(r.manifest,digest,index);
    if(e.chunkSHA256!==proof.chunkDigest)throw deny();
    const lease=crypto.randomUUID();
    store.atomic(tx=>{
      const archived=archivedJoinRow(tx,access.intent,digest),current=archived?.row??tx.get<Row>(manifestKey(digest))!;
      if(!archived)requireCommitted(tx,current,digest,false);
      if(!sameEnvelope(current.envelope,r.envelope))throw deny();
      reserveLease(tx,lease,digest,index,"read",access);
    });
    try{
      const bytes=await read(e,lease);
      if(!(bytes instanceof Uint8Array)||bytes.byteLength!==Math.min(CHUNK_BYTES,r.manifest.cipherBytes-index*CHUNK_BYTES))throw deny();
      await verifyBodyHash(bytes,e.chunkSHA256);
      await authorizeLease(lease,e,"read");
      return bytes;
    }finally{store.remove("chunk:lease:"+lease);}
  }
  // Internal owner-dashboard status only. No caller-chosen scope or digest,
  // no storage read, proof consumption, receipt renewal, grant or raw data.
  // A bounded scan may conservatively report linked when evidence is absent,
  // stale, outside the approved graph, or beyond this inspection window.
  // Production runtime preflight only. A test graph or graph without an
  // independently configured matching identity cannot satisfy a live policy.
  async function verifyPolicy(raw:unknown,credential:unknown){
    const probe=parseChunkPolicyProbe(raw);
    if(!graphId||probe.graphId!==graphId)throw deny();
    if(await authenticate(probe.workspace,probe.actor_node,JSON.stringify(probe),credential)!==true)throw deny();
    return checkPolicyCurrent(probe);
  }
  // Named private signer-only capability. Never mount this on Gate.
  async function eligible(raw:unknown){
    try{await checkPolicyCurrent(parseChunkPolicyProbe(raw));return true;}catch{return false;}
  }
  async function checkPolicyCurrent(probe:ChunkPolicyProbe){
    if(!graphId||probe.graphId!==graphId)throw deny();
    await checkLive(probe);
    const rule=requireRule(store,probe,probe.policyEpoch);
    const staged=await stagedEnvelopes(probe),envelope=staged?.local??await envelopeFor(probe);
    if(rule.lineage!==(staged?.id??store.get<ActiveLineage>(activeSlotKey(probe))?.id))throw deny();
    if(envelope.recoveryFingerprint!==probe.recoveryFingerprint||envelope.envelopeSHA256!==probe.envelopeSHA256)throw deny();
    await checkLive(probe);
    const current=requireRule(store,probe,rule.epoch),head=store.get<number>(headKey(probe,rule.lineage))??0;
    if(current.lineage!==rule.lineage)throw deny();
    if(probe.mode==="backup"?(head!==probe.generation-1&&head!==probe.generation):head!==probe.generation)throw deny();
    if(head>0){
      // Do not bless an existing head produced under another (e.g. synthetic)
      // graph just because the current deployment has production vars.
      const verified=store.get<VerifiedHead>(verifiedHeadKey(probe,rule.lineage));
      if(verified?.graphId!==graphId||!hash.test(verified.digest))throw deny();
      const committed=row(verified.digest);
      if(committed.manifest.generation!==head||key(committed.manifest)!==key(probe)||!committed.receipt)throw deny();
      if(head===probe.generation){
        requireCommitted(store,committed,verified.digest,false);
        if(!sameEnvelope(committed.envelope,envelope))throw deny();
      }
    }
    return {current:true,workspace:probe.workspace,dataset:probe.dataset,sender:probe.sender,receiver:probe.receiver,
      keyId:probe.keyId,keyEpoch:probe.keyEpoch,generation:probe.generation,recoveryFingerprint:probe.recoveryFingerprint,
      envelopeSHA256:probe.envelopeSHA256,mode:probe.mode,graphId:probe.graphId,headGeneration:head,policyEpoch:current.epoch};
  }
  async function hasVerifiedBaseline(workspace:string):Promise<boolean>{
    if(!graphId||!id.test(workspace))return false;
    const heads=store.list<VerifiedHead>("chunk:verified-head:",16);
    for(const [,a] of store.list<ActiveLineage>("chunk:rebaseline:active:",16)){
      if(!a?.finalized)continue;
      const r=store.get<Row>(manifestKey(a.manifestDigest));
        if(!r)continue;
      const k=verifiedHeadKey(r.manifest,a.id),head=store.get<VerifiedHead>(k);
        if(head)heads.push([k,head]);
    }
    for(const [k,head] of heads){
      if(head?.graphId!==graphId||!hash.test(head.digest))continue;
      try{
        const prior=row(head.digest);
        if(prior.manifest.workspace!==workspace||k!==verifiedHeadKey(prior.manifest,prior.lineage))continue;
        requireCommitted(store,prior,head.digest,false);
        await checkLive(prior.manifest);
        await pinnedEnvelope(prior);
        // After async external checks, reread current head/rule and envelope
        // to reject replacement/revocation that occurred during inspection.
        const current=store.get<VerifiedHead>(k),latest=row(head.digest);
        if(current?.digest!==head.digest||current.graphId!==graphId||!sameEnvelope(prior.envelope,latest.envelope))continue;
        requireCommitted(store,latest,head.digest,false);
        return true;
      }catch{ /* fail closed; no provider errors or evidence details returned */ }
    }
    return false;
  }
  // Private metadata-only evidence for a reviewed join custody verifier.
  // Exact current committed SAME-NODE baseline, no object reads, grants,
  // recovery key or receipt renewal. A retained historical receipt may be
  // expired for transport, but its exact signed identity remains evidence.
  async function joinSourceEvidence(workspace:string,sourceNode:string,dataset:string,expectedGraph:string){
    if(!graphId||expectedGraph!==graphId||![workspace,sourceNode,dataset].every(v=>typeof v==='string'&&id.test(v)))throw deny();
    const scope={workspace,dataset,sender:sourceNode,receiver:sourceNode};
      const tuple={...scope,keyId:"",keyEpoch:1};
      const active=store.get<ActiveLineage>(activeSlotKey(tuple));
      if(active&&!active.finalized)throw deny();
      const k=verifiedHeadKey(tuple,active?.id);
      const head=store.get<VerifiedHead>(k);
    if(!head||head.graphId!==graphId||!hash.test(head.digest))throw deny();
    const prior=row(head.digest),m=prior.manifest;
      if(prior.lineage!==active?.id||!Object.entries(scope).every(([field,value])=>m[field as keyof Manifest]===value))throw deny();
    const receipt=requireCommitted(store,prior,head.digest,false);await checkLive(m);
    // The original encrypted envelope and optional private workspace replica
    // are independent evidence for the same verified head. Keep both exact
    // checks but avoid serial R2/service reads.
    const [envelope,receiptDigest,workspaceRecovery]=await Promise.all([
      pinnedEnvelope(prior),sha(JSON.stringify(receipt)),
      workspaceRecoveryEnabled?workspaceEnvelopeFor(m).catch(()=>undefined):Promise.resolve(undefined)
    ]);
    if(active){
      const s=store.get<Stage>(stageKey(active.id)),a=s?.approval,d=a&&store.get<PreparedDecision>(decisionKey(active.id));
      // A finalized successor always has its approved workspace envelope.
      // Do not degrade it into apparent source-only readiness if a mirror
      // or activation marker no longer matches. Legacy optional behavior
      // remains unchanged.
      if(!a||!d?.receipt||d.receipt.body.decision!=="commit"||!durableActivation(d.receipt)||!workspaceRecovery||
        workspaceRecovery.keyId!==a.proposal.target.keyId||
        workspaceRecovery.recoveryFingerprint!==a.proposal.workspaceRecoveryFingerprint||
        workspaceRecovery.envelopeSHA256!==a.proposal.target.workspaceEnvelopeSHA256||!verifyPhysicalReplica||
        await verifyPhysicalReplica(envelope)!==true||
        JSON.stringify(store.get<ActiveLineage>(activeSlotKey(tuple)))!==JSON.stringify(active))throw deny();
    }
    const current=store.get<VerifiedHead>(k),latest=row(head.digest);if(current?.digest!==head.digest||current.graphId!==graphId||!sameEnvelope(prior.envelope,latest.envelope)||JSON.stringify(requireCommitted(store,latest,head.digest,false))!==JSON.stringify(receipt))throw deny();
    return {workspace,sourceNode,dataset,graphId,manifestDigest:head.digest,receiptDigest,generation:m.generation,keyEpoch:m.keyEpoch,recoveryFingerprint:envelope.recoveryFingerprint,policyEpoch:latest.epoch,...(workspaceRecovery?{workspaceRecoveryFingerprint:workspaceRecovery.recoveryFingerprint,workspaceRecoveryEnvelopeSHA256:workspaceRecovery.envelopeSHA256,workspaceRecoveryKeyId:workspaceRecovery.keyId}:{})};
  }
  // Exact independently provisioned root: historical receipt remains valid
  // for chain bootstrap even if transport expiry elapsed. The original
  // generation-one head, owner rule, envelope and enrolled source remain
  // current. A replacement full backup must never silently re-root deltas.
  async function physicalBaselineEvidence(p:PhysicalDeltaPolicy,observe?:(stage:RebaselineBlockedStage)=>void) {
    observe?.("old-root-row");
    const c=p.chain;
    if(!graphId||c.graphId!==graphId||c.sender!==c.receiver||c.dataset!=="sqlite-db")throw deny();
    const first=row(p.baselineManifestSHA256),m=first.manifest;
    if(m.workspace!==c.workspace||m.sender!==c.sender||m.receiver!==c.sender||m.dataset!=="all"||
      m.generation!==1||m.keyId!==p.baselineKeyId||m.keyEpoch!==p.baselineKeyEpoch||
      m.policyEpoch!==p.baselinePolicyEpoch||m.graphId!==c.graphId||await sha(JSON.stringify(m))!==p.baselineManifestSHA256)throw deny();
    observe?.("old-root-head");
    const verified=store.get<VerifiedHead>(verifiedHeadKey(m,first.lineage));
    if(verified?.digest!==p.baselineManifestSHA256||verified.graphId!==graphId)throw deny();
    observe?.("old-root-receipt");
    const approved=requireCommitted(store,first,p.baselineManifestSHA256,false);
    const receipt=first.historicalReceipt??approved;
    if(await sha(JSON.stringify(receipt))!==c.rootReceiptSHA256||
      JSON.stringify(receipt.claims.slice(0,14))!==JSON.stringify(approved.claims.slice(0,14)))throw deny();
    observe?.("old-root-envelope");
    const source=await pinnedEnvelope(first);
    if(source.recoveryFingerprint!==p.recoveryFingerprint||source.envelopeSHA256!==p.baselineEnvelopeSHA256)throw deny();
    observe?.("old-root-mirror");
    if(!verifyPhysicalReplica)throw deny();
    // Diagnostic path uses the same one full read, never a retry, and only
    // admits allowlisted fixed stages to the authenticated owner view.
    let detailed:EnvelopeReplicaDiagnostic|null=null;
    if(observe&&verifyPhysicalReplicaDiagnostic){
      try{detailed=await verifyPhysicalReplicaDiagnostic(source);}
      catch{observe("old-root-mirror-readiness-rpc");throw deny();}
    }
    if(detailed!==null){
      if(detailed?.verified!==true||Object.keys(detailed).length!==1){
        if(detailed?.verified===false&&isEnvelopeReplicaStage(detailed.stage))observe?.(detailed.stage);
        throw deny();
      }
    }else if(await verifyPhysicalReplica(source)!==true)throw deny();
    observe?.("old-root-live");
    await checkLive(m);
    observe?.("old-root-recheck");
    const current=row(p.baselineManifestSHA256),head=store.get<VerifiedHead>(verifiedHeadKey(m,current.lineage));
    const currentReceipt=requireCommitted(store,current,p.baselineManifestSHA256,false);
    if(head?.digest!==p.baselineManifestSHA256||head.graphId!==graphId||
       JSON.stringify(current.historicalReceipt??currentReceipt)!==JSON.stringify(receipt)||
       !sameEnvelope(current.envelope,source))throw deny();
    return receipt;
  }
  // Internal read for a rebaseline proposal. The old historical physical
  // root and renewed current baseline receipt are distinct signed evidence.
  // No change to the legacy verified head, grants or Join namespace.
  async function rebaselineBaselineEvidence(p:PhysicalDeltaPolicy,observe:(stage:RebaselineBlockedStage)=>void=()=>{}){
    observe("old-root");
    const root=await physicalBaselineEvidence(p,observe),c=p.chain;
    observe("current-baseline");
    const existing=await joinSourceEvidence(c.workspace,c.sender,"all",c.graphId);
    if(existing.manifestDigest!==p.baselineManifestSHA256||existing.generation!==1||
      existing.keyEpoch!==p.baselineKeyEpoch||existing.policyEpoch!==p.baselinePolicyEpoch)throw deny();
    observe("workspace-replica");
    if(existing.workspaceRecoveryKeyId!==p.baselineKeyId||!existing.workspaceRecoveryFingerprint||
      !existing.workspaceRecoveryEnvelopeSHA256||existing.workspaceRecoveryFingerprint===p.recoveryFingerprint||
      existing.workspaceRecoveryEnvelopeSHA256===p.baselineEnvelopeSHA256)throw deny();
    observe("current-receipt");
    const r=row(p.baselineManifestSHA256);
    const current=requireCommitted(store,r,p.baselineManifestSHA256,false);
    if(await sha(JSON.stringify(current))!==existing.receiptDigest||JSON.stringify(r.historicalReceipt??
      current)!==JSON.stringify(root))throw deny();
    observe("workspace-replica");
    // joinSourceEvidence just verified the exact immutable workspace bytes
    // with its own pre/post committed checks. Re-resolve current registry
    // scope here, rather than read those same immutable bytes twice in one
    // proof pass. The next full proof pass independently reads them again.
    const workspaceEnvelope=await resolveWorkspaceEnvelope(r.manifest);
    if(workspaceEnvelope.recoveryFingerprint!==existing.workspaceRecoveryFingerprint||
      workspaceEnvelope.envelopeSHA256!==existing.workspaceRecoveryEnvelopeSHA256||!sameEnvelope(await pinnedEnvelope(r),r.envelope))throw deny();
    observe("current-recheck");
    await checkLive(r.manifest);
    const latest=row(p.baselineManifestSHA256);
    if(store.get<VerifiedHead>(verifiedHeadKey(r.manifest,r.lineage))?.digest!==p.baselineManifestSHA256||
      JSON.stringify(requireCommitted(store,latest,p.baselineManifestSHA256,false))!==JSON.stringify(current)||
      JSON.stringify(latest.historicalReceipt??current)!==JSON.stringify(root))throw deny();
    return {root,current,workspaceRecoveryFingerprint:existing.workspaceRecoveryFingerprint,
        workspaceRecoveryEnvelopeSHA256:existing.workspaceRecoveryEnvelopeSHA256};
  }
  // Owner-only, read-only inspection through the named authority status
  // binding. Progress is durable protocol evidence, not bucket inventory.
  // Existing rows without timestamps remain readable after a rolling update.
  function backupProgress(workspace:string):BackupProgress[] {
    if(!graphId||!id.test(workspace))return [];
    return store.atomic(tx=>{
      const results:BackupProgress[]=[];
      const seen=new Set<string>();
      for(const prefix of ["chunk:pending:","chunk:verified-head:","chunk:rebaseline:active:"]){
        const refs=prefix==="chunk:rebaseline:active:"?tx.list<ActiveLineage>(prefix,16).flatMap(([,active])=>{
            if(!active?.finalized)return [];
            const r=tx.get<Row>(manifestKey(active.manifestDigest));
            if(!r)return [];
            const k=verifiedHeadKey(r.manifest,active.id),head=tx.get<VerifiedHead>(k);
            return head?[[k,head] as [string,{digest:string}]]:[];
            }):tx.list<{digest:string}>(prefix,16);
        for(const [k,ref] of refs){
          if(results.length>=16||!hash.test(ref?.digest)||seen.has(ref.digest))continue;
          try {
            const r=row(ref.digest),m=r.manifest;
            if(m.workspace!==workspace||m.graphId!==graphId||m.dataset!=="all"||m.sender!==m.receiver||
            (prefix==="chunk:pending:"?k!==pendingKey(m,r.lineage):k!==verifiedHeadKey(m,r.lineage)))continue;
            requireRule(tx,m,r.epoch);
            if(r.receipt)requireCommitted(tx,r,ref.digest,false);
            else if(prefix!=="chunk:pending:"||(tx.get<number>(headKey(m,r.lineage))??0)!==m.generation-1)continue;
            const stagedChunks=r.progress.filter(x=>x>=1).length;
            const promotedChunks=r.progress.filter(x=>x>=2).length;
            const verifiedChunks=r.progress.filter(x=>x===3).length;
            const verifiedBytes=r.progress.reduce((sum,x,i)=>sum+(x===3?Math.min(CHUNK_BYTES,m.cipherBytes-i*CHUNK_BYTES):0),0);
            results.push({nodeId:m.sender,generation:m.generation,totalChunks:m.chunkSHA256s.length,stagedChunks,promotedChunks,verifiedChunks,cipherBytes:m.cipherBytes,verifiedBytes,startedAt:r.startedAt??null,updatedAt:r.updatedAt??null,receiptCommitted:!!r.receipt});
            seen.add(ref.digest);
          }catch{/* Invalid/stale/fenced evidence never becomes progress. */}
        }
      }
      return results;
    });
  }
  // Manifests whose immutable chunks must survive a prune: every lineage head
  // (current committed baseline), pending upload, rebaseline active/archive
  // entry, and any uncommitted manifest touched inside the staging window.
  // A list that reaches its bound makes the set incomplete: refuse.
  function retainedChunkManifests(workspace:string,now=Date.now()):string[]{
    if(!graphId||!id.test(workspace))throw Error("chunk_prune_authority_unavailable");
    return store.atomic(tx=>{
      const keep=new Set<string>(),cap=512;
      const take=<T>(prefix:string,pick:(v:T)=>unknown)=>{
        const rows=tx.list<T>(prefix,cap);
        if(rows.length>=cap)throw Error("chunk_prune_keep_set_incomplete");
        for(const [,v] of rows){const d=pick(v);if(typeof d==="string"&&hash.test(d))keep.add(d);}
      };
      take<{digest:string}>("chunk:pending:",v=>v?.digest);
      take<{digest:string}>("chunk:verified-head:",v=>v?.digest);
      take<ActiveLineage>("chunk:rebaseline:active:",v=>v?.manifestDigest);
      take<ArchivedBaseline>("chunk:rebaseline:archive:",v=>v?.manifestDigest);
      const rows=tx.list<Row>("chunk:manifest:",4096);
      if(rows.length>=4096)throw Error("chunk_prune_keep_set_incomplete");
      for(const [k,r] of rows){
        const d=k.slice("chunk:manifest:".length);
        if(hash.test(d)&&!r?.receipt&&(r?.updatedAt??r?.startedAt??now)>now-48*60*60*1000)keep.add(d);
      }
      if(!keep.size)throw Error("chunk_prune_no_committed_baseline");
      return [...keep];
    });
  }
  async function rebaselineReadinessStage():Promise<RebaselineBlockedStage|null>{
    if(!rebaseline?.activation||!rebaseline.validation||!rebaseline.verifyHistoricalReceipt||
       !rebaseline.verifySourceCustody)return "readiness-graph";
    if(rebaseline.readinessStage)return rebaseline.readinessStage();
    return await rebaseline.readiness?.()===true?null:"readiness-graph";
  }
  return {rebaselineReady:async()=>await rebaselineReadinessStage()===null,rebaselineReadinessStage,
      readStagedRebaselineEvidence,stagedValidationFence,readStagedRebaselineChunk,readStagedRebaselineChunks,stageRebaseline,rebaselineStaged,decisionPhase,activateRebaseline,
      activeRebaselineJoinEvidence,rebaselineOwnerEvidence,finalizedSourceActivation,abortRebaseline,finalizeRebaseline,
      retainedDecision,durableActivation,preparedMatches,setRule,initialApproved,begin,status,operation,ensure,
      ensureRange,authorizeLease,commit,receipt,renewReceipt,readChunk,readJoinManifest,readJoinChunk,joinCommittedChunk,
      verifyPolicy,eligible,hasVerifiedBaseline,joinSourceEvidence,historicalSourceEvidence,physicalBaselineEvidence,
      rebaselineBaselineEvidence,backupProgress,retainedChunkManifests};
}

