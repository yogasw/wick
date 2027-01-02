import {joinStepExpiry,joinStepExpiryOK,joinCeremonyExpiryOK,isJoinAutoApproveWindow,JOIN_CEREMONY_MS} from "../../sync/join-policy.ts";
import {rebaselinePairAllowed,sameNodeValidatorMode} from "../../sync/rebaseline-same-node.ts";
import {parseRebaselineOverview,rebaselineWindowSeconds} from "../../sync/rebaseline-owner-view.ts";
import {exactJoinSourceEvidence,type JoinSourceEvidence} from '../../sync/logical-policy.ts';
import { joinRestoreRowObservations } from '../../sync/join-restore-observation.ts';
import type { JoinRestoreRowObservation } from '../../sync/join-restore-observation.ts';
import {canonicalWickAdminOrigin} from '../../sync/wick-admin-origin.ts'
import {parseNativeRuntime} from '../../sync/native-runtime-observation.ts'
import {validMatchResult} from '../../sync/logical-data-match.ts'
import type {MatchResult} from '../../sync/logical-data-match.ts'
import type {JoinRestoreIntent} from '../../sync/join-r2-restore-policy.ts'
import {validJoinRestoreIntent} from '../../sync/join-r2-restore-policy.ts'
import {joinBootstrapToken} from "./join-token.ts"
import type {JoinBootstrapToken} from "./join-token.ts"
import {newJoinSuccessorIntent,matchesSuccessorScope,successorIssue,successorDecisionMatches,joinSuccessorBody,
    sameSuccessorRecord} from "./join-successor.ts";
import type {JoinSuccessorIntent} from "./join-successor.ts";
import {replaceJoinWithSuccessor,acknowledgeJoin,claimJoin,joinAuthority,joinSourceLive,joinStrategyReady,
    parseJoinDecision,parseRecoveryPublic,readJoin,recordJoin,revokeJoin,resumeJoinIntent} from "./database-join.ts"
import type {DatabaseJoinDecision,DatabaseJoinStrategy,PendingDatabaseJoin,JoinRecipient,JoinOwnerProof} from "./database-join.ts"
import { deviceTargets, installCommand, installLLMText, installTokenDenial, installTokenPrefix, INSTALL_REPORT_TTL, newInstallTokenRecord, parseDeviceBuild, parseInstallReport, renderInstallScript, scriptSHA256, supportsRepair, versionStatus, type InstallTokenRecord } from './device-repair.ts'
import { alarmRun, enqueueRevocation, pendingRevocation, pendingRevocationList, runRevocation, scheduleRevocationAlarm } from './revocation.ts'
import { digest, isToken, sameOriginMutation, SignerRefused, signRegistryCommand, token, verifyEnrollment, verifyOwner } from './auth.ts'
import { SQLiteStore } from './store.ts'
import { backupV2NodeAction, backupV2OwnerStatus, BackupV2Error, deliverableBackupV2Request, newBackupV2Request, parseBackupV2Report, backupV2RequestPrefix, backupV2ReportPrefix, type BackupV2Request, type BackupV2Report, type BackupV2Intent, changesNodeAction, changesOwnerStatus, pruneBackupsV2, pruneChangesPending, type BackupV2Action, type BackupV2Device, type BackupV2Result, type ChangesAction, type ChangesDevice } from './backup-v2.ts'
import {acceptWake,acknowledgeWake,armPendingWake,clearWake,closeUnexpectedWakeMessage,closeWake,markWake,notifyWake,ownerWakeCandidate,ownerWakePath,prepareWakeAlarm,prepareWakeTicket,recordOwnerWake,retainWakeTicket,runWakeAlarm,type OwnerWakeKind} from './wake.ts'
import { parseBackupProgress } from '../../sync/backup-progress.ts'
import { validStorageUsage } from '../../sync/storage-metadata.ts'
import { chunkIdentityEnabled, enrolledSyncAuthMode, GATE_MACHINE_PREFIX, MAX_SYNC_INTENT_BYTES, needsDeviceProof, proofModeValid, SYNC_PROOF_PATH, verifyDeviceProof } from './device-proof.ts'
import type { RevocationComplete } from './revocation.ts'
import type {
  AuditEvent, CommandKind, CommandProposal, JsonObject, NodeRecord, PairingRecord, PairingStatusRecord, Platform, PublicNode,
  ReceiptRecord, Store, SyncJob, WorkerEnv,
} from './types.ts'

type Now = () => number
type Signer = (proposal: CommandProposal, env: WorkerEnv, request: Request) => Promise<string>
export interface HandleOptions {
  now?: Now
  owner?: (request: Request, env: WorkerEnv) => Promise<string | null>
  freshOwner?: (request: Request, env: WorkerEnv) => Promise<string | null>
  sign?: Signer
  machineHeartbeat?: boolean
  scheduleRevocation?: (time: number) => Promise<void>
  wake?: {prepare:(...nodes:string[])=>Promise<void>;send:(...nodes:string[])=>Promise<void>}
  closeWake?: (node:string)=>void
}
export interface MachineRoute { path: string, operation: 'enroll' | 'heartbeat' | 'wake-ticket' | 'wake' | 'backup-v2' | 'changes' }
const changesPath = /^\/v1\/nodes\/([a-zA-Z0-9_-]{1,64})\/changes\/(presign-put|commit|list)$/
const backupV2Path = /^\/v1\/nodes\/([a-zA-Z0-9_-]{1,64})\/backup-v2\/(presign-put|complete|presign-get|latest|intent|report)$/
const backupV2OwnerRequestPath = /^\/v1\/nodes\/([a-zA-Z0-9_-]{1,64})\/backup-v2\/request\/(run|status)$/
type JsonWithBytes = { value: JsonObject, raw: Uint8Array }

const ID = /^[a-zA-Z0-9_-]{1,64}$/
const nodePath = /^\/v1\/nodes\/([a-zA-Z0-9_-]{1,64})\/(heartbeat|poll|ack|commands|revoke|sync-now)$/
const nodeOperations = new Set(['heartbeat', 'poll', 'ack'])
const commandKinds = new Set(['connector.add', 'connector.pause', 'connector.configure', 'connector.remove'])
const requiresRevision = new Set(['connector.add', 'connector.configure'])
const expectedBody = 8192
const maxRecords = 200
const syncRequestLifetime = 10 * 60_000
const syncRequestCooldown = 60_000
const syncReadinessWindow = 2 * 60_000
const syncResults = new Set(['published', 'up_to_date', 'failed'])

const gateHeartbeat = /^\/v1\/nodes\/[a-zA-Z0-9_-]{1,64}\/heartbeat$/

export function gateSiteOrigin(value: unknown): string | null {
  if (typeof value !== 'string' || value.length > 261) return null
  try {
    const url = new URL(value)
    const hostname = url.hostname
    const label = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/
    return value === url.origin && url.protocol === 'https:' && !url.port &&
      hostname.includes('.') && /[a-z]/.test(hostname.split('.').at(-1) as string) &&
      hostname.split('.').every(part => label.test(part)) ? url.origin : null
  } catch {
    return null
  }
}

export function gateMachineOrigin(env: WorkerEnv): string | null {
  const owner = gateSiteOrigin(env.DASHBOARD_ORIGIN)
  const machine = gateSiteOrigin(env.GATE_MACHINE_ORIGIN)
  return owner && machine && owner !== machine ? machine : null
}

// Deployment-only links: the owner API can disclose only an explicitly
// configured canonical public HTTPS origin for this exact device. Device
// heartbeat and enrollment fields never supply a navigation destination.
function wickAdminOrigin(env:WorkerEnv,node:PublicNode):string|null{
  const raw=env.GATE_WICK_ADMIN_ORIGINS;
  if(node.revokedAt!==null||typeof raw!=='string'||raw.length>4096)return null;
  try{
    const values=JSON.parse(raw);
    if(!values||typeof values!=='object'||Array.isArray(values)||!Object.hasOwn(values,node.id))return null;
    const origin=canonicalWickAdminOrigin(values[node.id]);
    if(!origin||origin===gateSiteOrigin(env.DASHBOARD_ORIGIN)||origin===gateMachineOrigin(env))return null;
    return origin;
  }catch{return null}
}
export function gateMachineEnabled(env: WorkerEnv): boolean {
  return env.GATE_MACHINE_INGRESS_ENABLED === 'true' && env.NODE_REQUEST_AUTH === 'proof-v1' &&
    Boolean(gateMachineOrigin(env)) && identifier(env.WORKSPACE_ID)
}

function wakeEnabled(env:WorkerEnv):boolean {
  return env.GATE_DEVICE_WAKE_ENABLED==='true'&&gateMachineEnabled(env)
}

export function gateMachineRequest(request: Request, env: WorkerEnv, internal = false): MachineRoute | null {
  const url = new URL(request.url)
  const origin = gateMachineOrigin(env)
  if (!origin || request.url !== origin + url.pathname) return null
  if (internal && !url.pathname.startsWith(GATE_MACHINE_PREFIX + '/')) return null
  const path = internal ? url.pathname.slice(GATE_MACHINE_PREFIX.length) : url.pathname
  if(wakeEnabled(env)&&/^\/v1\/nodes\/[a-zA-Z0-9_-]{1,64}\/wake-ticket$/.test(path)&&
    request.method==='POST')return {path,operation:'wake-ticket'}
  if(wakeEnabled(env)&&/^\/v1\/nodes\/[a-zA-Z0-9_-]{1,64}\/wake$/.test(path)&&
    request.method==='GET'&&request.headers.get('upgrade')?.toLowerCase()==='websocket')
    return {path,operation:'wake'}
  if(request.method!=='POST')return null
  if (path === '/v1/enroll') return { path, operation: 'enroll' }
  if (backupV2Path.test(path)) return { path, operation: 'backup-v2' }
  if (changesPath.test(path)) return { path, operation: 'changes' }
  return gateHeartbeat.test(path) ? { path, operation: 'heartbeat' } : null
}

class Problem extends Error {
  status: number
  code: string

  constructor(status: number, code: string) {
    super(code)
    this.status = status
    this.code = code
  }
}

function assert(value: unknown, status: number, code: string): asserts value {
  if (!value) throw new Problem(status, code)
}

function reply(value: unknown, status = 200): Response {
  return Response.json(value, { status, headers: { 'cache-control': 'no-store' } })
}

async function json(request: Request, withBytes: true, byteLimit?: number): Promise<JsonWithBytes>
async function json(request: Request, withBytes?: false, byteLimit?: number): Promise<JsonObject>
async function json(request: Request, withBytes: boolean, byteLimit?: number): Promise<JsonObject | JsonWithBytes>
async function json(request: Request, withBytes = false, byteLimit = expectedBody): Promise<JsonObject | JsonWithBytes> {
  assert((request.headers.get('content-type') ?? '').split(';')[0].trim() === 'application/json', 415, 'json_required')
  assert(request.body, 400, 'invalid_json')
  // Enforce actual byte size even for chunked streams or false Content-Length.
  const reader = request.body!.getReader()
  const decoder = new TextDecoder('utf-8', { fatal: true })
  const raw = withBytes ? new Uint8Array(byteLimit) : null
  let size = 0
  let text = ''
  try {
    for (;;) {
      const { value, done } = await reader.read()
      if (done) break
      size += value.length
      assert(size <= byteLimit, 413, 'body_too_large')
      if (raw) raw.set(value, size - value.length)
      text += decoder.decode(value, { stream: true })
    }
    text += decoder.decode()
    const value: unknown = JSON.parse(text)
    assert(value && typeof value === 'object' && !Array.isArray(value), 400, 'invalid_json')
    return raw ? { value: value as JsonObject, raw: raw.subarray(0, size) } : value as JsonObject
  } catch (err) {
    await reader.cancel().catch(() => {})
    if (err instanceof Problem) throw err
    throw new Problem(400, 'invalid_json')
  } finally {
    reader.releaseLock()
  }
}

function exact(value: object, required: string[], optional: string[] = []): void {
  assert(required.every((key) => Object.hasOwn(value, key)), 400, 'invalid_fields')
  assert(Object.keys(value).every((key) => required.includes(key) || optional.includes(key)), 400, 'invalid_fields')
}

function identifier(value: unknown): value is string {
  return typeof value === 'string' && ID.test(value)
}

function displayLabel(value: unknown): value is string {
  return typeof value === 'string' && value.trim().length > 0 && value.length <= 80 &&
    !/[\x00-\x1f\x7f]/.test(value)
}

function publicNode({ tokenHash, sequence, deviceKey, requiresDeviceProof, legacyDeviceAuthExplicit, deltaSyncReadyAt, ...node }: NodeRecord): PublicNode {
  return node
}

function authenticateNode(tx: Store, nodeId: string, hash: string, request: Request): NodeRecord {
  const node = tx.get<NodeRecord>('node:' + nodeId)
  assert(node && node.tokenHash === hash && node.revokedAt == null, 401, 'invalid_node')
  const raw = request.headers.get('x-wick-sequence') ?? ''
  const seq = Number(raw)
  assert(/^[1-9]\d{0,15}$/.test(raw) && Number.isSafeInteger(seq), 400, 'invalid_sequence')
  assert(seq > node.sequence, 409, 'replayed_sequence')
  node.sequence = seq
  return node
}

function audit(tx: Store, operation: string, target: string | null, current: number, reference?: string | null): void {
  const seq = (tx.get<number>('audit:seq') ?? 0) + 1
  // Old audit rows are pruned; the sequence persists across restarts.
  if (seq > maxRecords) tx.remove(auditKey(seq - maxRecords))
  tx.put('audit:seq', seq)
  tx.put(auditKey(seq), { operation, target, reference: reference ?? null, at: current } satisfies AuditEvent)
}
const auditKey = (seq: number) => 'event:' + String(seq).padStart(16, '0')

function pruneExpired(tx: Store, prefix: string, current: number, expiryKey: string): number {
  const records = tx.list<Record<string, number>>(prefix, maxRecords + 1)
  let active = 0
  for (const [key, record] of records) {
    if (record[expiryKey] <= current) tx.remove(key)
    else active++
  }
  return active
}

const syncKey = (id: string) => 'sync-now:' + id

// Authority readiness already has a two-second budget. This leaves headroom
// for authentication, registry reads, and the dashboard's ten-second timeout.
function ownerJoinReadBudget(ms=4000){
  const deadline=Date.now()+ms;
  return async function read<T>(operation:()=>Promise<T>,onFailure?:(reason:'timeout'|'unavailable')=>void):Promise<T|null>{
    const remaining=deadline-Date.now();
    if(remaining<=0){
      onFailure?.('timeout');
      return null;
    }
    let timer:ReturnType<typeof setTimeout>|undefined;
    try {
      return await Promise.race([operation(),new Promise<null>(resolve=>{
        timer=setTimeout(()=>{
          onFailure?.('timeout');
          resolve(null);
        },remaining);
      })]);
    } catch {
      onFailure?.('unavailable');
      return null;
    }
    finally {if(timer!==undefined)clearTimeout(timer)}
  };
}

// On by default once the proof-v1 machine ingress is configured; set
// GATE_DELTA_SYNC_REQUESTS="false" to turn it off. Any other value is off.
// Service binding is a distinct private metadata capability; a binding or
// storage usage alone is not evidence. Reject cross-workspace/graph replies
// and any extra fields instead of carrying provider internals to the browser.
async function readAuthorityStatus(env:WorkerEnv):Promise<'not_linked'|'not_verified'|'linked'|'verified'> {
  if(!env.SYNC_AUTHORITY_STATUS)return 'not_linked'
  const graphId=env.SYNC_AUTHORITY_GRAPH_ID
  if(env.SYNC_AUTHORITY_STATUS_MODE!=='production'||typeof graphId!=='string'||!/^[0-9a-f]{64}$/u.test(graphId))return 'not_verified'
  let timer: ReturnType<typeof setTimeout> | undefined
  try{
    // A slow private service must not block the rest of the owner overview.
    const result=await Promise.race([env.SYNC_AUTHORITY_STATUS.readiness(),
      new Promise<null>(resolve => { timer=setTimeout(()=>resolve(null),2000) })])
    const r=result as Record<string,unknown>
    if(!r||Object.keys(r).length!==5||r.version!==1||r.mode!=='production'||r.workspaceId!==env.WORKSPACE_ID||
      r.graphId!==graphId||(r.status!=='linked'&&r.status!=='verified'))return 'not_verified'
    return r.status
  }catch{return 'not_verified'}finally{if(timer!==undefined)clearTimeout(timer)}
}

function deltaSyncEnabled(env: WorkerEnv): boolean {
  return [undefined, 'true'].includes(env.GATE_DELTA_SYNC_REQUESTS) && gateMachineEnabled(env)
}

function deltaSyncReady(node: NodeRecord | undefined, current: number): boolean {
  const readyAt = node?.deltaSyncReadyAt
  return node?.revokedAt === null && node.requiresDeviceProof === true &&
    Number.isSafeInteger(readyAt) && (readyAt as number) <= current &&
    current - (readyAt as number) < syncReadinessWindow
}

function publicSyncRequest(job: SyncJob): { id: string, kind: 'delta', expiresAt: number } {
  return { id: job.id, kind: 'delta' as const, expiresAt: job.expiresAt }
}

async function requestDeltaSync(store: Store, nodeId: string, request: Request, env: WorkerEnv, now: Now, wake?:HandleOptions['wake']): Promise<Response> {
  assert(deltaSyncEnabled(env), 503, 'delta_sync_unavailable')
  exact(await json(request), [])
  const observed = now()
  const prior=store.get<SyncJob>(syncKey(nodeId))
  if(deltaSyncReady(store.get<NodeRecord>('node:'+nodeId),observed)&&
    !(prior?.result===null&&prior.expiresAt>observed))await wake?.prepare(nodeId)
  const current = now()
  const response=store.atomic((tx) => {
    const node = tx.get<NodeRecord>('node:' + nodeId)
    assert(node && node.revokedAt == null, 404, 'node_unavailable')
    assert(deltaSyncReady(node, current), 409, 'delta_sync_not_ready')
    const key = syncKey(nodeId)
    const previous = tx.get<SyncJob>(key)
    if (previous?.result == null && (previous?.expiresAt as number) > current) {
      return reply({ syncRequest: publicSyncRequest(previous as SyncJob) }, 200)
    }
    assert(!previous || current - (previous.completedAt ?? previous.issuedAt) >= syncRequestCooldown,
      429, 'delta_sync_cooldown')
    const job: SyncJob = {
      id: crypto.randomUUID(), issuedAt: current, expiresAt: current + syncRequestLifetime,
      deliveredAt: null, completedAt: null, result: null,
    }
    tx.put(key, job)
    audit(tx, 'sync.requested', nodeId, current, job.id)
    markWake(tx,wakeEnabled(env),nodeId)
    return reply({ syncRequest: publicSyncRequest(job) }, 202)
  })
  await wake?.send(nodeId)
  return response
}

