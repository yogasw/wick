import {parseBackupV2Status} from './backup-v2-view.ts';
import {JOIN_STEP_TTL_MS,isJoinAutoApproveWindow} from "../../sync/join-policy.ts";
import { joinRestoreRowObservations } from '../../sync/join-restore-observation.ts';
import {parseRebaselineStatus} from './rebaseline-status.ts';
import {isRebaselineBlockedStage,isRebaselineSourceStage,parseContinuationOwnerView,parseRebaselineAutoStatus} from '../../sync/rebaseline-owner-view.ts';
import { restoreEvidenceReasons, joinStateReasons } from './owner-types.ts';
import {canonicalWorkspaceRecoveryDeposit,workspaceRecoveryDepositStatuses} from '../../sync/workspace-recovery-deposit-contract.ts';
import type {WorkspaceRecoveryDepositProposal,WorkspaceRecoveryDepositStatus} from '../../sync/workspace-recovery-deposit-contract.ts';
import {canonicalRegistrationView} from '../../kms/approvals.ts';
import type {RegistrationView} from '../../kms/approvals.ts';
import { parseBackupProgress } from '../../sync/backup-progress.ts';
import {canonicalWickAdminOrigin} from '../../sync/wick-admin-origin.ts';
import {parseNativeRuntimeState} from '../../sync/native-runtime-observation.ts';
import type {
  OwnerNode,
  OwnerEvent,
  PairingSetup,
  OwnerInfrastructure,
  OwnerOverview,
  JoinPasskey,
  OwnerRequestOptions,
  StorageUsage,
  StorageResult,
  PairingProgress,
  RevocationResult,
  PendingRevocation
} from './owner-types.ts';
export type * from './owner-types.ts';

// Cloudflare Access ends the owner session at this fixed path on the
// dashboard hostname, then shows its own signed-out page.
export const LOGOUT_PATH = '/cdn-cgi/access/logout';

const MAX_RECORDS = 200;
const MAX_RESPONSE_BYTES = 512 * 1024;
const REQUEST_TIMEOUT_MS = 10_000;
const MAX_DATE = 8_640_000_000_000_000;
const identifier = /^[a-zA-Z0-9_-]{1,64}$/;
const fingerprint = /^[a-zA-Z0-9_-]{43}$/;
const display = (value: unknown, size: number): value is string => typeof value === 'string' && value.length <= size && Boolean(value.trim()) && !/[\x00-\x1f\x7f]/.test(value);
const time = (value: unknown): value is number => typeof value === "number" && Number.isSafeInteger(value) && value >= 0 && value <= MAX_DATE;
const nullableTime = (value: unknown): value is number|null => value === null || time(value);
const isIdentifier = (value: unknown): value is string => typeof value === 'string' && identifier.test(value);
const platforms = new Set(['linux', 'android', 'darwin', 'windows']);
const syncStatuses = new Set(['unavailable', 'not_ready', 'ready', 'pending', 'published', 'up_to_date', 'failed']);
// Statuses from which the owner may ask for a new delta sync.
export const syncRequestable = new Set(['ready', 'published', 'up_to_date', 'failed']);
const operations = new Set([
  'pairing.created', 'node.enrolled', 'node.revoked', 'node.revocation_complete', 'command.queued',
  'command.applied', 'command.rejected', 'command.failed',
  'sync.requested', 'sync.published', 'sync.up_to_date', 'sync.failed',
  'backup_v2.run_requested', 'backup_v2.status_requested',
]);
// A newer Gate may add event kinds. Accept any "area.action" name so one new
// kind never hides the whole log; the view shows unknown kinds generically.
const operationName = /^[a-z0-9_]{1,32}\.[a-z0-9_]{1,48}$/;
export const knownAuditOperation = (operation: string) => operations.has(operation);

export class OwnerReadError extends Error {
  readonly code: string;
  constructor(code: string) {
    super(code);
    this.name = 'OwnerReadError';
    this.code = code;
  }
}

