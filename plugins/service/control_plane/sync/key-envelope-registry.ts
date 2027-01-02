// Private ciphertext-only recovery-envelope registry. The producer encrypts
// locally; this module never parses, decrypts, generates or receives raw keys.
// The policy pins a specific approved recovery public-key fingerprint and
// exact ciphertext digest before any opaque envelope may be stored.
import type {Store} from "../worker/src/types.ts";
export const KEY_ENVELOPE_LIMIT=16*1024;
// Hybrid ML-KEM768/X25519 encapsulation alone exceeds one KiB. This
// guards against accidentally passing a raw 32-byte key without parsing
// or claiming cryptographic validation of arbitrary opaque ciphertext.
export const KEY_ENVELOPE_MIN=1024;
import {parseEnvelopeScope,WORKSPACE_RECOVERY_RECIPIENT} from "./key-envelope-contract.ts";
import type {EnvelopeScope} from "./key-envelope-contract.ts";
import {canonicalRebaselineProposal,rebaselineProposalSHA256} from "./rebaseline-approval.ts";
import type {SignedRebaselineApproval} from "./rebaseline-approval.ts";
import {canonicalRebaselineActivationBody} from "./rebaseline-activation.ts";
import type {SignedRebaselineActivation} from "./rebaseline-activation.ts";
import type {JoinRestoreIntent} from "./join-restore-intent.ts";
export {parseEnvelopeScope,WORKSPACE_RECOVERY_RECIPIENT} from "./key-envelope-contract.ts";
export type {EnvelopeScope,EnvelopePurpose} from "./key-envelope-contract.ts";
type Policy={scope:EnvelopeScope,revision:number,enabled:boolean};
type RecordValue={scope:EnvelopeScope,ciphertext:string,length:number};
type RebaselineStage={
  approval:SignedRebaselineApproval;
  approvalSHA256:string;
  local:EnvelopeScope;
  custody:EnvelopeScope;
  delta:EnvelopeScope;
  oldLocal:Policy;
  oldCustody:Policy;
  oldDelta:Policy;
};
const exact=(a:unknown,b:unknown)=>JSON.stringify(a)===JSON.stringify(b);
const stageKey=(a:SignedRebaselineApproval)=>"key-envelope:rebaseline:stage:"+JSON.stringify([a.proposal.workspace,
  a.proposal.dataset,a.proposal.sourceNode,a.proposal.operationId]);
const settlementKey=(a:SignedRebaselineApproval)=>stageKey(a)+":settlement";
type Settlement={approvalSHA256:string;
    receipt:SignedRebaselineActivation};
const stageObjectKey=(a:SignedRebaselineApproval,s:EnvelopeScope)=>
  "key-envelope:rebaseline:opaque:"+JSON.stringify([a.proposal.workspace,a.proposal.dataset,a.proposal.sourceNode,
  a.proposal.operationId,s.purpose]);