// Owner "Backup now / Retry" (force run) or "Check status": store one request
// and wake the node through the existing wake socket (same path as sync-now).
async function requestBackupV2(store: Store, nodeId: string, intent: BackupV2Intent, request: Request, env: WorkerEnv, now: Now, wake?: HandleOptions['wake']): Promise<Response> {
  exact(await json(request), [])
  assert(wakeEnabled(env), 503, 'backup_v2_request_wake_unavailable')
  await wake?.prepare(nodeId)
  const current = now()
  const response = store.atomic(tx => {
    const node = tx.get<NodeRecord>('node:' + nodeId)
    assert(node && node.revokedAt == null, 404, 'node_unavailable')
    let req: BackupV2Request
    try { req = newBackupV2Request(intent, crypto.randomUUID(), current, tx.get<BackupV2Request>(backupV2RequestPrefix + nodeId)) }
    catch (err) { if (err instanceof BackupV2Error) throw new Problem(err.status, err.code); throw err }
    tx.put(backupV2RequestPrefix + nodeId, req)
    audit(tx, (intent === 'repair' ? 'device.repair' : 'backup_v2.' + (intent === 'backup_v2_run' ? 'run' : 'status')) + '_requested', nodeId, current, req.id)
    markWake(tx, wakeEnabled(env), nodeId)
    return reply({ request: req }, 202)
  })
  await wake?.send(nodeId)
  return response
}

function heartbeatSync(tx: Store, node: NodeRecord, body: JsonObject, current: number, enabled: boolean):
  { syncRequest?: ReturnType<typeof publicSyncRequest>, syncReceiptStatus?: string, syncWake?: ReturnType<typeof publicSyncRequest> } {
  if (Object.hasOwn(body, 'deltaSyncReady')) {
    assert(typeof body.deltaSyncReady === 'boolean', 400, 'invalid_sync_readiness')
  }
  const receipt = body.syncReceipt as JsonObject | undefined
  if (Object.hasOwn(body, 'syncReceipt')) {
    assert(receipt && typeof receipt === 'object' && !Array.isArray(receipt), 400, 'invalid_sync_receipt')
    exact(receipt, ['id', 'result'])
    assert(identifier(receipt.id) && syncResults.has(receipt.result as string), 400, 'invalid_sync_receipt')
  }
  if (!enabled || body.deltaSyncReady !== true) delete node.deltaSyncReadyAt
  else node.deltaSyncReadyAt = current
  if (!enabled) return {}

  const key = syncKey(node.id)
  const job = tx.get<SyncJob>(key)
  let syncReceiptStatus: string | undefined
  if (receipt) {
    if (!job || job.id !== receipt.id || job.deliveredAt === null || job.expiresAt <= current) {
      syncReceiptStatus = 'expired'
    } else {
      assert(job.result === null || job.result === receipt.result, 409, 'conflicting_sync_receipt')
      if (job.result === null) {
        job.result = receipt.result as string
        job.completedAt = current
        tx.put(key, job)
        audit(tx, 'sync.' + receipt.result, node.id, current, job.id)
      }
      syncReceiptStatus = 'recorded'
    }
  }
  let syncRequest: ReturnType<typeof publicSyncRequest> | undefined
  if (body.deltaSyncReady === true && job?.result === null && job.expiresAt > current) {
    if (job.deliveredAt === null) {
      job.deliveredAt = current
      tx.put(key, job)
    }
    syncRequest = publicSyncRequest(job)
  }
  // A cheap authenticated runtime heartbeat may wake an already accepted
  // exact owner job, without advertising readiness or marking delivered.
  // The subsequent SyncHeartbeat still requires fresh verified authority.
  const syncWake = !syncRequest && !receipt && !Object.hasOwn(body,'deltaSyncReady') &&
    Object.hasOwn(body,'nativeRuntime') && node.nativeRuntime?.physicalDelta !== 'off' &&
    job?.result === null && job.expiresAt > current ? publicSyncRequest(job) : undefined
  return { ...(syncRequest && { syncRequest }), ...(syncReceiptStatus && { syncReceiptStatus }), ...(syncWake && { syncWake }) }
}

// Automatic Join resume (Stage 2): on the recipient's own heartbeat, renew an
// expired Join step inside the owner's auto-approve window — no "Resume Join"
// click. Throttled; the last outcome is kept as a specific reason for Gate.
export async function autoResumeJoin(store:Store,env:WorkerEnv,nodeId:string,now:Now,wake?:HandleOptions['wake']):Promise<string>{
 if(env.GATE_JOIN_AUTO_RESUME_ENABLED!=='true'||env.GATE_JOIN_PASSKEY_REQUIRED!=='true')return 'join_auto_resume_disabled'
 const a=joinAuthority(env);if(typeof a?.resume!=='function'||typeof a.resumeStatus!=='function')return 'join_resume_unavailable'
 const mark='join-auto-resume:'+nodeId,last=store.get<{at:number;reason:string}>(mark)
 if(last&&now()-last.at<60_000)return last.reason
 store.put(mark,{at:now(),reason:'join_auto_checking'})
 let reason='join_resume_unavailable'
 try{
  const p=resumePending(store,env,nodeId),status=await a.resumeStatus(p.decision,p.recipient)
  if(status.resumeAvailable!==true)reason=status.state==='awaiting-artifact'?'join_in_progress':'join_resume_unavailable'
  else{
   const intent=resumeJoinIntent(p.decision,p.recipient,now()+JOIN_CEREMONY_MS)
   let result:unknown=null;try{result=await a.resume(intent,p.decision,p.recipient,{autoApprove:true})}catch{result=null}
   if(!result){
    const s=await env.JOIN_INVITATION_APPROVAL?.joinAutoStatus?.(p.decision.ticketHash).catch(()=>null)
    reason=s?.lastDenied?.reason??s?.reason??'join_auto_denied'
   }else{
    await wake?.prepare(p.decision.sourceNode,p.enrolledNodeId)
    const ok=store.atomic(tx=>{
     const live=readJoin(tx,p.enrolledNodeId)
     if(!live?.recipient||JSON.stringify(live.decision)!==JSON.stringify(p.decision)||
       JSON.stringify(live.recipient)!==JSON.stringify(p.recipient)||live.state==='awaiting-artifact')return false
     const acknowledged=acknowledgeJoin(tx,p.enrolledNodeId,live,result)
     if(acknowledged)markWake(tx,wakeEnabled(env),p.decision.sourceNode,p.enrolledNodeId)
     return acknowledged
    })
    reason=ok?'join_auto_resumed':'join_resume_unavailable'
    if(ok)await env.JOIN_INVITATION_APPROVAL?.joinAutoUpdate?.(p.decision.ticketHash,'progress').catch(()=>false)
   }
  }
 }catch(e){reason=e instanceof Problem?e.code:'join_resume_unavailable'}
 store.put(mark,{at:now(),reason})
 return reason
}
function resumePending(store:Store,env:WorkerEnv,nodeId:unknown){
 assert(identifier(nodeId),400,'invalid_join_source')
 const p=readJoin(store,nodeId),node=store.get<NodeRecord>('node:'+nodeId);
 assert(p?.recipient&&node&&node.revokedAt===null&&node.requiresDeviceProof===true&&p.enrolledFingerprint===node.fingerprint&&p.decision.strategy==='logical-merge'&&p.decision.graphId===env.SYNC_AUTHORITY_GRAPH_ID&&joinSourceLive(store,p.decision.sourceNode),409,'join_resume_unavailable')
 return {...p,recipient:p.recipient!}
}
async function beginResumeJoin(store:Store,body:JsonObject,request:Request,env:WorkerEnv,now:Now){
 exact(body,['resumeNode'])
 const a=joinAuthority(env);assert(env.GATE_JOIN_PASSKEY_REQUIRED==='true'&&env.JOIN_INVITATION_APPROVAL&&typeof a?.resume==='function'&&typeof a.resumeStatus==='function',409,'join_resume_unavailable')
 const p=resumePending(store,env,body.resumeNode)
 assert((await a.resumeStatus(p.decision,p.recipient)).resumeAvailable===true,409,'join_resume_unavailable')
 const jwt=request.headers.get('cf-access-jwt-assertion'),origin=request.headers.get('origin');assert(jwt&&origin,401,'owner_reauth_required')
 const issuedAt=now(),expiresAt=issuedAt+JOIN_CEREMONY_MS,intent=resumeJoinIntent(p.decision,p.recipient,expiresAt);
 const approval=await env.JOIN_INVITATION_APPROVAL.begin(intent,'Resume Join',{jwt,origin}) as {nonce?:unknown,options?:unknown}|null
 assert(approval&&isToken(approval.nonce)&&approval.options,409,'join_passkey_unavailable')
 return reply({issuedAt,expiresAt,nonce:approval.nonce,options:approval.options})
}
async function finishResumeJoin(store:Store,body:JsonObject,request:Request,env:WorkerEnv,now:Now,wake?:HandleOptions['wake']){
 exact(body,['mode','resumeNode','expiresAt','nonce','assertion'])
 const a=joinAuthority(env);assert(env.GATE_JOIN_PASSKEY_REQUIRED==='true'&&typeof a?.resume==='function'&&typeof a.resumeStatus==='function',409,'join_resume_unavailable')
 assert(Number.isSafeInteger(body.expiresAt)&&joinCeremonyExpiryOK(Number(body.expiresAt),now())&&isToken(body.nonce)&&body.assertion&&typeof body.assertion==='object',409,'join_passkey_required')
 const p=resumePending(store,env,body.resumeNode),intent=resumeJoinIntent(p.decision,p.recipient,Number(body.expiresAt))
 const jwt=request.headers.get('cf-access-jwt-assertion'),origin=request.headers.get('origin');assert(jwt&&origin,401,'owner_reauth_required')
 let result:unknown;try{result=await a.resume(intent,p.decision,p.recipient,{jwt,origin,joinPasskey:{label:'Resume Join',nonce:body.nonce,assertion:body.assertion}})}catch{throw new Problem(409,'join_resume_unavailable')}
 await wake?.prepare(p.decision.sourceNode,p.enrolledNodeId)
 const ok=store.atomic(tx=>{
  const live=readJoin(tx,p.enrolledNodeId)
  if(!live?.recipient||JSON.stringify(live.decision)!==JSON.stringify(p.decision)||
    JSON.stringify(live.recipient)!==JSON.stringify(p.recipient)||live.state==='awaiting-artifact')return false
  const acknowledged=acknowledgeJoin(tx,p.enrolledNodeId,live,result)
  if(acknowledged)markWake(tx,wakeEnabled(env),p.decision.sourceNode,p.enrolledNodeId)
  return acknowledged
 })
 assert(ok,409,'join_resume_unavailable')
 await wake?.send(p.decision.sourceNode,p.enrolledNodeId)
 return reply({status:'awaiting-recovery-proof',nodeId:p.enrolledNodeId},200)
}
type SuccessorReview = { intent: JoinSuccessorIntent;
    nonce: string;
    oldSignature: string }
const successorReviewKey = (node: string) => 'database-join-successor-review:' + node
async function successorReviewCandidate(store: Store, env: WorkerEnv, node: unknown, now: Now) {
  const a = joinAuthority(env)
  assert(
    env.GATE_REBASELINE_OWNER_SETUP_ENABLED === 'true' &&
      env.GATE_JOIN_PASSKEY_REQUIRED === 'true' &&
      env.GATE_WORKSPACE_RECOVERY_RELEASE_ENABLED === 'true' &&
      env.JOIN_INVITATION_APPROVAL &&
      typeof a?.successorCandidate === 'function' &&
      typeof a.issueSuccessor === 'function' &&
      typeof a.recoverSuccessor === 'function' &&
      node === env.REBASELINE_VALIDATOR_NODE_ID,
    409,
    'join_successor_unavailable',
  )
  const p = resumePending(store, env, node)
  assert(
    p.decision.sourceNode === env.REBASELINE_SOURCE_NODE_ID && p.decision.expiresAt <= now(),
    409,
    'join_successor_unavailable',
  )
  const e = await a.successorCandidate(p.decision, p.recipient)
  assert(
    e &&
      e.generation === 1 &&
      e.keyEpoch > p.decision.keyEpoch &&
      e.manifestDigest !== p.decision.manifestDigest &&
      e.receiptDigest !== p.decision.receiptDigest &&
      e.workspaceRecoveryKeyId?.startsWith('rb-data-'),
    409,
    'join_successor_unavailable',
  )
  return { a, p, e }
}
async function beginSuccessorJoin(
  store: Store,
  body: JsonObject,
  request: Request,
  env: WorkerEnv,
  now: Now,
  wake?:HandleOptions['wake'],
) {
  exact(body, ['successorNode'])
  const {
      a: authority,
      p,
      e,
    } = await successorReviewCandidate(store, env, body.successorNode, now),
    node = p.enrolledNodeId,
    prior = store.get<SuccessorReview>(successorReviewKey(node)),
    issuedAt = now()
  // Explicit owner review can recover an already committed exact successor
  // after a lost response. No new passkey or grant is issued in this branch.
  const recovered = await authority.recoverSuccessor!(p.decision, p.recipient)
  if (recovered) {
    const { intent: i, signed } = recovered,
      d = parseJoinDecision(signed.body.decision, successorIssue(i))
    assert(
      d &&
        matchesSuccessorScope(i, p.decision, p.recipient, e, signed.body.issuedAt) &&
        signed.body.expiresAt > now() &&
        sameSuccessorRecord(signed.body,joinSuccessorBody(i,d,signed.body.issuedAt)),
      409,
      'join_successor_unavailable',
    )
    await wake?.prepare(p.decision.sourceNode,node)
    assert(
      store.atomic((tx) => {
        if (
          signed.body.expiresAt<=now()||
          !replaceJoinWithSuccessor(tx, p, d, {
            oldTicketHash: p.decision.ticketHash,
            newTicketHash: d.ticketHash,
            expiresAt: signed.body.expiresAt,
            restoreExpiresAt: i.restoreExpiresAt,
          })
        )
          return false
        tx.remove(successorReviewKey(node))
        markWake(tx,wakeEnabled(env),p.decision.sourceNode,node)
        return true
      }),
      409,
      'join_successor_unavailable',
    )
    await wake?.send(p.decision.sourceNode,node)
    return reply({ status: 'awaiting-recovery-proof', nodeId: node })
  }
  const intent =
    prior &&
    prior.oldSignature === p.decision.signature &&
    matchesSuccessorScope(prior.intent, p.decision, p.recipient, e, issuedAt)
      ? prior.intent
      : newJoinSuccessorIntent(
          p.decision,
          p.recipient,
          e,
          token(),
          issuedAt + 5 * 60_000,
          issuedAt + 4 * 60 * 60_000,
        )
  assert(
    matchesSuccessorScope(intent, p.decision, p.recipient, e, issuedAt),
    409,
    'join_successor_unavailable',
  )
  const jwt = request.headers.get('cf-access-jwt-assertion'),
    origin = request.headers.get('origin')
  assert(jwt && origin, 401, 'owner_reauth_required')
  const a = (await env.JOIN_INVITATION_APPROVAL!.begin(intent, 'Review current backup restore', {
    jwt,
    origin,
  })) as { nonce?: unknown; options?: unknown } | null
  assert(a && isToken(a.nonce) && a.options, 409, 'join_passkey_unavailable')
  assert(
    store.atomic((tx) => {
      const old = readJoin(tx, node)
      if (
        !old ||
        JSON.stringify(old.decision) !== JSON.stringify(p.decision) ||
        JSON.stringify(old.recipient) !== JSON.stringify(p.recipient)
      )
        return false
      tx.put(successorReviewKey(node), {
        intent,
        nonce: a.nonce as string,
        oldSignature: p.decision.signature,
      } satisfies SuccessorReview)
      return true
    }),
    409,
    'join_successor_unavailable',
  )
  return reply({
    issuedAt,
    expiresAt: intent.expiresAt,
    nonce: a.nonce,
    options: a.options,
    manifestDigest: intent.manifestDigest,
    receiptDigest: intent.receiptDigest,
    keyEpoch: intent.keyEpoch,
    restoreExpiresAt: intent.restoreExpiresAt,
  })
}
async function finishSuccessorJoin(
  store: Store,
  body: JsonObject,
  request: Request,
  env: WorkerEnv,
  now: Now,
  wake?:HandleOptions['wake'],
) {
  exact(body, ['mode', 'successorNode', 'expiresAt', 'nonce', 'assertion'])
  const { a, p, e } = await successorReviewCandidate(store, env, body.successorNode, now),
    node = p.enrolledNodeId,
    row = store.get<SuccessorReview>(successorReviewKey(node))
  assert(
    row &&
      row.oldSignature === p.decision.signature &&
      row.nonce === body.nonce &&
      row.intent.expiresAt === body.expiresAt &&
      isToken(body.nonce) &&
      body.assertion &&
      typeof body.assertion === 'object' &&
      matchesSuccessorScope(row.intent, p.decision, p.recipient, e, now()),
    409,
    'join_successor_unavailable',
  )
  const jwt = request.headers.get('cf-access-jwt-assertion'),
    origin = request.headers.get('origin')
  assert(jwt && origin, 401, 'owner_reauth_required')
  const signed = await a.issueSuccessor!(row.intent, p.decision, p.recipient, {
    jwt,
    origin,
    joinPasskey: {
      label: 'Review current backup restore',
      nonce: row.nonce,
      assertion: body.assertion,
    },
  })
  const d = parseJoinDecision(signed?.body?.decision, successorIssue(row.intent))
  assert(
    d &&
      successorDecisionMatches(row.intent, d) &&
      sameSuccessorRecord(signed.body,joinSuccessorBody(row.intent,d,signed.body.issuedAt)) &&
      signed.body.expiresAt > now() &&
      typeof signed.signature === 'string' &&
      /^[A-Za-z0-9_-]{86}$/u.test(signed.signature),
    409,
    'join_successor_unavailable',
  )
  await wake?.prepare(p.decision.sourceNode,node)
  const ok = store.atomic((tx) => {
    const review = tx.get<SuccessorReview>(successorReviewKey(node))
    if (
      JSON.stringify(review) !== JSON.stringify(row) ||
      signed.body.expiresAt<=now()||
      !replaceJoinWithSuccessor(tx, p, d, {
        oldTicketHash: p.decision.ticketHash,
        newTicketHash: d.ticketHash,
        expiresAt: signed.body.expiresAt,
        restoreExpiresAt: row.intent.restoreExpiresAt,
      })
    )
      return false
    tx.remove(successorReviewKey(node))
    markWake(tx,wakeEnabled(env),p.decision.sourceNode,node)
    return true
  })
  assert(ok, 409, 'join_successor_unavailable')
  await wake?.send(p.decision.sourceNode,node)
  return reply({ status: 'awaiting-recovery-proof', nodeId: node })
}
type MatchRecheck={ticketHash:string,requestedAt:number}
const matchRecheckKey=(recipient:string)=>'join-match-recheck:'+recipient
function matchRecheck(store:Store,p:PendingDatabaseJoin):MatchRecheck|undefined {
 const r=store.get<MatchRecheck>(matchRecheckKey(p.enrolledNodeId))
 return r?.ticketHash===p.decision.ticketHash&&Number.isSafeInteger(r.requestedAt)&&r.requestedAt>0?r:undefined
}
async function requestJoinMatchRecheck(store:Store,request:Request,env:WorkerEnv,now:Now,wake?:HandleOptions['wake']){
 assert(env.GATE_LOGICAL_MATCH_ENABLED==='true'&&typeof env.LOGICAL_MAPPING_CANDIDATES?.summary==='function'&&typeof env.LOGICAL_MAPPING_CANDIDATES.matchSummary==='function',409,'match_unavailable')
 const body=await json(request);exact(body,['recipientNode','sourceNode'])
 assert(identifier(body.recipientNode)&&identifier(body.sourceNode),400,'invalid_match_pair')
 const p=readJoin(store,body.recipientNode)
 assert(p?.recipient&&p.state==='awaiting-artifact'&&p.decision.sourceNode===body.sourceNode&&p.enrolledNodeId===body.recipientNode&&joinSourceLive(store,p.decision.sourceNode)&&joinSourceLive(store,p.enrolledNodeId),409,'match_unavailable')
 const m=await env.LOGICAL_MAPPING_CANDIDATES.summary(p.decision.workspace,p.decision.sourceNode,p.enrolledNodeId)
 assert(m?.source==='approved'&&m.recipient==='approved',409,'mapping_not_approved')
 const prior=matchRecheck(store,p),current=now()
 if(!prior||current-prior.requestedAt>=30_000||current<prior.requestedAt)
  await wake?.prepare(p.decision.sourceNode,p.enrolledNodeId)
 const requestedAt=store.atomic(tx=>{
  const live=readJoin(tx,p.enrolledNodeId)
  assert(live?.state==='awaiting-artifact'&&live.decision.ticketHash===p.decision.ticketHash&&joinSourceLive(tx,p.decision.sourceNode)&&joinSourceLive(tx,p.enrolledNodeId),409,'match_unavailable')
  const t=now(),old=matchRecheck(tx,p)
  // Double click/reload does not keep invalidating ongoing verification.
  if(old&&t-old.requestedAt>=0&&t-old.requestedAt<30_000)return old.requestedAt
  tx.put(matchRecheckKey(p.enrolledNodeId),{ticketHash:p.decision.ticketHash,requestedAt:t})
  markWake(tx,wakeEnabled(env),p.decision.sourceNode,p.enrolledNodeId)
  return t
 })
 await wake?.send(p.decision.sourceNode,p.enrolledNodeId)
 return reply({status:'waiting-for-fresh-evidence',requestedAt},202)
}
function r2JoinReady(env:WorkerEnv){
 return env.GATE_JOIN_R2_RESTORE_ENABLED==='true'&&env.GATE_JOIN_PASSKEY_REQUIRED==='true'&&!!env.JOIN_INVITATION_APPROVAL&&typeof env.JOIN_R2_RESTORE_OWNER?.status==='function'&&!!env.JOIN_R2_SOURCE_EVIDENCE&&!!env.JOIN_R2_ENVELOPE&&!!env.JOIN_R2_CHUNK_READER&&!!joinAuthority(env);
}
// Evidence is exact to the invitation's immutable baseline. Workspace mode
// cannot offer a passkey ceremony until the independently verified deposit
// exists. Never downgrade to source-assisted custody without explicit scope.
// Only an allowlisted reason may leave the owner inventory boundary. Never
// forward provider exceptions, manifest identities, or recovery key fields.
type RestoreEvidenceReason = 'restore-status-timeout'|'restore-status-unavailable'|
  'source-evidence-timeout'|'source-evidence-unavailable'|'source-evidence-mismatch'|'restore-intent-invalid';

