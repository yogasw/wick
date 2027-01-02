import type { JoinRestoreRowObservation } from '../../sync/join-restore-observation.ts';
import type { RestoreEvidenceReason } from './owner-types.ts';
import type { OwnerNode, OwnerInfrastructure, PendingRevocation } from './owner-client.ts';
import { physicalRuntimeLabels, restoreRuntimeLabels } from '../../sync/native-runtime-observation.ts';
// Pure helpers for the owner dashboard view. Kept outside the component so
// node --test can cover them without a browser.

export const STALE_AFTER_MS = 5 * 60_000;
export const QUIET_AFTER_MS = 24 * 60 * 60_000;

const units: ReadonlyArray<readonly [number,string]> = [
  [365 * 24 * 3_600_000, 'year'],
  [30 * 24 * 3_600_000, 'month'],
  [24 * 3_600_000, 'day'],
  [3_600_000, 'hour'],
  [60_000, 'minute'],
];

export function relativeTime(time: number|null|undefined, now: number) {
  if (time === null || time === undefined) return '';
  const diff = now - time;
  const span = Math.abs(diff);
  if (span < 60_000) return 'just now';
  for (const [size, name] of units) {
    if (span >= size) {
      const count = Math.floor(span / size);
      const label = count + ' ' + name + (count === 1 ? '' : 's');
      return diff >= 0 ? label + ' ago' : 'in ' + label;
    }
  }
  return 'just now';
}

// Heartbeat health for one node: revoked, never seen, quiet (no heartbeat
// for a day) or recent. Purely informational; the registry decides access.
export function nodeHealth(node: Pick<OwnerNode,"revokedAt"|"lastSeen">, now: number) {
  if (node.revokedAt !== null) return 'revoked';
  if (node.lastSeen === null) return 'never';
  return now - node.lastSeen > QUIET_AFTER_MS ? 'quiet' : 'recent';
}

export function summarizeNodes(nodes: readonly Pick<OwnerNode,"revokedAt"|"lastSeen">[], now: number) {
  const out = { total: nodes.length, active: 0, revoked: 0, never: 0, quiet: 0 };
  for (const node of nodes) {
    const health = nodeHealth(node, now);
    if (health === 'revoked') out.revoked++;
    else {
      out.active++;
      if (health === 'never') out.never++;
      if (health === 'quiet') out.quiet++;
    }
  }
  return out;
}


// A fresh device joins through the same reviewed logical invitation as an
// existing-device merge. Never fall back to an independent token if a source
// is missing, revoked, or the authority cannot issue logical invitations.
export function pairingIntent(mode: unknown, source: unknown, infrastructure: Pick<OwnerInfrastructure,"logicalJoinToken">|null|undefined, nodes: readonly Pick<OwnerNode,"id"|"revokedAt"|"lastSeen">[]) {
  if (mode === 'new') return {available:true, usesSource:false, sourceNode:null};
  // Merge is deferred (one-time snapshot import, not built): never available.
  if (mode === 'merge') return {available:false, usesSource:false, sourceNode:null, reason:'merge_deferred'};
  const usesSource = mode === 'join';
  const eligible = usesSource && infrastructure?.logicalJoinToken === true &&
    typeof source === 'string' && source.length > 0 &&
    nodes.some(n=>n.id===source && n.revokedAt===null && n.lastSeen!==null);
  return {available:Boolean(eligible), usesSource, sourceNode:eligible?source:null};
}

// A prepared scope is not an applied receipt. Summarize only the exact
// proposed record keys; never use these counts as a data-match assertion.
export function mappingRecordSummary(recordKeys: unknown) {
  const counts = new Map<string, Set<string>>();
  if (!Array.isArray(recordKeys)) return [];
  for (const key of recordKeys) {
    if (!key || typeof key.dataset !== 'string' || typeof key.id !== 'string') continue;
    const ids = counts.get(key.dataset) ?? new Set();
    ids.add(key.id);
    counts.set(key.dataset, ids);
  }
  return [...counts.entries()].sort(([a], [b]) => a.localeCompare(b))
    .map(([dataset, ids]) => ({ dataset, records: ids.size }));
}


