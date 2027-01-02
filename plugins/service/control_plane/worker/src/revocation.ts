import type { Store, WorkerEnv } from "./types.ts"

// KMS is the only remote service that still holds state a revoked device
// could use. Backup v2 and two-way changes authorize every presign, complete
// and commit against the live registry record, which revoke removes in the
// same transaction, so they need no remote fence.
export type RevocationTarget = "kms" | "snapshot" | "join" | "logical"
export interface RevocationError { target: RevocationTarget, code: string }
export interface RevocationJob {
  workspace: string, actor: string, node: string, due: number, attempt: number,
  // Absent on jobs written by older Gate versions, which fenced snapshot too.
  targets?: RevocationTarget[], lastErrors?: RevocationError[], lastAttemptAt?: number
}
interface RevocationReceipt {
  workspace: string, node: string, target: RevocationTarget,
  reason?: "service_removed", detail?: string, at?: number
}
export interface PendingRevocationView {
  node: string, targets: RevocationTarget[], attempt: number, due: number,
  lastAttemptAt: number | null, lastErrors: RevocationError[]
}
export type RevocationComplete = (tx: Store, node: string, now: number) => void
export interface AlarmStorage { getAlarm(): Promise<number | null>, setAlarm(time: number): Promise<void> }

const required: RevocationTarget[] = ["kms"]
// Services removed from the product. A job enqueued while they existed still
// lists them; its next run records a service_removed receipt instead of
// retrying forever. No migration is needed.
const removedTargets = new Set<RevocationTarget>(["snapshot", "join", "logical"])
// Written by older Gate versions for join/logical; read only so those jobs drain.
const requiredKey = (node: string) => "revoke-required:" + node
const base = 1000
const cap = 5 * 60 * 1000
const timeout = 3500
const batch = 8
const listLimit = 1000
const detailLimit = 20
const wakePrefix = "revoke-due:"
const key = (node: string) => "revoke-job:" + node
const wakeKey = (due: number, node: string) => wakePrefix + String(due).padStart(16, "0") + ":" + node
const receiptKey = (node: string, target: RevocationTarget) => "revoke-receipt:" + node + ":" + target

// Absence enables forwarding; explicit opt-out and invalid values keep KMS
// pending rather than giving a misleading local-only success.
const fanoutEnabled = (env: WorkerEnv) => [undefined, "true"].includes(env.REVOCATION_FANOUT_ENABLED)

// Non-null means the target no longer exists and is acknowledged with this detail.
function removedDetail(env: WorkerEnv, target: RevocationTarget): string | null {
  if (removedTargets.has(target)) return "target_removed"
  if (target === "kms" && fanoutEnabled(env) && !env.KMS_REVOKER) return "binding_missing"
  return null
}

function targetsOf(store: Store, node: string): RevocationTarget[] {
  const job = store.get<RevocationJob>(key(node))
  if (!job) return required
  return job.targets ?? [...new Set<RevocationTarget>(["snapshot", ...required, ...(store.get<RevocationTarget[]>(requiredKey(node)) ?? [])])]
}

function unacknowledged(store: Store, workspace: string | undefined, node: string): RevocationTarget[] {
  return targetsOf(store, node).filter((target) => {
    const receipt = store.get<RevocationReceipt>(receiptKey(node, target))
    return receipt?.workspace !== workspace || receipt?.node !== node || receipt?.target !== target
  })
}

/** Targets that still have to confirm; removed services are not listed. */
export function pendingRevocation(store: Store, workspace: string | undefined, node: string, env: WorkerEnv): RevocationTarget[] {
  return unacknowledged(store, workspace, node).filter((target) => removedDetail(env, target) === null)
}

export function enqueueRevocation(tx: Store, workspace: string, actor: string, node: string, now: number): void {
  // A job is created even when every target is removed, so the next run
  // records the service_removed receipts and the completion audit event.
  if (!unacknowledged(tx, workspace, node).length || tx.get(key(node))) return
  const job: RevocationJob = {workspace, actor, node, due: now, attempt: 0, targets: [...required]}
  tx.put(key(node), job)
  tx.put(wakeKey(now, node), job)
}

async function bounded<T>(operation: () => Promise<T>): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined
  try {
    return await Promise.race([operation(), new Promise<never>((_, reject) => {
      timer = setTimeout(() => reject(new Error("remote revocation timeout")), timeout)
    })])
  } finally {
    clearTimeout(timer)
  }
}

