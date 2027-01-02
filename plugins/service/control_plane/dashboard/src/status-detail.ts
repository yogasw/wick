import type {OwnerNode} from './owner-types.ts';
// Pure helpers for the transparency footer on every owner status card and the
// DB delta / rebaseline progress card. Display only: nothing here authorizes,
// approves or proves a backup, restore or sync.

// Keys never echoed in a "Raw status" block: credentials, tickets, passkey
// material and storage object names/keys. Epoch counters stay visible.
const hiddenKey = /token|secret|password|passphrase|credential|nonce|assertion|ticket|bucket|object|^key$|[a-z]Key$|signature|envelope$/iu;

export function safeRawStatus(value: unknown, depth = 0): unknown {
  if (depth > 6) return '[depth limit]';
  if (Array.isArray(value)) return value.slice(0, 32).map(v => safeRawStatus(v, depth + 1));
  if (!value || typeof value !== 'object') return value;
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(value)) out[k] = hiddenKey.test(k) ? '[hidden]' : safeRawStatus(v, depth + 1);
  return out;
}
export const rawStatusJSON = (value: unknown) => JSON.stringify(safeRawStatus(value), null, 2) ?? 'null';

export type StageState = 'done' | 'running' | 'pending' | 'blocked';
export interface DeltaStage {id: string; label: string; state: StageState; done: number | null; total: number | null; note: string}
export interface DeltaProgressView {
  stage: string;
  stages: DeltaStage[];
  percent: number;
  lastActivity: number | null;
  stuckReason: string | null;
  uploading: boolean;
}
export const NO_PROGRESS_AFTER_MS = 180_000;
const order = ['awaiting-owner','approved','staging','staged','validating','validated','activating','active'];

// One ordered stage list for a staged rebaseline and the DB delta restart that
// follows it. Counts are shown only where Gate reports them (upload); other
// stages report their state and say that no count is reported.
export function deltaProgress(node: Pick<OwnerNode,'rebaseline'|'nativeRuntime'|'rebaselineAuto'>, current: boolean, now: number): DeltaProgressView | null {
  const r = node.rebaseline;
  if (!r) return null;
  const at = order.indexOf(r.status), reached = (s: string) => at >= order.indexOf(s);
  const blocked = r.status === 'blocked' || r.status === 'expired';
  const p = r.progress, c = r.committed, runtime = node.nativeRuntime?.physicalDelta;
  const stateOf = (doneWhen: boolean, runningWhen: boolean): StageState =>
    doneWhen ? 'done' : runningWhen ? (blocked ? 'blocked' : 'running') : 'pending';
  const uploadDone = !!c;
  const stages: DeltaStage[] = [
    {id:'upload',label:'Upload',state:stateOf(uploadDone,r.status==='staging'||(blocked&&!c)),
      done:uploadDone&&p?p.totalChunks:p?.verifiedChunks??null,total:p?.totalChunks??null,note:'Encrypted chunks verified in R2'},
    {id:'validation',label:'Validation',state:stateOf(c?.validatedAt!==undefined,r.status==='validating'||r.status==='staged'||(blocked&&!!c&&c.validatedAt===undefined)),
      done:null,total:null,note:c?.validatedAt!==undefined?'Detached validation verified':'Chunk count not reported by the validator'},
    {id:'activation',label:'Activation',state:stateOf(c?.activatedAt!==undefined,r.status==='activating'||r.status==='validated'||(blocked&&c?.validatedAt!==undefined&&c.activatedAt===undefined)),
      done:null,total:null,note:c?.activatedAt!==undefined?'Activation receipt verified':'Waiting for activation receipt'},
    {id:'initialize',label:'Physical delta initialize',
      state:r.status!=='active'?'pending':runtime==='cycle-verified'||runtime==='receipt-verified'?'done':
        runtime==='setup-unavailable'||runtime==='paused'||runtime==='layout-review'?'blocked':'running',
      done:null,total:null,note:runtime?'Node runtime: '+runtime:'Node runtime not reported'}
  ];
  const doneCount = stages.filter(s => s.state === 'done').length;
  const uploadShare = !uploadDone && p ? p.verifiedBytes / p.totalBytes : 0;
  const percent = Math.min(100, Math.round((doneCount + uploadShare) / stages.length * 1000) / 10);
  const lastActivity = Math.max(p?.checkedAt ?? 0, c?.activatedAt ?? 0, c?.validatedAt ?? 0, r.issuedAt) * 1000 || null;
  const uploading = r.status === 'staging' && !!p && p.verifiedChunks < p.totalChunks;
  let stuckReason: string | null = null;
  if (!current) stuckReason = 'status-unavailable';
  else if (r.status === 'blocked') stuckReason = node.rebaselineAuto?.reason ?? 'rebaseline-blocked';
  else if (r.status === 'expired' || (at < order.indexOf('active') && r.expiresAt * 1000 <= now)) stuckReason = 'approval-window-ended';
  else if (r.status === 'awaiting-owner') stuckReason = node.rebaselineAuto?.reason ?? 'owner-approval-required';
  else if (stages.some(s => s.state === 'blocked')) stuckReason = runtime ?? 'blocked';
  else if (uploading && p && now - p.checkedAt * 1000 > NO_PROGRESS_AFTER_MS) stuckReason = 'no-recent-progress';
  const running = stages.find(s => s.state === 'running' || s.state === 'blocked');
  const stage = reached('active') && stages[3].state === 'done' ? 'complete' : running?.id ?? (r.status === 'awaiting-owner' ? 'owner-approval' : r.status);
  return {stage, stages, percent, lastActivity, stuckReason, uploading};
}