// Only one owner action belongs on the receiving device. Recovery and R2
// scope are independent of mapping consent: never skip a required approval.
export function joinNextAction(join: {
  role:string; state:string; resumeAvailable?:boolean; r2Restore?:string;
  mapping?:{source:string;recipient:string}|null; match?:string; matchRecheck?:{status:string}|null
}, r2Enabled:boolean, matchEnabled:boolean) {
  if (join.role!=='recipient') return 'source';
  if (['resume-required','expired'].includes(join.state) && join.resumeAvailable) return 'resume';
  if (join.state!=='awaiting-artifact') return 'wait';
  if (r2Enabled) {
    if (join.r2Restore==='not-started' || join.r2Restore==='resume-required') return 'restore';
    if (join.r2Restore==='workspace-recovery-pending') return 'workspace-deposit';
    if (join.r2Restore==='restore-evidence-unavailable') return 'wait-r2';
    if (join.r2Restore==='successor-approved'||join.r2Restore==='awaiting-envelope' || join.r2Restore==='envelope-ready') return 'wait-r2';
    // No verified R2 plan is not a reason to block an independently
    // authorized existing-device logical merge.
  }
  const mapping=join.mapping;
  if (!mapping) return 'wait-mapping';
  if (mapping.source==='awaiting-owner' || mapping.recipient==='awaiting-owner') return 'mapping';
  if (mapping.source!=='approved' || mapping.recipient!=='approved') return 'wait-mapping';
  if (!matchEnabled) return 'sync';
  if (join.matchRecheck?.status==='timeout') return 'retry-match';
  if (['not-verified','different'].includes(join.match??'') && join.matchRecheck?.status!=='pending') return 'request-match';
  return 'verify';
}


// Source-card navigation is informational, never a second approval. Only
// point to an actual mirrored recipient card for the same join.
export function joinRecipientTarget(sourceId:string, peerId:string, nodes:readonly {id:string;logicalJoins?:readonly {peerId:string;role:string}[]}[]) {
  const peer=nodes.find(n=>n.id===peerId);
  return peer?.logicalJoins?.some(j=>j.role==='recipient' && j.peerId===sourceId)?'join:'+peerId+':'+sourceId:null;
}

// Connectivity is inferred from the last authenticated heartbeat, not an active
// network probe. Never invent a round-trip latency or treat an old read as live.
export function deviceConnectivity(
  node: Pick<OwnerNode, 'revokedAt' | 'lastSeen' | 'heartbeatStatus' | 'heartbeatStaleAfterMs'>,
  now: number,
  checkedAt: number | null,
) {
  if (node.revokedAt !== null || node.heartbeatStatus === 'revoked') return 'revoked';
  if (node.lastSeen === null || node.heartbeatStatus === 'never' || node.lastSeen > now + 60_000) return 'unknown';
  if (checkedAt === null || now - checkedAt > STALE_AFTER_MS) return 'unknown';
  const age = now - node.lastSeen;
  const presenceWindow=node.heartbeatStaleAfterMs===20*60_000?20*60_000:STALE_AFTER_MS;
  if (node.heartbeatStatus === 'current' && age > presenceWindow) return 'unknown';
  if (age > QUIET_AFTER_MS) return 'offline';
  if (age > presenceWindow || node.heartbeatStatus === 'stale') return 'stale';
  return 'online';
}

export const connectivityLabels = {
  online: 'Online', stale: 'Stale', offline: 'Offline estimate', unknown: 'Unknown', revoked: 'Access revoked',
} as const;

export const platformLabels = {
  linux: 'Linux', android: 'Android', darwin: 'macOS', windows: 'Windows',
} as const;

