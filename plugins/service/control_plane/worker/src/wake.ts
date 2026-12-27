// Hibernating sockets deliver only an opaque, durable invalidation revision.
// They are not command, key, restore, liveness or approval authority.
import { digest, isToken, token } from './auth.ts'
import type { NodeRecord, Store, WorkerEnv } from './types.ts'
import { scheduleRevocationAlarm } from './revocation.ts'

const ticketLifetime = 30_000
const retryDelay = 30_000
const maxRetries = 3
const duePrefix = 'wake-due:'
const pendingKey = (node: string) => 'wake-pending:' + node
const dueKey = (due: number, node: string) => duePrefix + String(due).padStart(16, '0') + ':' + node
type PendingWake = { node: string; revision: number; due: number; attempt: number }
const ticketKey = (node: string) => 'wake-ticket:' + node
const revisionKey = (node: string) => 'wake-revision:' + node
export const ownerWakePath = '/__wick-private/wake/owner-approved'
export type OwnerWakeKind = 'rebaseline' | 'physical' | 'logical-mapping'
const ownerKinds: OwnerWakeKind[] = ['rebaseline', 'physical', 'logical-mapping']
const ownerEventKey = (node: string, kind: OwnerWakeKind) => 'wake-owner-event:' + node + ':' + kind
const tag = (node: string) => 'wake:' + node
type WakeTicket = { hash: string; fingerprint: string; tokenHash: string; expiresAt: number }
type WakeAttachment = { node: string; fingerprint: string; tokenHash: string; sent: number }

function trustedNode(store: Store, node: string): NodeRecord | undefined {
  const value = store.get<NodeRecord>('node:' + node)
  if (
    !value ||
    value.id !== node ||
    value.revokedAt !== null ||
    value.requiresDeviceProof !== true ||
    !value.deviceKey ||
    !isToken(value.fingerprint) ||
    !isToken(value.tokenHash)
  )
    return undefined
  return value
}

export async function prepareWakeTicket() {
  const secret = token()
  return { secret, hash: await digest(secret) }
}

// Called only inside the existing, independently authenticated sequence
// transaction. The raw ticket is returned once and never stored.
export function retainWakeTicket(
  tx: Store,
  node: string,
  hash: string,
  current: number
): number | null {
  const value = trustedNode(tx, node)
  if (!value || !isToken(hash) || !Number.isSafeInteger(current)) return null
  const expiresAt = current + ticketLifetime
  tx.put(ticketKey(node), {
    hash,
    fingerprint: value.fingerprint,
    tokenHash: value.tokenHash!,
    expiresAt
  } satisfies WakeTicket)
  return expiresAt
}

// One use, exact node identity, exact current bearer hash. No authentication
// or proof sequence is inferred through the socket itself.
export function consumeWakeTicket(
  tx: Store,
  node: string,
  hash: string,
  current: number
): WakeAttachment | null {
  const value = trustedNode(tx, node),
    ticket = tx.get<WakeTicket>(ticketKey(node))
  if (
    !Number.isSafeInteger(current) ||
    !value ||
    !ticket ||
    ticket.hash !== hash ||
    ticket.fingerprint !== value.fingerprint ||
    ticket.tokenHash !== value.tokenHash ||
    ticket.expiresAt <= current ||
    ticket.expiresAt > current + ticketLifetime
  )
    return null
  tx.remove(ticketKey(node))
  return { node, fingerprint: value.fingerprint, tokenHash: value.tokenHash!, sent: -1 }
}

function dropPending(tx: Store, node: string) {
  const prior = tx.get<PendingWake>(pendingKey(node))
  if (prior) {
    tx.remove(dueKey(prior.due, node))
    tx.remove(pendingKey(node))
  }
}

export function markWake(tx: Store, enabled: boolean, ...nodes: string[]) {
  if (!enabled) return
  for (const node of new Set(nodes)) {
    if (!trustedNode(tx, node)) continue
    const next = (tx.get<number>(revisionKey(node)) ?? 0) + 1
    if (Number.isSafeInteger(next) && next > 0) {
      tx.put(revisionKey(node), next)
      dropPending(tx, node)
      const job: PendingWake = { node, revision: next, due: Date.now() + retryDelay, attempt: 0 }
      tx.put(pendingKey(node), job)
      tx.put(dueKey(job.due, node), job)
    }
  }
}

export function clearWake(tx: Store, node: string) {
  tx.remove(ticketKey(node))
  tx.remove(revisionKey(node))
  dropPending(tx, node)
  for (const kind of ownerKinds) tx.remove(ownerEventKey(node, kind))
}