async function readR2JoinEvidence(p:PendingDatabaseJoin,env:WorkerEnv){
  let evidence;
  try {
    evidence=await env.JOIN_R2_SOURCE_EVIDENCE!.evidence(
      p.decision.workspace,p.decision.sourceNode,p.decision.dataset,p.decision.graphId);
  } catch {
    return {evidence:null,reason:'source-evidence-unavailable' as const};
  }
  if(!evidence)return {evidence:null,reason:'source-evidence-unavailable' as const};
  const exact=evidence.manifestDigest===p.decision.manifestDigest&&
    evidence.receiptDigest===p.decision.receiptDigest&&evidence.generation===p.decision.generation&&
    evidence.keyEpoch===p.decision.keyEpoch&&evidence.workspace===p.decision.workspace&&
    evidence.graphId===p.decision.graphId&&evidence.sourceNode===p.decision.sourceNode&&
    evidence.dataset===p.decision.dataset;
  return exact?{evidence,reason:null}:{evidence:null,reason:'source-evidence-mismatch' as const};
}

async function r2JoinEvidence(p:PendingDatabaseJoin,env:WorkerEnv){
  return (await readR2JoinEvidence(p,env)).evidence;
}
async function r2JoinIntent(store:Store,env:WorkerEnv,nodeId:unknown,expiresAt:number,now:Now){
 assert(r2JoinReady(env)&&identifier(nodeId)&&Number.isSafeInteger(expiresAt),409,'join_r2_unavailable')
 const p=readJoin(store,nodeId as string)
 assert(p?.recipient&&p.state==='awaiting-artifact'&&p.enrolledNodeId===nodeId&&joinSourceLive(store,p.decision.sourceNode)&&joinSourceLive(store,nodeId as string),409,'join_r2_unavailable')
 const successor=store.get<{newTicketHash:string;
     restoreExpiresAt:number;
     fingerprint:string}>('database-join-successor:'+p.enrolledNodeId);
 assert(!successor||successor.newTicketHash!==p.decision.ticketHash||
   successor.fingerprint!==p.enrolledFingerprint||successor.restoreExpiresAt<=now(),409,'join_successor_restore_already_approved')
 let status,e;
 try{[status,e]=await Promise.all([
   env.JOIN_R2_RESTORE_OWNER!.status!(p.decision,p.recipient),
   r2JoinEvidence(p,env),
 ])}catch{throw new Problem(409,'join_r2_unavailable')}
 assert(status&&(status.state==='not-started'||status.state==='resume-required'),409,'join_r2_unavailable')
 return r2JoinIntentFromEvidence(store,env,p,expiresAt,now,status,e)
}
type R2OwnerStatus=Awaited<ReturnType<NonNullable<NonNullable<WorkerEnv['JOIN_R2_RESTORE_OWNER']>['status']>>>;
function r2JoinIntentFromEvidence(store:Store,env:WorkerEnv,p:PendingDatabaseJoin,expiresAt:number,now:Now,status:R2OwnerStatus|null,e:Awaited<ReturnType<typeof r2JoinEvidence>>){
 // Read-only reuse requires the same exact stored claim and live pair after the
 // independent RPCs. The mutation path still re-reads both private authorities.
 assert(p.recipient&&p.state==='awaiting-artifact'&&JSON.stringify(readJoin(store,p.enrolledNodeId))===JSON.stringify(p)&&joinSourceLive(store,p.decision.sourceNode)&&joinSourceLive(store,p.enrolledNodeId),409,'join_r2_unavailable')
 assert(status&&(status.state==='not-started'||status.state==='resume-required'),409,'join_r2_unavailable')
 const renewal=status.state==='resume-required'?status.renewalScope:undefined
 assert(status.state!=='resume-required'||renewal,409,'join_r2_unavailable')
 // A valid prior source-assisted permit stays source-assisted. A prior
 // workspace permit cannot silently downgrade if the flag is disabled.
 const workspaceMode=renewal?Object.hasOwn(renewal,'workspaceRecoveryFingerprint'):env.GATE_WORKSPACE_RECOVERY_RELEASE_ENABLED==='true'
 assert(!workspaceMode||env.GATE_WORKSPACE_RECOVERY_RELEASE_ENABLED==='true',409,'join_r2_unavailable')
 assert(e,409,'join_r2_unavailable')
 const intent:JoinRestoreIntent={kind:'r2-existing-baseline',workspace:p.decision.workspace,graphId:p.decision.graphId,ticketHash:p.decision.ticketHash,sourceNode:p.decision.sourceNode,recipientNode:p.recipient.nodeId,sourceRecoveryFingerprint:e.recoveryFingerprint,recipientFingerprint:p.recipient.fingerprint,recipientRecoveryFingerprint:p.recipient.recoveryFingerprint,dataset:p.decision.dataset,manifestDigest:p.decision.manifestDigest,receiptDigest:p.decision.receiptDigest,generation:p.decision.generation,keyEpoch:p.decision.keyEpoch,policyEpoch:e.policyEpoch,expiresAt,...(workspaceMode?{workspaceRecoveryFingerprint:e.workspaceRecoveryFingerprint,workspaceRecoveryEnvelopeSHA256:e.workspaceRecoveryEnvelopeSHA256,workspaceRecoveryKeyId:e.workspaceRecoveryKeyId}:{})}
 assert(validJoinRestoreIntent(intent,env.WORKSPACE_ID??'',env.SYNC_AUTHORITY_GRAPH_ID??'',now()),409,'join_r2_unavailable')
 const {expiresAt:_,...scope}=intent
 // RPC serialization may reorder own fields. The validated scope consists
 // entirely of primitive values; compare every exact field, not key order.
 assert(!renewal||(typeof renewal==='object'&&!Array.isArray(renewal)&&
   Object.keys(scope).length===Object.keys(renewal).length&&
   Object.entries(scope).every(([key,value])=>Object.hasOwn(renewal,key)&&
     renewal[key as keyof typeof renewal]===value)),409,'join_r2_unavailable')
 return {intent,decision:p.decision,recipient:p.recipient}
}
async function beginR2JoinRestore(store:Store,request:Request,env:WorkerEnv,now:Now){
 const body=await json(request);exact(body,['recipientNode'])
 const issuedAt=now(),expiresAt=issuedAt+4*60*60_000
 const p=await r2JoinIntent(store,env,body.recipientNode,expiresAt,now)
 const jwt=request.headers.get('cf-access-jwt-assertion'),origin=request.headers.get('origin');assert(jwt&&origin,401,'owner_reauth_required')
 let a;try{a=await env.JOIN_INVITATION_APPROVAL!.begin(p.intent,'Restore from R2',{jwt,origin}) as {nonce?:unknown,options?:unknown}|null}catch{throw new Problem(409,'join_r2_unavailable')}
 assert(a&&isToken(a.nonce)&&a.options,409,'join_passkey_unavailable')
 return reply({issuedAt,expiresAt,nonce:a.nonce,options:a.options,intent:p.intent})
}
async function approveR2JoinRestore(store:Store,request:Request,env:WorkerEnv,now:Now,wake?:HandleOptions['wake']){
 const body=await json(request);exact(body,['recipientNode','expiresAt','nonce','assertion'])
 assert(Number.isSafeInteger(body.expiresAt)&&isToken(body.nonce)&&body.assertion&&typeof body.assertion==='object',409,'join_passkey_required')
 const p=await r2JoinIntent(store,env,body.recipientNode,Number(body.expiresAt),now)
 const jwt=request.headers.get('cf-access-jwt-assertion'),origin=request.headers.get('origin');assert(jwt&&origin,401,'owner_reauth_required')
 let result;try{result=await env.JOIN_R2_RESTORE_OWNER!.approve(p.intent,p.decision,p.recipient,{jwt,origin,joinPasskey:{label:'Restore from R2',nonce:body.nonce,assertion:body.assertion}}) as {status?:unknown}}catch{throw new Problem(409,'join_r2_unavailable')}
 assert(result&&['approved','already-approved'].includes(String(result.status)),409,'join_r2_unavailable')
 if(result.status==='approved'&&wakeEnabled(env)){
  await wake?.prepare(p.decision.sourceNode,p.recipient.nodeId)
  store.atomic(tx=>markWake(tx,true,p.decision.sourceNode,p.recipient.nodeId))
  await wake?.send(p.decision.sourceNode,p.recipient.nodeId)
 }
 return reply({status:'restore-approved',nodeId:p.recipient.nodeId})
}
async function beginJoinPairing(store:Store, request:Request, env:WorkerEnv, now:Now,wake?:HandleOptions['wake']):Promise<Response>{
  assert(env.GATE_JOIN_PASSKEY_REQUIRED==='true'&&env.JOIN_INVITATION_APPROVAL&&joinAuthority(env),409,'database_join_unavailable')
  const body=await json(request)
  if(Object.hasOwn(body,'successorNode'))return beginSuccessorJoin(store,body,request,env,now,wake)
  if(Object.hasOwn(body,'resumeNode'))return beginResumeJoin(store,body,request,env,now)
  exact(body,['label','sourceNode'])
  assert(displayLabel(body.label)&&identifier(body.sourceNode)&&joinSourceLive(store,body.sourceNode as string),409,'database_join_unavailable')
  const label=body.label as string
  assert(label.trim()===label,400,'invalid_label')
  const jwt=request.headers.get('cf-access-jwt-assertion'),origin=request.headers.get('origin')
  assert(jwt&&origin,401,'owner_reauth_required')
  const ticket=token(),issuedAt=now(),expiresAt=joinStepExpiry(issuedAt)
  const intent={workspace:env.WORKSPACE_ID as string,sourceNode:body.sourceNode as string,dataset:'all',strategy:'logical-merge' as const,graphId:env.SYNC_AUTHORITY_GRAPH_ID as string,ticketHash:await digest(ticket),expiresAt}
  let approval:unknown
  try{approval=await env.JOIN_INVITATION_APPROVAL.begin(intent,label,{jwt,origin})}catch{throw new Problem(503,'join_passkey_unavailable')}
  const a=approval as {nonce?:unknown,options?:unknown,error?:unknown}|null
  const diagnostic=['join_passkey_configuration','join_passkey_intent','join_passkey_access','join_passkey_state','join_passkey_busy','join_passkey_not_enrolled','join_passkey_legacy_unavailable','join_passkey_options']
  if(a&&typeof a.error==='string'&&diagnostic.includes(a.error))throw new Problem(409,a.error)
  assert(a&&isToken(a.nonce)&&a.options,409,'join_passkey_unavailable')
  // A pending ticket is not registered or usable. The private approval binds
  // its hash, exact label, source and expiry before the browser can commit.
  return reply({ticket,issuedAt,expiresAt,nonce:a.nonce,options:a.options})
}

