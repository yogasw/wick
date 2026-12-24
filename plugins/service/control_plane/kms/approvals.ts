// Authorization state and bounded opaque encrypted bundles only; no raw key material.
import {managementFingerprintToKMS} from "./session-proof.ts";
import type {ExchangeBinding,PublicP256JWK} from "./session-proof.ts";
const RESOURCE_ID = /^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$/u;
const SHA256 = /^[a-f0-9]{64}$/u;
const MAX_TTL = 2 * 60_000;
const MAX_WINDOW = 32;
// Standing authorization is bounded independently from the short exchange.
export const MAX_UNLOCK_POLICY_TTL = 7 * 86400_000;
const MAX_POLICY_SESSIONS = 128;
const SCOPES = new Set(["core", "secure_exchange", "sync"]);

export type Scope = "core" | "secure_exchange" | "sync";
export type Role = "owner" | "node";

// Built by the gateway from verified server-side identities, never from
// caller input. Inputs arriving over RPC are still untrusted shapes.
export interface Actor {
  role: Role;
  workspace: string;
  subject: string;
  recipient?: string;
}

export interface Binding {
  scope: Scope;
  bundle: string;
  recipient: string;
  session: string;
}

interface WindowEntry {
  id: string;
  expiresAt: number;
}

export interface NodeRecord {
  recipient?: string;
  generation: number;
  revoked: boolean;
  permanentlyRevoked?: boolean;
  bundles?: Partial<Record<Scope, string>>;
  // Optional exact workspace key identity pin from the owner's enrollment.
  // Legacy registrations remain manual-only.
  keyPins?: Partial<Record<Scope, UnlockKeyPin>>;
  encryptedBundles?:Partial<Record<UnlockScope,string>>;
  unlockPolicies?: Partial<Record<UnlockScope, UnlockPolicyRecord>>;
  window: WindowEntry[];
}

export type UnlockScope = "core" | "secure_exchange";
export interface UnlockKeyPin { keyId:string; keyEpoch:number }
export interface UnlockPolicyProposal extends UnlockKeyPin {
  workspace:string; node:string; scope:UnlockScope; recipient:string; bundle:string;
  generation:number; mode:"manual"|"auto"; expiresAt:number|null; expectedRevision:number;
}
interface UnlockPolicyRecord extends Omit<UnlockPolicyProposal,"expectedRevision"> {
  revision:number; approvedBy:string; sessions:string[];
}
interface AutoApproval extends UnlockKeyPin { policyRevision:number }

export type RequestStatus = "pending" | "approved" | "denied" | "consumed";

export interface RequestRecord {
  id: string;
  node: string;
  generation: number;
  binding: Binding;
  createdAt: number;
  expiresAt: number;
  status: RequestStatus;
  decidedAt?: number;
  // An auto-approved record remains fenced by the exact owner grant through
  // consume; switching to manual or renewing invalidates stale approvals.
  autoApproval?: AutoApproval;
  routineKeyPin?:UnlockKeyPin;
  signer?:{fingerprint:string;jwk:PublicP256JWK};
  manualApproval?:{owner:string;keyId:string;keyEpoch:number};
  consumedAt?: number;
}

// The subset of Durable Object transactional storage this module uses.
export interface ApprovalTx {
  get<T = unknown>(key: string): Promise<T | undefined>;
  put<T>(key: string, value: T): Promise<void>;
  delete(key: string): Promise<boolean>;
}

export interface ApprovalStore {
  transaction<T>(closure: (tx: ApprovalTx) => Promise<T>): Promise<T>;
}

export type ApprovalInput = Record<string, unknown>;

export class ApprovalError extends Error {
  readonly code: string;

  constructor(code: string) {
    super(code);
    this.code = code;
  }
}

function assert(condition: unknown, code: string): asserts condition {
  if (!condition) throw new ApprovalError(code);
}

function id(value: unknown): string {
  assert(typeof value === "string" && RESOURCE_ID.test(value), "invalid_id");
  return value;
}

function digest(value: unknown): string {
  assert(typeof value === "string" && SHA256.test(value), "invalid_fingerprint");
  return value;
}

function isScope(value: unknown): value is Scope {
  return typeof value === "string" && SCOPES.has(value);
}