const compactSyncLabels = {
  unavailable: 'Unavailable', not_ready: 'Not ready', ready: 'Ready',
  pending: 'Requested', published: 'Changes published', up_to_date: 'Up to date', failed: 'Failed',
} as const;

export function deviceSyncLabel(node: OwnerNode) {
  return node.syncNow ? compactSyncLabels[node.syncNow.status] : 'Not reported';
}

// Fresh proof-bound observations explain node progress. They cannot establish
// authorization, an independent receipt or actual data equality.
function freshRuntime(node:Pick<OwnerNode,'nativeRuntime'|'revokedAt'>, now:number, online:boolean){
  const r=node.nativeRuntime;
  return online&&node.revokedAt===null&&r&&now-r.observedAt<=STALE_AFTER_MS&&r.observedAt<=now+60_000?r:null;
}
// Local source setup is distinct from an owner passkey approval. Never
// request a source-only physical backup setup on a recipient-only device.
export function deviceRuntimeSetupRequired(node: OwnerNode, enabled: boolean|undefined, now:number, online:boolean) {
  const joins=node.logicalJoins ?? [];
  return enabled===true && freshRuntime(node,now,online)?.physicalDelta==='off' &&
    (!joins.length || joins.some(j=>j.role==='source'));
}

export function deviceJoinStatusRetry(node:OwnerNode, now:number, registryCheckedAt:number|null) {
  if(node.revokedAt!==null||registryCheckedAt===null||now-registryCheckedAt>STALE_AFTER_MS||registryCheckedAt>now+60_000)return false;
  return (node.logicalJoins??[]).some(j=>j.state==='status-unavailable'||
    j.r2Restore==='restore-evidence-unavailable'&&j.r2RestoreReason!=='source-evidence-mismatch'&&
      j.r2RestoreReason!=='restore-intent-invalid');
}

export function restoreEvidenceExplanation(reason:RestoreEvidenceReason|undefined,row?:JoinRestoreRowObservation){
  const labels:Record<RestoreEvidenceReason,string> = {
    'restore-status-timeout':'Restore authority timed out.',
    'restore-status-unavailable':'Restore authority is unavailable.',
    'source-evidence-timeout':'Backup evidence check timed out.',
    'source-evidence-unavailable':'Source backup evidence is unavailable.',
    'source-evidence-mismatch':'The source backup no longer matches this Join.',
    'restore-intent-invalid':'The recovery scope does not pass validation.',
  };
  const observations:Record<JoinRestoreRowObservation,string>={
    'absent':'No permit recorded.',
    'recorded-unexpired':'Permit recorded; validity unchecked.',
    'recorded-expired':'Expired permit recorded.',
    'recorded-preview':'Restore preview recorded; validity unchecked.',
    'revoked':'Local revocation recorded.',
    'invalid':'Permit record could not be validated.',
  };
  const detail=reason===undefined?'The exact original backup’s restore evidence is unavailable.':labels[reason];
  return row?detail+' '+observations[row]:detail;
}
// The compact card shows the reason only for the matching authoritative Join
// state. Other pending joins or native observations cannot override it.
export function deviceJoinEvidenceObservation(node:OwnerNode){
  if(deviceJoinLabel(node)!=='Restore evidence unavailable')return null;
  const join=node.logicalJoins?.find(j=>j.r2Restore==='restore-evidence-unavailable'&&j.r2RestoreReason);
  return join?.r2RestoreReason?restoreEvidenceExplanation(join.r2RestoreReason,join.r2RestoreRowObservation):null;
}
export function deviceRestoreObservation(node:OwnerNode, now:number, online:boolean) {
  const r = freshRuntime(node, now, online);
  if (!r) return null;
  if (node.logicalJoins?.length && node.logicalJoins.every(join => join.role === 'source') &&
    ['downloading', 'validating', 'awaiting-ack', 'snapshot-validated'].includes(r.r2Restore)) return null;
  return restoreRuntimeLabels[r.r2Restore];
}