async function createPairing(store: Store, request: Request, env: WorkerEnv, now: Now, freshOwner: NonNullable<HandleOptions["freshOwner"]>,wake?:HandleOptions['wake']): Promise<Response> {
  const body = await json(request)
  if(body.mode==='successor')return finishSuccessorJoin(store,body,request,env,now,wake)
  if(body.mode==='resume')return finishResumeJoin(store,body,request,env,now,wake)
  const invite = body.mode === 'invite'
  const origin = invite && gateMachineEnabled(env) ? gateMachineOrigin(env) : null
  if (invite) {
    // Join cannot silently degrade to independent pairing.
    if (body.database === 'join') {
      assert(joinAuthority(env),409,'database_join_unavailable')
      exact(body,['label','mode','database','sourceNode','dataset','strategy',...(env.GATE_JOIN_PASSKEY_REQUIRED==='true'?['passkey']:[]),
        ...(Object.hasOwn(body,'autoApprove')?['autoApprove']:[])])
      assert(!Object.hasOwn(body,'autoApprove')||(env.GATE_JOIN_PASSKEY_REQUIRED==='true'&&isJoinAutoApproveWindow(body.autoApprove)),400,'invalid_join_auto_approve')
      assert(identifier(body.sourceNode) && identifier(body.dataset) &&
        ['empty-bootstrap','logical-merge'].includes(body.strategy as string),400,'invalid_join_source')
    } else if (body.database === 'new') exact(body, ['label', 'mode', 'database'])
    else exact(body, ['label', 'mode'])
    assert(origin, 503, 'pairing_unavailable')
  } else {
    exact(body, ['label', 'fingerprint'])
    assert(isToken(body.fingerprint), 400, 'invalid_fingerprint')
  }
  assert(displayLabel(body.label), 400, 'invalid_label')
  const current = now()
  const needsPasskey=invite&&body.database==='join'&&env.GATE_JOIN_PASSKEY_REQUIRED==='true'
  let pending:{ticket:string,expiresAt:number,nonce:string,assertion:unknown}|null=null
  if(needsPasskey){
    const p=body.passkey
    assert(p&&typeof p==='object'&&!Array.isArray(p),409,'join_passkey_required')
    exact(p as JsonObject,['ticket','expiresAt','nonce','assertion'])
    const v=p as Record<string,unknown>
    assert(body.strategy==='logical-merge'&&body.dataset==='all'&&isToken(v.ticket)&&isToken(v.nonce)&&joinStepExpiryOK(Number(v.expiresAt),current)&&v.assertion&&typeof v.assertion==='object',409,'join_passkey_required')
    pending=v as {ticket:string,expiresAt:number,nonce:string,assertion:unknown}
  }
  const ticket = pending?.ticket ?? token()
  const hash = await digest(ticket)
  const expiresAt = pending?.expiresAt ?? (invite && body.database==='join' ? joinStepExpiry(current) : current + 5 * 60_000)
  const statusId = invite ? crypto.randomUUID() : null
  let decision:DatabaseJoinDecision|null=null
  let bootstrap:JoinBootstrapToken|null=null
  if (invite && body.database==='join') {
    const authority=joinAuthority(env)
    assert(authority && joinSourceLive(store,body.sourceNode as string),409,'database_join_unavailable')
    const intent={workspace:env.WORKSPACE_ID as string,sourceNode:body.sourceNode as string,dataset:body.dataset as string,strategy:body.strategy as DatabaseJoinStrategy,
      graphId:env.SYNC_AUTHORITY_GRAPH_ID as string,ticketHash:hash,expiresAt}
    const jwt=request.headers.get('cf-access-jwt-assertion')
    const origin=request.headers.get('origin')
    assert(jwt && origin,401,'owner_reauth_required')
    // The private authority also checks freshness. Report a stale Access
    // proof as an actionable owner error before invoking that authority.
    if(!needsPasskey)assert(await freshOwner(request,env),409,'owner_reauth_required')
    const proof:JoinOwnerProof=pending?{jwt,origin,joinPasskey:{label:body.label as string,nonce:pending.nonce,assertion:pending.assertion},
      ...(isJoinAutoApproveWindow(body.autoApprove)?{autoApprove:body.autoApprove}:{})}:{jwt,origin}
    let signed:unknown
    try {
      // Join = owner-approved R2 restore + read-only physical mirror follower.
      assert(intent.strategy!=='logical-merge'||env.GATE_PHYSICAL_MIRROR_ENABLED==='true',409,'database_join_mirror_required')
      assert(joinStrategyReady(await authority.readiness(),intent.graphId,intent.strategy),409,'database_join_unavailable')
      signed=await authority.issue(intent,proof)
    }
    catch (error) {if(error instanceof Problem)throw error;throw new Problem(503,'database_join_unavailable')}
    decision=parseJoinDecision(signed,intent)
    assert(decision && now()<expiresAt,409,'database_join_unavailable')
    if(env.GATE_LOGICAL_JOIN_TOKEN_ENABLED==='true'&&decision.strategy==='logical-merge'){
      assert(env.GATE_LOGICAL_MAPPING_SETUP_ENABLED==='true'&&env.LOGICAL_MAPPING_SETUP&&env.LOGICAL_MAPPING_CANDIDATES&&env.GATE_OWNER_POLICY_STEPUP_ENABLED==='true',409,'database_join_unavailable')
      bootstrap=await joinBootstrapToken(env.GATE_JOIN_BOOTSTRAP_PINS,decision);
      assert(bootstrap,409,'database_join_unavailable')
      if(env.GATE_LOGICAL_JOIN_AUTO_SOURCE_ENABLED==='true'){
        assert(authority.sourceTrustFor,409,'database_join_unavailable');let signed;try{signed=await authority.sourceTrustFor(decision)}catch{throw new Problem(409,'database_join_unavailable')}
        assert(signed?.claims?.decision?.signature===decision.signature&&JSON.stringify(signed.claims.pins)===JSON.stringify(bootstrap.pins)&&signed.claims.origin===gateMachineOrigin(env)&&signed.claims.expiresAt>now(),409,'database_join_unavailable')
      }
    }
  }
  if(decision)await wake?.prepare(decision.sourceNode)
  store.atomic((tx) => {
    assert(pruneExpired(tx, 'pairing:', current, 'expiresAt') < maxRecords, 429, 'registry_limit')
    if (statusId) {
      assert(pruneExpired(tx, 'pairing-status:', current, 'retainUntil') < maxRecords, 429, 'registry_limit')
      tx.put('pairing-status:' + statusId, {expiresAt, retainUntil: expiresAt + 5 * 60_000, nodeId: null} satisfies PairingStatusRecord)
    }
    if (decision) assert(decision.expiresAt>now()&&joinSourceLive(tx,decision.sourceNode),409,'database_join_unavailable')
    tx.put('pairing:' + hash, { label: body.label as string, fingerprint: invite ? null : body.fingerprint as string, expiresAt, ...(statusId && {statusId}), ...(decision && {databaseJoin:decision}) } satisfies PairingRecord)
    audit(tx, 'pairing.created', null, current)
    if(decision)markWake(tx,wakeEnabled(env),decision.sourceNode)
  })
  if(decision)await wake?.send(decision.sourceNode)
  if (invite) {
    // The payload is a transport envelope, not a JWT or a signature. The
    // high-entropy ticket is hashed in the registry and consumed atomically.
    const payload = JSON.stringify({ origin, workspace: env.WORKSPACE_ID, ticket, expiresAt, ...(bootstrap?{join:bootstrap}:{}) })
    const pairingToken = (bootstrap?'wickpair2.':'wickpair1.') + btoa(payload).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
    return reply({ pairingToken, expiresAt, pairingId: statusId, serverTime: now() }, 201)
  }
  return reply({ ticket, expiresAt }, 201)
}

async function enroll(store: Store, request: Request, env: WorkerEnv, now: Now,wake?:HandleOptions['wake']): Promise<Response> {
  const body = await json(request)
  exact(body, ['ticket', 'platform', 'fingerprint', 'publicKey', 'proof'])
  assert(isToken(body.ticket) && ['linux', 'android', 'darwin', 'windows'].includes(body.platform as string) &&
    isToken(body.fingerprint), 400, 'invalid_enrollment')
  const fingerprint = body.fingerprint
  assert(await verifyEnrollment(body, env.WORKSPACE_ID), 401, 'invalid_device_proof')
  const secret = token()
  const [ticketHash, tokenHash] = await Promise.all([digest(body.ticket), digest(secret)])
  const observed = now()
  const candidate=store.get<PairingRecord>('pairing:'+ticketHash)
  if(candidate?.databaseJoin&&candidate.expiresAt>observed)await wake?.prepare(candidate.databaseJoin.sourceNode)
  const current = now()
  const {node,source}=store.atomic((tx) => {
    const ticketKey = 'pairing:' + ticketHash
    const pairing = tx.get<PairingRecord>(ticketKey)
    assert(pairing && pairing.expiresAt > current &&
      (pairing.fingerprint === fingerprint || (pairing.fingerprint === null && gateMachineEnabled(env))),
      401, 'invalid_pairing')
    assert(activeNodes(tx).length < maxRecords, 429, 'registry_limit')
    const publicKey = body.publicKey as { x: string, y: string }
    const node: NodeRecord = {
      id: crypto.randomUUID(), label: pairing.label, platform: body.platform as Platform,
      fingerprint, tokenHash, sequence: 0, createdAt: current,
      deviceKey: { kty: 'EC', crv: 'P-256', x: publicKey.x, y: publicKey.y },
      requiresDeviceProof: needsDeviceProof(env),
      legacyDeviceAuthExplicit: !needsDeviceProof(env),
      lastSeen: null, revokedAt: null, version: null,
    }
    if (pairing.databaseJoin) {
      assert(joinAuthority(env) && pairing.databaseJoin.ticketHash===ticketHash &&
        pairing.databaseJoin.expiresAt>current && pairing.databaseJoin.graphId===env.SYNC_AUTHORITY_GRAPH_ID && recordJoin(tx,node,pairing.databaseJoin),409,'database_join_unavailable')
    }
    tx.put('node:' + node.id, node)
    tx.remove(ticketKey)
    if (pairing.statusId) {
      const statusKey = 'pairing-status:' + pairing.statusId
      const status = tx.get<PairingStatusRecord>(statusKey)
      assert(status && status.nodeId === null, 409, 'pairing_status_unavailable')
      tx.put(statusKey, {...status, nodeId: node.id})
    }
    audit(tx, 'node.enrolled', node.id, current)
    const source=pairing.databaseJoin?.sourceNode
    if(source)markWake(tx,wakeEnabled(env),source)
    return {node:publicNode(node),source}
  })
  if(source)await wake?.send(source)
  return reply({ node, token: secret, workspace: env.WORKSPACE_ID }, 201)
}

function readPairingStatus(store: Store, id: string, current: number): Response {
  return store.atomic(tx => {
    const record = tx.get<PairingStatusRecord>('pairing-status:' + id)
    assert(record && record.retainUntil > current, 404, 'pairing_unavailable')
    let node: NodeRecord | undefined
    if (record.nodeId) {
      node = tx.get<NodeRecord>('node:' + record.nodeId) ?? tx.get<NodeRecord>('revoked-node:' + record.nodeId)
      assert(node, 404, 'pairing_unavailable')
    }
    const status = node
      ? node.revokedAt !== null ? 'revoked' : node.lastSeen === null ? 'paired' : 'connected'
      : record.expiresAt <= current ? 'expired' : 'waiting'
    const join=node && readJoin(tx,node.id)
    return reply({pairingId:id,expiresAt:record.expiresAt,status,...(node && {node:publicNode(node)}),
      ...(join && {databaseJoin:{state:join.state,strategy:join.decision.strategy}})})
  })
}

async function createCommand(store: Store, nodeId: string, request: Request, env: WorkerEnv, now: Now, sign: Signer): Promise<Response> {
  const body = await json(request)
  exact(body, ['kind', 'connectorId'], ['revision'])
  const needsRevision = requiresRevision.has(body.kind as string)
  assert(commandKinds.has(body.kind as string) && identifier(body.connectorId) &&
    (needsRevision ? identifier(body.revision) : !Object.hasOwn(body, 'revision')), 400, 'invalid_command')
  const current = now()
  const prefix = 'command:' + nodeId + ':'
  const receipts = 'receipt:' + nodeId + ':'
  const orderKey = 'command-order:' + nodeId
  const command = {
    id: crypto.randomUUID(), workspace: env.WORKSPACE_ID as string, nodeId,
    kind: body.kind as CommandKind, connectorId: body.connectorId, revision: (body.revision ?? null) as string | null,
    issuedAt: current, expiresAt: current + 120_000,
  }
  // Signing is async. Commit the signed ordinal only if it still follows the
  // persisted counter. Neither a lost race nor a signer failure queues work.
  for (let attempt = 0; attempt < 8; attempt++) {
    const node = store.get<NodeRecord>('node:' + nodeId)
    assert(node && node.revokedAt == null, 404, 'node_unavailable')
    const previous = store.get<number>(orderKey) ?? 0
    const order = previous + 1
    assert(Number.isSafeInteger(order) && order > 0, 503, 'registry_unavailable')
    const proposal: CommandProposal = { ...command, order }
    try {
      proposal.signature = await sign(proposal, env, request)
    } catch (err) {
      // A refused owner proof is not an outage: the owner must sign in to
      // Access again. Every other signer failure stays a generic 503.
      if (err instanceof SignerRefused) throw new Problem(401, 'owner_reauth_required')
      throw err
    }
    const committed = store.atomic((tx) => {
      const node = tx.get<NodeRecord>('node:' + nodeId)
      assert(node && node.revokedAt == null, 404, 'node_unavailable')
      const at = now()
      assert(command.expiresAt > at, 409, 'expired_command')
      const pending = pruneExpired(tx, prefix, at, 'expiresAt')
      const recorded = pruneExpired(tx, receipts, at, 'expiresAt')
      // Each accepted command reserves its future result slot until expiry.
      assert(pending + recorded < maxRecords, 429, 'registry_limit')
      if ((tx.get<number>(orderKey) ?? 0) !== previous) return false
      tx.put(orderKey, order)
      tx.put(prefix + proposal.id, proposal)
      audit(tx, 'command.queued', nodeId, at, proposal.id)
      return true
    })
    if (committed) return reply({ command: proposal }, 201)
  }
  throw new Problem(409, 'command_order_busy')
}

function activeNodes(tx: Store): NodeRecord[] {
  const active: NodeRecord[] = []
  // Legacy registries counted revoked records within the same 200-slot cap.
  // Move legacy tombstones before applying the new active-only capacity.
  for (const [key, node] of tx.list<NodeRecord>('node:', maxRecords)) {
    if (node.revokedAt != null) {
      tx.put('revoked-node:' + node.id, node)
      tx.remove(key)
    } else active.push(node)
  }
  return active
}

const revokeComplete: RevocationComplete = (tx, node, now) => audit(tx, "node.revocation_complete", node, now)

// ---- Fix / Update ----
const REPAIR_ONLINE_MS = 20 * 60_000
const REVOCATION_RETRY_COOLDOWN = 10_000

// Owner: one-time install link bound to this node (hashed at rest, 15 min, single use).
async function createInstallToken(store: Store, nodeId: string, request: Request, env: WorkerEnv, now: Now): Promise<Response> {
  exact(await json(request), [])
  const current = now(), secret = token(), hash = await digest(secret)
  const gate = new URL(request.url).origin
  const node = store.get<NodeRecord>('node:' + nodeId) ?? store.get<NodeRecord>('revoked-node:' + nodeId)
  assert(node, 404, 'node_unavailable')
  const targets = deviceTargets(env), status = versionStatus(node.build, targets)
  const command = installCommand(gate, secret)
  store.atomic(tx => {
    for (const [key, r] of tx.list<InstallTokenRecord>(installTokenPrefix, maxRecords))
      if (current > Math.max(r.expiresAt, r.reportUntil ?? 0)) tx.remove(key)
    tx.put(installTokenPrefix + hash, newInstallTokenRecord(nodeId, current))
    audit(tx, 'device.install_token_created', nodeId, current)
  })
  return reply({ command, expiresAt: current + 15 * 60_000, targets, versionStatus: status, llm: installLLMText(nodeId, command, targets, status) }, 201)
}

// Unauthenticated: the one-time token is the credential. Consumed on first fetch.
async function serveInstallScript(store: Store, secret: string, request: Request, env: WorkerEnv, now: Now): Promise<Response> {
  const hash = await digest(secret), current = now(), gate = new URL(request.url).origin
  const record = store.atomic(tx => {
    const r = tx.get<InstallTokenRecord>(installTokenPrefix + hash)
    const denied = installTokenDenial(r, current)
    if (denied) throw new Problem(denied === 'install_token_unknown' ? 404 : 410, denied)
    const used = { ...r!, usedAt: current, reportUntil: current + INSTALL_REPORT_TTL }
    tx.put(installTokenPrefix + hash, used)
    audit(tx, 'device.install_script_served', used.nodeId, current)
    return used
  })
  let script: string
  try { script = renderInstallScript({ gate, token: secret, nodeId: record.nodeId, targets: deviceTargets(env) }) }
  catch { throw new Problem(503, 'install_script_input_invalid') }
  return new Response(script, { status: 200, headers: { 'content-type': 'text/x-shellscript; charset=utf-8', 'cache-control': 'no-store',
    'x-content-type-options': 'nosniff', 'x-wick-script-sha256': await scriptSHA256(script) } })
}

async function acceptInstallReport(store: Store, secret: string, request: Request, now: Now): Promise<Response> {
  const body = await json(request), hash = await digest(secret), current = now()
  const report = parseInstallReport(body, current)
  assert(report, 400, 'install_report_invalid')
  return store.atomic(tx => {
    const r = tx.get<InstallTokenRecord>(installTokenPrefix + hash)
    assert(r, 404, 'install_token_unknown')
    assert(r.usedAt !== null, 409, 'install_token_not_used')
    assert(r.reportUntil !== null && current <= r.reportUntil, 410, 'install_report_expired')
    tx.put(installTokenPrefix + hash, { ...r, report })
    audit(tx, 'device.install_' + report!.state, r.nodeId, current)
    return reply({ ok: true })
  })
}

// Owner: wake intent "repair" to an online node whose plugin reports it.
async function requestRepair(store: Store, nodeId: string, request: Request, env: WorkerEnv, now: Now, wake?: HandleOptions['wake']): Promise<Response> {
  const node = store.get<NodeRecord>('node:' + nodeId)
  assert(node && node.revokedAt == null, 404, 'node_unavailable')
  assert(supportsRepair(node.build), 409, 'repair_not_supported')
  assert(node.lastSeen !== null && now() - node.lastSeen <= REPAIR_ONLINE_MS, 409, 'node_offline')
  return await requestBackupV2(store, nodeId, 'repair', request, env, now, wake)
}

// Owner: "Retry now" for a pending revocation (same fence as the alarm).
async function retryRevocation(store: Store, nodeId: string, request: Request, env: WorkerEnv, now: Now): Promise<Response> {
  exact(await json(request), [])
  const node = store.get<NodeRecord>('revoked-node:' + nodeId)
  assert(node && node.revokedAt != null, 404, 'revocation_unavailable')
  const before = pendingRevocationList(store, env).items.find(i => i.node === nodeId)
  assert(pendingRevocation(store, env.WORKSPACE_ID, nodeId, env).length, 409, 'revocation_not_pending')
  assert(!before?.lastAttemptAt || now() - before.lastAttemptAt >= REVOCATION_RETRY_COOLDOWN, 429, 'revocation_retry_cooldown')
  store.atomic(tx => audit(tx, 'node.revocation_retry', nodeId, now()))
  await runRevocation(store, env, nodeId, now, revokeComplete)
  const pending = pendingRevocation(store, env.WORKSPACE_ID, nodeId, env)
  const after = pendingRevocationList(store, env).items.find(i => i.node === nodeId)
  return reply({ propagation: pending.length ? 'pending' : 'complete', pending, lastErrors: after?.lastErrors ?? [] }, pending.length ? 503 : 200)
}

export async function revoke(store: Store, env: WorkerEnv, actor: string, nodeId: string, current: number,
  schedule?: (time: number) => Promise<void>,closeDevice?:HandleOptions['closeWake']): Promise<Response> {
  // Arm before the tombstone/write and again afterwards to close the
  // alarm-delivery window for an immediately due or pre-existing alarm.
  if (schedule) await schedule(current + 1000)
  // Owner revoke also ends any Join auto-approve grant for this device.
  const revokedTickets=[...store.list<PendingDatabaseJoin>('database-join:',201)].filter(([,r])=>
    r.enrolledNodeId===nodeId||r.decision.sourceNode===nodeId).map(([,r])=>r.decision.ticketHash)
  const node = store.atomic((tx) => {
    const key = 'node:' + nodeId
    const archived = 'revoked-node:' + nodeId
    const node = tx.get<NodeRecord>(archived) ?? tx.get<NodeRecord>(key)
    assert(node, 404, 'node_unavailable')
    if (node.revokedAt == null) {
      node.revokedAt = current
      node.tokenHash = null
      delete node.deltaSyncReadyAt
      delete node.nativeRuntime
      tx.remove(syncKey(node.id))
      clearWake(tx,node.id)
      revokeJoin(tx,nodeId)
      for (const [key] of tx.list('command:' + nodeId + ':')) tx.remove(key)
      audit(tx, 'node.revoked', nodeId, current)
    }
    tx.put(archived, node)
    tx.remove(key)
    enqueueRevocation(tx, env.WORKSPACE_ID as string, actor, nodeId, current)
    return node
  })
  closeDevice?.(nodeId)
  for(const t of revokedTickets)await env.JOIN_INVITATION_APPROVAL?.joinAutoUpdate?.(t,'revoke').catch(()=>false)
  try {
    if (schedule) await schedule(current + 1000)
  } catch {
    // Pending remains durable; owner readback must not report success.
  }
  await runRevocation(store, env, nodeId, () => current, revokeComplete)
  const pending = pendingRevocation(store, env.WORKSPACE_ID, nodeId, env)
  return reply({node:publicNode(node),propagation:pending.length ? "pending" : "complete",pending},pending.length ? 503 : 200)
}