function exact(raw:unknown,keys:string[]): raw is Record<string,unknown> {
  return !!raw && typeof raw==="object"&&!Array.isArray(raw)&&
    Object.keys(raw).length===keys.length&&keys.every(k=>Object.hasOwn(raw,k));
}
function positive(value:unknown,code:string):number {
  assert(typeof value==="number"&&Number.isSafeInteger(value)&&value>0&&value<=0xffffffff,code);
  return value;
}
function pin(raw:unknown):UnlockKeyPin {
  assert(exact(raw,["keyId","keyEpoch"]),"invalid_unlock_key");
  return {keyId:digest(raw.keyId),keyEpoch:positive(raw.keyEpoch,"invalid_key_epoch")};
}
function isUnlockScope(value:unknown):value is UnlockScope {
  return value==="core"||value==="secure_exchange";
}
// Shared canonical proposal for the existing owner passkey ceremony and DO.
export function canonicalUnlockPolicy(raw:unknown,workspace:string):UnlockPolicyProposal {
  assert(exact(raw,["workspace","node","scope","recipient","bundle","generation","keyId","keyEpoch","mode","expiresAt","expectedRevision"]),"invalid_unlock_policy");
  assert(raw.workspace===workspace&&isUnlockScope(raw.scope),"invalid_unlock_policy");
  assert(raw.mode==="manual"||raw.mode==="auto","invalid_unlock_policy");
  assert((raw.mode==="manual"&&raw.expiresAt===null)||(raw.mode==="auto"&&typeof raw.expiresAt==="number"&&Number.isSafeInteger(raw.expiresAt)&&raw.expiresAt>0),"invalid_unlock_policy");
  assert(typeof raw.expectedRevision==="number"&&Number.isSafeInteger(raw.expectedRevision)&&raw.expectedRevision>=0&&raw.expectedRevision<Number.MAX_SAFE_INTEGER,"invalid_policy_revision");
  return {workspace:id(workspace),node:id(raw.node),scope:raw.scope,recipient:digest(raw.recipient),bundle:digest(raw.bundle),generation:positive(raw.generation,"invalid_generation"),keyId:digest(raw.keyId),keyEpoch:positive(raw.keyEpoch,"invalid_key_epoch"),mode:raw.mode,expiresAt:raw.expiresAt as number|null,expectedRevision:raw.expectedRevision};
}
export async function unlockPolicyDigest(raw:unknown,workspace:string):Promise<string>{
  const proposal=canonicalUnlockPolicy(raw,workspace);
  const digest=new Uint8Array(await crypto.subtle.digest("SHA-256",new TextEncoder().encode(JSON.stringify(["wick:kms-unlock-policy:v1",proposal]))));
  return Array.from(digest,v=>v.toString(16).padStart(2,"0")).join("");
}
export interface ManualUnlockDecision extends Binding,UnlockKeyPin {workspace:string;node:string;id:string;generation:number;scope:UnlockScope;decision:"approved"|"denied"}
export function canonicalManualUnlock(raw:unknown,workspace:string):ManualUnlockDecision{
  assert(exact(raw,["workspace","node","id","generation","scope","bundle","recipient","session","keyId","keyEpoch","decision"])&&raw.workspace===workspace&&isUnlockScope(raw.scope)&&(raw.decision==="approved"||raw.decision==="denied"),"invalid_unlock_decision");
  return {workspace:id(workspace),node:id(raw.node),id:id(raw.id),generation:positive(raw.generation,"invalid_generation"),scope:raw.scope,bundle:digest(raw.bundle),recipient:digest(raw.recipient),session:digest(raw.session),keyId:digest(raw.keyId),keyEpoch:positive(raw.keyEpoch,"invalid_key_epoch"),decision:raw.decision};
}
export async function manualUnlockDigest(raw:unknown,workspace:string):Promise<string>{
  return shaHex(new TextEncoder().encode(JSON.stringify(["wick:kms-manual-decision:v1",canonicalManualUnlock(raw,workspace)])));
}
const shaHex=async(data:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",Uint8Array.from(data))),x=>x.toString(16).padStart(2,"0")).join("");
function decodeBundle(raw:unknown):Uint8Array{
  assert(typeof raw==="string"&&raw.length>=1515&&raw.length<=5462&&/^[A-Za-z0-9_-]+$/.test(raw),"invalid_encrypted_bundle");
  const b=Uint8Array.from(atob(raw.replace(/-/g,"+").replace(/_/g,"/")+"=".repeat((4-raw.length%4)%4)),x=>x.charCodeAt(0));
  assert(b.length===1200&&btoa(String.fromCharCode(...b)).replace(/\+/g,"-").replace(/\//g,"_").replace(/=+$/,"")===raw,"invalid_encrypted_bundle");
  return b;
}
async function enrolledSigner(raw:unknown,recipient:string):Promise<{fingerprint:string;jwk:PublicP256JWK}>{
 assert(exact(raw,["fingerprint","jwk"])&&managementFingerprintToKMS(raw.fingerprint)===recipient&&exact(raw.jwk,["kty","crv","x","y"]),"invalid_signer");
 const {kty,crv,x,y}=raw.jwk;
 assert(kty==="EC"&&crv==="P-256"&&typeof x==="string"&&typeof y==="string"&&/^[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]$/.test(x)&&/^[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]$/.test(y),"invalid_signer");
 assert(await shaHex(new TextEncoder().encode(JSON.stringify({crv,kty,x,y})))===recipient,"invalid_signer");
 return {fingerprint:raw.fingerprint as string,jwk:{kty,crv,x,y}};
}
export interface RoutineUnlockIntent extends Binding, UnlockKeyPin {
  action:"request_routine_unlock"; workspace:string; actor_node:string; scope:UnlockScope; ttlMs:number;
}
export function canonicalRoutineUnlockIntent(raw:unknown,workspace:string):RoutineUnlockIntent {
  assert(exact(raw,["action","workspace","actor_node","scope","bundle","recipient","session","keyId","keyEpoch","ttlMs"]),"invalid_unlock_request");
  assert(raw.action==="request_routine_unlock"&&raw.workspace===workspace&&isUnlockScope(raw.scope),"invalid_unlock_request");
  assert(typeof raw.ttlMs==="number"&&Number.isSafeInteger(raw.ttlMs)&&raw.ttlMs>0&&raw.ttlMs<=MAX_TTL,"invalid_ttl");
  return {action:"request_routine_unlock",workspace:id(workspace),actor_node:id(raw.actor_node),scope:raw.scope,bundle:digest(raw.bundle),recipient:digest(raw.recipient),session:digest(raw.session),keyId:digest(raw.keyId),keyEpoch:positive(raw.keyEpoch,"invalid_key_epoch"),ttlMs:raw.ttlMs};
}
function actorFor(actor: Actor | undefined, role: Role): Actor {
  assert(actor?.role === role, "forbidden");
  id(actor.workspace);
  id(actor.subject);
  return actor;
}

function binding(input: ApprovalInput): Binding {
  assert(isScope(input?.scope), "invalid_scope");
  return {
    scope: input.scope,
    bundle: digest(input.bundle),
    recipient: digest(input.recipient),
    session: digest(input.session),
  };
}

function nodeAuth(node: NodeRecord | undefined, actor: Actor): NodeRecord {
  assert(node && !node.revoked && node.recipient === actor.recipient, "node_inactive");
  return node;
}

function pending(record: RequestRecord | undefined, now: number): RequestRecord {
  assert(record && now < record.expiresAt, "expired_or_missing");
  return record;
}

function sameBinding(a: Binding, b: Binding): boolean {
  return a.scope === b.scope && a.bundle === b.bundle &&
    a.recipient === b.recipient && a.session === b.session;
}

export class Approvals {
  readonly workspace: string;
  private readonly store: ApprovalStore;
  private readonly now: () => number;
  private readonly uuid: () => string;

  constructor(workspace: string, store: ApprovalStore, now: () => number = Date.now,
    uuid: () => string = () => crypto.randomUUID()) {
    this.workspace = id(workspace);
    this.store = store;
    this.now = now;
    this.uuid = uuid;
  }

  require(actor: Actor | undefined, role: Role): asserts actor is Actor {
    actorFor(actor, role);
    assert(actor!.workspace === this.workspace, "forbidden");
  }

  async register(actor: Actor, input: ApprovalInput): Promise<{ node: string; generation: number }> {
    this.require(actor, "owner");
    const node = id(input.node);
    const recipient = digest(input.recipient);
    const rawBundles = input.bundles;
    assert(rawBundles && typeof rawBundles === "object" && !Array.isArray(rawBundles), "invalid_bundle_set");
    const entries = Object.entries(rawBundles);
    assert(entries.length > 0 && entries.every(([scope]) => SCOPES.has(scope)), "invalid_bundle_set");
    const bundles: Partial<Record<Scope, string>> =
      Object.fromEntries(entries.map(([scope, value]) => [scope, digest(value)]));
    const keyPins: Partial<Record<Scope, UnlockKeyPin>> = {};
    if(input.keyPins!==undefined){
      const raw=input.keyPins;
      assert(raw&&typeof raw==="object"&&!Array.isArray(raw),"invalid_unlock_key");
      const pinned=Object.entries(raw);
      assert(pinned.every(([scope])=>isUnlockScope(scope)&&Object.hasOwn(bundles,scope)),"invalid_unlock_key");
      for(const [scope,value] of pinned)keyPins[scope as UnlockScope]=pin(value);
    }
    const encryptedBundles:Partial<Record<UnlockScope,string>>={};
    if(input.encryptedBundles!==undefined){
      assert(input.encryptedBundles&&typeof input.encryptedBundles==="object"&&!Array.isArray(input.encryptedBundles),"invalid_encrypted_bundle");
      for(const [scope,raw] of Object.entries(input.encryptedBundles)){
        assert(isUnlockScope(scope)&&!!keyPins[scope]&&!!bundles[scope]&&await shaHex(decodeBundle(raw))===bundles[scope],"invalid_encrypted_bundle");
        encryptedBundles[scope]=raw as string;
      }
    }
    return this.store.transaction(async (tx) => {
      const key = `node:${node}`;
      const previous = await tx.get<NodeRecord>(key);
      assert(!previous?.permanentlyRevoked, "node_permanently_revoked");
      assert(!previous || previous.revoked, "node_already_registered");
      const record: NodeRecord = {
        recipient, generation: (previous?.generation ?? 0) + 1,
        revoked: false, bundles, ...(Object.keys(keyPins).length?{keyPins}:{}), ...(Object.keys(encryptedBundles).length?{encryptedBundles}:{}), window: previous?.window ?? [],
      };
      await tx.put(key, record);
      return { node, generation: record.generation };
    });
  }

  async revoke(actor: Actor, input: ApprovalInput): Promise<{ node: string; revoked: true }> {
    this.require(actor, "owner");
    const node = id(input.node);
    return this.store.transaction(async (tx) => {
      const key = `node:${node}`;
      const record = await tx.get<NodeRecord>(key);
      const permanent = input.permanent === true;
      assert(input.permanent === undefined || typeof input.permanent === "boolean", "invalid_revocation");
      assert(record || permanent, "unknown_node");
      if (!record) {
        const tombstone: NodeRecord = { generation: 1, revoked: true, permanentlyRevoked: true, window: [] };
        await tx.put(key, tombstone);
      } else if (!record.revoked || (permanent && !record.permanentlyRevoked)) {
        if (!record.revoked) record.generation++;
        record.revoked = true;
        delete record.unlockPolicies;
        if (permanent) record.permanentlyRevoked = true;
        await tx.put(key, record);
      }
      return { node, revoked: true as const };
    });
  }

  // Called only by the existing private owner step-up after its passkey
  // proof has been consumed. There is no generic node/owner apply operation
  // for changing this setting.
  async setUnlockPolicy(actor:Actor,raw:unknown):Promise<{revision:number}> {
    this.require(actor,"owner");
    const proposal=canonicalUnlockPolicy(raw,this.workspace);
    return this.store.transaction(async tx=>{
      const nodeKey=`node:${proposal.node}`,node=await tx.get<NodeRecord>(nodeKey),now=this.now();
      assert(node&&!node.revoked&&node.generation===proposal.generation&&node.recipient===proposal.recipient,"node_inactive");
      const keyPin=node.keyPins?.[proposal.scope];
      assert(node.bundles?.[proposal.scope]===proposal.bundle&&keyPin?.keyId===proposal.keyId&&keyPin.keyEpoch===proposal.keyEpoch,"key_not_registered");
      const prior=node.unlockPolicies?.[proposal.scope];
      assert((prior?.revision??0)===proposal.expectedRevision,"stale_policy_revision");
      assert(proposal.mode==="manual"||(proposal.expiresAt!==null&&proposal.expiresAt>now&&proposal.expiresAt-now<=MAX_UNLOCK_POLICY_TTL),"invalid_policy_expiry");
      const {expectedRevision,...policy}=proposal;
      const revision=expectedRevision+1;
      node.unlockPolicies={...node.unlockPolicies,[proposal.scope]:{...policy,revision,approvedBy:actor.subject,sessions:[]}};
      await tx.put(nodeKey,node);
      return {revision};
    });
  }
  async request(actor: Actor, input: ApprovalInput): Promise<RequestRecord> {
    return this.createRequest(actor,input);
  }
  // The DO's dedicated entrypoint authenticates a fresh exact enrolled proof
  // before calling this. Normal requests cannot use a caller-provided flag.
  async requestRoutine(actor:Actor,raw:unknown,signerRaw?:unknown):Promise<RequestRecord> {
    const routine=canonicalRoutineUnlockIntent(raw,this.workspace);
    assert(routine.actor_node===actor.subject&&routine.recipient===actor.recipient,"binding_mismatch");
    const signer=signerRaw===undefined?undefined:await enrolledSigner(signerRaw,routine.recipient);
    return this.createRequest(actor,{...routine},routine,signer);
  }
  private async createRequest(actor: Actor,input:ApprovalInput,routine?:RoutineUnlockIntent,signer?:RequestRecord["signer"]):Promise<RequestRecord>{
    this.require(actor, "node");
    const proposed = binding(input);
    assert(proposed.recipient === actor.recipient, "binding_mismatch");
    const ttl = input.ttlMs ?? MAX_TTL;
    assert(Number.isSafeInteger(ttl) && typeof ttl === "number" && ttl > 0 && ttl <= MAX_TTL, "invalid_ttl");
    const requestID = id(this.uuid());
    return this.store.transaction(async (tx) => {
      const now = this.now();
      const key = `node:${actor.subject}`;
      const node = nodeAuth(await tx.get<NodeRecord>(key), actor);
      assert(node.bundles?.[proposed.scope] === proposed.bundle, "bundle_not_registered");
      const window: WindowEntry[] = [];
      for (const entry of node.window) {
        if (entry.expiresAt <= now) await tx.delete(`request:${entry.id}`);
        else window.push(entry);
      }
      assert(window.length < MAX_WINDOW, "node_rate_limit");
      const record: RequestRecord = {
        id: requestID, node: actor.subject, generation: node.generation,
        binding: proposed, createdAt: now, expiresAt: now + ttl, status: "pending",
      };
      if(routine){
        const keyPin=node.keyPins?.[routine.scope];
        assert(keyPin?.keyId===routine.keyId&&keyPin.keyEpoch===routine.keyEpoch,"key_not_registered");
        record.routineKeyPin={keyId:routine.keyId,keyEpoch:routine.keyEpoch};if(signer)record.signer=signer;
        const policy=node.unlockPolicies?.[routine.scope];
        if(policy?.mode==="auto"&&policy.generation===node.generation&&policy.recipient===proposed.recipient&&
          policy.bundle===proposed.bundle&&policy.keyId===routine.keyId&&policy.keyEpoch===routine.keyEpoch&&
          policy.expiresAt!==null&&policy.expiresAt>now){
          assert(!policy.sessions.includes(proposed.session),"unlock_session_replayed");
          assert(policy.sessions.length<MAX_POLICY_SESSIONS,"unlock_policy_exhausted");
          policy.sessions.push(proposed.session);
          record.status="approved";record.decidedAt=now;
          record.expiresAt=Math.min(record.expiresAt,policy.expiresAt);
          record.autoApproval={policyRevision:policy.revision,keyId:policy.keyId,keyEpoch:policy.keyEpoch};
        }
      }
      const recordKey = `request:${requestID}`;
      assert(!await tx.get(recordKey), "duplicate_id");
      await tx.put(recordKey, record);
      node.window = [...window, { id: requestID, expiresAt: record.expiresAt }];
      await tx.put(key, node);
      return record;
    });
  }

  async inspect(actor: Actor, input: ApprovalInput): Promise<RequestRecord> {
    this.require(actor, "owner");
    const requestID = id(input.id);
    return this.store.transaction(async (tx) => {
      const record = pending(await tx.get<RequestRecord>(`request:${requestID}`), this.now());
      const node = await tx.get<NodeRecord>(`node:${record.node}`);
      assert(node && !node.revoked && node.generation === record.generation, "node_inactive");
      return record;
    });
  }

  async decide(actor: Actor, input: ApprovalInput): Promise<RequestRecord> {
    this.require(actor, "owner");
    const decision = input.decision;
    assert(decision === "approved" || decision === "denied", "invalid_decision");
    const requestID = id(input.id);
    const expected = binding(input);
    const expectedNode = id(input.node);
    return this.store.transaction(async (tx) => {
      const key = `request:${requestID}`;
      const now = this.now();
      const record = pending(await tx.get<RequestRecord>(key), now);
      assert(record.status === "pending", "already_decided");
      assert(record.node === expectedNode && sameBinding(record.binding, expected), "binding_mismatch");
      const node = await tx.get<NodeRecord>(`node:${record.node}`);
      assert(node && !node.revoked && node.generation === record.generation, "node_inactive");
      record.status = decision;
      record.decidedAt = now;
      await tx.put(key, record);
      return record;
    });
  }

  // Only the private step-up DO invokes this after its one-use exact owner
  // passkey witness is consumed. Generic legacy decide is not a release grant.
  async decideManual(actor:Actor,raw:unknown):Promise<{approved:boolean}>{
    this.require(actor,"owner");const p=canonicalManualUnlock(raw,this.workspace);
    return this.store.transaction(async tx=>{
      const record=pending(await tx.get<RequestRecord>(`request:${p.id}`),this.now());
      const node=await tx.get<NodeRecord>(`node:${p.node}`);
      assert(record.status==="pending"&&record.node===p.node&&record.generation===p.generation&&sameBinding(record.binding,p)&&record.signer&&record.routineKeyPin?.keyId===p.keyId&&record.routineKeyPin.keyEpoch===p.keyEpoch,"binding_mismatch");
      assert(node&&!node.revoked&&node.generation===p.generation&&node.bundles?.[p.scope]===p.bundle&&node.keyPins?.[p.scope]?.keyId===p.keyId&&node.keyPins[p.scope]?.keyEpoch===p.keyEpoch,"node_inactive");
      record.status=p.decision;record.decidedAt=this.now();
      if(p.decision==="approved")record.manualApproval={owner:actor.subject,keyId:p.keyId,keyEpoch:p.keyEpoch};
      await tx.put(`request:${p.id}`,record);return {approved:p.decision==="approved"};
    });
  }
  private authorizedRelease(record:RequestRecord,node:NodeRecord,now:number,consumed=false){
    const binding=record.binding,scope=binding.scope;
    assert(isUnlockScope(scope)&&record.status===(consumed?"consumed":"approved")&&record.signer&&record.routineKeyPin&&node.generation===record.generation,"proof_authority_denied");
    const p=node.keyPins?.[scope],cipher=node.encryptedBundles?.[scope];
    assert(p?.keyId===record.routineKeyPin.keyId&&p.keyEpoch===record.routineKeyPin.keyEpoch&&node.bundles?.[scope]===binding.bundle&&typeof cipher==="string","proof_authority_denied");
    let kind:"trusted-device-policy"|"manual-passkey",owner:string,revision:number;
    if(record.autoApproval){
      const a=record.autoApproval,policy=node.unlockPolicies?.[scope];
      assert(policy?.mode==="auto"&&policy.revision===a.policyRevision&&policy.generation===node.generation&&policy.recipient===binding.recipient&&policy.bundle===binding.bundle&&policy.keyId===a.keyId&&policy.keyEpoch===a.keyEpoch&&p.keyId===policy.keyId&&p.keyEpoch===policy.keyEpoch&&policy.expiresAt!==null&&policy.expiresAt>now&&policy.sessions.includes(binding.session),"unlock_policy_inactive");
      kind="trusted-device-policy";owner=policy.approvedBy;revision=policy.revision;
    }else{
      assert(record.manualApproval&&record.manualApproval.keyId===p.keyId&&record.manualApproval.keyEpoch===p.keyEpoch,"manual_owner_witness_required");
      kind="manual-passkey";owner=record.manualApproval.owner;revision=0;
    }
    // The authoritative witness contains only immutable metadata. All state
    // fields, registered epoch and owner grant are recomputed in consume.
    const witness=JSON.stringify([record.id,record.node,record.generation,record.createdAt,record.decidedAt,record.expiresAt,binding.scope,binding.bundle,binding.recipient,binding.session,p.keyId,p.keyEpoch,kind,owner,revision]);
    return {kind,witness,p,cipher};
  }
  async inspectRelease(actor:Actor,exchange:ExchangeBinding){
    this.require(actor,"node");
    return this.store.transaction(async tx=>{
      const record=pending(await tx.get<RequestRecord>(`request:${id(exchange.id)}`),this.now()),node=nodeAuth(await tx.get<NodeRecord>(`node:${actor.subject}`),actor);
      assert(record.node===actor.subject&&sameBinding(record.binding,exchange),"binding_mismatch");
      const a=this.authorizedRelease(record,node,this.now());
      return {nodeActive:true,ownerSessionActive:false,ownerMFA:true,authorizationKind:a.kind,authorizationActive:true,status:record.status,epoch:node.generation,witness:a.witness,workspace:this.workspace,node:actor.subject,enrolledJWK:record.signer!.jwk,fingerprint:record.signer!.fingerprint,keyId:a.p.keyId,keyEpoch:a.p.keyEpoch,exchange:{id:record.id,...record.binding}};
    });
  }
  async consumeRelease(actor:Actor,exchange:ExchangeBinding,epoch:number,witness:string){
    this.require(actor,"node");
    return this.store.transaction(async tx=>{
      const key=`request:${id(exchange.id)}`,record=pending(await tx.get<RequestRecord>(key),this.now()),node=nodeAuth(await tx.get<NodeRecord>(`node:${actor.subject}`),actor);
      assert(record.node===actor.subject&&node.generation===epoch&&sameBinding(record.binding,exchange),"binding_mismatch");
      const a=this.authorizedRelease(record,node,this.now());assert(a.witness===witness,"stale_release_witness");
      // Exact ciphertext hash is already pinned at owner registration.
      record.status="consumed";record.consumedAt=this.now();await tx.put(key,record);
      return {id:record.id,status:record.status,keyId:a.p.keyId,keyEpoch:a.p.keyEpoch,ciphertext:a.cipher};
    });
  }
  async releaseStillCurrent(actor:Actor,exchange:ExchangeBinding,epoch:number,witness:string){
    this.require(actor,"node");
    return this.store.transaction(async tx=>{
      const record=pending(await tx.get<RequestRecord>(`request:${id(exchange.id)}`),this.now()),node=nodeAuth(await tx.get<NodeRecord>(`node:${actor.subject}`),actor);
      assert(record.node===actor.subject&&node.generation===epoch&&sameBinding(record.binding,exchange),"binding_mismatch");
      return this.authorizedRelease(record,node,this.now(),true).witness===witness;
    });
  }
  async consume(actor: Actor, input: ApprovalInput): Promise<RequestRecord> {
    this.require(actor, "node");
    const requestID = id(input.id);
    const expected = binding(input);
    return this.store.transaction(async (tx) => {
      const key = `request:${requestID}`;
      const now = this.now();
      const record = pending(await tx.get<RequestRecord>(key), now);
      assert(record.status === "approved", "not_approved");
      assert(record.node === actor.subject && sameBinding(record.binding, expected), "binding_mismatch");
      assert(expected.recipient === actor.recipient, "binding_mismatch");
      const node = nodeAuth(await tx.get<NodeRecord>(`node:${actor.subject}`), actor);
      assert(node.generation === record.generation, "node_inactive");
      if(record.autoApproval){
        const pin=node.keyPins?.[expected.scope],policy=isUnlockScope(expected.scope)?node.unlockPolicies?.[expected.scope]:undefined;
        assert(policy?.mode==="auto"&&policy.revision===record.autoApproval.policyRevision&&policy.generation===node.generation&&
          policy.recipient===expected.recipient&&policy.bundle===expected.bundle&&policy.keyId===record.autoApproval.keyId&&policy.keyEpoch===record.autoApproval.keyEpoch&&
          pin?.keyId===policy.keyId&&pin.keyEpoch===policy.keyEpoch&&policy.expiresAt!==null&&policy.expiresAt>now&&policy.sessions.includes(expected.session),"unlock_policy_inactive");
      }
      record.status = "consumed";
      record.consumedAt = now;
      await tx.put(key, record);
      return record;
    });
  }
}

export type ApprovalOperation = "register" | "revoke" | "request" | "inspect" | "decide";
