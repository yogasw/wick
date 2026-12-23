import type { Store, WorkerEnv } from "./types.ts"

export type RevocationTarget = "snapshot" | "kms" | "join" | "logical"
export interface RevocationJob { workspace: string, actor: string, node: string, due: number, attempt: number }
interface RevocationReceipt { workspace: string, node: string, target: RevocationTarget }
export type RevocationComplete = (tx: Store, node: string, now: number) => void
export interface AlarmStorage { getAlarm(): Promise<number | null>, setAlarm(time: number): Promise<void> }

const names: RevocationTarget[] = ["snapshot", "kms"]
const requiredKey=(node:string)=>"revoke-required:"+node
// Persist extra targets when any reviewed join/logical graph is configured.
// Disabling its flag/binding later cannot erase an unacknowledged fence.
export function additionalRevocations(env:WorkerEnv):RevocationTarget[]{const out:RevocationTarget[]=[];if(env.GATE_DATABASE_JOIN_ENABLED==="true"||env.DATABASE_JOIN_AUTHORITY||env.JOIN_REVOKER)out.push("join");if(env.GATE_LOGICAL_SYNC_INGRESS_ENABLED==="true"||env.LOGICAL_DELIVERY||env.LOGICAL_REVOKER)out.push("logical");return out;}
const base = 1000
const cap = 5 * 60 * 1000
const timeout = 3500
const batch = 8
const wakePrefix = "revoke-due:"
const key = (node: string) => "revoke-job:" + node
const wakeKey = (due: number, node: string) => wakePrefix + String(due).padStart(16, "0") + ":" + node
const receiptKey = (node: string, target: RevocationTarget) => "revoke-receipt:" + node + ":" + target

export function pendingRevocation(store: Store, workspace: string | undefined, node: string): RevocationTarget[] {
  return [...new Set([...names,...(store.get<RevocationTarget[]>(requiredKey(node))??[])])].filter((target) => {
    const receipt = store.get<RevocationReceipt>(receiptKey(node, target))
    return receipt?.workspace !== workspace || receipt?.node !== node || receipt?.target !== target
  })
}

export function enqueueRevocation(tx: Store, workspace: string, actor: string, node: string, now: number,extra:RevocationTarget[]=[]): void {
  if(extra.length)tx.put(requiredKey(node),[...new Set([...(tx.get<RevocationTarget[]>(requiredKey(node))??[]),...extra])]);
  if (!pendingRevocation(tx, workspace, node).length || tx.get(key(node))) return
  const job: RevocationJob = {workspace, actor, node, due: now, attempt: 0}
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

async function fence(env: WorkerEnv, job: RevocationJob, target: RevocationTarget): Promise<boolean> {
  // Absence enables forwarding; explicit opt-out and invalid values remain
  // pending, rather than giving a misleading local-only success.
  if (![undefined, "true"].includes(env.REVOCATION_FANOUT_ENABLED) ||
      env.WORKSPACE_ID !== job.workspace) return false
  const {workspace, actor, node} = job
  try {
    const result = await bounded(async () => target === "snapshot"
      ? env.SNAPSHOT_REVOKER!.revokeNode(workspace,node)
      : target === "kms" ? (await env.KMS_REVOKER!.apply("revoke",{workspace,subject:actor},{node,permanent:true}))?.result
      : target === "join" ? env.JOIN_REVOKER!.revokeNode(workspace,node) : env.LOGICAL_REVOKER!.revokeNode(workspace,node))
    return result?.workspace === workspace && result?.node === node && result?.revoked === true
  } catch {
    return false
  }
}

export async function runRevocation(store: Store, env: WorkerEnv, node: string, now: () => number,
  onComplete: RevocationComplete = () => {}): Promise<void> {
  const job = store.get<RevocationJob>(key(node))
  if (!job) return
  const pending = pendingRevocation(store, job.workspace, node)
  await Promise.all(pending.map(async (target) => {
    if (!await fence(env, job, target)) return
    store.atomic((tx) => tx.put(receiptKey(node, target), {workspace:job.workspace,node,target} satisfies RevocationReceipt))
  }))
  store.atomic((tx) => {
    const live = tx.get<RevocationJob>(key(node))
    if (!live || live.workspace !== job.workspace) return
    if (!pendingRevocation(tx, live.workspace, live.node).length) {
      tx.remove(wakeKey(live.due, node))
      tx.remove(key(node))
      onComplete(tx, node, now())
    } else if (live.attempt === job.attempt) {
      tx.remove(wakeKey(live.due, node))
      live.attempt = Math.min(live.attempt + 1, 31)
      live.due = now() + Math.min(cap, base * 2 ** Math.min(live.attempt - 1, 19))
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

// The overview badge is capped; the alarm still drains the queue by due time.
export const pendingRevocationCount = (store: Store): number => store.list(wakePrefix,1000).length