function compactTargets(t: ReturnType<typeof deviceTargets>) {
  return { ...(t.coreRef ? { coreRef: t.coreRef } : {}), ...(t.pluginRef ? { pluginRef: t.pluginRef } : {}), ...(t.repo ? { repo: t.repo } : {}) }
}

function nodeWork(tx: Store, node: NodeRecord, operation: string, body: JsonObject, current: number,
  machineHeartbeat: boolean, deltaEnabled: boolean, targets?: ReturnType<typeof deviceTargets>): object {
  const prefix = 'command:' + node.id + ':'
  if (operation === 'heartbeat') {
    exact(body, ['version'], machineHeartbeat ? ['deltaSyncReady', 'syncReceipt', 'joinRecoveryPublic', 'nativeRuntime', 'build'] : [])
    assert(displayLabel(body.version), 400, 'invalid_version')
    // This field is admitted only on the verified machine heartbeat. Its
    // values are observations, never permission or evidence for either sync path.
    if (Object.hasOwn(body,'nativeRuntime')) {
      const runtime=parseNativeRuntime(body.nativeRuntime)
      assert(runtime,400,'invalid_native_runtime')
      node.nativeRuntime={...runtime,observedAt:current}
    }
    // Advisory build report, parsed tolerantly: a bad field is dropped, never a refused heartbeat.
    const build = Object.hasOwn(body,'build') ? parseDeviceBuild(body.build, current) : null
    if (build) node.build = build
    node.lastSeen = current
    node.version = body.version
    const sync = machineHeartbeat ? heartbeatSync(tx, node, body, current, deltaEnabled) : {}
    return { node: publicNode(node), ...sync, ...(build && targets ? { targets: compactTargets(targets) } : {}) }
  }
  if (operation === 'poll') {
    exact(body, [])
    return { commands: tx.list<CommandProposal>(prefix, maxRecords).map(([, command]) => command)
      .filter((command) => command.expiresAt > current && Number.isSafeInteger(command.order) && command.order > 0)
      .sort((a, b) => a.order - b.order).slice(0, 25) }
  }
  exact(body, ['commandId', 'result'])
  assert(identifier(body.commandId) && ['applied', 'rejected', 'failed'].includes(body.result as string), 400, 'invalid_ack')
  const receipts = 'receipt:' + node.id + ':'
  const receiptKey = receipts + body.commandId
  const previous = tx.get<ReceiptRecord>(receiptKey)
  if (previous && previous.expiresAt > current) {
    assert(previous.result === body.result, 409, 'conflicting_ack')
    return { outcome: 'recorded' }
  }
  const command = tx.get<CommandProposal>(prefix + body.commandId)
  assert(command && command.expiresAt > current, 404, 'command_unavailable')
  // Acknowledging swaps a pending entry for a receipt without increasing
  // capacity. Do not evict receipts or reject accepted v2 commands at ACK.
  // Pre-v2 pending entries did not reserve slots; bound only those legacy ACKs.
  if (!Number.isSafeInteger(command.order) || command.order <= 0) {
    assert(pruneExpired(tx, receipts, current, 'expiresAt') < maxRecords, 429, 'registry_limit')
  }
  tx.put(receiptKey, { result: body.result as string, expiresAt: current + 300_000 } satisfies ReceiptRecord)
  tx.remove(prefix + body.commandId)
  audit(tx, 'command.' + body.result, node.id, current, command.id)
  return { outcome: 'recorded' }
}

async function issueWakeTicket(store:Store,id:string,request:Request,env:WorkerEnv,now:Now):Promise<Response> {
  try {
    assert(wakeEnabled(env),404,'not_found')
    const auth=request.headers.get('authorization')??'',secret=auth.startsWith('Bearer ')?auth.slice(7):''
    assert(isToken(secret),401,'invalid_node')
    const enrolled=store.get<NodeRecord>('node:'+id)
    const [hash,body,ticket]=await Promise.all([digest(secret),json(request,true),prepareWakeTicket()])
    exact(body.value,[])
    assert(enrolled?.requiresDeviceProof===true&&enrolled.revokedAt===null&&
      enrolled.tokenHash===hash&&await verifyDeviceProof(enrolled,env.WORKSPACE_ID,request,hash,body.raw),
      401,'invalid_node')
    const expiresAt=store.atomic(tx=>{
      const node=authenticateNode(tx,id,hash,request)
      assert(node.requiresDeviceProof===true&&node.fingerprint===enrolled.fingerprint&&
        node.deviceKey?.x===enrolled.deviceKey?.x&&node.deviceKey?.y===enrolled.deviceKey?.y,401,'invalid_node')
      tx.put('node:'+id,node)
      return retainWakeTicket(tx,id,ticket.hash,now())
    })
    assert(expiresAt,401,'invalid_node')
    return reply({ticket:ticket.secret,expiresAt})
  }catch(e){return e instanceof Problem?reply({error:e.code},e.status):reply({error:'invalid_node'},401)}
}

async function nodeRequest(store: Store, id: string, op: string, request: Request, env: WorkerEnv, now: Now,
  machineHeartbeat: boolean,wake?:HandleOptions['wake']): Promise<Response> {
  const auth = request.headers.get('authorization') ?? ''
  const secret = auth.startsWith('Bearer ') ? auth.slice(7) : null
  assert(isToken(secret), 401, 'invalid_node')
  const enrolled = store.get<NodeRecord>('node:' + id)
  const proofRequired = needsDeviceProof(env, enrolled)
  const [hash, parsed] = await Promise.all([digest(secret), json(request, proofRequired)])
  const withBytes = parsed as JsonWithBytes
  if (proofRequired) {
    assert(enrolled?.tokenHash === hash && enrolled.revokedAt == null &&
      await verifyDeviceProof(enrolled, env.WORKSPACE_ID, request, hash, withBytes.raw), 401, 'invalid_node')
  }
  const current = now()
  const body=proofRequired ? withBytes.value : parsed as JsonObject
  const authority=joinAuthority(env)
  const wantsJoin=Object.hasOwn(body,'joinRecoveryPublic')
  const verifiedMachine=machineHeartbeat && gateMachineEnabled(env) && proofRequired
  const recovery=wantsJoin ? await parseRecoveryPublic(body.joinRecoveryPublic) : null
  if (wantsJoin) assert(op==='heartbeat' && verifiedMachine && authority && recovery,400,'database_join_unavailable')
  const {result,pending}=store.atomic((tx) => {
    let pending:PendingDatabaseJoin|undefined
    const node = authenticateNode(tx, id, hash, request)
    // Verify that the proof was checked for the same registered device key.
    // Authorization, replay update and the action are then atomic.
    if (needsDeviceProof(env, node)) {
      assert(proofRequired && node.fingerprint === enrolled?.fingerprint &&
        node.deviceKey?.x === enrolled?.deviceKey?.x && node.deviceKey?.y === enrolled?.deviceKey?.y, 401, 'invalid_node')
      node.requiresDeviceProof = true
      delete node.legacyDeviceAuthExplicit
    }
    if (wantsJoin && recovery) {
      const claim=claimJoin(tx,node,recovery,now())
      assert(claim && claim.decision.graphId===env.SYNC_AUTHORITY_GRAPH_ID,409,'database_join_unavailable')
      pending=claim
    }
    const result = nodeWork(tx,node,op,body,current,verifiedMachine,deltaSyncEnabled(env),deviceTargets(env))
    tx.put('node:' + node.id, node)
    return {result,pending}
  })
  if (pending?.recipient && (pending.state==='awaiting-authority'||pending.state==='awaiting-recovery-proof'||pending.state==='expired'&&env.GATE_JOIN_PASSKEY_REQUIRED==='true') && authority) {
    try {
      const queued=await authority.queueJoin(pending.decision,pending.recipient)
      const status=(queued as {status?:string}|null)?.status
      if((status==='queued')||
        (status==='challenged'&&pending.state!=='awaiting-recovery-proof')||
        (status==='expired'&&pending.state!=='expired'))await wake?.prepare(pending.decision.sourceNode,id)
      const changed=store.atomic(tx=>{
        const before=readJoin(tx,id)
        const result=acknowledgeJoin(tx,id,pending!,queued)
        const after=readJoin(tx,id)
        if(result&&JSON.stringify(before)!==JSON.stringify(after)){
          markWake(tx,wakeEnabled(env),pending!.decision.sourceNode,id)
          return true
        }
        return false
      })
      if(changed)await wake?.send(pending!.decision.sourceNode,id)
    } catch {/* Retain the durable exact pending claim for retry. */}
  }
  // Read back only a state label, never a capability, public key or receipt.
  const join=verifiedMachine && authority ? readJoin(store,id) : undefined
  let rebaselineValidation:{operationId:string;
      proposalSHA256:string}|undefined;
  if(verifiedMachine&&op==="heartbeat"&&env.GATE_REBASELINE_OWNER_SETUP_ENABLED==="true"&&id===env.REBASELINE_VALIDATOR_NODE_ID){
    const hint=store.get<{operationId:string;
        proposalSHA256:string;
        expiresAt:number;
        sourceNode:string;
        validatorNode:string;
        graphId:string;
        proofFingerprint:string}>("rebaseline:assignment:"+id),active=store.get<NodeRecord>("node:"+id);
    if(hint&&hint.validatorNode===id&&hint.sourceNode===env.REBASELINE_SOURCE_NODE_ID&&
      hint.graphId===env.SYNC_AUTHORITY_GRAPH_ID&&hint.expiresAt>Math.floor(now()/1000)&&active?.revokedAt===null&&
      active.requiresDeviceProof===true&&active.fingerprint===hint.proofFingerprint&&joinSourceLive(store,
      hint.sourceNode)&&/^[a-f0-9]{64}$/.test(hint.operationId)&&
      /^[a-f0-9]{64}$/.test(hint.proposalSHA256))rebaselineValidation={operationId:hint.operationId,proposalSHA256:hint.proposalSHA256};
  }
  // Stage 2: renew an expired Join step automatically (owner auto-approve window).
  let joinAutoResume:string|undefined
  if(verifiedMachine&&op==='heartbeat'&&join?.recipient&&env.GATE_JOIN_AUTO_RESUME_ENABLED==='true'&&join.state!=='awaiting-artifact')
    joinAutoResume=await autoResumeJoin(store,env,id,now,wake)
  let joinSuccessor:{oldTicketHash:string;
      newTicketHash:string}|undefined;
  if(verifiedMachine&&op==='heartbeat'&&join&&env.GATE_REBASELINE_OWNER_SETUP_ENABLED==='true'&&id===env.REBASELINE_VALIDATOR_NODE_ID){
    const hint=store.get<{oldTicketHash:string;
        newTicketHash:string;
        fingerprint:string;
        expiresAt:number}>('database-join-successor:'+id),n=store.get<NodeRecord>('node:'+id);
    if(hint&&hint.newTicketHash===join.decision.ticketHash&&hint.fingerprint===n?.fingerprint&&
      n?.revokedAt===null&&hint.expiresAt>now()&&joinSourceLive(store,join.decision.sourceNode))joinSuccessor={
        oldTicketHash:hint.oldTicketHash,newTicketHash:hint.newTicketHash};
  }
  return reply({...result,...(join && {databaseJoin:{state:join.state,...(joinAutoResume?{autoResume:joinAutoResume}:{})}}),...(rebaselineValidation?{
        rebaselineValidation}:{}),...(joinSuccessor?{joinSuccessor}:{})})
}

const backupV2Prefix = 'backup-v2:'
const changesPrefix = 'changes:'
function readBackupV2Devices(store: Store): BackupV2Device[] {
  return store.list<BackupV2Device>(backupV2Prefix, 1000).map(([, v]) => v)
}

// Backup v2 node actions. Same bearer + device proof + durable sequence as
// heartbeat (proof is mandatory here); a verified backup is one DO write.
async function backupV2Request(store: Store, id: string, action: BackupV2Action | ChangesAction, request: Request, env: WorkerEnv, now: Now, changes = false, wake?: HandleOptions['wake']): Promise<Response> {
  const auth = request.headers.get('authorization') ?? ''
  const secret = auth.startsWith('Bearer ') ? auth.slice(7) : null
  assert(isToken(secret), 401, 'invalid_node')
  const enrolled = store.get<NodeRecord>('node:' + id)
  assert(enrolled && enrolled.revokedAt == null, 401, 'invalid_node')
  assert(needsDeviceProof(env, enrolled), 401, 'backup_v2_device_proof_required')
  const [hash, parsed] = await Promise.all([digest(secret!), json(request, true)])
  assert(enrolled!.tokenHash === hash && await verifyDeviceProof(enrolled, env.WORKSPACE_ID, request, hash, parsed.raw), 401, 'invalid_node')
  store.atomic(tx => {
    const node = authenticateNode(tx, id, hash, request)
    assert(node.fingerprint === enrolled!.fingerprint, 401, 'invalid_node')
    tx.put('node:' + node.id, node)
  })
  if (!changes && (action as string) === 'intent') {
    // One delivery per owner request; a repeated fetch returns null.
    const req = store.atomic(tx => {
      const current = now(), r = deliverableBackupV2Request(tx.get<BackupV2Request>(backupV2RequestPrefix + id), current)
      if (!r) return null
      const delivered = { ...r, deliveredAt: current }
      tx.put(backupV2RequestPrefix + id, delivered)
      return delivered
    })
    return reply({ request: req ? { id: req.id, intent: req.intent, force: req.force } : null })
  }
  if (!changes && (action as string) === 'report') {
    let report: BackupV2Report
    try { report = parseBackupV2Report(parsed.value, now()) }
    catch (err) { if (err instanceof BackupV2Error) throw new Problem(err.status, err.code); throw err }
    store.atomic(tx => {
      tx.put(backupV2ReportPrefix + id, report)
      const r = tx.get<BackupV2Request>(backupV2RequestPrefix + id)
      if (r && report.requestId === r.id && r.completedAt === null) tx.put(backupV2RequestPrefix + id, { ...r, completedAt: report.reportedAt })
    })
    return reply({ ok: true })
  }
  let result: BackupV2Result & { changes?: ChangesDevice; wakePeers?: boolean }
  try {
    result = changes
      ? await changesNodeAction(action as ChangesAction, id, parsed.value, env, now(), new Map(store.list<ChangesDevice>(changesPrefix, 1000).map(([, d]) => [d.device, d])))
      : await backupV2NodeAction(action as BackupV2Action, id, parsed.value, env, now(), new Map(readBackupV2Devices(store).map(d => [d.device, d])))
  }
  catch (err) { if (err instanceof BackupV2Error) throw new Problem(err.status, err.code); throw new Problem(502, changes ? 'changes_storage_error' : 'backup_v2_storage_error') }
  if (result.record) { const record = result.record; store.atomic(tx => tx.put(backupV2Prefix + id, record)) }
  if (result.changes) {
    const record = result.changes
    // Head move and peer wake marks are one transaction; then wake the
    // peers through the existing Gate wake socket (no polling on devices).
    const peers = store.atomic(tx => {
      tx.put(changesPrefix + id, record)
      const others = result.wakePeers ? activeNodes(tx).map(n => n.id).filter(n => n !== id) : []
      markWake(tx, wakeEnabled(env), ...others)
      return others
    })
    if (peers.length && wake) { await wake.prepare(...peers); await wake.send(...peers) }
  }
  return reply(result.body, result.status)
}

// DASHBOARD_MODE: "manage" (default) or "readonly". Readonly refuses every
// owner write here, server-side; the dashboard only mirrors it. Any other
// value is a configuration error and fails closed.
export function dashboardMode(env: WorkerEnv): 'manage' | 'readonly' | null {
  const mode = env.DASHBOARD_MODE ?? 'manage'
  return mode === 'manage' || mode === 'readonly' ? mode : null
}