function stagedScopes(a:SignedRebaselineApproval){
  const p=a.proposal,t=p.target,base={workspace:p.workspace,dataset:p.dataset,sender:p.sourceNode,keyId:t.keyId,keyEpoch:t.keyEpoch};
  return {
    local:parseEnvelopeScope({purpose:"snapshot",...base,receiver:p.sourceNode,recoveryFingerprint:
        t.sourceRecoveryFingerprint,envelopeSHA256:t.envelopeSHA256}),
    custody:parseEnvelopeScope({purpose:"workspace-recovery",...base,receiver:WORKSPACE_RECOVERY_RECIPIENT,
        recoveryFingerprint:p.workspaceRecoveryFingerprint,envelopeSHA256:t.workspaceEnvelopeSHA256}),
    delta:parseEnvelopeScope({purpose:"delta",...base,dataset:"sqlite-db",receiver:p.sourceNode,keyId:t.deltaKeyId,
        keyEpoch:t.deltaKeyEpoch,recoveryFingerprint:t.sourceRecoveryFingerprint,envelopeSHA256:t.deltaEnvelopeSHA256}),
  };
}
const deny=()=>Error("key_envelope_not_authorized");
// Same denial, with a fixed stage code for rebaseline staging diagnostics.
const denyStage=(code:string)=>Error("key_envelope_not_authorized:"+code);
async function denyAs<T>(code:string,work:()=>T|Promise<T>):Promise<T>{
  try{return await work();}
  catch(e){if(e instanceof Error&&e.message.startsWith("key_envelope_not_authorized:"))throw e;
    throw denyStage(code);}
}
const sha=async(bytes:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",bytes)),b=>b.toString(16).padStart(2,"0")).join("");
const signedApprovalSHA256=(a:SignedRebaselineApproval)=>sha(new TextEncoder().encode(JSON.stringify(a)));
// Deterministic, immutable replica identity. Do not expose workspace/node
// names in the R2 object key. The scope is authenticated by the existing
// registry before the private Storage Worker may act on this object.
export async function envelopeReplicaRef(raw:unknown):Promise<string>{
  const scope=parseEnvelopeScope(raw);
  return "wick-key-envelope/v1/"+await sha(new TextEncoder().encode(JSON.stringify(scope)));
}
export const validEnvelopeBytes=async(scope:EnvelopeScope,bytes:unknown):Promise<boolean>=>
  bytes instanceof Uint8Array&&bytes.byteLength>=KEY_ENVELOPE_MIN&&bytes.byteLength<=KEY_ENVELOPE_LIMIT&&await sha(bytes)===scope.envelopeSHA256;
const equal=(a:EnvelopeScope,b:EnvelopeScope)=>JSON.stringify(a)===JSON.stringify(b);
const scopeKey=(s:EnvelopeScope)=>JSON.stringify([s.purpose,s.workspace,s.dataset,s.sender,s.receiver]);
export const ADOPTED_COPY="0".repeat(64);
const policyKey=(s:EnvelopeScope)=>"key-envelope:policy:"+scopeKey(s);
// Narrow freeze covers only the three exact old envelope tuples. It is
// never released because a local timer expired: an independently verified
// authoritative abort or activation receipt must settle the operation.
const freezeKey=(s:EnvelopeScope)=>"key-envelope:rebaseline:freeze:"+scopeKey(s);
const archiveKey=(s:EnvelopeScope)=>"key-envelope:rebaseline:archive:"+JSON.stringify(s);
type Archive={stage:string;
    policy:Policy;
    settlement:string};
type Freeze={stage:string;
    approvalSHA256:string;
    operationId:string;
    proposalSHA256:string;
    expiresAt:number;
    freezeSHA256:string};
const freezeValue=(a:SignedRebaselineApproval,row:RebaselineStage,freezeSHA256:string):Freeze=>({stage:stageKey(a),
    approvalSHA256:row.approvalSHA256,
  operationId:a.proposal.operationId,proposalSHA256:a.witness.proposalSHA256,expiresAt:a.proposal.expiresAt,freezeSHA256});
const objectKey=(s:EnvelopeScope)=>"key-envelope:opaque:"+scopeKey(s)+":"+s.keyEpoch;
function opaqueEncode(bytes:Uint8Array):string {
  return btoa(String.fromCharCode(...bytes));
}
function opaqueDecode(row:RecordValue):Uint8Array {
  if(!Number.isSafeInteger(row.length)||row.length<KEY_ENVELOPE_MIN||row.length>KEY_ENVELOPE_LIMIT||
    typeof row.ciphertext!=="string"||row.ciphertext.length>Math.ceil(KEY_ENVELOPE_LIMIT/3)*4)throw deny();
  const bytes=Uint8Array.from(atob(row.ciphertext),x=>x.charCodeAt(0));
  if(bytes.byteLength!==row.length||opaqueEncode(bytes)!==row.ciphertext)throw deny();
  return bytes;
}
export interface EnvelopeDeps {
  store:Store;
  authenticate:(workspace:string,actor:string,intent:string,credential:unknown)=>Promise<boolean>;
  live:(workspace:string,node:string)=>Promise<boolean>;
  // Join authority: node holds an unrevoked shared workspace key release.
  sharedKeyMirror?:(workspace:string,node:string)=>Promise<boolean>;
  workspaceRecoveryFingerprint?:string;
  // Supplied only by independently wired private rebaseline orchestration.
  // It must verify the pinned signature AND exact current candidate evidence.
  verifyCurrentRebaselineApproval?:(raw:unknown)=>Promise<SignedRebaselineApproval>;
  // Independent private provider verifier of the exact staged scope; only
  // used at freeze (never for each chunk or legacy reads).
  verifyRebaselineReplica?:(approval:SignedRebaselineApproval,scope:EnvelopeScope)=>Promise<boolean>;
  // Trusted private receipt verifier MUST independently check pinned receipt
  // signer AND exact authoritative durable settlement membership.
  verifyRebaselineActivation?:(receipt:unknown,approval:SignedRebaselineApproval)=>Promise<SignedRebaselineActivation>;
  now?:()=>number;
}
export function createKeyEnvelopeRegistry({store,authenticate,live,sharedKeyMirror,workspaceRecoveryFingerprint,
    verifyCurrentRebaselineApproval,verifyRebaselineReplica,verifyRebaselineActivation,now=Date.now}:EnvelopeDeps) {
  function sourcePolicy(tx:Store,scope:EnvelopeScope){
    // Workspace copies are pinned to the exact approved source snapshot/delta.
    const purpose=scope.purpose==="workspace-recovery"?"snapshot" as const:scope.purpose==="workspace-delta"?"delta" as const:undefined;
    if(!purpose)return;
    if(!workspaceRecoveryFingerprint||scope.recoveryFingerprint!==workspaceRecoveryFingerprint)throw deny();
    const source={...scope,purpose,receiver:scope.sender};
    const p=tx.get<Policy>(policyKey(source));
    if(!p?.enabled||p.scope.keyId!==scope.keyId||p.scope.keyEpoch!==scope.keyEpoch||
      p.scope.recoveryFingerprint===scope.recoveryFingerprint||p.scope.envelopeSHA256===scope.envelopeSHA256)throw deny();
    const original=tx.get<RecordValue>(objectKey(p.scope));
    if(!original||!equal(original.scope,p.scope))throw deny();
  }
  function requirePolicy(tx:Store,scope:EnvelopeScope,revision?:number):Policy {
    sourcePolicy(tx,scope);
    const p=tx.get<Policy>(policyKey(scope));
    if(!p?.enabled||!equal(p.scope,scope)||(revision!==undefined&&p.revision!==revision))throw deny();
    return p;
  }
  // Only an independently authenticated owner policy manager gets this
  // capability. Policy revisions CAS; retired epoch cannot be re-enabled
  // or changed to another key, recipient fingerprint, or ciphertext digest.
  function setPolicy(raw:unknown,enabled:boolean,expectedRevision:number){
    const scope=parseEnvelopeScope(raw);
    if(typeof enabled!=="boolean"||!Number.isSafeInteger(expectedRevision)||
        expectedRevision<0||expectedRevision>=Number.MAX_SAFE_INTEGER)throw deny();
    return store.atomic(tx=>{
      const prior=tx.get<Policy>(policyKey(scope));
      // Irreversibly revoke one exact archived scope, never re-enable it.
      // Current data-key revisions remain separate from historical permits.
      const archive=tx.get<Archive>(archiveKey(scope));
      if(archive){
        if(enabled||!equal(archive.policy.scope,scope)||archive.policy.revision!==expectedRevision||!archive.policy.enabled)throw deny();
        tx.put(archiveKey(scope),{...archive,policy:{...archive.policy,enabled:false,revision:expectedRevision+1}});
        return {revision:expectedRevision+1};
      }
      // Frozen old scopes cannot be renewed, replaced or re-enabled. Exact
      // revocation remains possible, and invalidates the authority fence.
      const freeze=tx.get<Freeze>(freezeKey(scope));
      if(freeze&&(enabled||!prior||!equal(prior.scope,scope)))throw deny();
      if(enabled)sourcePolicy(tx,scope);
      // Ordinary snapshot and delta remain separate; workspace custody
      // is additionally pinned to the exact existing source epoch.
      if(scope.purpose==="snapshot"||scope.purpose==="delta"){
        const other=tx.get<Policy>(policyKey({...scope,purpose:scope.purpose==="snapshot"?"delta":"snapshot"}));
        if(other?.scope.envelopeSHA256===scope.envelopeSHA256)throw deny();
      }
      if((prior?.revision??0)!==expectedRevision||
        (prior&&(scope.keyEpoch<prior.scope.keyEpoch||
          (scope.keyEpoch>prior.scope.keyEpoch&&scope.envelopeSHA256===prior.scope.envelopeSHA256)||
          (scope.keyEpoch===prior.scope.keyEpoch&&(!equal(scope,prior.scope)||(!prior.enabled&&enabled))))))throw deny();
      tx.put(policyKey(scope),{scope,enabled,revision:expectedRevision+1});
      return {revision:expectedRevision+1};
    });
  }
  function initialApproved(raw:unknown){
    try{const scope=parseEnvelopeScope(raw),prior=store.get<Policy>(policyKey(scope));sourcePolicy(store,scope);return prior?.enabled===true&&prior.revision===1&&equal(prior.scope,scope);}catch{return false;}
  }
  // An initial custody approval cannot replace, rotate, or revive a retired
  // policy. Distinguish a genuinely empty CAS slot from a stale proposal.
  function workspaceDepositPolicyState(raw: unknown): "ready" | "approved" | "blocked" {
    try {
      const scope = parseEnvelopeScope(raw);
      if (scope.purpose !== "workspace-recovery") return "blocked";
      sourcePolicy(store, scope);
      const prior = store.get<Policy>(policyKey(scope));
      if (!prior) return "ready";
      return prior.enabled && prior.revision === 1 && equal(prior.scope, scope) ? "approved" : "blocked";
    } catch { return "blocked"; }
  }
  async function checkLive(scope:EnvelopeScope){
    if(await live(scope.workspace,scope.sender)!==true)throw deny();
    if(scope.purpose==="workspace-recovery"||scope.purpose==="workspace-delta"){
      if(scope.recoveryFingerprint!==workspaceRecoveryFingerprint)throw deny();
    }else if(scope.receiver!==scope.sender&&await live(scope.workspace,scope.receiver)!==true)throw deny();
  }
  async function proof(scope:EnvelopeScope,actor:string,action:"store_key_envelope"|"read_key_envelope",credential:unknown){
    const intent=JSON.stringify({action,workspace:scope.workspace,actor_node:actor,purpose:scope.purpose,
      dataset:scope.dataset,sender:scope.sender,receiver:scope.receiver,keyId:scope.keyId,keyEpoch:scope.keyEpoch,
      recoveryFingerprint:scope.recoveryFingerprint,envelopeSHA256:scope.envelopeSHA256});
    if(await authenticate(scope.workspace,actor,intent,credential)!==true)throw deny();
    await checkLive(scope);
  }
  // The workspace copy of an approved delta key needs no second owner approval:
  // it is pinned to the enabled source delta policy (same key id and epoch, its
  // envelope stored) and to the workspace custody fingerprint; first write wins
  // per epoch. A wrong key only makes mirror opens fail; the source already holds
  // the plaintext. Revoking the source delta policy blocks every later read.
  function adoptWorkspaceDelta(scope:EnvelopeScope){
    store.atomic(tx=>{
      try{sourcePolicy(tx,scope);}catch{throw Error("key_envelope_workspace_delta_source_not_approved");}
      const prior=tx.get<Policy>(policyKey(scope));
      if(prior&&prior.scope.keyEpoch===scope.keyEpoch){
        if(!equal(prior.scope,scope)||!prior.enabled)throw Error("key_envelope_workspace_delta_conflict");
        return;
      }
      if(prior&&prior.scope.keyEpoch>scope.keyEpoch)throw Error("key_envelope_workspace_delta_stale");
      tx.put(policyKey(scope),{scope,enabled:true,revision:(prior?.revision??0)+1});
    });
  }
  async function publish(raw:unknown,ciphertext:Uint8Array,credential:unknown) {
    const scope=parseEnvelopeScope(raw);
    if(!(ciphertext instanceof Uint8Array)||ciphertext.byteLength<KEY_ENVELOPE_MIN||ciphertext.byteLength>KEY_ENVELOPE_LIMIT)throw deny();
    const bytes=Uint8Array.from(ciphertext);
    await proof(scope,scope.sender,"store_key_envelope",credential);
    if(scope.purpose==="workspace-delta")adoptWorkspaceDelta(scope);
    const p=requirePolicy(store,scope);
    if(store.get<Freeze>(freezeKey(scope)))throw deny();
    if(await sha(bytes)!==scope.envelopeSHA256)throw deny();
    await checkLive(scope);
    return store.atomic(tx=>{
      requirePolicy(tx,scope,p.revision);
      if(tx.get<Freeze>(freezeKey(scope)))throw deny();
      const existing=tx.get<RecordValue>(objectKey(scope)),encoded=opaqueEncode(bytes);
      if(existing){
        if(!equal(existing.scope,scope)||existing.length!==bytes.length||existing.ciphertext!==encoded)throw deny();
        return {envelopeSHA256:scope.envelopeSHA256,stored:true,created:false};
      }
      tx.put(objectKey(scope),{scope,ciphertext:encoded,length:bytes.length});
      return {envelopeSHA256:scope.envelopeSHA256,stored:true,created:true};
    });
  }
  async function read(raw:unknown,credential:unknown) {
    const scope=parseEnvelopeScope(raw);
    // Custody is not an enrolled node. No device-readable workspace envelope.
    if(scope.purpose==="workspace-recovery"||scope.purpose==="workspace-delta")throw deny();
    await proof(scope,scope.receiver,"read_key_envelope",credential);
    const p=requirePolicy(store,scope);
    let existing=store.get<RecordValue>(objectKey(scope));
    if(!existing){
      // Only an authenticated exact recipient with current approved scope can
      // observe durable absence. Transport/provider errors always throw.
      await checkLive(scope);requirePolicy(store,scope,p.revision);
      existing=store.get<RecordValue>(objectKey(scope));
      if(!existing)return null;
    }
    if(!equal(existing.scope,scope))throw deny();
    const bytes=opaqueDecode(existing);
    if(await sha(bytes)!==scope.envelopeSHA256)throw deny();
    await checkLive(scope);
    requirePolicy(store,scope,p.revision);
    return bytes;
  }
  // Approved read-only mirror: the source delta key wrapped to the shared
  // workspace key. Only a live node the join authority lists as shared-key mirror.
  // A mirror does not know the adopted copy's digest: an all-zero digest asks
  // for the adopted copy of exactly this key id, epoch and workspace fingerprint.
  async function readMirror(raw:unknown,actor:string,credential:unknown){
    let scope=parseEnvelopeScope(raw);
    if(scope.purpose!=="workspace-delta"||typeof actor!=="string"||actor===scope.sender||actor===WORKSPACE_RECOVERY_RECIPIENT)throw Error("key_envelope_mirror_scope");
    await proof(scope,actor,"read_key_envelope",credential);
    if(await live(scope.workspace,actor)!==true)throw Error("key_envelope_mirror_not_live");
    if(!sharedKeyMirror||await sharedKeyMirror(scope.workspace,actor)!==true)throw Error("key_envelope_mirror_not_approved");
    if(scope.envelopeSHA256===ADOPTED_COPY){
      const adopted=store.get<Policy>(policyKey(scope))?.scope;
      if(!adopted||adopted.keyId!==scope.keyId||adopted.keyEpoch!==scope.keyEpoch||adopted.recoveryFingerprint!==scope.recoveryFingerprint)return null;
      scope=adopted;
    }
    const p=requirePolicy(store,scope),existing=store.get<RecordValue>(objectKey(scope));
    if(!existing)return null;
    if(!equal(existing.scope,scope))throw deny();
    const bytes=opaqueDecode(existing);
    if(await sha(bytes)!==scope.envelopeSHA256)throw deny();
    requirePolicy(store,scope,p.revision);
    return bytes;
  }
  // Metadata-only capability for trusted chunk or delta authority. It checks
  // exact policy, recipient public hash, purpose, key epoch, opaque digest and
  // liveness; it returns no ciphertext or key material. Each use rechecks
  // current state; do not cache readiness across revocation/policy changes.
  // Internal ciphertext-only read after the private DO has independently
  // verified an exact signed workspace restore permit. No device or named
  // public-facing publisher/recipient RPC has access to this method.
  async function readWorkspaceCustody(raw:unknown){
    const scope=parseEnvelopeScope(raw);if(scope.purpose!=="workspace-recovery")throw deny();
    const p=requirePolicy(store,scope);
    const existing=store.get<RecordValue>(objectKey(scope));if(!existing||!equal(existing.scope,scope))throw deny();
    const bytes=opaqueDecode(existing);if(await sha(bytes)!==scope.envelopeSHA256)throw deny();
    await checkLive(scope);requirePolicy(store,scope,p.revision);
    return bytes;
  }
  async function committed(raw:unknown) {
    const scope=parseEnvelopeScope(raw);
    const p=requirePolicy(store,scope);
    const existing=store.get<RecordValue>(objectKey(scope));
    if(!existing||!equal(existing.scope,scope))return false;
    if(await sha(opaqueDecode(existing))!==scope.envelopeSHA256)throw deny();
    await checkLive(scope);
    requirePolicy(store,scope,p.revision);
    return true;
  }
  // Private immutable mirror write eligibility, not a read authorization.
  // The exact committed scope remains readable during a freeze, but no new
  // old ciphertext PUT may be authorized. No generic access to staged rows.
  async function mirrorWritable(raw:unknown):Promise<boolean>{
    try{
      const scope=parseEnvelopeScope(raw),p=requirePolicy(store,scope);
      if(store.get<Freeze>(freezeKey(scope))||!await committed(scope))return false;
      return store.atomic(tx=>{requirePolicy(tx,scope,p.revision);
          return !tx.get<Freeze>(freezeKey(scope));
          });
    }catch{return false;}
  }
  async function resolveCommitted(raw:unknown):Promise<EnvelopeScope|null>{
    const keys=["purpose","workspace","dataset","sender","receiver","keyId","keyEpoch"];
    if(raw===null||typeof raw!=="object"||Array.isArray(raw)||Object.keys(raw).length!==keys.length||
         !keys.every(k=>Object.hasOwn(raw,k)))throw deny();
    const query=parseEnvelopeScope({...raw,recoveryFingerprint:"0".repeat(64),envelopeSHA256:"0".repeat(64)});
    const p=store.get<Policy>(policyKey(query));
    if(!p?.enabled||p.scope.keyId!==query.keyId||p.scope.keyEpoch!==query.keyEpoch)throw deny();
    return await committed(p.scope)?p.scope:null;
  }
  // Private staging does not use the legacy tuple policy or opaque key. No
  // existing publication/read/readiness path can discover a staged lineage.
  // A future same-authority activation consumes this exact immutable stage.
  async function checkedApproval(raw:unknown):Promise<SignedRebaselineApproval>{
    if(!verifyCurrentRebaselineApproval)throw deny();
    const a=await verifyCurrentRebaselineApproval(raw);
    if(!a||!exact(raw,a))throw deny();
    const p=canonicalRebaselineProposal(a.proposal,a.proposal.workspace,Math.floor(now()/1000));
    if(a.witness.proposalSHA256!==await rebaselineProposalSHA256(p)||
       p.workspaceRecoveryFingerprint!==workspaceRecoveryFingerprint||
       p.target.sourceRecoveryFingerprint===p.workspaceRecoveryFingerprint)throw deny();
    return JSON.parse(JSON.stringify(a)) as SignedRebaselineApproval;
  }
  function priorPolicies(tx:Store,a:SignedRebaselineApproval){
    const p=a.proposal,{local,custody,delta:targetDelta}=stagedScopes(a);
    const c=p.prior.physicalChain;
    const deltaQuery=parseEnvelopeScope({purpose:"delta",workspace:c.workspace,dataset:c.dataset,sender:c.sender,receiver:c.receiver,
      keyId:c.keyId,keyEpoch:c.keyEpoch,recoveryFingerprint:local.recoveryFingerprint,envelopeSHA256:"0".repeat(64)});
    const oldLocal=tx.get<Policy>(policyKey(local)),oldCustody=tx.get<Policy>(policyKey(custody)),oldDelta=
      tx.get<Policy>(policyKey(deltaQuery));
    if(!oldLocal?.enabled||!oldCustody?.enabled||!oldDelta?.enabled||
       oldLocal.scope.keyId!==p.prior.baselineKeyId||oldLocal.scope.keyEpoch!==p.prior.baselineKeyEpoch||
       oldCustody.scope.keyId!==p.prior.baselineKeyId||oldCustody.scope.keyEpoch!==p.prior.baselineKeyEpoch||
       oldLocal.scope.recoveryFingerprint!==local.recoveryFingerprint||oldCustody.scope.recoveryFingerprint!==custody.recoveryFingerprint||
       !equal(oldDelta.scope,{...deltaQuery,envelopeSHA256:oldDelta.scope.envelopeSHA256})||
       [oldLocal.scope.envelopeSHA256,oldCustody.scope.envelopeSHA256,oldDelta.scope.envelopeSHA256].some(digest=>
         [local,custody,targetDelta].some(s=>digest===s.envelopeSHA256)))throw deny();
    requirePolicy(tx,oldLocal.scope,oldLocal.revision);
    requirePolicy(tx,oldCustody.scope,oldCustody.revision);
    requirePolicy(tx,oldDelta.scope,oldDelta.revision);
    const original=tx.get<RecordValue>(objectKey(oldLocal.scope)),mirror=
      tx.get<RecordValue>(objectKey(oldCustody.scope)),delta=tx.get<RecordValue>(objectKey(oldDelta.scope));
    if(!original||!equal(original.scope,oldLocal.scope)||!mirror||!equal(mirror.scope,oldCustody.scope)||!delta||
      !equal(delta.scope,oldDelta.scope))throw deny();
    return {oldLocal,oldCustody,oldDelta};
  }
  function storedStage(tx:Store,a:SignedRebaselineApproval,expectedDigest?:string):RebaselineStage {
    const row=tx.get<RebaselineStage>(stageKey(a));
    if(!row||typeof row.approvalSHA256!=="string"||!/^[a-f0-9]{64}$/u.test(row.approvalSHA256)||
      expectedDigest!==undefined&&row.approvalSHA256!==expectedDigest||
      !exact(row.approval,a)||!exact({local:row.local,custody:row.custody,delta:row.delta},stagedScopes(a)))throw deny();
    return row;
  }
  function requireStage(tx:Store,a:SignedRebaselineApproval,expectedDigest?:string):RebaselineStage {
    if(a.proposal.expiresAt<=Math.floor(now()/1000)||tx.get<Settlement>(settlementKey(a)))throw deny();
    const row=storedStage(tx,a,expectedDigest),prior=priorPolicies(tx,a);
    if(!row||typeof row.approvalSHA256!=="string"||!/^[a-f0-9]{64}$/u.test(row.approvalSHA256)||
       expectedDigest!==undefined&&row.approvalSHA256!==expectedDigest||
       !exact(row,{approval:a,approvalSHA256:row.approvalSHA256,...stagedScopes(a),...prior}))throw deny();
    return row;
  }
  function exactStageScope(row:RebaselineStage,raw:unknown):EnvelopeScope {
    const scope=parseEnvelopeScope(raw);
    if(!equal(scope,row.local)&&!equal(scope,row.custody)&&!equal(scope,row.delta))throw deny();
    return scope;
  }
  async function stageRebaseline(rawApproval:unknown) {
    // Each refusal keeps the registry's denial and adds a fixed stage code so
    // the staging job can persist why it failed (no request data).
    const a=await denyAs("stage_approval_not_current",()=>checkedApproval(rawApproval)),approvalSHA256=
      await signedApprovalSHA256(a),scopes=await denyAs("stage_scope_invalid",()=>stagedScopes(a)),
      prior=await denyAs("stage_prior_policy",()=>priorPolicies(store,a));
    // Cheap local policy checks do not replace independent current evidence or
    // verification of the old opaque rows before admitting the stage.
    if(!await committed(prior.oldLocal.scope))throw denyStage("stage_prior_local_uncommitted");
    if(!await committed(prior.oldCustody.scope))throw denyStage("stage_prior_custody_uncommitted");
    if(!await committed(prior.oldDelta.scope))throw denyStage("stage_prior_delta_uncommitted");
    await denyAs("stage_approval_not_current",()=>checkedApproval(a));
    await denyAs("stage_source_not_live",()=>checkLive(scopes.local));
    return store.atomic(tx=>{
      if(a.proposal.expiresAt<=Math.floor(now()/1000))throw denyStage("stage_expired");
      if(tx.get<Settlement>(settlementKey(a)))throw denyStage("stage_settled");
      let current;
      try{current=priorPolicies(tx,a);}catch{throw denyStage("stage_prior_policy_changed");}
      if(!exact(current,prior))throw denyStage("stage_prior_policy_changed");
      const row={approval:a,approvalSHA256,...scopes,...prior};
      const existing=tx.get<RebaselineStage>(stageKey(a));
      if(existing&&!exact(existing,row))throw denyStage("stage_record_mismatch");
      if(!existing)tx.put(stageKey(a),row);
      return {operationId:a.proposal.operationId,proposalSHA256:a.witness.proposalSHA256,local:scopes.local,
          custody:scopes.custody,delta:scopes.delta,created:!existing};
    });
  }
  // Cheap exact readback of an already admitted stage: local rows only, no
  // owner verifier, provider read or liveness RPC. Never an authorization;
  // stageRebaseline admitted this exact signed approval with every check and
  // each later publish/commit step re-verifies it in full.
  async function rebaselineStaged(rawApproval:unknown):Promise<boolean>{
    try{
      if(!rawApproval||typeof rawApproval!=="object"||Array.isArray(rawApproval))return false;
      const a=rawApproval as SignedRebaselineApproval,digest=await signedApprovalSHA256(a);
      return store.atomic(tx=>{requireStage(tx,a,digest);
          return true;});
    }catch{return false;}
  }
  function stagedRecord(tx:Store,a:SignedRebaselineApproval,scope:EnvelopeScope) {
    const row=tx.get<RecordValue>(stageObjectKey(a,scope));
    if(row&&!equal(row.scope,scope))throw deny();
    return row;
  }
  async function verifiedStagedRecord(a:SignedRebaselineApproval,scope:EnvelopeScope){
    const row=stagedRecord(store,a,scope);
    if(row&&await sha(opaqueDecode(row))!==scope.envelopeSHA256)throw deny();
    return row;
  }
  async function publishRebaseline(rawApproval:unknown,rawScope:unknown,ciphertext:Uint8Array,credential:unknown) {
    if(!(ciphertext instanceof Uint8Array)||ciphertext.length<KEY_ENVELOPE_MIN||ciphertext.length>KEY_ENVELOPE_LIMIT)throw deny();
    const bytes=Uint8Array.from(ciphertext);
    const a=await checkedApproval(rawApproval),stage=requireStage(store,a,await signedApprovalSHA256(a)),scope=
      exactStageScope(stage,rawScope);
    // The proof is distinct from ordinary envelope publication and binds this
    // exact independently signed operation; the caller cannot supply lineage.
    const intent=JSON.stringify({action:"store_rebaseline_key_envelope",workspace:scope.workspace,actor_node:scope.sender,
      operationId:a.proposal.operationId,proposalSHA256:a.witness.proposalSHA256,purpose:scope.purpose,dataset:scope.dataset,
      sender:scope.sender,receiver:scope.receiver,keyId:scope.keyId,keyEpoch:scope.keyEpoch,recoveryFingerprint:
        scope.recoveryFingerprint,envelopeSHA256:scope.envelopeSHA256});
    if(await authenticate(scope.workspace,scope.sender,intent,credential)!==true||await sha(bytes)!==scope.envelopeSHA256)throw deny();
    const source=scope.purpose==="workspace-recovery"?await verifiedStagedRecord(a,stage.local):undefined;
    if(scope.purpose==="workspace-recovery"&&!source)throw deny();
    await checkedApproval(a);
    await checkLive(scope);
    return store.atomic(tx=>{
      requireStage(tx,a,stage.approvalSHA256);
      if(source&&!exact(stagedRecord(tx,a,stage.local),source))throw deny();
      const existing=stagedRecord(tx,a,scope),encoded=opaqueEncode(bytes);
      if(existing){
        if(existing.length!==bytes.length||existing.ciphertext!==encoded)throw deny();
        return {envelopeSHA256:scope.envelopeSHA256,stored:true,created:false};
      }
      tx.put(stageObjectKey(a,scope),{scope,ciphertext:encoded,length:bytes.length});
      return {envelopeSHA256:scope.envelopeSHA256,stored:true,created:true};
    });
  }
  // Private RKMS-only staged custody read for the independently approved
  // detached validator. Never expose through generic recipient/readiness RPC.
  // The caller must additionally verify exact staged receipt and enrolled
  // validator identity; no legacy tuple or previously active key fallback.
  async function readRebaselineWorkspaceCustody(rawApproval:unknown,rawScope:unknown){
    const a=await checkedApproval(rawApproval),stage=requireStage(store,a,await signedApprovalSHA256(a));
    const scope=exactStageScope(stage,rawScope);
    if(scope.purpose!=="workspace-recovery"||!equal(scope,stage.custody))throw deny();
    const [row,source]=await Promise.all([verifiedStagedRecord(a,scope),verifiedStagedRecord(a,stage.local)]);
    if(!row||!source)throw deny();
    const bytes=opaqueDecode(row);
    try{
      await checkedApproval(a);
      await checkLive(scope);
      if(await live(a.proposal.workspace,a.proposal.validator.nodeId)!==true)throw deny();
      return store.atomic(tx=>{
        requireStage(tx,a,stage.approvalSHA256);
        if(!exact(stagedRecord(tx,a,scope),row)||!exact(stagedRecord(tx,a,stage.local),source))throw deny();
        return bytes;
      });
    }catch(e){bytes.fill(0);
        throw e;}
  }
  // Exact approval-scoped readiness metadata; no generic staged ciphertext access.
  async function committedStaged(a:SignedRebaselineApproval,stage:RebaselineStage,scope:EnvelopeScope){
    const row=await verifiedStagedRecord(a,scope);
    const source=scope.purpose==="workspace-recovery"?await verifiedStagedRecord(a,stage.local):undefined;
    if(scope.purpose==="workspace-recovery"&&!source)throw deny();
    await checkedApproval(a);
    await checkLive(scope);
    return store.atomic(tx=>{
      requireStage(tx,a,stage.approvalSHA256);
      if(!exact(stagedRecord(tx,a,scope),row)||source&&!exact(stagedRecord(tx,a,stage.local),source))throw deny();
      return !!row;
    });
  }
  async function rebaselineCommitted(rawApproval:unknown,rawScope:unknown) {
    const a=await checkedApproval(rawApproval),stage=requireStage(store,a,await signedApprovalSHA256(a)),scope=
      exactStageScope(stage,rawScope);
    return committedStaged(a,stage,scope);
  }
  async function resolveRebaselineCommitted(rawApproval:unknown,raw:unknown):Promise<EnvelopeScope|null>{
    const keys=["purpose","workspace","dataset","sender","receiver","keyId","keyEpoch"];
    if(!raw||typeof raw!=="object"||Array.isArray(raw)||Object.keys(raw).length!==keys.length||!keys.every(k=>
      Object.hasOwn(raw,k)))throw deny();
    const query=parseEnvelopeScope({...raw,recoveryFingerprint:"0".repeat(64),envelopeSHA256:"0".repeat(64)});
    const a=await checkedApproval(rawApproval),stage=requireStage(store,a,await signedApprovalSHA256(a));
    const scope=[stage.local,stage.custody,stage.delta].find(s=>keys.every(k=>
      s[k as keyof EnvelopeScope]===query[k as keyof EnvelopeScope]));
    if(!scope)throw deny();
    return await committedStaged(a,stage,scope)?scope:null;
  }
  // Lightweight same-store fence for already staged chunk leases. It is not
  // owner authorization, device liveness, R2 evidence or a promotion grant.
  // No caller-supplied old scope or mutable lineage; the verified immutable
  // approval and all three old policy revisions were pinned during staging.
  // The caller still checks existing proof/liveness and fully re-verifies the
  // approval and provider evidence at begin/commit, not each chunk.
  function rebaselineStageFence(rawApproval:unknown):boolean {
    try {
      if(!rawApproval||typeof rawApproval!=="object"||Array.isArray(rawApproval))return false;
      return store.atomic(tx=>{
        const a=rawApproval as SignedRebaselineApproval,stage=requireStage(tx,a);
        const local=stagedRecord(tx,a,stage.local),custody=stagedRecord(tx,a,stage.custody),delta=stagedRecord(tx,a,stage.delta);
        if(!local||!custody||!delta)return false;
        // Decode bounded immutable records to reject malformed persisted data;
        // full ciphertext digest verification remains begin/commit work.
        opaqueDecode(local);
          opaqueDecode(custody);
          opaqueDecode(delta);
        return true;
      });
    } catch { return false; }
  }
  function verifyFrozen(tx:Store,a:SignedRebaselineApproval,stage:RebaselineStage,freezeSHA256:string){
    if(typeof freezeSHA256!=="string"||!/^[a-f0-9]{64}$/u.test(freezeSHA256))throw deny();
    const freeze=freezeValue(a,stage,freezeSHA256);
    for(const prior of [stage.oldLocal,stage.oldCustody,stage.oldDelta])
      if(!exact(tx.get<Freeze>(freezeKey(prior.scope)),freeze))throw deny();
    return freeze;
  }
  // One exact approval, independently verified immutable ciphertext mirrors,
  // and atomic old policy/opaque record fence. Freeze must precede the
  // physical CAS; it prevents old envelope mutation in the cross-DO gap.
  async function freezeRebaseline(rawApproval:unknown){
    if(!verifyRebaselineReplica)throw deny();
    const a=await checkedApproval(rawApproval),stage=requireStage(store,a,await signedApprovalSHA256(a));
    const scopes=[stage.local,stage.custody,stage.delta];
    const rows=await Promise.all(scopes.map(s=>verifiedStagedRecord(a,s)));
    if(rows.some(r=>!r))throw deny();
    if(!(await Promise.all(scopes.map(s=>verifyRebaselineReplica(a,s)))).every(v=>v===true))throw deny();
    await checkedApproval(a);
    const freezeSHA256=await sha(new TextEncoder().encode(JSON.stringify({
      approvalSHA256:stage.approvalSHA256,operationId:a.proposal.operationId,proposalSHA256:
        a.witness.proposalSHA256,expiresAt:a.proposal.expiresAt,
      oldLocal:stage.oldLocal,oldCustody:stage.oldCustody,oldDelta:stage.oldDelta,local:stage.local,custody:stage.custody,delta:stage.delta,
    })));
    await checkLive(stage.local);
    return store.atomic(tx=>{
      requireStage(tx,a,stage.approvalSHA256);
      if(scopes.some((s,i)=>!exact(stagedRecord(tx,a,s),rows[i])))throw deny();
      const freeze=freezeValue(a,stage,freezeSHA256);
      const keys=[stage.oldLocal,stage.oldCustody,stage.oldDelta].map(p=>freezeKey(p.scope));
      const existing=keys.map(k=>tx.get<Freeze>(k));
      if(existing.some(Boolean)){
        if(!existing.every(v=>exact(v,freeze)))throw deny();
        return {operationId:freeze.operationId,proposalSHA256:freeze.proposalSHA256,freezeSHA256,created:false};
      }
      for(const k of keys)tx.put(k,freeze);
      return {operationId:freeze.operationId,proposalSHA256:freeze.proposalSHA256,freezeSHA256,created:true};
    });
  }
  // Same-store lightweight authoritative CAS fence. Device proof and live
  // checks remain independent; this is not a signed activation receipt.
  function rebaselineActivationFence(rawApproval:unknown,freezeSHA256:string):boolean{
    try{
      if(!rawApproval||typeof rawApproval!=="object"||Array.isArray(rawApproval))return false;
      return store.atomic(tx=>{
        const a=rawApproval as SignedRebaselineApproval,stage=requireStage(tx,a);
        verifyFrozen(tx,a,stage,freezeSHA256);
        for(const scope of [stage.local,stage.custody,stage.delta]){
          const row=stagedRecord(tx,a,scope);
            if(!row)return false;
          opaqueDecode(row);
        }
        return true;
      });
    }catch{return false;}
  }
  // Immutable freeze metadata for the authoritative no-CAS abort signer.
  // Unlike the activation fence this can observe a revoked/expired stage;
  // it grants no write/read/activation or release permission by itself.
  function rebaselineFreezeRecorded(rawApproval:unknown,freezeSHA256:string):boolean{
    try{
      if(!rawApproval||typeof rawApproval!=="object"||Array.isArray(rawApproval))return false;
      return store.atomic(tx=>{
        const a=rawApproval as SignedRebaselineApproval;
        if(tx.get<Settlement>(settlementKey(a)))return false;
        verifyFrozen(tx,a,storedStage(tx,a),freezeSHA256);
        return true;
      });
    }catch{return false;}
  }
  function retainedRebaselineFreeze(rawApproval:unknown){
    try{
      if(!rawApproval||typeof rawApproval!=="object"||Array.isArray(rawApproval))return null;
      return store.atomic(tx=>{
        const a=rawApproval as SignedRebaselineApproval;
        if(tx.get<Settlement>(settlementKey(a)))return null;
        const stage=storedStage(tx,a),f=tx.get<Freeze>(freezeKey(stage.oldLocal.scope));
        if(!f||!f.freezeSHA256)return null;
        return verifyFrozen(tx,a,stage,f.freezeSHA256).freezeSHA256;
      });
    }catch{return null;}
  }
  // Called after the authoritative physical CAS (commit) or exact durable
  // no-CAS settlement (abort). No interpretation of wall-clock expiry as an
  // abort. A committed receipt remains consumable after approval expiry,
  // only if the independently verified decision was within its window.
  async function settleRebaseline(rawApproval:unknown,rawReceipt:unknown){
    if(!verifyRebaselineActivation||!rawApproval||typeof rawApproval!=="object"||Array.isArray(rawApproval))throw deny();
    const a=structuredClone(rawApproval) as SignedRebaselineApproval,stage=storedStage(store,a,await signedApprovalSHA256(a));
    const verify=async()=> {
      const receipt=await verifyRebaselineActivation(rawReceipt,a);
      if(!receipt||!exact(rawReceipt,receipt)||!exact(receipt.body,canonicalRebaselineActivationBody(receipt.body,
        a,Math.floor(now()/1000))))throw deny();
      return structuredClone(receipt);
    };
    const receipt=await verify(),settlement={approvalSHA256:stage.approvalSHA256,receipt};
    const isCommit=receipt.body.decision==="commit",freezeSHA256=receipt.body.freezeSHA256;
    // Exact retries after successful settlement do not mutate old/new rows.
    // A second different receipt, an aborted stage, or a revoked current
    // target must not reopen an already settled operation.
    const already=store.get<Settlement>(settlementKey(a));
    if(already&&!exact(already,settlement))throw deny();
    if(already){
      if(isCommit){await checkLive(stage.local);
          if(await live(a.proposal.workspace,a.proposal.validator.nodeId)!==true)throw deny();}
      return store.atomic(tx=>{
        if(!exact(tx.get<Settlement>(settlementKey(a)),settlement))throw deny();
        if(isCommit)for(const scope of [stage.local,stage.custody,stage.delta])requirePolicy(tx,scope);
        return {decision:receipt.body.decision,created:false};
      });
    }
    verifyFrozen(store,a,stage,freezeSHA256);
    const scopes=[stage.local,stage.custody,stage.delta],old=[stage.oldLocal,stage.oldCustody,stage.oldDelta];
    const rows=isCommit?await Promise.all(scopes.map(s=>verifiedStagedRecord(a,s))):[];
    if(isCommit&&rows.some(r=>!r))throw deny();
    if(!exact(await verify(),receipt))throw deny();
    if(isCommit){await checkLive(stage.local);
        if(await live(a.proposal.workspace,a.proposal.validator.nodeId)!==true)throw deny();}
    return store.atomic(tx=>{
      const concurrent=tx.get<Settlement>(settlementKey(a));
      if(concurrent){
        if(!exact(concurrent,settlement))throw deny();
        if(isCommit)for(const scope of scopes)requirePolicy(tx,scope);
        return {decision:receipt.body.decision,created:false};
      }
      if(!exact(storedStage(tx,a,stage.approvalSHA256),stage))throw deny();
      verifyFrozen(tx,a,stage,freezeSHA256);
      if(isCommit){
        // Old live policy revisions and exact committed rows must still
        // match the frozen stage. Revocation racing CAS fails closed.
        if(!exact(priorPolicies(tx,a),{oldLocal:stage.oldLocal,oldCustody:stage.oldCustody,oldDelta:stage.oldDelta})||
          old.some(p=>p.revision>=Number.MAX_SAFE_INTEGER)||
          scopes.some((s,i)=>!exact(stagedRecord(tx,a,s),rows[i])||tx.get<RecordValue>(objectKey(s))||
            tx.get<Archive>(archiveKey(old[i].scope))))throw deny();
        for(let i=0;
          i<scopes.length;
          i++){
          const p=old[i],scope=scopes[i];
          tx.put(archiveKey(p.scope),{stage:stageKey(a),settlement:settlementKey(a),policy:p} satisfies Archive);
          tx.put(objectKey(scope),rows[i]);
          tx.put(policyKey(scope),{scope,enabled:true,revision:p.revision+1} satisfies Policy);
        }
      }
      // Abort only removes exact frozen pointers; disabled old policy stays
      // disabled. Both commit and abort permanently seal this stage.
      for(const p of old)tx.remove(freezeKey(p.scope));
      tx.put(settlementKey(a),settlement);
      return {decision:receipt.body.decision,created:true};
    });
  }
  // Read-only evidence of finalized envelope activation. The physical CAS
  // can complete its own transition only when this exact durable settlement
  // and all three current committed new scopes are independently verified.
  // It never implicitly settles a pending receipt or mutates a policy.
  async function rebaselineSettlementVerified(rawApproval:unknown,rawReceipt:unknown):Promise<boolean>{
    try{
      if(!verifyRebaselineActivation||!rawApproval||typeof rawApproval!=="object"||Array.isArray(rawApproval))return false;
      const a=structuredClone(rawApproval) as SignedRebaselineApproval,stage=storedStage(store,a,await signedApprovalSHA256(a));
      const settlement=store.get<Settlement>(settlementKey(a));
      if(!settlement||settlement.approvalSHA256!==stage.approvalSHA256||
        settlement.receipt.body.decision!=="commit"||!exact(settlement.receipt,rawReceipt))return false;
      const receipt=await verifyRebaselineActivation(rawReceipt,a);
      if(!receipt||!exact(receipt,settlement.receipt)||!exact(receipt.body,
        canonicalRebaselineActivationBody(receipt.body,a,Math.floor(now()/1000))))return false;
      const scopes=[stage.local,stage.custody,stage.delta],old=[stage.oldLocal,stage.oldCustody,stage.oldDelta];
      const rows=scopes.map((scope,i)=>{
        requirePolicy(store,scope,old[i].revision+1);
        const row=store.get<RecordValue>(objectKey(scope));
        if(!row||!equal(row.scope,scope))throw deny();
        return row;
      });
      if(!(await Promise.all(rows.map((r,i)=>sha(opaqueDecode(r)).then(h=>h===scopes[i].envelopeSHA256)))).every(Boolean))return false;
      await checkLive(stage.local);
      if(await live(a.proposal.workspace,a.proposal.validator.nodeId)!==true)return false;
      return store.atomic(tx=>{
        if(!exact(tx.get<Settlement>(settlementKey(a)),settlement)||!exact(storedStage(tx,a,stage.approvalSHA256),stage))return false;
        return scopes.every((scope,i)=>!!requirePolicy(tx,scope,old[i].revision+1)&&exact(tx.get<RecordValue>(objectKey(scope)),rows[i]));
      });
    }catch{return false;}
  }
  // This historical custody path is reachable only by the existing private
  // readWorkspaceRestore DO method AFTER verifying its exact signed permit.
  // No machine-read/readiness/replica lookup falls back to archives.
  function matchPriorRestore(stage:RebaselineStage,scope:EnvelopeScope,i:JoinRestoreIntent){
    const p=stage.approval.proposal,prior=p.prior;
    if(i.workspace!==p.workspace||i.sourceNode!==p.sourceNode||i.dataset!==p.dataset||i.graphId!==p.graphId||
      i.manifestDigest!==prior.baselineManifestSHA256||i.receiptDigest!==prior.baselineCurrentReceiptSHA256||
      i.generation!==1||i.keyEpoch!==prior.baselineKeyEpoch||i.policyEpoch!==prior.baselinePolicyEpoch||
      i.sourceRecoveryFingerprint!==stage.oldLocal.scope.recoveryFingerprint)throw deny();
    const custody=stage.oldCustody.scope;
    if((scope.purpose==="workspace-recovery"||i.workspaceRecoveryFingerprint!==undefined)&&
      (i.workspaceRecoveryKeyId!==custody.keyId||i.workspaceRecoveryFingerprint!==custody.recoveryFingerprint||
       i.workspaceRecoveryEnvelopeSHA256!==custody.envelopeSHA256))throw deny();
  }
  // Between the same-authority CAS and envelope finalization the old tuples
  // are still frozen and readable. Only the exact verified durable commit
  // receipt can bridge this interval for an existing historical Join permit.
  function pendingArchivedRestore(tx:Store,stage:RebaselineStage,scope:EnvelopeScope,i:JoinRestoreIntent,receipt:
    SignedRebaselineActivation){
    const a=stage.approval;
    if(tx.get<Settlement>(settlementKey(a))||!exact(storedStage(tx,a,stage.approvalSHA256),stage)||
      !equal(stage.oldLocal.scope,scope)||stage.oldCustody.scope.recoveryFingerprint!==workspaceRecoveryFingerprint||
      receipt.body.decision!=="commit"||!exact(priorPolicies(tx,a),{oldLocal:stage.oldLocal,oldCustody:
          stage.oldCustody,oldDelta:stage.oldDelta}))throw deny();
    verifyFrozen(tx,a,stage,receipt.body.freezeSHA256);
    matchPriorRestore(stage,scope,i);
    const value=tx.get<RecordValue>(objectKey(scope)),custody=tx.get<RecordValue>(objectKey(stage.oldCustody.scope));
    if(!value||!custody||!equal(value.scope,scope)||!equal(custody.scope,stage.oldCustody.scope))throw deny();
    return {stage,value,custody};
  }
  function archivedRestore(tx:Store,scope:EnvelopeScope,i:JoinRestoreIntent){
    const archive=tx.get<Archive>(archiveKey(scope));
    if(!archive?.policy.enabled||!equal(archive.policy.scope,scope)||
      !["snapshot","workspace-recovery"].includes(scope.purpose))throw deny();
    const stage=tx.get<RebaselineStage>(archive.stage),settlement=tx.get<Settlement>(archive.settlement);
    if(!stage||!settlement||settlement.approvalSHA256!==stage.approvalSHA256||settlement.receipt.body.decision!=="commit"||
      archive.stage!==stageKey(stage.approval)||archive.settlement!==settlementKey(stage.approval)||
      !(equal(stage.oldCustody.scope,scope)||equal(stage.oldLocal.scope,scope))||
      stage.oldCustody.scope.recoveryFingerprint!==workspaceRecoveryFingerprint)throw deny();
    matchPriorRestore(stage,scope,i);
    const old=[stage.oldLocal,stage.oldCustody,stage.oldDelta];
    for(const original of old){
      const ar=tx.get<Archive>(archiveKey(original.scope)),obj=tx.get<RecordValue>(objectKey(original.scope));
      if(!ar||!exact(ar,{stage:archive.stage,settlement:archive.settlement,policy:original})||!obj||
        !equal(obj.scope,original.scope))throw deny();
    }
    const value=tx.get<RecordValue>(objectKey(scope))!;
    return {archive,stage,settlement,value};
  }
  // Metadata-only exact prior source scope for an EXISTING independently
  // approved Join permit. The private Join authority must verify its durable
  // permit row and signature before calling this method; no generic lookup.
  async function archivedEnvelopeEvidence(i:JoinRestoreIntent,raw:unknown,rawCommitReceipt?:unknown):Promise<boolean>{
    try{
      const scope=parseEnvelopeScope(raw),pinned=structuredClone(i);
      if(scope.purpose!=="snapshot"||!Number.isSafeInteger(pinned.expiresAt)||pinned.expiresAt<=now())return false;
      if(!store.get<Archive>(archiveKey(scope))){
        const freeze=store.get<Freeze>(freezeKey(scope)),stage=freeze&&store.get<RebaselineStage>(freeze.stage);
        if(!freeze||!stage||!rawCommitReceipt||!verifyRebaselineActivation)return false;
        const receipt=await verifyRebaselineActivation(rawCommitReceipt,stage.approval);
        if(!receipt||!exact(receipt,rawCommitReceipt)||!exact(receipt.body,
          canonicalRebaselineActivationBody(receipt.body,stage.approval,Math.floor(now()/1000)))||
          receipt.body.decision!=="commit"||receipt.body.freezeSHA256!==freeze.freezeSHA256)return false;
        const pending=pendingArchivedRestore(store,stage,scope,pinned,receipt);
        if(await sha(opaqueDecode(pending.value))!==scope.envelopeSHA256||
          pinned.workspaceRecoveryFingerprint!==undefined&&
            await sha(opaqueDecode(pending.custody))!==stage.oldCustody.scope.envelopeSHA256)return false;
        await checkLive(scope);
        if(await live(scope.workspace,pinned.recipientNode)!==true||pinned.expiresAt<=now())return false;
        return store.atomic(tx=>exact(pendingArchivedRestore(tx,stage,scope,pinned,receipt),pending));
      }
      const prior=archivedRestore(store,scope,pinned),custody=prior.stage.oldCustody.scope;
      if(rawCommitReceipt!==undefined&&!exact(rawCommitReceipt,prior.settlement.receipt))return false;
      if(await sha(opaqueDecode(prior.value))!==scope.envelopeSHA256)return false;
      const mirror=pinned.workspaceRecoveryFingerprint!==undefined?archivedRestore(store,custody,pinned):undefined;
      if(mirror&&await sha(opaqueDecode(mirror.value))!==custody.envelopeSHA256)return false;
      await checkLive(scope);
      if(await live(scope.workspace,pinned.recipientNode)!==true||pinned.expiresAt<=now())return false;
      return store.atomic(tx=>exact(archivedRestore(tx,scope,pinned),prior)&&(!mirror||exact(archivedRestore(tx,custody,pinned),mirror)));
    }catch{return false;}
  }
  async function readWorkspaceCustodyForRestore(raw:unknown,i:JoinRestoreIntent){
    const scope=parseEnvelopeScope(raw);
    if(scope.purpose!=="workspace-recovery")throw deny();
    const current=store.get<Policy>(policyKey(scope));
    if(current&&equal(current.scope,scope))return readWorkspaceCustody(scope);
    if(!Number.isSafeInteger(i.expiresAt)||i.expiresAt<=now())throw deny();
    const pinned=structuredClone(i),prior=archivedRestore(store,scope,pinned),bytes=opaqueDecode(prior.value);
    if(await sha(bytes)!==scope.envelopeSHA256)throw deny();
    await checkLive(scope);
    if(await live(scope.workspace,pinned.recipientNode)!==true||pinned.expiresAt<=now())throw deny();
    return store.atomic(tx=>{
      if(!exact(archivedRestore(tx,scope,pinned),prior))throw deny();
      return bytes;
    });
  }
  return {initialApproved,setPolicy,publish,read,readMirror,committed,mirrorWritable,resolveCommitted,readWorkspaceCustody,workspaceDepositPolicyState,
    stageRebaseline,rebaselineStaged,publishRebaseline,readRebaselineWorkspaceCustody,rebaselineCommitted,
      resolveRebaselineCommitted,rebaselineStageFence,freezeRebaseline,rebaselineActivationFence,
      rebaselineFreezeRecorded,retainedRebaselineFreeze,settleRebaseline,rebaselineSettlementVerified,
      readWorkspaceCustodyForRestore,archivedEnvelopeEvidence};
}