export function ownerWakeCandidate(
  store: Store,
  node: string,
  kind: OwnerWakeKind,
  reference: string
): boolean {
  return (
    ownerKinds.includes(kind) &&
    /^[a-f0-9]{64}$/.test(reference) &&
    !!trustedNode(store, node) &&
    store.get(ownerEventKey(node, kind)) !== reference
  )
}
export function recordOwnerWake(
  tx: Store,
  node: string,
  kind: OwnerWakeKind,
  reference: string
): boolean {
  if (!ownerWakeCandidate(tx, node, kind, reference)) return false
  tx.put(ownerEventKey(node, kind), reference)
  markWake(tx, true, node)
  return true
}

// Called only after the existing owner/step-up path has independently
// verified the exact approved result. No owner proof or policy is forwarded.
export async function notifyOwnerApproval(
  env: WorkerEnv,
  node: string,
  kind: OwnerWakeKind,
  reference: string
) {
  if (
    env.GATE_DEVICE_WAKE_ENABLED !== 'true' ||
    env.GATE_MACHINE_INGRESS_ENABLED !== 'true' ||
    env.NODE_REQUEST_AUTH !== 'proof-v1' ||
    !env.WORKSPACE_ID ||
    !env.REGISTRY ||
    !/^[A-Za-z0-9_-]{1,64}$/.test(node) ||
    !ownerKinds.includes(kind) ||
    !/^[a-f0-9]{64}$/.test(reference)
  )
    return
  let timeout: ReturnType<typeof setTimeout> | undefined
  try {
    const registry = env.REGISTRY.get(env.REGISTRY.idFromName(env.WORKSPACE_ID))
    const request = registry.fetch(
      new Request('https://registry.invalid' + ownerWakePath, {
        method: 'POST',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify({ workspace: env.WORKSPACE_ID, node, kind, reference })
      })
    )
    const response = await Promise.race([
      request,
      new Promise<null>((resolve) => {
        timeout = setTimeout(() => resolve(null), 2000)
      })
    ])
    await response?.body?.cancel()
  } catch {
    /* wake is advisory; the previously approved decision remains authoritative */
  } finally {
    if (timeout !== undefined) clearTimeout(timeout)
  }
}

function attachment(ws: WebSocket): WakeAttachment | null {
  try {
    const a = ws.deserializeAttachment() as WakeAttachment | null
    if (
      !a ||
      Object.keys(a).length !== 4 ||
      typeof a.node !== 'string' ||
      !isToken(a.fingerprint) ||
      !isToken(a.tokenHash) ||
      !Number.isSafeInteger(a.sent) ||
      a.sent < -1
    )
      return null
    return a
  } catch {
    return null
  }
}

function close(ws: WebSocket) {
  try {
    ws.close(1008, 'wake unavailable')
  } catch {
    /* disconnected */
  }
}

export function closeWake(ctx: DurableObjectState, node: string) {
  for (const ws of ctx.getWebSockets(tag(node))) close(ws)
}

function sendRevision(store: Store, ws: WebSocket, node: string, force = false) {
  const a = attachment(ws),
    value = trustedNode(store, node)
  if (
    !a ||
    a.node !== node ||
    !value ||
    a.fingerprint !== value.fingerprint ||
    a.tokenHash !== value.tokenHash
  ) {
    close(ws)
    return
  }
  const revision = store.get<number>(revisionKey(node)) ?? 0
  if (!Number.isSafeInteger(revision) || revision < 0) {
    close(ws)
    return
  }
  if (revision < a.sent) {
    close(ws)
    return
  }
  if (revision === a.sent && !force) return
  try {
    ws.send(JSON.stringify({ revision }))
    ws.serializeAttachment({ ...a, sent: revision })
  } catch {
    close(ws)
  }
}

// Invoke only after the authoritative write transaction has completed.
export function notifyWake(ctx: DurableObjectState, store: Store, ...nodes: string[]) {
  for (const node of new Set(nodes))
    for (const ws of ctx.getWebSockets(tag(node))) sendRevision(store, ws, node)
}