function nodeRecord(raw: any): OwnerNode {
  const { id, label, platform, fingerprint: fp, createdAt, lastSeen, revokedAt, version } = raw ?? {};
  if (!isIdentifier(id) || !display(label, 80) || !platforms.has(platform) ||
      typeof fp !== 'string' || !fingerprint.test(fp) || !time(createdAt) ||
      !nullableTime(lastSeen) || !nullableTime(revokedAt) ||
      (version !== null && !display(version, 80))) {
    throw new OwnerReadError('invalid_response');
  }
  const status = raw.syncNow?.status;
  const syncNow = revokedAt === null && syncStatuses.has(status) ? { status } : null;
  const heartbeatStatus=['revoked','never','stale','current'].includes(raw.heartbeatStatus)?raw.heartbeatStatus:null;
  const wickAdminOrigin=revokedAt===null?canonicalWickAdminOrigin(raw.wickAdminOrigin):null;
  const nativeRuntime=revokedAt===null?parseNativeRuntimeState(raw.nativeRuntime):null;
  const logicalJoins=Array.isArray(raw.logicalJoins)?raw.logicalJoins.slice(0,200).flatMap((j:any)=>{
    if(!j||!isIdentifier(j.peerId)||!['source','recipient'].includes(j.role)||!['awaiting-recovery-key','awaiting-authority','awaiting-recovery-proof','awaiting-artifact','expired','resume-required','status-unavailable'].includes(j.state)||!nullableTime(j.sourceTrustExpiresAt)||typeof j.resumeAvailable!=='boolean'||!['not-verified','matching','different','match'].includes(j.match))return [];
    const m=j.mapping,stages=['waiting-catalog','awaiting-owner','approved'];
    const mapping=m&&stages.includes(m.source)&&stages.includes(m.recipient)&&['waiting','matched','different'].includes(m.catalogMatch)&&[m.sourceRecords,m.recipientRecords,m.matchedRecords].every(v=>v===null||Number.isSafeInteger(v)&&v>=0&&v<=1024)?{source:m.source,recipient:m.recipient,catalogMatch:m.catalogMatch,sourceRecords:m.sourceRecords,recipientRecords:m.recipientRecords,matchedRecords:m.matchedRecords}:null;
    const dm=j.dataMatch,components=dm?.components,types=['connector','connector-account','connector-setting','connector-definition','shared-setting'];
    const valid=dm&&dm.state===j.match&&Number.isSafeInteger(dm.checkedAt)&&Array.isArray(components)&&components.length>0&&components.length<=5&&new Set(components.map(x=>x.dataset)).size===components.length&&components.every(c=>types.includes(c.dataset)&&[c.expected,c.matched,c.pending,c.conflicts,c.different].every(n=>Number.isSafeInteger(n)&&n>=0&&n<=1024)&&c.expected>0&&c.matched+c.pending+c.conflicts+c.different===c.expected);
    const actual=valid?(components.some(c=>c.conflicts||c.different)?'different':components.some(c=>c.pending)?'matching':'match'):'not-verified';
    const dataMatch=valid&&actual===j.match&&mapping?.source==='approved'&&mapping.recipient==='approved'?{state:actual,checkedAt:dm.checkedAt,components:components.map(({dataset,expected,matched,pending,conflicts,different})=>({dataset,expected,matched,pending,conflicts,different}))}:null;
    const recheck=j.matchRecheck&&time(j.matchRecheck.requestedAt)&&['pending','timeout','complete'].includes(j.matchRecheck.status)?{requestedAt:j.matchRecheck.requestedAt,status:j.matchRecheck.status}:null;
    const k=j.recoveryIdentity;
    const recoveryIdentity=['awaiting-envelope','envelope-ready','snapshot-validated'].includes(j.r2Restore)&&k&&
      typeof k.sourceRecoveryFingerprint==='string'&&/^[a-f0-9]{64}$/.test(k.sourceRecoveryFingerprint)&&
      typeof k.recipientRecoveryFingerprint==='string'&&/^[a-f0-9]{64}$/.test(k.recipientRecoveryFingerprint)&&
      Number.isSafeInteger(k.keyEpoch)&&k.keyEpoch>0&&k.keyEpoch<=0xffffffff?
      {sourceRecoveryFingerprint:k.sourceRecoveryFingerprint,recipientRecoveryFingerprint:k.recipientRecoveryFingerprint,keyEpoch:k.keyEpoch,...(typeof k.workspaceRecoveryFingerprint==='string'&&/^[a-f0-9]{64}$/.test(k.workspaceRecoveryFingerprint)&&k.workspaceRecoveryFingerprint!==k.sourceRecoveryFingerprint&&k.workspaceRecoveryFingerprint!==k.recipientRecoveryFingerprint?{workspaceRecoveryFingerprint:k.workspaceRecoveryFingerprint}:{})}:null;
    return [{peerId:j.peerId,role:j.role,state:j.state,...(j.state==='status-unavailable'&&joinStateReasons.includes(j.stateReason)?{stateReason:j.stateReason}:{}),sourceTrustExpiresAt:j.sourceTrustExpiresAt,resumeAvailable:
        j.role==='recipient'&&j.resumeAvailable,mapping,match:dataMatch?.state??'not-verified',...(dataMatch?{dataMatch}:
        {}),...(recheck?{matchRecheck:recheck}:{}),...(recoveryIdentity?{recoveryIdentity}:{}),
        ...(j.r2Restore==='snapshot-validated'&&j.r2Preview&&[j.r2Preview.connectorCount,
        j.r2Preview.customDefinitionCount].every(n=>Number.isSafeInteger(n)&&n>=0&&n<=100000)&&
        Number.isSafeInteger(j.r2Preview.verifiedAt)?{r2Preview:{connectorCount:j.r2Preview.connectorCount,
            customDefinitionCount:j.r2Preview.customDefinitionCount,verifiedAt:j.r2Preview.verifiedAt}}:{}),
        ...(['successor-approved','not-started','awaiting-envelope','envelope-ready','expired-or-revoked',
        'snapshot-validated','resume-required','workspace-recovery-pending',
        'restore-evidence-unavailable'].includes(j.r2Restore)?{r2Restore:j.r2Restore}:{}),
        ...(j.r2Restore==='restore-evidence-unavailable'&&restoreEvidenceReasons.some(reason=>reason===j.r2RestoreReason)?{
          r2RestoreReason:j.r2RestoreReason}:{}),...(j.r2Restore==='restore-evidence-unavailable'&&
        joinRestoreRowObservations.some(value=>value===j.r2RestoreRowObservation)?{r2RestoreRowObservation:j.r2RestoreRowObservation}:{})}]
  }):[];
  const rebaseline=revokedAt===null?parseRebaselineStatus(raw.rebaseline,id):null;
  const v = raw.joinSuccessor,
    h = /^[a-f0-9]{64}$/u
  const joinSuccessor =
    revokedAt === null &&
    v &&
    typeof v === 'object' &&
    !Array.isArray(v) &&
    Object.keys(v).length === 5 &&
    ['sourceNode', 'manifestDigest', 'receiptDigest', 'keyEpoch', 'policyEpoch'].every((k) =>
      Object.hasOwn(v, k),
    ) &&
    isIdentifier(v.sourceNode) &&
    v.sourceNode !== id &&
    typeof v.manifestDigest === 'string' &&
    h.test(v.manifestDigest) &&
    typeof v.receiptDigest === 'string' &&
    h.test(v.receiptDigest) &&
    Number.isSafeInteger(v.keyEpoch) &&
    v.keyEpoch > 1 &&
    Number.isSafeInteger(v.policyEpoch) &&
    v.policyEpoch > 1
      ? {
          sourceNode: v.sourceNode,
          manifestDigest: v.manifestDigest,
          receiptDigest: v.receiptDigest,
          keyEpoch: v.keyEpoch,
          policyEpoch: v.policyEpoch,
        }
      : null
  let continuation;
  try{if(revokedAt===null&&raw.rebaselineContinuation){
    const c=parseContinuationOwnerView(raw.rebaselineContinuation);if(c.ref.sourceNode===id)continuation=c;
  }}catch{/* untrusted invalid status */}
  let rebaselineAuto;
  try{if(revokedAt===null&&raw.rebaselineAuto)rebaselineAuto=parseRebaselineAutoStatus(raw.rebaselineAuto);}catch{/* untrusted invalid status */}
  return { id, label, platform, fingerprint: fp, createdAt, lastSeen, revokedAt, version,
      ...(rebaselineAuto?{rebaselineAuto}:{}),
      ...(continuation?{rebaselineContinuation:continuation}:{}),
    ...(wickAdminOrigin?{wickAdminOrigin}:{}),...(syncNow ? { syncNow } : {}),...(heartbeatStatus?{
        heartbeatStatus}:{}),...(raw.heartbeatStaleAfterMs===20*60_000?{heartbeatStaleAfterMs:20*60_000}:{}),...(nativeRuntime?{nativeRuntime}:{}),...(logicalJoins.length?{logicalJoins}:{}),
      ...(rebaseline?{rebaseline}:{}),
      ...(!rebaseline&&revokedAt===null&&isRebaselineBlockedStage(raw.rebaselineBlockedStage)?
        {rebaselineBlockedStage:raw.rebaselineBlockedStage,
          ...(raw.rebaselineBlockedStage.startsWith('readiness-')&&isRebaselineSourceStage(raw.rebaselineLastSourceStage)?
            {rebaselineLastSourceStage:raw.rebaselineLastSourceStage}:{})}:{}),...(joinSuccessor?{joinSuccessor}:{}) };
}