// Native physical-policy evidence is independent of legacy Sync Now.
// An approved policy is not a signed incremental-backup receipt.
export function devicePhysicalDeltaLabel(node: Pick<OwnerNode, 'revokedAt'|'nativeRuntime'>,
  enabled: boolean | undefined, evidence: {status:string|null;checkedAt:number}|undefined,
  now: number, online: boolean) {
  if (node.revokedAt !== null) return 'Revoked';
  if (enabled === false) return 'Not enabled';
  if (enabled !== true || !online) return 'Status unknown';
  const runtime=freshRuntime(node,now,online);
  if (runtime) return physicalRuntimeLabels[runtime.physicalDelta];
  if (!evidence) return 'Checking setup';
  if (now - evidence.checkedAt > STALE_AFTER_MS || evidence.checkedAt > now + 60_000) return 'Status stale';
  switch (evidence.status) {
    case 'not-configured': return 'Setup required';
    case 'awaiting-owner': return 'Approval required';
    case 'pending': return 'Approval in progress';
    case 'prepared': return 'Installing policy';
    case 'approved': return 'Policy approved · sync unverified';
    case 'scope-conflict': return 'Scope conflict';
    default: return 'Setup status unavailable';
  }
}

// The DB delta card and the Rebaseline card share one source of truth: while
// a staged rebaseline is moving (or the node still reports the old generic
// layout code for it), name the rebaseline stage instead of a layout review.
const rebaselineStageText:Record<string,string>={
  'awaiting-owner':'owner approval required',approved:'approved · staging next',staging:'uploading encrypted snapshot',
  staged:'snapshot committed · detached validation next',validating:'detached validation running',
  validated:'validated · activation next',activating:'activation running',active:'activated · delta sync initializing',
  blocked:'blocked',expired:'approval window expired'
};
export function deviceDeltaStageLabel(base:string,node:Pick<OwnerNode,'nativeRuntime'|'rebaseline'>,peerVerified:boolean,now:number){
  const code=node.nativeRuntime?.physicalDelta;
  const r=node.rebaseline;
  // Only a fresh runtime label (already chosen by devicePhysicalDeltaLabel) is refined.
  const fresh=(code==='rebaseline-in-progress'||code==='layout-review')&&base===physicalRuntimeLabels[code];
  if(!r||!peerVerified||!fresh)return base;
  const at=r.committed?.activatedAt??r.committed?.validatedAt??r.progress?.checkedAt??null;
  const when=at?' '+new Date(at*1000).toLocaleTimeString([], {hour:'2-digit',minute:'2-digit'}):'';
  if(r.status==='active'&&r.committed?.activatedAt&&code==='layout-review')return base;
  if(rebaselineWindowEndedAt(r,now))return 'New baseline · approval window ended';
  return 'New baseline · '+(rebaselineStageText[r.status]??r.status)+when;
}
function rebaselineWindowEndedAt(r:NonNullable<OwnerNode['rebaseline']>,now:number){
  return !['active','blocked','expired'].includes(r.status)&&r.expiresAt*1000<=now;
}

// For multiple peers, report a match only when every reported scope matches.
export function deviceMatchLabel(node: Pick<OwnerNode, 'logicalJoins'>) {
  const joins = node.logicalJoins ?? [];
  if (!joins.length) return 'No Join';
  if (joins.some(join => join.match === 'different')) return 'Conflict';
  if (joins.every(join => join.match === 'match')) return 'Matched';
  if (joins.some(join => join.match === 'matching' || join.matchRecheck?.status === 'pending')) return 'Verifying';
  return 'Not verified';
}