export async function handle(request: Request, env: WorkerEnv, store: Store, options: HandleOptions = {}): Promise<Response> {
  const now = options.now ?? Date.now
  const owner = options.owner ?? verifyOwner
  // General owner authentication never substitutes the explicit recent-Access check.
  const freshOwner = options.freshOwner ?? ((r: Request,e: WorkerEnv)=>verifyOwner(r,e,{now,maxTokenAgeSeconds:60}))
  const sign = options.sign ?? signRegistryCommand
  try {
    const path = new URL(request.url).pathname
    assert(identifier(env.WORKSPACE_ID) && proofModeValid(env) && dashboardMode(env), 503, 'workspace_not_configured')
    const route = nodePath.exec(path)
    if (request.method === 'POST' && path === '/v1/enroll') return await enroll(store, request, env, now,options.wake)
    const backupRoute = backupV2Path.exec(path)
    if (request.method === 'POST' && backupRoute) return await backupV2Request(store, backupRoute[1]!, backupRoute[2] as BackupV2Action, request, env, now)
    const changesRoute = changesPath.exec(path)
    if (request.method === 'POST' && changesRoute) return await backupV2Request(store, changesRoute[1]!, changesRoute[2] as ChangesAction, request, env, now, true, options.wake)
    if (request.method === 'POST' && route && nodeOperations.has(route[2])) {
      return await nodeRequest(store, route[1], route[2], request, env, now, options.machineHeartbeat === true,options.wake)
    }
    const install = /^\/install\/([A-Za-z0-9_-]{43})(\/report)?$/.exec(path)
    if (install && request.method === 'GET' && !install[2]) return await serveInstallScript(store, install[1]!, request, env, now)
    if (install && request.method === 'POST' && install[2]) return await acceptInstallReport(store, install[1]!, request, now)
    const actor = await owner(request, env)
    assert(actor, 401, 'owner_required')
    const pairingStatus = /^\/v1\/pairings\/([a-zA-Z0-9_-]{1,64})$/.exec(path)
    if (request.method === 'GET' && pairingStatus) return readPairingStatus(store, pairingStatus[1], now())
    if (request.method === 'GET' && path === '/v1/storage/progress') {
      assert(new URL(request.url).search === '', 400, 'invalid_storage_query')
      const status=env.SYNC_AUTHORITY_STATUS
      const graphId=env.SYNC_AUTHORITY_GRAPH_ID
      if(env.SYNC_AUTHORITY_STATUS_MODE!=='production'||typeof graphId!=='string'||!/^[0-9a-f]{64}$/u.test(graphId)||typeof status?.backupProgress!=='function')
        return reply({status:'unavailable'})
      let timer:ReturnType<typeof setTimeout>|undefined
      try {
        const data=await Promise.race([status.backupProgress(),new Promise<null>(resolve=>{timer=setTimeout(()=>resolve(null),2000)})]) as Record<string,unknown>|null
        if(!data||Object.keys(data).length!==5||data.version!==1||data.mode!=='production'||data.workspaceId!==env.WORKSPACE_ID||data.graphId!==graphId)
          return reply({status:'unavailable'})
        const rows=parseBackupProgress(data.rows)
        if(!rows)return reply({status:'unavailable'})
        const active=new Set(store.atomic(tx=>activeNodes(tx)).map(n=>n.id))
        return reply({status:'configured',rows:rows.filter(r=>active.has(r.nodeId)),checkedAt:now()})
      } catch { return reply({status:'unavailable'}) }
      finally {if(timer!==undefined)clearTimeout(timer)}
    }
    if (request.method === 'GET' && path === '/v1/backup-v2/status') return reply({...backupV2OwnerStatus(env, readBackupV2Devices(store)), twoWay: changesOwnerStatus(store.list<ChangesDevice>(changesPrefix, 1000).map(([, d]) => d)),
      requests: store.list<BackupV2Request>(backupV2RequestPrefix, 1000).map(([k, v]) => ({ device: k.slice(backupV2RequestPrefix.length), ...v })),
      reports: store.list<BackupV2Report>(backupV2ReportPrefix, 1000).map(([k, v]) => ({ device: k.slice(backupV2ReportPrefix.length), ...v }))})
    if (request.method === 'GET' && path === '/v1/storage/status') {
      assert(new URL(request.url).search === '', 400, 'invalid_storage_query')
      if (typeof env.STORAGE_METADATA?.usage !== 'function') return reply({status:'unconfigured'})
      const readUsage = async (read: () => Promise<unknown>, optional = false) => {
        try {
          const usage = await read()
          if (optional && usage === null) return {status:'unconfigured' as const}
          if (!validStorageUsage(usage, now())) return {status:'unavailable' as const}
          // Copy only the validated fields, never a provider response or keys.
          const {bucketName, bytes, objects, complete, checkedAt} = usage
          return {status:'configured' as const, bucketName, bytes, objects, complete, checkedAt}
        } catch {
          return {status:'unavailable' as const}
        }
      }
      const primary = await readUsage(() => env.STORAGE_METADATA!.usage())
      if (typeof env.STORAGE_METADATA.temporaryUsage !== 'function') return reply(primary)
      const temporary = await readUsage(() => env.STORAGE_METADATA!.temporaryUsage!(), true)
      if (primary.status === 'configured' && temporary.status === 'configured' && primary.bucketName === temporary.bucketName) {
        return reply({...primary, temporary:{status:'unavailable'}})
      }
      return reply({...primary, temporary})
    }

    if (request.method === 'GET' && path === '/v1/nodes') {
      const authorityIntegration = await readAuthorityStatus(env)
      const readRebaseline=ownerJoinReadBudget(2000);
      const rebaselineOverview=env.GATE_REBASELINE_OWNER_SETUP_ENABLED==="true"&&
        env.GATE_OWNER_POLICY_STEPUP_ENABLED==="true"&&dashboardMode(env)==='manage'&&env.WORKSPACE_ID&&env.SYNC_AUTHORITY_GRAPH_ID&&
        typeof env.OWNER_POLICY_STEPUP?.rebaselineOverview==="function"&&
          typeof env.OWNER_POLICY_STEPUP.rebaselineBegin==="function"&&
          typeof env.OWNER_POLICY_STEPUP.rebaselineFinish==="function"&&typeof env.OWNER_POLICY_STEPUP.rebaselineStatus==="function"
        ? readRebaseline(async()=>parseRebaselineOverview(await env.OWNER_POLICY_STEPUP!.rebaselineOverview!({jwt:
            request.headers.get("cf-access-jwt-assertion"),origin:env.DASHBOARD_ORIGIN}),env.WORKSPACE_ID!,
          env.SYNC_AUTHORITY_GRAPH_ID!,Math.floor(now()/1000))) : Promise.resolve(null);
      // A configured expired old claim can obtain only a bounded, independent
      // current-finalized successor candidate. Run alongside the owner reads,
      // not after their deadline or after the fresh local enrollment snapshot.
      const successorRead=ownerJoinReadBudget(4000)
      const successorOld=env.GATE_REBASELINE_OWNER_SETUP_ENABLED==='true'&&
        dashboardMode(env)==='manage'&&env.REBASELINE_VALIDATOR_NODE_ID
        ?readJoin(store,env.REBASELINE_VALIDATOR_NODE_ID):null
      const successorPending=successorOld?.recipient&&successorOld.decision.expiresAt<=now()&&successorOld.decision.sourceNode===env.REBASELINE_SOURCE_NODE_ID
        ?successorRead(()=>successorReviewCandidate(store,env,successorOld.enrolledNodeId,now)):Promise.resolve(null)
      const joinRows=store.list<PendingDatabaseJoin>('database-join:',201).map(([,p])=>p)
      const authority=joinAuthority(env)
      // Owner inventory must stay available even when a private Join service
      // stalls. All enrichment here is read-only: a timed-out row reports
      // unknown instead of inventing verified evidence or approval actions.
      const joinStatus=await Promise.all(joinRows.slice(0,200).map(p=>{
        const read=ownerJoinReadBudget();
        return (async()=>{
          let state:string=p.state,sourceTrustExpiresAt:number|null=null,resumeAvailable=false,stateReason:string|null=null
          let dataMatch:MatchResult|null=null
          const refresh=matchRecheck(store,p)
          let recheck:{requestedAt:number,status:string}|null=null
          let r2Restore:string|null=null
          let r2RestoreReason:RestoreEvidenceReason|null=null;
          let restoreRowObservation:JoinRestoreRowObservation|null=null;
          let restoreReadFailure:RestoreEvidenceReason='restore-status-unavailable';
          let evidenceReadFailure:RestoreEvidenceReason='source-evidence-unavailable';
          let recoveryIdentity:{sourceRecoveryFingerprint:string;recipientRecoveryFingerprint:string;keyEpoch:number;workspaceRecoveryFingerprint?:string}|null=null
          let r2Preview:{connectorCount:number;customDefinitionCount:number;verifiedAt:number}|null=null
          let mapping:{source:string;recipient:string;catalogMatch:string;sourceRecords:number|null;recipientRecords:number|null;matchedRecords:number|null}|null=null
          // Independent status RPCs for the same already claimed pair can run
          // together. None is trusted for display until resume status confirms
          // the authority's current exact possession.
          const mappingRead=()=>p.recipient&&typeof env.LOGICAL_MAPPING_CANDIDATES?.summary==='function'
            ?read(()=>env.LOGICAL_MAPPING_CANDIDATES!.summary!(p.decision.workspace,p.decision.sourceNode,p.enrolledNodeId)):Promise.resolve(null);
          const restoreRead=()=>p.recipient&&r2JoinReady(env)&&typeof env.JOIN_R2_RESTORE_OWNER?.status==='function'
            ?read(()=>env.JOIN_R2_RESTORE_OWNER!.status!(p.decision,p.recipient!),reason=>{
              restoreReadFailure=reason==='timeout'?'restore-status-timeout':'restore-status-unavailable';
            }):Promise.resolve(null);
          const evidenceRead=()=>p.recipient&&r2JoinReady(env)&&env.GATE_WORKSPACE_RECOVERY_RELEASE_ENABLED==='true'
            ?read(()=>readR2JoinEvidence(p,env),reason=>{
              evidenceReadFailure=reason==='timeout'?'source-evidence-timeout':'source-evidence-unavailable';
            }):Promise.resolve(null);
          let mappingPending=p.state==='awaiting-artifact'?mappingRead():null;
          let authoritativeNoPermit=false,successorRestorePending=false;
          let renewalCandidate:R2OwnerStatus|null=null;
          let verifiedSourceObservation:{evidence:JoinSourceEvidence|null;reason:RestoreEvidenceReason|null}|undefined;
          if(p.recipient&&typeof authority?.resumeStatus==='function'){
            const v=await read(()=>authority.resumeStatus!(p.decision,p.recipient!));
            if(v&&['awaiting-authority','awaiting-recovery-proof','awaiting-artifact','resume-required'].includes(v.state)&&typeof v.resumeAvailable==='boolean'&&(v.sourceTrustExpiresAt===null||Number.isSafeInteger(v.sourceTrustExpiresAt))){
              state=v.state;sourceTrustExpiresAt=v.sourceTrustExpiresAt;resumeAvailable=v.resumeAvailable&&env.GATE_JOIN_PASSKEY_REQUIRED==='true'&&dashboardMode(env)==='manage';
              authoritativeNoPermit=v.state==='awaiting-artifact'&&!v.resumeAvailable&&v.restoreNoPermit===true&&
                (v.restoreRowObservation===undefined||v.restoreRowObservation==='absent');
              successorRestorePending=authoritativeNoPermit&&v.successorRestorePending===true;
              if(v.state==='awaiting-artifact'&&joinRestoreRowObservations.some(s=>s===v.restoreRowObservation)){
                restoreRowObservation=v.restoreRowObservation!;
                if(restoreRowObservation==='recorded-expired'&&!v.resumeAvailable&&v.restoreNoPermit!==true&&
                    v.restoreRenewalCandidate&&typeof v.restoreRenewalCandidate==='object'){
                  renewalCandidate={state:'resume-required',renewalScope:v.restoreRenewalCandidate};
                }
              }
              if((authoritativeNoPermit||renewalCandidate)&&Object.hasOwn(v,'restoreSourceEvidence')){
                const evidence=v.restoreSourceEvidence;
                verifiedSourceObservation=exactJoinSourceEvidence(evidence,p.decision)
                  ?{evidence,reason:null}:{evidence:null,reason:'source-evidence-mismatch'};
              }
            }else{state='status-unavailable';stateReason='authority-status-invalid';}
          }else if(p.recipient||state==='awaiting-artifact'){
            state='status-unavailable';stateReason=p.recipient?'authority-status-missing':'recipient-status-missing';
          }
          // The same private Join DO already verified this exact claim and
          // can observe that its restore row is absent in that transaction.
          // Avoid competing with it through a duplicate status RPC. Existing
          // permits and older Security builds use the one bounded legacy read.
          // An exact expired candidate similarly avoids repeating the claim
          // verification, but requires current source evidence before display.
          const restorePending=state==='awaiting-artifact'&&p.recipient
            ?authoritativeNoPermit?Promise.resolve<R2OwnerStatus>({state:'not-started'}):renewalCandidate?Promise.resolve(renewalCandidate):restoreRead()
            :null;
          // Reuse only evidence from the same freshly verified exact claim.
          // Older authorities omit the field and retain one bounded fallback;
          // a malformed modern observation is a denial, never another read.
          const evidencePending=restorePending?.then(v=>{
            if(verifiedSourceObservation)return verifiedSourceObservation;
            return renewalCandidate?read(()=>readR2JoinEvidence(p,env),reason=>{
              evidenceReadFailure=reason==='timeout'?'source-evidence-timeout':'source-evidence-unavailable';
            }):v?.state==='not-started'?evidenceRead():null;
          })??null;
          if(state==='awaiting-artifact'&&p.recipient){
            mappingPending??=mappingRead();
            const m=await mappingPending;
            const stages=['waiting-catalog','awaiting-owner','approved'];
            if(m&&stages.includes(m.source)&&stages.includes(m.recipient)&&['waiting','matched','different'].includes(m.catalogMatch)&&[m.sourceRecords,m.recipientRecords,m.matchedRecords].every(v=>v===null||Number.isSafeInteger(v)&&v>=0&&v<=1024))mapping={source:m.source,recipient:m.recipient,catalogMatch:m.catalogMatch,sourceRecords:m.sourceRecords,recipientRecords:m.recipientRecords,matchedRecords:m.matchedRecords};
          }
          if(state==='awaiting-artifact'&&mapping?.source==='approved'&&mapping.recipient==='approved'&&env.GATE_LOGICAL_MATCH_ENABLED==='true'&&typeof env.LOGICAL_MAPPING_CANDIDATES?.matchSummary==='function'){
            try{const v=await read(()=>env.LOGICAL_MAPPING_CANDIDATES!.matchSummary!(p.decision.workspace,p.decision.sourceNode,p.enrolledNodeId,refresh?.requestedAt));if(validMatchResult(v,now()))dataMatch=v}catch{/* never infer data equality */}
          }
          if(state==='awaiting-artifact'&&p.recipient&&r2JoinReady(env)&&typeof env.JOIN_R2_RESTORE_OWNER?.status==='function'){
            try{const status=await restorePending;if(!status)throw Error('owner_restore_status_unavailable');if(['not-started','awaiting-envelope','envelope-ready','expired-or-revoked','snapshot-validated','resume-required'].includes(status.state))r2Restore=status.state;const v=status.preview;if(r2Restore==='snapshot-validated'&&v&&[v.connectorCount,v.customDefinitionCount].every(n=>Number.isSafeInteger(n)&&n>=0&&n<=100000)&&Number.isSafeInteger(v.verifiedAt)&&v.verifiedAt>0&&v.verifiedAt<=now())r2Preview={connectorCount:v.connectorCount,customDefinitionCount:v.customDefinitionCount,verifiedAt:v.verifiedAt};if(r2Restore==='snapshot-validated'&&!r2Preview)r2Restore=null
              if(renewalCandidate){
                const result=await evidencePending;
                if(!result?.evidence){
                  r2Restore='restore-evidence-unavailable';
                  r2RestoreReason=result?.reason??evidenceReadFailure;
                }else try{
                  r2JoinIntentFromEvidence(store,env,p,now()+4*60*60_000,now,status,result.evidence);
                }catch{
                  r2Restore='restore-evidence-unavailable';
                  r2RestoreReason='restore-intent-invalid';
                }
              }
              if(r2Restore==='not-started'&&successorRestorePending)r2Restore='successor-approved';
              if(r2Restore==='not-started'&&env.GATE_WORKSPACE_RECOVERY_RELEASE_ENABLED==='true'){
                const result=await evidencePending;
                const e=result?.evidence;
                if(!e){
                  r2Restore='restore-evidence-unavailable';
                  r2RestoreReason=result?.reason??evidenceReadFailure;
                }
                else if(!e.workspaceRecoveryFingerprint||!e.workspaceRecoveryEnvelopeSHA256||!e.workspaceRecoveryKeyId)r2Restore='workspace-recovery-pending';
                else {
                  try{r2JoinIntentFromEvidence(store,env,p,now()+4*60*60_000,now,status,e)}
                  catch{
                    r2Restore='restore-evidence-unavailable';
                    r2RestoreReason='restore-intent-invalid';
                  }
                }
              }
              const k=status.recoveryIdentity
              if(r2Restore&&['awaiting-envelope','envelope-ready','snapshot-validated'].includes(r2Restore)&&k&&
                typeof k.sourceRecoveryFingerprint==='string'&&/^[a-f0-9]{64}$/.test(k.sourceRecoveryFingerprint)&&
                typeof k.recipientRecoveryFingerprint==='string'&&/^[a-f0-9]{64}$/.test(k.recipientRecoveryFingerprint)&&
                k.recipientRecoveryFingerprint===p.recipient.recoveryFingerprint&&Number.isSafeInteger(k.keyEpoch)&&k.keyEpoch>0&&k.keyEpoch<=0xffffffff&&k.keyEpoch===p.decision.keyEpoch)
                recoveryIdentity={sourceRecoveryFingerprint:k.sourceRecoveryFingerprint,recipientRecoveryFingerprint:k.recipientRecoveryFingerprint,keyEpoch:k.keyEpoch,...(typeof k.workspaceRecoveryFingerprint==='string'&&/^[a-f0-9]{64}$/.test(k.workspaceRecoveryFingerprint)&&k.workspaceRecoveryFingerprint!==k.sourceRecoveryFingerprint&&k.workspaceRecoveryFingerprint!==k.recipientRecoveryFingerprint?{workspaceRecoveryFingerprint:k.workspaceRecoveryFingerprint}:{})}
            }catch{
              r2Restore='restore-evidence-unavailable';
              r2RestoreReason=restoreReadFailure;
            }
          }
          // A claim or enrollment changed while waiting: discard all derived
          // authority results, never offer a stale action for a rotated pair.
          if(JSON.stringify(readJoin(store,p.enrolledNodeId))!==JSON.stringify(p)||!joinSourceLive(store,p.decision.sourceNode)||!joinSourceLive(store,p.enrolledNodeId)){
            state='status-unavailable';stateReason=!joinSourceLive(store,p.decision.sourceNode)?'source-not-live':!joinSourceLive(store,p.enrolledNodeId)?'recipient-not-live':'claim-changed';sourceTrustExpiresAt=null;resumeAvailable=false;
            dataMatch=null;r2Restore=null;r2RestoreReason=null;restoreRowObservation=null;recoveryIdentity=null;r2Preview=null;mapping=null;
          }
          if(refresh&&state!=='status-unavailable'&&env.GATE_LOGICAL_MATCH_ENABLED==='true')recheck={requestedAt:refresh.requestedAt,status:dataMatch&&dataMatch.state!=='not-verified'?'complete':now()-refresh.requestedAt>180_000?'timeout':'pending'}
          return {claim:p,source:p.decision.sourceNode,recipient:p.enrolledNodeId,state,stateReason:state==='status-unavailable'?stateReason:null,sourceTrustExpiresAt,resumeAvailable,mapping,dataMatch,recheck,r2Restore,r2RestoreReason,restoreRowObservation,r2Preview,recoveryIdentity}
        })()
      }))
      const [rebaseline,successorCandidate]=await Promise.all([rebaselineOverview,successorPending]);
      // No await after this fresh node snapshot: a revoked or rotated
      // device must not keep a stale navigation origin or Join approval.
      const current = now()
      const active = store.atomic(tx => activeNodes(tx))
      const syncReadyDevices = deltaSyncEnabled(env) ? active.filter(node => deltaSyncReady(node,current)).length : 0
      const nodeRows = store.atomic((tx) => activeNodes(tx).map((node) => {
        const safe = publicNode(node)
        if (dashboardMode(env) !== 'manage') return safe
        // Always report a status so the owner sees why Sync now is or is
        // not available, instead of a button that silently never appears.
        if (!deltaSyncEnabled(env)) return { ...safe, syncNow: { status: 'unavailable' } }
        if (!deltaSyncReady(node, current)) return { ...safe, syncNow: { status: 'not_ready' } }
        const job = tx.get<SyncJob>(syncKey(node.id))
        const status = (job?.expiresAt as number) > current ? (job!.result ?? 'pending') : 'ready'
        return { ...safe, syncNow: { status } }
      }))
      const currentJoins=joinStatus.map(j=>{
        if(JSON.stringify(readJoin(store,j.recipient))===JSON.stringify(j.claim)&&joinSourceLive(store,j.source)&&joinSourceLive(store,j.recipient))return j;
        return {...j,state:'status-unavailable',stateReason:!joinSourceLive(store,j.source)?'source-not-live':!joinSourceLive(store,j.recipient)?'recipient-not-live':'claim-changed',sourceTrustExpiresAt:null,resumeAvailable:false,mapping:null,dataMatch:null,recheck:null,r2Restore:null,r2RestoreReason:null,restoreRowObservation:null,r2Preview:null,recoveryIdentity:null};
      });
      const rebaselineRows=rebaseline?.ready?rebaseline.rows.filter(r=>active.some(n=>n.id===r.sourceNode&&
        n.revokedAt===null&&n.requiresDeviceProof===true)&&active.some(n=>n.id===r.validatorNode&&n.revokedAt===null&&
        n.requiresDeviceProof===true)):[];
      // One exact owner-only successor candidate, only after verified active
      // rebaseline on the configured pair. No native/idle fanout or inferred
      // action from an old unavailable status.
      let successorSummary:{
        nodeId:string;sourceNode:string;manifestDigest:string;receiptDigest:string;
        keyEpoch:number;policyEpoch:number
      }|null=null;
      const successorRow=rebaselineRows.find(r=>r.role==='validator'&&r.status==='active'&&r.validatorNode===env.REBASELINE_VALIDATOR_NODE_ID);
      if(successorRow&&successorCandidate&&successorCandidate.p.enrolledNodeId===successorRow.validatorNode&&
        JSON.stringify(readJoin(store,successorCandidate.p.enrolledNodeId))===JSON.stringify(successorCandidate.p)&&
        joinSourceLive(store,successorCandidate.p.decision.sourceNode)&&joinSourceLive(store,successorCandidate.p.enrolledNodeId)){
        const {p,e}=successorCandidate
        successorSummary={nodeId:p.enrolledNodeId,sourceNode:p.decision.sourceNode,
          manifestDigest:e.manifestDigest,receiptDigest:e.receiptDigest,
          keyEpoch:e.keyEpoch,policyEpoch:e.policyEpoch}
      }
      const nodes=nodeRows.map(node=>{const logicalJoins=currentJoins.filter(j=>j.source===node.id||
          j.recipient===node.id).map(j=>({peerId:j.source===node.id?j.recipient:j.source,role:j.source===node.id?'source':
            'recipient',state:j.state,...(j.stateReason?{stateReason:j.stateReason}:{}),sourceTrustExpiresAt:j.sourceTrustExpiresAt,resumeAvailable:j.recipient===node.id&&
            j.resumeAvailable,mapping:j.mapping,match:j.dataMatch?.state??'not-verified',...(j.dataMatch?{dataMatch:
              j.dataMatch}:{}),...(j.recheck?{matchRecheck:j.recheck}:{}),...(j.r2Restore?{r2Restore:j.r2Restore}:{}),
            ...(j.r2Restore==='restore-evidence-unavailable'&&j.r2RestoreReason?{r2RestoreReason:j.r2RestoreReason}:{}),
            ...(j.r2Restore==='restore-evidence-unavailable'&&j.restoreRowObservation?{r2RestoreRowObservation:
              j.restoreRowObservation}:{}),...(j.r2Preview?{r2Preview:j.r2Preview}:{}),...(j.recoveryIdentity?{recoveryIdentity:
              j.recoveryIdentity}:{})}));
          // Presence only: signed action and runtime evidence windows are unchanged.
          const heartbeatStaleAfterMs=wakeEnabled(env)?20*60_000:5*60_000;
          const targets=deviceTargets(env);
          const heartbeatStatus=node.revokedAt!==null?"revoked":node.lastSeen===null?"never":current-node.lastSeen>heartbeatStaleAfterMs?
          "stale":"current";
          const admin=wickAdminOrigin(env,node);
          const rb=rebaselineRows.find(r=>(r.role==='source'?r.sourceNode:r.validatorNode)===node.id);
          return {...node,heartbeatStatus,versionStatus:versionStatus(node.build,targets),repairSupported:supportsRepair(node.build),...(wakeEnabled(env)?{heartbeatStaleAfterMs}:{}),...(successorSummary?.nodeId===node.id?{joinSuccessor:{sourceNode:
                successorSummary.sourceNode,manifestDigest:successorSummary.manifestDigest,receiptDigest:
                successorSummary.receiptDigest,keyEpoch:successorSummary.keyEpoch,policyEpoch:successorSummary.policyEpoch}}:{}),
            ...(rb?{rebaseline:rb}:{}),
            ...(rebaseline?.continuation?.ref.sourceNode===node.id&&node.id===env.REBASELINE_SOURCE_NODE_ID&&node.revokedAt===null&&
              active.some(n=>n.id===node.id&&n.requiresDeviceProof===true)?{rebaselineContinuation:rebaseline.continuation}:{}),
            ...(!rb&&rebaseline?.blockedStage&&node.id===env.REBASELINE_SOURCE_NODE_ID&&node.revokedAt===null&&
              active.some(n=>n.id===node.id&&n.requiresDeviceProof===true)?{
                rebaselineBlockedStage:rebaseline.blockedStage,
                ...(rebaseline.lastSourceStage?{rebaselineLastSourceStage:rebaseline.lastSourceStage}:{})}:{}),
            // Automatic-policy reason code only (no secret), so the owner sees why a rebaseline waits.
            ...(rebaseline?.auto&&node.id===env.REBASELINE_SOURCE_NODE_ID&&node.revokedAt===null&&
              (!rb||rb.operationId===rebaseline.auto.operationId)?{rebaselineAuto:rebaseline.auto}:{}),
            ...(admin?{wickAdminOrigin:admin}:{}),...(logicalJoins.length?{logicalJoins}:{})}})
      const revocations = pendingRevocationList(store, env)
      // Publish only the actual validated machine endpoint and workspace, never
      // Access settings, registry internals or tokens. This path has passed owner auth.
      const deviceOrigin = gateMachineEnabled(env) ? gateMachineOrigin(env) : null
      const pairingSetup = deviceOrigin ? { deviceOrigin, workspaceId: env.WORKSPACE_ID } : null
      // The responding registry is a Durable Object in the Gate Worker, not
      // another Worker. Report only deployment metadata and actual bindings,
      // never Cloudflare account inventory, secret values or credentials.
      const dashboardOrigin = gateSiteOrigin(env.DASHBOARD_ORIGIN)
      const workerName = typeof env.GATE_WORKER_NAME === 'string' && /^[a-z0-9][a-z0-9_-]{0,62}$/.test(env.GATE_WORKER_NAME)
        ? env.GATE_WORKER_NAME : null
      const infrastructure = dashboardOrigin ? {
        workerName, dashboardOrigin, deviceOrigin, workspaceId: env.WORKSPACE_ID,
        registry: 'responding',
        commandSigner: Boolean(env.COMMAND_SIGNER),
        kmsRevoker: Boolean(env.KMS_REVOKER),
        snapshotRevoker: Boolean(env.SNAPSHOT_REVOKER),
        syncRequests: deltaSyncEnabled(env),
        syncReadyDevices, authorityIntegration,
        ...(env.GATE_REBASELINE_OWNER_SETUP_ENABLED!==undefined?{rebaselineOwnerSetup:rebaseline?.ready===true}:{}),
        ...(env.GATE_OWNER_POLICY_STEPUP_ENABLED!==undefined||env.OWNER_POLICY_STEPUP ? {
          ownerPolicyStepUp:env.GATE_OWNER_POLICY_STEPUP_ENABLED==="true"&&
            typeof env.OWNER_POLICY_STEPUP?.begin==="function"&&typeof env.OWNER_POLICY_STEPUP?.finish==="function"&&
            typeof env.OWNER_POLICY_STEPUP?.status==="function"&&typeof env.OWNER_POLICY_STEPUP?.resume==="function"&&
            typeof env.BASELINE_POLICY_DELIVERY?.read==="function"&&
            env.ENROLLED_SYNC_CHUNK_IDENTITY==="true"&&Boolean(deviceOrigin)&&Boolean(env.GATE_BACKUP_SETUP_PROPOSALS)
        } : {}),
        ...(env.GATE_KMS_CORE_RELEASE_ENABLED!==undefined?{
          kmsRemoteRelease:env.GATE_KMS_CORE_RELEASE_ENABLED==="true"&&env.ENROLLED_SYNC_CHUNK_IDENTITY==="true"&&
            typeof env.KMS_NODE_APPROVAL?.requestRoutine==="function"&&typeof env.KMS_NODE_APPROVAL?.releaseRoutine==="function",
        }:{}),
        ...(env.GATE_WORKSPACE_RECOVERY_DEPOSIT_ENABLED!==undefined?{
          workspaceRecoveryDeposit:env.GATE_WORKSPACE_RECOVERY_DEPOSIT_ENABLED==="true"&&env.GATE_OWNER_POLICY_STEPUP_ENABLED==="true"&&
            typeof env.OWNER_POLICY_STEPUP?.begin==="function"&&typeof env.OWNER_POLICY_STEPUP?.finish==="function"&&
            typeof env.OWNER_POLICY_STEPUP?.workspaceRecoveryDepositStatus==="function",
        }:{}),
        ...(env.GATE_KMS_REGISTRATION_ENABLED!==undefined?{
          kmsRegistration:env.GATE_KMS_REGISTRATION_ENABLED==="true"&&env.GATE_KMS_UNLOCK_POLICY_ENABLED==="true"&&env.GATE_OWNER_POLICY_STEPUP_ENABLED==="true"&&
            typeof env.OWNER_POLICY_STEPUP?.begin==="function"&&typeof env.OWNER_POLICY_STEPUP?.finish==="function"&&
            env.ENROLLED_SYNC_CHUNK_IDENTITY==="true"&&typeof env.KMS_NODE_APPROVAL?.stageRegistration==="function"&&
            typeof env.OWNER_POLICY_STEPUP?.registrationCandidate==="function",
        }:{}),
        ...(env.GATE_LOGICAL_MAPPING_SETUP_ENABLED!==undefined?{logicalMappingSetup:env.GATE_LOGICAL_MAPPING_SETUP_ENABLED==="true"&&env.GATE_OWNER_POLICY_STEPUP_ENABLED==="true"&&!!env.LOGICAL_MAPPING_SETUP&&!!env.LOGICAL_MAPPING_CANDIDATES&&!!env.OWNER_POLICY_STEPUP}:{}),
        ...(env.GATE_LOGICAL_JOIN_TOKEN_ENABLED!==undefined?{logicalJoinToken:env.GATE_LOGICAL_JOIN_TOKEN_ENABLED==='true'&&!!env.GATE_JOIN_BOOTSTRAP_PINS&&!!joinAuthority(env)&&env.GATE_LOGICAL_MAPPING_SETUP_ENABLED==='true'&&(env.GATE_JOIN_PASSKEY_REQUIRED!=='true'||!!env.JOIN_INVITATION_APPROVAL)}:{}),
        ...(env.GATE_JOIN_R2_RESTORE_ENABLED!==undefined?{r2JoinRestore:r2JoinReady(env)}:{}),
        ...(env.GATE_PHYSICAL_DELTA_OWNER_ENABLED!==undefined?{physicalOwnerSetup:env.GATE_PHYSICAL_DELTA_OWNER_ENABLED==='true'&&env.GATE_OWNER_POLICY_STEPUP_ENABLED==='true'&&typeof env.OWNER_POLICY_STEPUP?.physicalCandidate==='function'&&typeof env.BASELINE_POLICY_DELIVERY?.proposePhysical==='function'}:{}),
        ...(env.GATE_LOGICAL_MATCH_ENABLED!==undefined?{logicalMatchEnabled:env.GATE_LOGICAL_MATCH_ENABLED==='true'&&typeof env.LOGICAL_MAPPING_CANDIDATES?.matchSummary==='function'}:{}),
        ...(env.GATE_JOIN_PASSKEY_REQUIRED!==undefined?{logicalJoinPasskey:env.GATE_JOIN_PASSKEY_REQUIRED==='true'&&!!env.JOIN_INVITATION_APPROVAL}:{}),
        storageMetadata: typeof env.STORAGE_METADATA?.usage === 'function',
      } : null
      const listTargets = deviceTargets(env)
      return reply({ nodes, mode: dashboardMode(env), ...(listTargets.coreRef || listTargets.pluginRef || listTargets.repo ? { targets: listTargets } : {}), ...(revocations.count ? {pendingRevocations: revocations.count, pendingRevocationDetails: revocations.items} : {}), ...(pairingSetup ? {pairingSetup} : {}), ...(infrastructure ? {infrastructure} : {}) })
    }
    const revocation = /^\/v1\/nodes\/([a-zA-Z0-9_-]{1,64})\/revocation$/.exec(path)
    if (request.method === 'GET' && revocation) {
      const id = revocation[1]
      const node = store.get<NodeRecord>("revoked-node:" + id) ?? store.get<NodeRecord>("node:" + id)
      assert(node, 404, "node_unavailable")
      if (node.revokedAt == null) return reply({node:publicNode(node),propagation:"active"})
      const pending = pendingRevocation(store,env.WORKSPACE_ID,id,env)
      return reply({node:publicNode(node),propagation:pending.length ? "pending" : "complete",pending})
    }
    if (request.method === 'GET' && path === '/v1/audit') {
      return reply({ events: store.list<AuditEvent>('event:', maxRecords).reverse().map(([, event]) => event) })
    }
    if (request.method === 'POST') {
      assert(sameOriginMutation(request, env), 403, 'origin_required')
      assert(dashboardMode(env) === 'manage', 403, 'read_only')
      if(path === '/v1/pairings/challenge') return await beginJoinPairing(store,request,env,now,options.wake)
      if(path === '/v1/join-match/recheck') return await requestJoinMatchRecheck(store,request,env,now,options.wake)
      if(path === '/v1/join-r2/challenge') return await beginR2JoinRestore(store,request,env,now)
      if(path === '/v1/join-r2/approve') return await approveR2JoinRestore(store,request,env,now,options.wake)
      if (path === '/v1/pairings') return await createPairing(store, request, env, now, freshOwner,options.wake)
      if (route?.[2] === 'sync-now') {
        assert(request.url === new URL(request.url).origin + path, 400, 'invalid_sync_path')
        return await requestDeltaSync(store, route[1], request, env, now,options.wake)
      }
      const backupV2Owner = backupV2OwnerRequestPath.exec(path)
      if (backupV2Owner) {
        assert(request.url === new URL(request.url).origin + path, 400, 'invalid_backup_v2_request_path')
        return await requestBackupV2(store, backupV2Owner[1]!, backupV2Owner[2] === 'run' ? 'backup_v2_run' : 'backup_v2_status', request, env, now, options.wake)
      }
      const deviceAction = /^\/v1\/nodes\/([a-zA-Z0-9_-]{1,64})\/(install-token|repair|revocation\/retry)$/.exec(path)
      if (deviceAction) {
        assert(request.url === new URL(request.url).origin + path, 400, 'invalid_device_action_path')
        if (deviceAction[2] === 'install-token') return await createInstallToken(store, deviceAction[1]!, request, env, now)
        if (deviceAction[2] === 'repair') return await requestRepair(store, deviceAction[1]!, request, env, now, options.wake)
        return await retryRevocation(store, deviceAction[1]!, request, env, now)
      }
      if (route?.[2] === 'commands') return await createCommand(store, route[1], request, env, now, sign)
      if (route?.[2] === 'revoke') {
        exact(await json(request), [])
        return await revoke(store, env, actor, route[1], now(), options.scheduleRevocation,options.closeWake)
      }
    }
    return reply({ error: 'not_found' }, 404)
  } catch (err) {
    if (err instanceof Problem) {
      if (err.status >= 500) console.warn(JSON.stringify({event:'registry_problem_5xx',code:err.code}))
      return reply({ error: err.code }, err.status)
    }
    // Do not return storage, key-import or request payload details; log only
    // a sanitized bounded message so the live log names the failure.
    console.warn(JSON.stringify({event:'registry_unavailable',message:err instanceof Error?
      err.message.replace(/[^A-Za-z0-9_:. -]/gu,'?').slice(0,160):'non_error'}))
    return reply({ error: 'registry_unavailable' }, 503)
  }
}