export async function acceptWake(
  ctx: DurableObjectState,
  store: Store,
  request: Request,
  node: string,
  now: () => number
): Promise<Response> {
  const auth = request.headers.get('authorization') ?? ''
  const secret = auth.startsWith('WickWake ') ? auth.slice(9) : ''
  if (
    request.method !== 'GET' ||
    request.headers.get('upgrade')?.toLowerCase() !== 'websocket' ||
    !isToken(secret)
  )
    return Response.json({ error: 'invalid_node' }, { status: 401 })
  const hash = await digest(secret)
  const pair = new WebSocketPair()
  const a = store.atomic((tx) => consumeWakeTicket(tx, node, hash, now()))
  if (!a) return Response.json({ error: 'invalid_node' }, { status: 401 })
  // Replace an old connection only after the exact new ticket was consumed.
  // No await between consumption, attach and first revision.
  closeWake(ctx, node)
  ctx.acceptWebSocket(pair[1], [tag(node)])
  pair[1].serializeAttachment(a)
  sendRevision(store, pair[1], node)
  try {
    await armPendingWake(ctx, store)
  } catch {
    close(pair[1])
  }
  return new Response(null, { status: 101, webSocket: pair[0] })
}

// Acknowledgement is only delivery to this socket. It never acknowledges
// the separately authenticated action, modifies readiness, or clears a job.
export function acknowledgeWake(store: Store, ws: WebSocket, message: string | ArrayBuffer) {
  const a = attachment(ws)
  if (!a || typeof message !== 'string' || message.length > 64) {
    close(ws)
    return
  }
  let ack: number
  try {
    const v = JSON.parse(message) as { ack?: unknown }
    if (
      !v ||
      typeof v !== 'object' ||
      Array.isArray(v) ||
      Object.keys(v).length !== 1 ||
      !Number.isSafeInteger(v.ack) ||
      Number(v.ack) < 0 ||
      Number(v.ack) > a.sent
    ) {
      close(ws)
      return
    }
    ack = Number(v.ack)
    if (message !== JSON.stringify({ ack })) {
      close(ws)
      return
    }
  } catch {
    close(ws)
    return
  }
  const valid = store.atomic((tx) => {
    const n = trustedNode(tx, a.node)
    if (!n || n.fingerprint !== a.fingerprint || n.tokenHash !== a.tokenHash) return false
    const pending = tx.get<PendingWake>(pendingKey(a.node))
    // A delayed ACK never consumes a newer revision. Identical ACKs are harmless.
    if (ack === a.sent && pending?.revision === ack) dropPending(tx, a.node)
    return true
  })
  if (!valid) close(ws)
}

export async function prepareWakeAlarm(ctx: DurableObjectState) {
  await scheduleRevocationAlarm(ctx.storage, Date.now() + retryDelay)
}
export async function armPendingWake(ctx: DurableObjectState, store: Store) {
  const first = store.list<PendingWake>(duePrefix, 1)[0]?.[1]
  if (first) await scheduleRevocationAlarm(ctx.storage, Math.max(Date.now() + 1_000, first.due))
}

// Shared Registry alarm: only a real durable pending revision is retried.
// The pre-armed watchdog closes the crash window, without periodic idle alarms.
export async function runWakeAlarm(
  ctx: DurableObjectState,
  store: Store,
  enabled: boolean,
  now: () => number
) {
  const first = store.list<PendingWake>(duePrefix, 1)[0]?.[1]
  if (!first) return
  if (first.due > now()) {
    await scheduleRevocationAlarm(ctx.storage, first.due)
    return
  }
  await scheduleRevocationAlarm(ctx.storage, now() + retryDelay)
  const ready = store
    .list<PendingWake>(duePrefix, 8)
    .map(([, v]) => v)
    .filter((v) => v.due <= now())
  for (const job of ready) {
    const sockets = ctx.getWebSockets(tag(job.node))
    const active = store.atomic((tx) => {
      const current = tx.get<PendingWake>(pendingKey(job.node))
      if (!current || current.revision !== job.revision || current.attempt !== job.attempt)
        return 'superseded'
      const live = trustedNode(tx, job.node)
      if (!enabled || !live || !sockets.length || current.attempt >= maxRetries) {
        dropPending(tx, job.node)
        return !enabled || !live || current.attempt >= maxRetries ? 'close' : 'gone'
      }
      tx.remove(dueKey(current.due, job.node))
      current.attempt++
      current.due = now() + retryDelay
      tx.put(pendingKey(job.node), current)
      tx.put(dueKey(current.due, job.node), current)
      return 'retry'
    })
    if (active === 'retry') {
      for (const ws of sockets) sendRevision(store, ws, job.node, true)
    } else if (active === 'close') {
      for (const ws of sockets) close(ws)
    }
  }
  const next = store.list<PendingWake>(duePrefix, 1)[0]?.[1]
  if (next) await scheduleRevocationAlarm(ctx.storage, Math.max(now() + 1_000, next.due))
}

export function closeUnexpectedWakeMessage(ws: WebSocket) {
  close(ws)
}