// Explain the prerequisite without pretending that a snapshot preview or a policy
// approval verified the live data. Keep the authoritative match result separate.
export function deviceMatchBlocker(node: Pick<OwnerNode, 'logicalJoins'>) {
  const joins = (node.logicalJoins ?? []).filter(join => join.match !== 'match');
  if (joins.some(join => ['successor-approved','not-started','awaiting-envelope','envelope-ready',
    'resume-required','workspace-recovery-pending','restore-evidence-unavailable'].includes(join.r2Restore ??
    ''))) return 'Waiting for R2 validation';
  if (joins.some(join => join.mapping && (join.mapping.source !== 'approved' || join.mapping.recipient !== 'approved'))) return 'Waiting for approved scope';
  if (joins.some(join => join.state === 'awaiting-artifact' && join.mapping?.source === 'approved' && join.mapping?.recipient === 'approved' && join.match === 'not-verified')) return 'Waiting for signed match evidence';
  return null;
}

// Join scope approval is not evidence of portable data sync completion.
export function deviceJoinLabel(node: Pick<OwnerNode, 'logicalJoins'>) {
  const joins = node.logicalJoins ?? [];
  if (!joins.length) return 'No Join';
  if (joins.some(join => join.state === 'status-unavailable')) return 'Join status unavailable';
  if (joins.some(join => join.state === 'resume-required' || join.state === 'expired')) return 'Resume required';
  if (joins.some(join => join.state !== 'awaiting-artifact')) return 'Recovery pending';
  if (joins.some(join => join.r2Restore === 'restore-evidence-unavailable')) return 'Restore evidence unavailable';
  if (joins.some(join => join.r2Restore === 'workspace-recovery-pending')) return 'Recovery deposit required';
  if (joins.some(join => ['not-started','resume-required'].includes(join.r2Restore ?? ''))) return 'Restore approval required';
  if (joins.some(join => join.r2Restore === 'awaiting-envelope')) return 'Preparing recovery envelope';
  if (joins.some(join => join.r2Restore === 'envelope-ready')) return 'Waiting for node restore';
  if (joins.some(join => join.r2Restore === 'expired-or-revoked')) return 'Restore authorization expired or revoked';
  if (joins.some(join => join.mapping?.source === 'awaiting-owner' || join.mapping?.recipient === 'awaiting-owner')) return 'Approval pending';
  if (joins.every(join => join.mapping?.source === 'approved' && join.mapping?.recipient === 'approved')) return 'Scope approved';
  return 'Preparing scope';
}

// Only recent, authoritative evidence of an owner action creates an amber
// indicator. Never infer an approval from disabled/unavailable transport,
// missing data, an already approved policy, or a waiting source/recipient.
export type DeviceApprovalCategory = 'recovery'|'physical'|'join'|'rkms'|'rebaseline'|'successor';
type Evidence = {status:string|null;checkedAt:number};
export function rebaselinePeer(node:OwnerNode,nodes:readonly OwnerNode[]){
  const status=node.rebaseline;
    if(!status)return null;
  const id=status.role==='source'?status.validatorNode:status.sourceNode;
  // Same-node custody (owner opt-in, enforced by the shared parser): Gate
  // emits one authority row for the single device, so there is no second
  // device row to cross-check. The device itself is its validator.
  if(status.validatorMode==='same-node-r2-restore-v1'&&status.sourceNode===status.validatorNode&&id===node.id)
    return node.revokedAt===null&&node.heartbeatStatus!=='revoked'?node:null;
  const peer=nodes.find(n=>n.id===id),other=peer?.rebaseline;
  if(!peer||peer.revokedAt!==null||peer.heartbeatStatus==='revoked'||!other||
    other.role===(status.role)||other.operationId!==status.operationId||other.proposalSHA256!==status.proposalSHA256||
    other.sourceNode!==status.sourceNode||other.validatorNode!==status.validatorNode||other.validatorMode!==status.validatorMode||
    other.issuedAt!==status.issuedAt||other.expiresAt!==status.expiresAt||other.status!==status.status||
    JSON.stringify(other.committed)!==JSON.stringify(status.committed)||
    JSON.stringify(other.prior)!==JSON.stringify(status.prior)||JSON.stringify(other.target)!==JSON.stringify(status.target)||
    JSON.stringify(other.schemaTransition)!==JSON.stringify(status.schemaTransition))return null;
  return peer;
}
export function rebaselineApprovalRequired(node:OwnerNode,nodes:readonly OwnerNode[],infrastructure:
  OwnerInfrastructure|null,canWrite:boolean,now:number,checkedAt:number|null){
  const r=node.rebaseline;
  if(!canWrite||infrastructure?.ownerPolicyStepUp!==true||infrastructure?.rebaselineOwnerSetup!==true||checkedAt===null||
   now-checkedAt>STALE_AFTER_MS||checkedAt>now+60_000||node.revokedAt!==null||node.heartbeatStatus==='revoked'||
     r?.role!=='source'||r.status!=='awaiting-owner'||
   r.issuedAt*1000>now+60_000||r.expiresAt*1000<=now)return false;
  return rebaselinePeer(node,nodes)?.rebaseline?.status==='awaiting-owner';
}