function eventRecord(raw: any): OwnerEvent {
  const { operation, target, reference, at } = raw ?? {};
  if (typeof operation !== 'string' || !operationName.test(operation) || (target !== null && !isIdentifier(target)) ||
      (reference !== null && !isIdentifier(reference)) || !time(at)) {
    throw new OwnerReadError('invalid_response');
  }
  return { operation, target, reference, at };
}

async function parseResponse(response: Response, signal: AbortSignal): Promise<any> {
  const advertised = response.headers.get('content-length');
  if ((advertised !== null && Number(advertised) > MAX_RESPONSE_BYTES) || !response.body) {
    void response.body?.cancel().catch(() => {});
    throw new OwnerReadError('invalid_response');
  }
  const reader = response.body.getReader();
  const decoder = new TextDecoder('utf-8', { fatal: true });
  const abort = () => { void reader.cancel().catch(() => {}); };
  signal.addEventListener('abort', abort, { once: true });
  let bytes = 0;
  let payload = '';
  try {
    for (;;) {
      if (signal.aborted) throw new OwnerReadError('unavailable');
      const { value, done } = await reader.read();
      if (signal.aborted) throw new OwnerReadError('unavailable');
      if (done) return JSON.parse(payload + decoder.decode());
      bytes += value.byteLength;
      if (bytes > MAX_RESPONSE_BYTES) throw new OwnerReadError('invalid_response');
      payload += decoder.decode(value, { stream: true });
    }
  } catch (error) {
    abort();
    if (signal.aborted) throw new OwnerReadError('unavailable');
    if (error instanceof OwnerReadError) throw error;
    throw new OwnerReadError('invalid_response');
  } finally {
    signal.removeEventListener('abort', abort);
    reader.releaseLock();
  }
}

export async function requestJSON(path: string, signal: AbortSignal, request: typeof fetch, write = false, body: unknown = {}) {
  let response;
  try {
    // Access is the upstream identity gate. The UI never issues, inspects,
    // synthesizes, or stores an assertion, API key, or bearer token.
    response = await request(path, {
      method: write ? 'POST' : 'GET',
      mode: 'same-origin',
      credentials: 'same-origin',
      redirect: 'manual',
      cache: 'no-store',
      headers: write
        ? { Accept: 'application/json', 'Content-Type': 'application/json' }
        : { Accept: 'application/json' },
      ...(write ? { body: JSON.stringify(body) } : {}),
      signal,
    });
  } catch {
    throw new OwnerReadError('unavailable');
  }
  if (write && response.status === 403 &&
      response.headers.get('content-type')?.split(';')[0].trim().toLowerCase() === 'application/json') {
    // The Worker refuses owner writes while DASHBOARD_MODE is readonly.
    let body: any = null;
    try { body = await parseResponse(response, signal); } catch { /* fall through */ }
    if (body?.error === 'read_only') throw new OwnerReadError('read_only');
    throw new OwnerReadError('access_required');
  }
  if (response.type === 'opaqueredirect' || (response.status >= 300 && response.status < 400) ||
      response.status === 401 || response.status === 403) {
    throw new OwnerReadError('access_required');
  }
  if (write && response.status === 404) throw new OwnerReadError('node_unavailable');
  if (response.status === 429) throw new OwnerReadError(write ? 'registry_limit' : 'rate_limited');
  // An explicit refusal of the current state (for example a device that is
  // not ready for Sync now). The write did not happen; it is not a lost reply.
  if (write && path === '/v1/pairings' && [409,503].includes(response.status)) {
    let error: string|null = null;
    try { error = (await parseResponse(response, signal))?.error; } catch { /* generic fallback */ }
    if (['owner_reauth_required','database_join_unavailable','database_join_mirror_required','join_passkey_required','join_passkey_unavailable'].includes(error ?? '')) throw new OwnerReadError(error!);
    throw new OwnerReadError(response.status === 409 ? 'conflict' : 'unavailable');
  }
  if (write && response.status === 409) throw new OwnerReadError('conflict');
  if (write && response.status === 400) throw new OwnerReadError('invalid_request');
  if (!response.ok && !(write && response.status === 503)) throw new OwnerReadError('unavailable');
  if (response.headers.get('content-type')?.split(';')[0].trim().toLowerCase() !== 'application/json') {
    throw new OwnerReadError('invalid_response');
  }
  const parsed = await parseResponse(response, signal);
  if (response.status === 503 && parsed?.propagation !== 'pending') throw new OwnerReadError('unavailable');
  return parsed;
}