const privateNodeAuth = "/__wick-private/enrolled-sync"
async function syncIdentity(request: Request, env: WorkerEnv, store: Store, activeOnly: boolean, signed: boolean): Promise<Response> {
  try {
    const workspace = request.headers.get("x-wick-workspace")
    const nodeId = request.headers.get("x-wick-node")
    assert(request.method === "POST" && (env.ENROLLED_SYNC_STAGING === "true" || (signed && chunkIdentityEnabled(env))) &&
      proofModeValid(env) && workspace === env.WORKSPACE_ID && identifier(nodeId), 401, "invalid_node")
    const enrolled = store.get<NodeRecord>("node:" + nodeId)
    // Separate private paths for legacy and proof staging. Neither is an
    // alternative way to authorize an enrolled device after proof binding.
    const mode = enrolledSyncAuthMode(env)
    assert(enrolled && enrolled.revokedAt == null && (signed
      ? mode === "proof-v1" && enrolled.deviceKey
      : mode === "legacy" && !needsDeviceProof(env, enrolled)), 401, "invalid_node")
    if (activeOnly) return reply({workspace, nodeId})
    const token = (request.headers.get("authorization") ?? "").slice(7)
    assert(isToken(token) && request.headers.get("authorization") === "Bearer " + token, 401, "invalid_node")
    const hash = await digest(token)
    let kmsSigner=false;
    if (signed) {
      const { raw, value } = await json(request, true, MAX_SYNC_INTENT_BYTES)
      assert(enrolled.tokenHash === hash && value.workspace === workspace && value.actor_node === nodeId &&
        await verifyDeviceProof(enrolled, workspace, request, hash, raw), 401, "invalid_node")
      kmsSigner=chunkIdentityEnabled(env)&&(
        (env.GATE_KMS_CORE_RELEASE_ENABLED==="true"&&(value.action==="request_routine_unlock"||value.action==="consume_routine_unlock"))||
        (env.GATE_KMS_REGISTRATION_ENABLED==="true"&&value.action==="stage_kms_registration"));
    }
    return store.atomic((tx) => {
      const node = authenticateNode(tx,nodeId,hash,request)
      if (signed) {
        assert(node.fingerprint === enrolled.fingerprint &&
          node.deviceKey?.x === enrolled.deviceKey!.x && node.deviceKey?.y === enrolled.deviceKey!.y, 401, "invalid_node")
        node.requiresDeviceProof = true
        delete node.legacyDeviceAuthExplicit
      } else {
        assert(!needsDeviceProof(env, node), 401, "invalid_node")
      }
      tx.put("node:" + nodeId,node)
      return reply({workspace, nodeId,...(kmsSigner?{signer:{fingerprint:node.fingerprint,jwk:node.deviceKey}}:{})})
    })
  } catch {
    return reply({error:"invalid_node"},401)
  }
}

