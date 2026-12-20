const names = ["snapshot", "kms"]
const base = 1000
const cap = 5 * 60 * 1000
const timeout = 3500
const batch = 8
const wakePrefix = "revoke-due:"
const key = (node) => "revoke-job:" + node
const wakeKey = (due, node) => wakePrefix + String(due).padStart(16, "0") + ":" + node
const receiptKey = (node, target) => "revoke-receipt:" + node + ":" + target

export function pendingRevocation(store, workspace, node) {
  return names.filter((target) => {
    const receipt = store.get(receiptKey(node, target))
    return receipt?.workspace !== workspace || receipt?.node !== node || receipt?.target !== target
  })
}

export function enqueueRevocation(tx, workspace, actor, node, now) {
  if (!pendingRevocation(tx, workspace, node).length || tx.get(key(node))) return
  const job = {workspace, actor, node, due: now, attempt: 0}
  tx.put(key(node), job)
  tx.put(wakeKey(now, node), job)
}

async function bounded(operation) {
  let timer
  try {
    return await Promise.race([operation(), new Promise((_, reject) => {
      timer = setTimeout(() => reject(new Error("remote revocation timeout")), timeout)
    })])
  } finally {
    clearTimeout(timer)
  }
}

async function fence(env, job, target) {
  // Absence enables forwarding; explicit opt-out and invalid values remain
  // pending, rather than giving a misleading local-only success.
  if (![undefined, "true"].includes(env.REVOCATION_FANOUT_ENABLED) ||
      env.WORKSPACE_ID !== job.workspace) return false
  const {workspace, actor, node} = job
  try {
    const result = await bounded(async () => target === "snapshot"
      ? env.SNAPSHOT_REVOKER.revokeNode(workspace,node)
      : (await env.KMS_REVOKER.apply("revoke",{workspace,subject:actor},{node,permanent:true}))?.result)
    return result?.workspace === workspace && result?.node === node && result?.revoked === true
  } catch {
    return false
  }
}

export async function runRevocation(store, env, node, now, onComplete = () => {}) {
  const job = store.get(key(node))
  if (!job) return
  const pending = pendingRevocation(store, job.workspace, node)
  await Promise.all(pending.map(async (target) => {
    if (!await fence(env, job, target)) return
    store.atomic((tx) => tx.put(receiptKey(node, target), {workspace:job.workspace,node,target}))
  }))
  store.atomic((tx) => {
    const live = tx.get(key(node))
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

export async function alarmRun(store, env, storage, now, onComplete) {
  const first = store.list(wakePrefix, 1)[0]?.[1]
  if (!first) return
  if (first.due > now()) {
    await scheduleRevocationAlarm(storage, first.due)
    return
  }
  // Install the next watchdog before any asynchronous service invocation.
  // On an isolate restart the job remains durable, with no in-flight promise.
  await scheduleRevocationAlarm(storage, now() + timeout + base)
  const ready = store.list(wakePrefix, batch).map(([, job]) => job).filter((job) => job.due <= now())
  await Promise.all(ready.map((job) => runRevocation(store, env, job.node, now, onComplete)))
  const next = store.list(wakePrefix, 1)[0]?.[1]
  // Do not postpone a wake scheduled by a concurrent owner request. The
  // watchdog, if earlier, makes one harmless follow-up pass.
  if (next) await scheduleRevocationAlarm(storage, Math.max(now()+base,next.due))
}

export async function scheduleRevocationAlarm(storage, time) {
  if (!storage?.getAlarm || !storage?.setAlarm) throw new Error("revocation alarm unavailable")
  const armed = await storage.getAlarm()
  if (armed === null || armed > time) await storage.setAlarm(time)
}

// The overview badge is capped; the alarm still drains the queue by due time.
export const pendingRevocationCount = (store) => store.list(wakePrefix,1000).length