async function readList<T>(path: string, key: string, normalize: (value: unknown)=>T, signal: AbortSignal, request: typeof fetch): Promise<T[]> {
  const body = await requestJSON(path, signal, request);
  if (!Array.isArray(body?.[key]) || body[key].length > MAX_RECORDS) {
    throw new OwnerReadError('invalid_response');
  }
  return body[key].map(normalize);
}

export async function withRequestTimeout<T>(signal: AbortSignal|undefined, action: (signal: AbortSignal)=>Promise<T>): Promise<T> {
  const requestController = new AbortController();
  const relayAbort = () => requestController.abort();
  signal?.addEventListener('abort', relayAbort, { once: true });
  if (signal?.aborted) relayAbort();
  const timer = setTimeout(relayAbort, REQUEST_TIMEOUT_MS);
  try {
    return await action(requestController.signal);
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener('abort', relayAbort);
    requestController.abort();
  }
}

// Pairing configuration is authoritative only when the authenticated Worker
// advertises both a valid HTTPS device origin and exact workspace identifier.
function pairingSetupRecord(raw: any): PairingSetup|null {
  if (raw == null || !isIdentifier(raw.workspaceId) || typeof raw.deviceOrigin !== 'string' ||
      Object.keys(raw).length !== 2 || raw.deviceOrigin.length > 261) return null;
  try {
    const url = new URL(raw.deviceOrigin);
    const label = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/;
    if (url.protocol !== 'https:' || url.port || url.origin !== raw.deviceOrigin ||
        !url.hostname.includes('.') || !/[a-z]/.test((url.hostname.split('.').at(-1)??'')) ||
        !url.hostname.split('.').every(part => label.test(part))) return null;
    if (typeof window !== 'undefined' && window.location.origin === url.origin) return null;
    return { deviceOrigin: url.origin, workspaceId: raw.workspaceId };
  } catch { return null; }
}