// Returns null when the target acknowledged, otherwise a specific error code.
async function fence(env: WorkerEnv, job: RevocationJob, target: RevocationTarget): Promise<string | null> {
  if (!fanoutEnabled(env)) return "fanout_disabled"
  if (env.WORKSPACE_ID !== job.workspace) return "workspace_mismatch"
  if (target !== "kms") return "unknown_target"
  const {workspace, actor, node} = job
  try {
    const out = await bounded(async () => env.KMS_REVOKER!.apply("revoke", {workspace, subject: actor}, {node, permanent: true}))
    const result = out?.result
    if (result?.workspace === workspace && result?.node === node && result?.revoked === true) return null
    const error = (out as {error?: unknown} | null | undefined)?.error
    return typeof error === "string" && /^[a-z0-9_.-]{1,48}$/.test(error) ? "kms_" + error : "kms_not_acknowledged"
  } catch (err) {
    return err instanceof Error && err.message === "remote revocation timeout" ? "kms_timeout" : "kms_unreachable"
  }
}

export async function runRevocation(store: Store, env: WorkerEnv, node: string, now: () => number,
  onComplete: RevocationComplete = () => {}): Promise<void> {
  const job = store.get<RevocationJob>(key(node))
  if (!job) return
  const errors: RevocationError[] = []
  await Promise.all(unacknowledged(store, job.workspace, node).map(async (target) => {
    const removed = removedDetail(env, target)
    const code = removed === null ? await fence(env, job, target) : null
    if (code !== null) {
      errors.push({target, code})
      return
    }
    const receipt: RevocationReceipt = {workspace: job.workspace, node, target, at: now(),
      ...(removed === null ? {} : {reason: "service_removed" as const, detail: removed})}
    store.atomic((tx) => tx.put(receiptKey(node, target), receipt))
  }))
  store.atomic((tx) => {
    const live = tx.get<RevocationJob>(key(node))
    if (!live || live.workspace !== job.workspace) return
    if (!unacknowledged(tx, live.workspace, live.node).length) {
      tx.remove(wakeKey(live.due, node))
      tx.remove(key(node))
      onComplete(tx, node, now())
    } else if (live.attempt === job.attempt) {
      tx.remove(wakeKey(live.due, node))
      live.attempt = Math.min(live.attempt + 1, 31)
      live.due = now() + Math.min(cap, base * 2 ** Math.min(live.attempt - 1, 19))
      live.lastErrors = errors
      live.lastAttemptAt = now()
      tx.put(key(node), live)
      tx.put(wakeKey(live.due, node), live)
    }
  })
}

export async function alarmRun(store: Store, env: WorkerEnv, storage: AlarmStorage, now: () => number,
  onComplete: RevocationComplete): Promise<void> {
  const first = store.list<RevocationJob>(wakePrefix, 1)[0]?.[1]
  if (!first) return
  if (first.due > now()) {
    await scheduleRevocationAlarm(storage, first.due)
    return
  }
  // Install the next watchdog before any asynchronous service invocation.
  // On an isolate restart the job remains durable, with no in-flight promise.
  await scheduleRevocationAlarm(storage, now() + timeout + base)
  const ready = store.list<RevocationJob>(wakePrefix, batch).map(([, job]) => job).filter((job) => job.due <= now())
  await Promise.all(ready.map((job) => runRevocation(store, env, job.node, now, onComplete)))
  const next = store.list<RevocationJob>(wakePrefix, 1)[0]?.[1]
  // Do not postpone a wake scheduled by a concurrent owner request. The
  // watchdog, if earlier, makes one harmless follow-up pass.
  if (next) await scheduleRevocationAlarm(storage, Math.max(now()+base,next.due))
}

export async function scheduleRevocationAlarm(storage: Partial<AlarmStorage> | null | undefined, time: number): Promise<void> {
  if (!storage?.getAlarm || !storage?.setAlarm) throw new Error("revocation alarm unavailable")
  const armed = await storage.getAlarm()
  if (armed === null || armed > time) await storage.setAlarm!(time)
}

/** Jobs still waiting on a live target, soonest retry first. The count is
 * capped at 1000 and the detail list at 20; the alarm drains by due time. */
export function pendingRevocationList(store: Store, env: WorkerEnv): {count: number, items: PendingRevocationView[]} {
  const items: PendingRevocationView[] = []
  for (const [, wake] of store.list<RevocationJob>(wakePrefix, listLimit)) {
    const job = store.get<RevocationJob>(key(wake.node)) ?? wake
    const targets = pendingRevocation(store, job.workspace, job.node, env)
    if (!targets.length) continue
    items.push({node: job.node, targets, attempt: job.attempt, due: job.due,
      lastAttemptAt: job.lastAttemptAt ?? null, lastErrors: (job.lastErrors ?? []).filter((e) => targets.includes(e.target))})
  }
  return {count: items.length, items: items.slice(0, detailLimit)}
}