export class Registry {
  env: WorkerEnv
  storage: DurableObjectStorage
  store: SQLiteStore
  private context:DurableObjectState

  constructor(ctx: DurableObjectState, env: WorkerEnv) {
    this.env = env
    this.context=ctx
    this.storage = ctx.storage
    this.store = new SQLiteStore(ctx.storage)
  }
  fetch(request: Request): Response | Promise<Response> {
    const pathname = new URL(request.url).pathname
    if (pathname.startsWith(GATE_MACHINE_PREFIX + '/')) {
      const route = gateMachineRequest(request, this.env, true)
      if (!route) return reply({error:'not_found'},404)
      if (!gateMachineEnabled(this.env) || request.headers.get('x-wick-gate-machine-workspace') !== this.env.WORKSPACE_ID) {
        console.warn(JSON.stringify({event:'registry_machine_unavailable',operation:route.operation,
          reason:gateMachineEnabled(this.env)?'workspace_header_mismatch':'machine_ingress_unconfigured'}))
        return reply({error:'machine_unavailable'},503)
      }
      // Restore the exact wire path that is covered by the existing device
      // proof. This dispatch never invokes an owner or command operation.
      const url = new URL(request.url)
      url.pathname = route.path
      const forwarded=new Request(url,request)
      if(route.operation==='wake-ticket'||route.operation==='wake'){
        const node=route.path.split('/')[3]!
        return route.operation==='wake-ticket'?issueWakeTicket(this.store,node,forwarded,this.env,Date.now):
          acceptWake(this.context,this.store,forwarded,node,Date.now)
      }
      const result=handle(forwarded,this.env,this.store,{machineHeartbeat:route.operation==='heartbeat',wake:this.wakeNotifier()})
      if(route.operation==='heartbeat'&&!wakeEnabled(this.env)){
        return result.then(response=>{
          if(response.ok)try{closeWake(this.context,route.path.split('/')[3]!)}catch{/* old test/runtime */}
          return response
        })
      }
      return result
    }
    if(pathname===ownerWakePath)return (async()=>{
      try{
        assert(wakeEnabled(this.env)&&request.method==='POST',404,'not_found')
        const b=await json(request,false,512)
        exact(b,['workspace','node','kind','reference'])
        assert(b.workspace===this.env.WORKSPACE_ID&&identifier(b.node)&&
          ['rebaseline','physical','logical-mapping'].includes(String(b.kind))&&
          typeof b.reference==='string'&&/^[a-f0-9]{64}$/.test(b.reference),403,'wake_unavailable')
        const node=String(b.node),kind=b.kind as OwnerWakeKind,reference=b.reference
        if(kind==='rebaseline')assert(node===this.env.REBASELINE_SOURCE_NODE_ID,403,'wake_unavailable')
        if(ownerWakeCandidate(this.store,node,kind,reference)){
          await this.prepareWake(node)
          const changed=this.store.atomic(tx=>recordOwnerWake(tx,node,kind,reference))
          if(changed)await this.wake(node)
        }
        return reply({recorded:true})
      }catch{return reply({error:'wake_unavailable'},403)}
    })()
    // Reachable only via private service/DO binding (default fetch rejects
    // private paths). Validate exact current enrollment and claim, not an
    // arbitrary request body presented as an owner grant.
    if(pathname==='/__wick-private/rebaseline/record-assignment'||
      pathname==='/__wick-private/rebaseline/clear-assignment')return (async()=>{
      try{
        const e=this.env,clear=pathname.endsWith('/clear-assignment'),hash=/^[a-f0-9]{64}$/;
        assert(request.method==="POST"&&e.GATE_REBASELINE_OWNER_SETUP_ENABLED==="true"&&chunkIdentityEnabled(e),
          403,"rebaseline_unavailable");
        const b=await json(request,false,4096);
          exact(b,["workspace","sourceNode","validatorNode","graphId","assignment"]);
        assert(b.workspace===e.WORKSPACE_ID&&b.sourceNode===e.REBASELINE_SOURCE_NODE_ID&&
          b.validatorNode===e.REBASELINE_VALIDATOR_NODE_ID&&b.graphId===e.SYNC_AUTHORITY_GRAPH_ID&&identifier(b.sourceNode)&&
          identifier(b.validatorNode)&&rebaselinePairAllowed(e,b.sourceNode,b.validatorNode),403,"rebaseline_unavailable");
        const a=b.assignment as JsonObject;
          exact(a,["operationId","proposalSHA256","expiresAt"]);
        assert(typeof a.operationId==="string"&&hash.test(a.operationId)&&typeof a.proposalSHA256==="string"&&
          hash.test(a.proposalSHA256)&&Number.isSafeInteger(a.expiresAt),403,"rebaseline_unavailable");
        const source=String(b.sourceNode),validator=String(b.validatorNode),key="rebaseline:assignment:"+validator;
        const prior=this.store.get<{operationId:string;proposalSHA256:string;expiresAt:number}>(key)
        const candidate=this.store.get<NodeRecord>('node:'+validator)
        const claim=readJoin(this.store,validator),current=Math.floor(Date.now()/1000)
        // Same-node validation (REBASELINE_SAME_NODE_VALIDATION, checked by
        // rebaselinePairAllowed above): the validator is the live enrolled
        // source itself, so no Join recipient claim exists and the two
        // fingerprints are equal by construction. Detached pairs keep every
        // recipient-claim check below.
        const same=source===validator
        const preflight=clear?(prior&&prior.operationId===a.operationId&&prior.proposalSHA256===a.proposalSHA256&&prior.expiresAt===a.expiresAt):
          same?candidate?.revokedAt===null&&candidate.requiresDeviceProof===true&&joinSourceLive(this.store,source)&&
            Number(a.expiresAt)>current&&Number(a.expiresAt)<=current+rebaselineWindowSeconds&&(!prior||prior.expiresAt<=current):
          candidate?.revokedAt===null&&candidate.requiresDeviceProof===true&&claim?.recipient&&claim.decision.sourceNode===source&&
          claim.decision.graphId===b.graphId&&claim.enrolledFingerprint===candidate.fingerprint&&claim.recipient.fingerprint===candidate.fingerprint&&
          joinSourceLive(this.store,source)&&Number(a.expiresAt)>current&&Number(a.expiresAt)<=current+rebaselineWindowSeconds&&
          (!prior||prior.expiresAt<=current)
        if(preflight)await this.prepareWake(source,validator)
        const response=this.store.atomic(tx=>{
          const old=tx.get<{operationId:string;
              proposalSHA256:string;
              expiresAt:number;
              sourceNode:string;
              validatorNode:string;
              graphId:string;
              proofFingerprint:string}>(key);
          if(clear){
            if(old&&(old.operationId!==a.operationId||old.proposalSHA256!==a.proposalSHA256||
              old.expiresAt!==a.expiresAt))return reply({error:"rebaseline_unavailable"},403);
            if(old){
              tx.remove(key)
              markWake(tx,wakeEnabled(e),source,validator)
            }
            return reply({recorded:true});
          }
          const n=tx.get<NodeRecord>("node:"+validator),p=readJoin(tx,validator),now=Math.floor(Date.now()/1000);
          if(same){
            assert(n?.revokedAt===null&&n.requiresDeviceProof===true&&joinSourceLive(tx,source),403,"rebaseline_same_node_source_not_live");
            assert(Number(a.expiresAt)>now&&Number(a.expiresAt)<=now+rebaselineWindowSeconds,403,"rebaseline_assignment_expiry_invalid");
          }else assert(n?.revokedAt===null&&n.requiresDeviceProof===true&&p?.recipient&&p.decision.sourceNode===source&&
            p.decision.graphId===b.graphId&&p.enrolledFingerprint===n.fingerprint&&p.recipient.fingerprint===n.fingerprint&&
            tx.get<NodeRecord>("node:"+source)?.fingerprint!==n.fingerprint&&joinSourceLive(tx,source)&&
            Number(a.expiresAt)>now&&Number(a.expiresAt)<=now+rebaselineWindowSeconds,403,"rebaseline_unavailable");
          const v={operationId:a.operationId,proposalSHA256:a.proposalSHA256,expiresAt:a.expiresAt,sourceNode:
              source,validatorNode:validator,graphId:b.graphId,proofFingerprint:n.fingerprint};
          if(old&&old.expiresAt>now&&JSON.stringify(old)!==JSON.stringify(v))return reply({error:"rebaseline_assignment_conflict"},403);
          if(!old||JSON.stringify(old)!==JSON.stringify(v)){
            tx.put(key,v)
            markWake(tx,wakeEnabled(e),validator)
          }
          return reply({recorded:true});
        });
        if(response.ok)await this.wake(source,validator)
        return response
      }catch(err){
        const code=err instanceof Problem&&/^rebaseline_[a-z_]{1,64}$/u.test(err.code)?err.code:"rebaseline_unavailable"
        console.warn(JSON.stringify({event:"rebaseline_assignment_denied",code}))
        return reply({error:code},403);
      }
    })();
    if(pathname==='/__wick-private/rebaseline/validator-identity')return (async()=>{
      try{
        const e=this.env;
        assert(request.method==='POST'&&e.GATE_REBASELINE_OWNER_SETUP_ENABLED==='true'&&chunkIdentityEnabled(e),
          403,'rebaseline_unavailable');
        const b=await json(request,false,8192);
          exact(b,['workspace','sourceNode','validatorNode','graphId']);
        assert(b.workspace===e.WORKSPACE_ID&&b.graphId===e.SYNC_AUTHORITY_GRAPH_ID&&identifier(b.sourceNode)&&
          identifier(b.validatorNode)&&b.sourceNode===e.REBASELINE_SOURCE_NODE_ID&&
          b.validatorNode===e.REBASELINE_VALIDATOR_NODE_ID&&rebaselinePairAllowed(e,b.sourceNode,b.validatorNode),403,'rebaseline_unavailable');
        if(b.sourceNode===b.validatorNode){
          // Same-node validation (auto + REBASELINE_SAME_NODE_VALIDATION): the
          // source's own enrolled device proof plus an owner-pinned, separate
          // validation recovery public key. No Join record exists for self.
          const node=String(b.sourceNode),self=this.store.get<NodeRecord>('node:'+node);
          if(!self?.deviceKey||self.revokedAt!==null||self.requiresDeviceProof!==true||!joinSourceLive(this.store,node))
            return reply({error:'rebaseline_same_node_source_not_live'},403);
          if(await digest(JSON.stringify({crv:self.deviceKey.crv,kty:self.deviceKey.kty,x:self.deviceKey.x,y:self.deviceKey.y}))!==self.fingerprint)
            return reply({error:'rebaseline_same_node_proof_mismatch'},403);
          const selfRecovery=e.REBASELINE_SAME_NODE_RECOVERY_PUBLIC?await parseRecoveryPublic(e.REBASELINE_SAME_NODE_RECOVERY_PUBLIC):null;
          if(!selfRecovery)return reply({error:'rebaseline_same_node_recovery_unconfigured'},403);
          return reply({nodeId:node,proofFingerprint:self.fingerprint,proofPublicJWK:self.deviceKey,
            recoveryFingerprint:selfRecovery.recoveryFingerprint,recoveryPublic:selfRecovery.recoveryPublic,mode:sameNodeValidatorMode,live:true});
        }
        const source=String(b.sourceNode),validator=String(b.validatorNode),p=readJoin(this.store,validator),n=
          this.store.get<NodeRecord>('node:'+validator);
        assert(p?.recipient&&n?.deviceKey&&n.revokedAt===null&&n.requiresDeviceProof===true&&
          p.enrolledFingerprint===n.fingerprint&&p.recipient.fingerprint===n.fingerprint&&p.recipient.nodeId===validator&&
          p.decision.workspace===b.workspace&&p.decision.graphId===b.graphId&&p.decision.sourceNode===source&&
          this.store.get<NodeRecord>("node:"+source)?.fingerprint!==n.fingerprint&&joinSourceLive(this.store,source),403,'rebaseline_unavailable');
        const recovery=await parseRecoveryPublic(p.recipient.recoveryPublic);
        assert(recovery&&recovery.recoveryFingerprint===p.recipient.recoveryFingerprint&&
          await digest(JSON.stringify({crv:n.deviceKey.crv,kty:n.deviceKey.kty,x:n.deviceKey.x,y:
            n.deviceKey.y}))===n.fingerprint,403,'rebaseline_unavailable');
        const current=this.store.get<NodeRecord>('node:'+validator);
        assert(current?.revokedAt===null&&current.requiresDeviceProof===true&&current.fingerprint===n.fingerprint&&
          JSON.stringify(current.deviceKey)===JSON.stringify(n.deviceKey)&&JSON.stringify(readJoin(this.store,
          validator))===JSON.stringify(p)&&this.store.get<NodeRecord>("node:"+source)?.fingerprint!==n.fingerprint&&
          joinSourceLive(this.store,source),403,'rebaseline_unavailable');
        return reply({nodeId:validator,proofFingerprint:n.fingerprint,proofPublicJWK:n.deviceKey,
            recoveryFingerprint:recovery.recoveryFingerprint,recoveryPublic:recovery.recoveryPublic,mode:'detached-r2-restore-v1',live:true});
      }catch{return reply({error:'rebaseline_unavailable'},403);}
    })();
    if(pathname==='/__wick-private/database-join/verify-recipient')return (async()=>{
      try{
        assert(request.method==='POST'&&joinAuthority(this.env)&&chunkIdentityEnabled(this.env),403,'database_join_unavailable');
        const body=await json(request,false,8192);exact(body,['decision','recipient']);const decision=body.decision as unknown as DatabaseJoinDecision,recipient=body.recipient as unknown as JoinRecipient;
        assert(decision&&recipient&&identifier(recipient.nodeId)&&decision.workspace===this.env.WORKSPACE_ID&&decision.graphId===this.env.SYNC_AUTHORITY_GRAPH_ID,403,'database_join_unavailable');
        const pending=readJoin(this.store,recipient.nodeId),node=this.store.get<NodeRecord>('node:'+recipient.nodeId);
        assert(pending?.recipient&&node&&node.revokedAt===null&&node.requiresDeviceProof===true&&node.fingerprint===recipient.fingerprint&&joinSourceLive(this.store,decision.sourceNode)&&JSON.stringify(pending.decision)===JSON.stringify(decision)&&JSON.stringify(pending.recipient)===JSON.stringify(recipient),403,'database_join_unavailable');
        return reply({verified:true});
      }catch{return reply({error:'database_join_unavailable'},403)}
    })();
    const signed = pathname === SYNC_PROOF_PATH || pathname === SYNC_PROOF_PATH + "/live"
    if (signed || pathname === privateNodeAuth || pathname === privateNodeAuth + "/live") {
      return syncIdentity(request, this.env, this.store, pathname.endsWith("/live"), signed)
    }
    return handle(request, this.env, this.store, {
      scheduleRevocation: (time) => scheduleRevocationAlarm(this.storage,time),
      wake:this.wakeNotifier(),
      closeWake:(node)=>{try{closeWake(this.context,node)}catch{/* advisory socket */}},
    })
  }
  private async prepareWake(...nodes:string[]) {
    if(!wakeEnabled(this.env))return
    try{await prepareWakeAlarm(this.context)}catch{
      for(const node of new Set(nodes)){try{closeWake(this.context,node)}catch{/* advisory */}}
    }
  }
  private async wake(...nodes:string[]) {
    if(!wakeEnabled(this.env))return
    try{
      notifyWake(this.context,this.store,...nodes)
      await armPendingWake(this.context,this.store)
    }catch{
      for(const node of new Set(nodes)){try{closeWake(this.context,node)}catch{/* advisory */}}
    }
  }
  private wakeNotifier():HandleOptions['wake']{
    return {prepare:(...nodes)=>this.prepareWake(...nodes),send:(...nodes)=>this.wake(...nodes)}
  }
  webSocketMessage(ws:WebSocket,message:string|ArrayBuffer) {
    if(wakeEnabled(this.env))acknowledgeWake(this.store,ws,message)
    else closeUnexpectedWakeMessage(ws)
  }
  webSocketError(ws:WebSocket) {closeUnexpectedWakeMessage(ws)}
  webSocketClose(ws:WebSocket,code:number) {
    try {if(code!==1006)ws.close()}catch{/* peer already closed */}
  }
  async alarm(): Promise<void> {
    try{await alarmRun(this.store,this.env,this.storage,Date.now,revokeComplete)}
    finally{
      await runWakeAlarm(this.context,this.store,wakeEnabled(this.env),Date.now)
      // Backup v2 retention (24h all, daily 30d, monthly); opt-in, never blocks the alarm.
      if(this.env.BACKUP_V2_PRUNE_ENABLED==='true'){
        await pruneBackupsV2(this.env,Date.now()).catch(()=>undefined)
        await pruneChangesPending(this.env,this.store.list<ChangesDevice>(changesPrefix,1000).map(([,d])=>d),Date.now()).catch(()=>undefined)
      }
    }
  }
}

export default {
  fetch(request: Request, env: WorkerEnv): Response | Promise<Response> {
    if (new URL(request.url).pathname.startsWith("/__wick-private/")) return reply({error:"not_found"},404)
    if (!identifier(env.WORKSPACE_ID) || !env.REGISTRY) return reply({ error: 'workspace_not_configured' }, 503)
    return env.REGISTRY.get(env.REGISTRY.idFromName(env.WORKSPACE_ID)).fetch(request)
  },
}