// Read only the owner's deployment topology. No secret values, account
// inventory or claimed service health are accepted from this response.
function infrastructureRecord(raw: any, setup:PairingSetup|null): OwnerInfrastructure|null {
  const required=['workerName','dashboardOrigin','deviceOrigin','workspaceId','registry','commandSigner','kmsRevoker','snapshotRevoker','syncRequests'];
  const allowed=new Set([...required,'storageMetadata','authorityIntegration','syncReadyDevices',
    'ownerPolicyStepUp','kmsRegistration','workspaceRecoveryDeposit','kmsRemoteRelease','logicalMappingSetup',
    'logicalJoinToken','logicalJoinPasskey','r2JoinRestore','logicalMatchEnabled','physicalOwnerSetup','rebaselineOwnerSetup']);
  if (!raw || required.some(k=>!Object.hasOwn(raw,k)) || Object.keys(raw).some(k=>!allowed.has(k)) ||
      (Object.hasOwn(raw,'storageMetadata') && typeof raw.storageMetadata !== 'boolean') ||
      (Object.hasOwn(raw,'r2JoinRestore') && typeof raw.r2JoinRestore !== 'boolean') ||
      (Object.hasOwn(raw,'physicalOwnerSetup') && typeof raw.physicalOwnerSetup !== 'boolean') ||
      (Object.hasOwn(raw,'rebaselineOwnerSetup') && typeof raw.rebaselineOwnerSetup !== 'boolean') ||
      (Object.hasOwn(raw,'logicalMatchEnabled') && typeof raw.logicalMatchEnabled !== 'boolean') ||
      (Object.hasOwn(raw,'logicalJoinToken') && typeof raw.logicalJoinToken !== 'boolean') ||
      (Object.hasOwn(raw,'logicalJoinPasskey') && typeof raw.logicalJoinPasskey !== 'boolean') ||
      (Object.hasOwn(raw,'logicalMappingSetup') && typeof raw.logicalMappingSetup !== 'boolean') ||
      (Object.hasOwn(raw,'kmsRemoteRelease') && typeof raw.kmsRemoteRelease !== 'boolean') ||
      (Object.hasOwn(raw,'kmsRegistration') && typeof raw.kmsRegistration !== 'boolean') ||
      (Object.hasOwn(raw,'workspaceRecoveryDeposit') && typeof raw.workspaceRecoveryDeposit !== 'boolean') ||
      (Object.hasOwn(raw,'ownerPolicyStepUp') && typeof raw.ownerPolicyStepUp !== 'boolean') ||
      (Object.hasOwn(raw,'authorityIntegration') && !['not_linked','not_verified','linked','verified'].includes(raw.authorityIntegration)) ||
      (Object.hasOwn(raw,'syncReadyDevices') && (!Number.isSafeInteger(raw.syncReadyDevices)||raw.syncReadyDevices<0||raw.syncReadyDevices>MAX_RECORDS||(!raw.syncRequests&&raw.syncReadyDevices!==0))) ||
      !isIdentifier(raw.workspaceId) || raw.registry !== 'responding' ||
      !(raw.workerName === null || (typeof raw.workerName === 'string' && /^[a-z0-9][a-z0-9_-]{0,62}$/.test(raw.workerName))) ||
      !['commandSigner','kmsRevoker','snapshotRevoker','syncRequests'].every(k => typeof raw[k] === 'boolean')) return null;
  function origin(value: string) {
    try {
      const u = new URL(value);
      return u.protocol === 'https:' && u.origin === value && !u.port && u.hostname.includes('.') && value.length <= 261;
    } catch { return false; }
  }
  if (!origin(raw.dashboardOrigin) || (raw.deviceOrigin === null && setup !== null) ||
      (raw.deviceOrigin !== null && (!setup || setup.deviceOrigin !== raw.deviceOrigin || setup.workspaceId !== raw.workspaceId ||
        raw.deviceOrigin === raw.dashboardOrigin))) return null;
  return {workerName:raw.workerName,dashboardOrigin:raw.dashboardOrigin,deviceOrigin:raw.deviceOrigin,workspaceId:raw.workspaceId,
    registry:'responding',commandSigner:raw.commandSigner,kmsRevoker:raw.kmsRevoker,snapshotRevoker:raw.snapshotRevoker,syncRequests:raw.syncRequests,
    ...(typeof raw.storageMetadata === 'boolean' ? {storageMetadata:raw.storageMetadata} : {}),
    ...(typeof raw.authorityIntegration === 'string' ? {authorityIntegration:raw.authorityIntegration} : {}),
    ...(Number.isSafeInteger(raw.syncReadyDevices) ? {syncReadyDevices:raw.syncReadyDevices} : {}),
    ...(typeof raw.ownerPolicyStepUp === 'boolean' ? {ownerPolicyStepUp:raw.ownerPolicyStepUp} : {}),
    ...(typeof raw.kmsRegistration === 'boolean' ? {kmsRegistration:raw.kmsRegistration} : {}),
    ...(typeof raw.workspaceRecoveryDeposit === 'boolean' ? {workspaceRecoveryDeposit:raw.workspaceRecoveryDeposit} : {}),
    ...(typeof raw.kmsRemoteRelease === 'boolean' ? {kmsRemoteRelease:raw.kmsRemoteRelease} : {}),
    ...(typeof raw.logicalMappingSetup === 'boolean' ? {logicalMappingSetup:raw.logicalMappingSetup} : {}),
    ...(typeof raw.logicalJoinToken==='boolean'?{logicalJoinToken:raw.logicalJoinToken}:{}),
    ...(typeof raw.r2JoinRestore==='boolean'?{r2JoinRestore:raw.r2JoinRestore}:{}),
    ...(typeof raw.physicalOwnerSetup==='boolean'?{physicalOwnerSetup:raw.physicalOwnerSetup}:{}),
    ...(typeof raw.rebaselineOwnerSetup==='boolean'?{rebaselineOwnerSetup:raw.rebaselineOwnerSetup}:{}),
    ...(typeof raw.logicalMatchEnabled==='boolean'?{logicalMatchEnabled:raw.logicalMatchEnabled}:{}),
    ...(typeof raw.logicalJoinPasskey==='boolean'?{logicalJoinPasskey:raw.logicalJoinPasskey}:{})};
}

/** Load the audit log only when it is explicitly viewed. */
export async function loadOwnerAudit({signal,request=fetch}:OwnerRequestOptions={}):Promise<OwnerEvent[]>{
  return withRequestTimeout(signal,active=>readList('/v1/audit','events',eventRecord,active,request));
}

const revocationCode = /^[a-z0-9_.-]{1,64}$/;
// Same fields the Worker stores on the retry job; anything else is dropped.
function pendingRevocationRecord(raw: any): PendingRevocation {
  const time = (v: unknown) => Number.isSafeInteger(v) && (v as number) >= 0;
  if (!raw || typeof raw !== 'object' || typeof raw.node !== 'string' || !/^[a-zA-Z0-9_-]{1,64}$/.test(raw.node) ||
      !Array.isArray(raw.targets) || !raw.targets.length || raw.targets.length > 8 || !raw.targets.every((t: unknown) => typeof t === 'string' && revocationCode.test(t)) ||
      !Number.isSafeInteger(raw.attempt) || raw.attempt < 0 || !time(raw.due) ||
      !(raw.lastAttemptAt === null || time(raw.lastAttemptAt)) || !Array.isArray(raw.lastErrors) || raw.lastErrors.length > 8 ||
      !raw.lastErrors.every((e: any) => e && typeof e.target === 'string' && revocationCode.test(e.target) && typeof e.code === 'string' && revocationCode.test(e.code)))
    throw new OwnerReadError('invalid_response');
  return {node: raw.node, targets: [...raw.targets], attempt: raw.attempt, due: raw.due, lastAttemptAt: raw.lastAttemptAt,
    lastErrors: raw.lastErrors.map((e: any) => ({target: e.target, code: e.code}))};
}