export function devicePendingApprovals(node:OwnerNode, infrastructure:OwnerInfrastructure|null, canWrite:boolean,
  now:number, registryCheckedAt:number|null, recovery?:Evidence, physical?:Evidence, rkms?:{pending:number;
      checkedAt:number},allNodes:readonly OwnerNode[]=[]):DeviceApprovalCategory[]{
  if(!canWrite||!infrastructure||registryCheckedAt===null||now-registryCheckedAt>STALE_AFTER_MS||node.revokedAt!==null||node.heartbeatStatus==='revoked')return [];
  const out:DeviceApprovalCategory[]=[];
  const fresh=(e:{checkedAt:number}|undefined)=>e&&now-e.checkedAt<=STALE_AFTER_MS&&now>=e.checkedAt-60_000;
  if(infrastructure.workspaceRecoveryDeposit&&fresh(recovery)&&recovery?.status==='ready')out.push('recovery');
  if(infrastructure.physicalOwnerSetup&&fresh(physical)&&physical?.status==='awaiting-owner')out.push('physical');
  const successor = node.joinSuccessor,
    rb = node.rebaseline,
    peer = rebaselinePeer(node, allNodes)
  if (
    infrastructure.rebaselineOwnerSetup &&
    successor &&
    rb?.role === 'validator' &&
    rb.status === 'active' &&
    peer?.rebaseline?.status === 'active' &&
    successor.sourceNode === rb.sourceNode &&
    successor.manifestDigest === rb.committed?.manifestSHA256 &&
    successor.keyEpoch === rb.target.keyEpoch &&
    successor.policyEpoch === rb.target.policyEpoch
  )
    out.push('successor')
  if(!node.joinSuccessor&&node.logicalJoins?.some(join=>{
    const action=joinNextAction(join,infrastructure.r2JoinRestore===true,infrastructure.logicalMatchEnabled===true);
    return action==='restore'||action==='resume'||action==='mapping'&&infrastructure.logicalMappingSetup===true;
  }))out.push('join');
  if(infrastructure.kmsRegistration&&fresh(rkms)&&(rkms?.pending??0)>0)out.push('rkms');
  if(rebaselineApprovalRequired(node,allNodes,infrastructure,canWrite,now,registryCheckedAt))out.push('rebaseline');
  return out;
}

/** One line of facts per pending revocation: short device id, the targets
 * still waiting, attempts, next retry and the last error code per target. */
export function pendingRevocationRows(items: readonly PendingRevocation[]) {
  return items.map((r) => ({
    node: r.node,
    shortNode: r.node.length > 12 ? r.node.slice(0, 12) + '…' : r.node,
    targets: r.targets.join(', '),
    attempts: r.attempt,
    due: r.due,
    lastAttemptAt: r.lastAttemptAt,
    lastError: r.lastErrors.length ? r.lastErrors.map((e) => e.target + ':' + e.code).join(', ') : 'none',
  }));
}