export async function loadOwnerOverview({ signal, request = fetch, includeAudit = true }: OwnerRequestOptions & {includeAudit?:boolean} = {}): Promise<OwnerOverview> {
  // Fixed relative paths keep requests inside the explicitly configured
  // ingress origin. Do not add configurable cross-origin URL parameters.
  const [overview, events] = await withRequestTimeout(signal, (active) => Promise.all([
    requestJSON('/v1/nodes', active, request),
    includeAudit ? readList('/v1/audit', 'events', eventRecord, active, request) : Promise.resolve([]),
  ]));
  if (!Array.isArray(overview?.nodes) || overview.nodes.length > MAX_RECORDS) throw new OwnerReadError('invalid_response');
  const nodes: OwnerNode[] = overview.nodes.map(nodeRecord);
  const pending = overview.pendingRevocations ?? 0;
  if (!Number.isSafeInteger(pending) || pending < 0 || pending > 1000) throw new OwnerReadError('invalid_response');
  const rawDetails = overview.pendingRevocationDetails ?? [];
  if (!Array.isArray(rawDetails) || rawDetails.length > 20) throw new OwnerReadError('invalid_response');
  const pendingDetails = rawDetails.map(pendingRevocationRecord);
  if (new Set(nodes.map(({ id }) => id)).size !== nodes.length) {
    throw new OwnerReadError('invalid_response');
  }
  // Older Workers send no mode; the Worker enforces it either way.
  const mode = overview.mode ?? 'manage';
  if (mode !== 'manage' && mode !== 'readonly') throw new OwnerReadError('invalid_response');
  const pairingSetup = pairingSetupRecord(overview.pairingSetup);
  const infrastructure = infrastructureRecord(overview.infrastructure, pairingSetup);
  return { nodes, events, mode, ...(pending ? {pendingRevocations:pending, pendingRevocationDetails:pendingDetails} : {}), ...(pairingSetup ? {pairingSetup} : {}), ...(infrastructure ? {infrastructure} : {}) };
}

export async function requestOwnerMatchRecheck(recipientNode: string,sourceNode:string,{signal,request=fetch}: OwnerRequestOptions={}){
  if(!isIdentifier(recipientNode)||!isIdentifier(sourceNode)||recipientNode===sourceNode)throw new OwnerReadError('invalid_node');
  const result=await withRequestTimeout(signal,active=>requestJSON('/v1/join-match/recheck',active,request,true,{recipientNode,sourceNode}));
  if(result?.status!=='waiting-for-fresh-evidence'||!time(result.requestedAt))throw new OwnerReadError('invalid_response');
  return result;
}

/** Backup v2 "Backup now / Retry" (run) or "Check status": Gate wakes the node. */
export async function requestOwnerBackupV2(nodeId: string, kind: 'run'|'status', { signal, request = fetch }: OwnerRequestOptions = {}) {
  if (!isIdentifier(nodeId)) throw new OwnerReadError('invalid_node');
  const body = await withRequestTimeout(signal, (active) =>
    requestJSON('/v1/nodes/' + nodeId + '/backup-v2/request/' + kind, active, request, true));
  const r = body?.request;
  if (typeof r?.id !== 'string' || !time(r.requestedAt)) throw new OwnerReadError('invalid_response');
  return { id: r.id as string, requestedAt: r.requestedAt as number };
}

export async function requestOwnerDeltaSync(nodeId: string, { signal, request = fetch }: OwnerRequestOptions = {}) {
  if (!isIdentifier(nodeId)) throw new OwnerReadError('invalid_node');
  const body = await withRequestTimeout(signal, (active) =>
    requestJSON('/v1/nodes/' + nodeId + '/sync-now', active, request, true));
  const job = body?.syncRequest;
  if (!isIdentifier(job?.id) || job.kind !== 'delta' || !time(job.expiresAt) ||
      Object.keys(job).length !== 3) throw new OwnerReadError('invalid_response');
  return { id: job.id, kind: job.kind, expiresAt: job.expiresAt };
}

export async function revokeOwnerNode(nodeId: string, { signal, request = fetch }: OwnerRequestOptions = {}) {
  if (!isIdentifier(nodeId)) throw new OwnerReadError('invalid_node');
  const body = await withRequestTimeout(signal, (active) =>
    requestJSON('/v1/nodes/' + nodeId + '/revoke', active, request, true));
  return revocationRecord(body, nodeId, false);
}

function revocationRecord(body: any, nodeId: string, allowActive:boolean): RevocationResult {
  const node = nodeRecord(body?.node);
  const propagation = body?.propagation ?? 'local_only';
  const pending = body?.pending ?? [];
  if (node.id !== nodeId || !['active','local_only','pending','complete'].includes(propagation) ||
      (propagation === 'active' ? !allowActive || node.revokedAt !== null : node.revokedAt === null) ||
      !Array.isArray(pending) || pending.length > 4 || new Set(pending).size !== pending.length ||
      pending.some((target) => !['snapshot','kms','join','logical'].includes(target)) ||
      ((propagation === 'pending') !== (pending.length > 0))) {
    throw new OwnerReadError('invalid_response');
  }
  return {...node, propagation, pending};
}

export async function readOwnerRevocation(nodeId:string, {signal, request = fetch}:OwnerRequestOptions = {}) {
  if (!isIdentifier(nodeId)) throw new OwnerReadError('invalid_node');
  const body = await withRequestTimeout(signal, (active) =>
    requestJSON('/v1/nodes/' + nodeId + '/revocation', active, request));
  return revocationRecord(body, nodeId, true);
}

export const pairingLabel = (value:unknown) => display(value, 80);
export const pairingFingerprint = (value:unknown) => typeof value === 'string' && fingerprint.test(value);

export async function createOwnerPairing({ label, fingerprint: fp }: {label:string;fingerprint:string}, { signal, request = fetch, now = Date.now }:OwnerRequestOptions & {now?:()=>number} = {}) {
  // The fingerprint is read from the device that is being paired. The ticket
  // is shown once and never stored; it expires after five minutes.
  if (!pairingLabel(label) || !pairingFingerprint(fp)) throw new OwnerReadError('invalid_pairing');
  const body = await withRequestTimeout(signal, (active) =>
    requestJSON('/v1/pairings', active, request, true, { label, fingerprint: fp }));
  const { ticket, expiresAt } = body ?? {};
  if (typeof ticket !== 'string' || !fingerprint.test(ticket) || !time(expiresAt) ||
      expiresAt <= now() - 60_000 || expiresAt > now() + 10 * 60_000) {
    throw new OwnerReadError('invalid_response');
  }
  return { ticket, expiresAt };
}

// Server-generated invitation includes the canonical connection settings. We
// verify the envelope against the authenticated overview before showing it.
export async function createOwnerInvitation({ label, setup, sourceNode=null, passkey=null, autoApprove=null }: {label:string;setup:PairingSetup;sourceNode?:string|null;passkey?:JoinPasskey|null;autoApprove?:string|null}, { signal, request = fetch }:OwnerRequestOptions = {}) {
  const expected = pairingSetupRecord(setup);
  if (!pairingLabel(label) || !expected || (sourceNode!==null&&!isIdentifier(sourceNode))||(passkey!==null&&(!sourceNode||typeof passkey!=='object'))||(autoApprove!==null&&(passkey===null||!isJoinAutoApproveWindow(autoApprove)))) throw new OwnerReadError('invalid_pairing');
  const body = await withRequestTimeout(signal, (active) =>
    requestJSON('/v1/pairings', active, request, true, sourceNode?{label,mode:'invite',database:'join',sourceNode,dataset:'all',strategy:'logical-merge',...(passkey?{passkey}:{}),...(autoApprove?{autoApprove}:{})}:{ label, mode: 'invite' }));
  const { pairingToken, expiresAt, pairingId, serverTime } = body ?? {};
  if (!isIdentifier(pairingId) || typeof pairingToken !== 'string' || !(sourceNode?/^wickpair2\.[A-Za-z0-9_-]{1,4086}$/:/^wickpair1\.[A-Za-z0-9_-]{1,758}$/).test(pairingToken) ||
      !time(expiresAt) || !time(serverTime) || serverTime <= 0 || expiresAt <= serverTime || expiresAt-serverTime > JOIN_STEP_TTL_MS || (passkey!==null&&expiresAt!==passkey.expiresAt)) {
    throw new OwnerReadError('invalid_response');
  }
  try {
    const payload = pairingToken.slice('wickpair1.'.length);
    const data = JSON.parse(atob(payload.replace(/-/g, '+').replace(/_/g, '/')));
    if (Object.keys(data).length !== (sourceNode?5:4) || data.origin !== expected.deviceOrigin ||
        data.workspace !== expected.workspaceId || data.expiresAt !== expiresAt ||
        !pairingFingerprint(data.ticket)) throw new Error();
    if(sourceNode){const j=data.join,d=j?.decision,p=j?.pins;if(!d||d.workspace!==expected.workspaceId||d.sourceNode!==sourceNode||d.strategy!=='logical-merge'||d.dataset!=='all'||d.expiresAt!==expiresAt||!p||Object.keys(p).length!==4||!['joinPublicDER','ownerPublicDER','receiptPublicDER','remotePublicDER'].every(k=>typeof p[k]==='string'&&/^[A-Za-z0-9_-]{1,256}$/.test(p[k])))throw new Error();}
  } catch {
    throw new OwnerReadError('invalid_response');
  }
  return { ticket: pairingToken, expiresAt, pairingId, serverTime };
}

export async function readOwnerPairingStatus(pairingId:string, {signal, request = fetch}:OwnerRequestOptions = {}): Promise<PairingProgress> {
  if (!isIdentifier(pairingId)) throw new OwnerReadError('invalid_pairing');
  const data = await withRequestTimeout(signal, active =>
    requestJSON('/v1/pairings/' + pairingId, active, request));
  if (data?.pairingId !== pairingId || !time(data.expiresAt) ||
      !['waiting','paired','connected','expired','revoked'].includes(data.status)) {
    throw new OwnerReadError('invalid_response');
  }
  const needsNode = ['paired','connected','revoked'].includes(data.status);
  const node = needsNode ? nodeRecord(data.node) : null;
  if ((node && (data.status === 'connected' && (node.lastSeen === null || node.revokedAt !== null) ||
      data.status === 'paired' && (node.lastSeen !== null || node.revokedAt !== null) ||
      data.status === 'revoked' && node.revokedAt === null)) || (!needsNode && data.node !== undefined)) {
    throw new OwnerReadError('invalid_response');
  }
  return { pairingId, expiresAt: data.expiresAt, status: data.status, node };
}

// This endpoint has no bucket name, object key or request-supplied prefix.
// The owner-authenticated Gate reads only explicitly configured private bindings.
function parseUsage(body: any): StorageUsage|{status:"unconfigured"|"unavailable"} {
  if (body?.status === 'unconfigured' || body?.status === 'unavailable') {
    if (Object.keys(body).length !== 1) throw new OwnerReadError('invalid_response');
    return {status:body.status};
  }
  const {status,bucketName,bytes,objects,complete,checkedAt} = body ?? {};
  if (status !== 'configured' || Object.keys(body).length !== 6 ||
      typeof bucketName !== 'string' || !/^[a-z0-9][a-z0-9-]{1,62}[a-z0-9]$/.test(bucketName) ||
      !Number.isSafeInteger(bytes) || bytes < 0 || !Number.isSafeInteger(objects) || objects < 0 || objects > 5000 ||
      typeof complete !== 'boolean' || !time(checkedAt)) throw new OwnerReadError('invalid_response');
  return {status,bucketName,bytes,objects,complete,checkedAt};
}
export async function readOwnerStorageStatus({signal, request = fetch}:OwnerRequestOptions = {}): Promise<StorageResult> {
  const body = await withRequestTimeout(signal, active => requestJSON('/v1/storage/status', active, request));
  if (!body || typeof body !== 'object' || Array.isArray(body)) throw new OwnerReadError('invalid_response');
  const {temporary, ...primary} = body;
  const result = parseUsage(primary);
  if (temporary === undefined) return result;
  const second = parseUsage(temporary);
  if (result.status === 'configured' && second.status === 'configured' && result.bucketName === second.bucketName) throw new OwnerReadError('invalid_response');
  return {...result, temporary:second};
}

export async function readOwnerBackupV2Status({signal,request=fetch}:OwnerRequestOptions={}){
 const body=await withRequestTimeout(signal,active=>requestJSON('/v1/backup-v2/status',active,request));
 const parsed=parseBackupV2Status(body);
 if(!parsed)throw new OwnerReadError('invalid_response');
 return parsed;
}

export async function readOwnerBackupProgress({signal,request=fetch}:OwnerRequestOptions={}){
 const body=await withRequestTimeout(signal,active=>requestJSON('/v1/storage/progress',active,request));
 if(body?.status==='unavailable'&&Object.keys(body).length===1)return {status:'unavailable' as const};
 const rows=parseBackupProgress(body?.rows);
 if(body?.status!=='configured'||Object.keys(body).length!==3||!rows||!time(body.checkedAt))
   throw new OwnerReadError('invalid_response');
 return {status:'configured' as const,rows,checkedAt:body.checkedAt as number};
}


export type {RegistrationView} from '../../kms/approvals.ts';

// Accept the exact owner-visible public state. The encrypted bundle remains
// in Security and is never fetched by the dashboard.
export async function readOwnerKMSRegistration(node:string,workspace:string,
  {signal,request=fetch}:OwnerRequestOptions={}):Promise<RegistrationView>{
  if(!isIdentifier(node)||!isIdentifier(workspace))throw new OwnerReadError('invalid_response');
  const body=await withRequestTimeout(signal,active=>requestJSON('/v1/owner/policy/kms-registration?node='+node,active,request));
  try{return canonicalRegistrationView(body,workspace,node);}
  catch{throw new OwnerReadError('invalid_response');}
}

export type WorkspaceRecoveryDepositView =
  { proposal: null; status: 'not-configured' } |
  { proposal: WorkspaceRecoveryDepositProposal; status: WorkspaceRecoveryDepositStatus };

// Bounded owner-only public metadata. R2 ciphertext and recovery material
// are never read by the browser.
export async function readOwnerWorkspaceRecoveryDeposit(node:string,workspace:string,
  {signal,request=fetch}:OwnerRequestOptions={}):Promise<WorkspaceRecoveryDepositView>{
  if(!isIdentifier(node)||!isIdentifier(workspace))throw new OwnerReadError('invalid_response');
  const body=await withRequestTimeout(signal,active=>requestJSON('/v1/owner/policy/workspace-recovery?node='+node,active,request));
  try{
    if(!body||typeof body!=='object'||Object.keys(body).length!==2||!Object.hasOwn(body,'proposal')||!Object.hasOwn(body,'status'))throw Error('invalid_response');
    if(body.proposal===null&&body.status==='not-configured')return {proposal:null,status:'not-configured'};
    const proposal=canonicalWorkspaceRecoveryDeposit(body.proposal,workspace);
    if(proposal.scope.sender!==node||!workspaceRecoveryDepositStatuses.has(body.status))throw Error('invalid_response');
    return {proposal,status:body.status};
  }catch{throw new OwnerReadError('invalid_response');}
}


// Shared validated read for both the device list and the open approval panel.
// No status read performs a mutation or resumes an approved policy.
export type PhysicalSetupStatus = 'unavailable'|'not-configured'|'awaiting-owner'|'pending'|'prepared'|'approved'|'scope-conflict';
export type PhysicalSetupView<P> = {proposal:P|null; status:PhysicalSetupStatus};
export async function readOwnerPhysicalSetup<P extends {policy:{source:{node_id:string}}}>(node:string,workspace:string,
  canonicalProposal:(raw:unknown,workspace:string)=>P,{signal,request=fetch}:OwnerRequestOptions={}):Promise<PhysicalSetupView<P>>{
  if(!isIdentifier(node)||!isIdentifier(workspace))throw new OwnerReadError('invalid_response');
  let notFound=false;
  const tracked:typeof fetch=async(input,init)=>{
    const response=await request(input,init);
    if(response.status===404&&response.headers.get('content-type')?.split(';')[0].trim().toLowerCase()==='application/json')notFound=true;
    return response;
  };
  let view:any;
  try{view=await withRequestTimeout(signal,active=>requestJSON('/v1/owner/policy/physical?node='+node,active,tracked));}
  catch(error){if(notFound&&!signal?.aborted)return {proposal:null,status:'unavailable'};throw error;}
  try{
    if(!view||typeof view!=='object'||Object.keys(view).length!==2||!Object.hasOwn(view,'proposal')||!['not-configured','awaiting-owner','pending','prepared','approved','scope-conflict'].includes(view.status))throw Error('status');
    const proposal=view.proposal===null?null:canonicalProposal(view.proposal,workspace);
    if((view.status==='not-configured')!==(proposal===null)||proposal&&proposal.policy.source.node_id!==node)throw Error('status');
    return {proposal,status:view.status};
  }catch{throw new OwnerReadError('invalid_response');}
}
