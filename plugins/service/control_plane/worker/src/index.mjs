import { alarmRun, enqueueRevocation, pendingRevocation, pendingRevocationCount, runRevocation, scheduleRevocationAlarm } from './revocation.mjs'
import { digest, isToken, sameOriginMutation, SignerRefused, signRegistryCommand, token, verifyEnrollment, verifyOwner } from './auth.mjs'
import { SQLiteStore } from './store.mjs'
import { enrolledSyncAuthMode, MAX_SYNC_INTENT_BYTES, needsDeviceProof, proofModeValid, SYNC_PROOF_PATH, verifyDeviceProof } from './device-proof.mjs'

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
export const GATE_MACHINE_PREFIX = '/__wick-private/gate-machine'

export function gateSiteOrigin(value) {
  if (typeof value !== 'string' || value.length > 261) return null
  try {
    const url = new URL(value)
    const hostname = url.hostname
    const label = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/
    return value === url.origin && url.protocol === 'https:' && !url.port &&
      hostname.includes('.') && /[a-z]/.test(hostname.split('.').at(-1)) &&
      hostname.split('.').every(part => label.test(part)) ? url.origin : null
  } catch {
    return null
  }
}

export function gateMachineOrigin(env) {
  const owner = gateSiteOrigin(env.DASHBOARD_ORIGIN)
  const machine = gateSiteOrigin(env.GATE_MACHINE_ORIGIN)
  return owner && machine && owner !== machine ? machine : null
}

export function gateMachineEnabled(env) {
  return env.GATE_MACHINE_INGRESS_ENABLED === 'true' && env.NODE_REQUEST_AUTH === 'proof-v1' &&
    Boolean(gateMachineOrigin(env)) && identifier(env.WORKSPACE_ID)
}

export function gateMachineRequest(request, env, internal = false) {
  const url = new URL(request.url)
  const origin = gateMachineOrigin(env)
  if (request.method !== 'POST' || !origin || request.url !== origin + url.pathname) return null
  if (internal && !url.pathname.startsWith(GATE_MACHINE_PREFIX + '/')) return null
  const path = internal ? url.pathname.slice(GATE_MACHINE_PREFIX.length) : url.pathname
  if (path === '/v1/enroll') return { path, operation: 'enroll' }
  return gateHeartbeat.test(path) ? { path, operation: 'heartbeat' } : null
}

class Problem extends Error {
  constructor(status, code) {
    super(code)
    this.status = status
    this.code = code
  }
}

function assert(value, status, code) {
  if (!value) throw new Problem(status, code)
}

function reply(value, status = 200) {
  return Response.json(value, { status, headers: { 'cache-control': 'no-store' } })
}

async function json(request, withBytes = false, byteLimit = expectedBody) {
  assert((request.headers.get('content-type') ?? '').split(';')[0].trim() === 'application/json', 415, 'json_required')
  assert(request.body, 400, 'invalid_json')
  // Enforce actual byte size even for chunked streams or false Content-Length.
  const reader = request.body.getReader()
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
    const value = JSON.parse(text)
    assert(value && typeof value === 'object' && !Array.isArray(value), 400, 'invalid_json')
    return raw ? { value, raw: raw.subarray(0, size) } : value
  } catch (err) {
    await reader.cancel().catch(() => {})
    if (err instanceof Problem) throw err
    throw new Problem(400, 'invalid_json')
  } finally {
    reader.releaseLock()
  }
}

function exact(value, required, optional = []) {
  assert(required.every((key) => Object.hasOwn(value, key)), 400, 'invalid_fields')
  assert(Object.keys(value).every((key) => required.includes(key) || optional.includes(key)), 400, 'invalid_fields')
}

function identifier(value) {
  return typeof value === 'string' && ID.test(value)
}

function displayLabel(value) {
  return typeof value === 'string' && value.trim().length > 0 && value.length <= 80 &&
    !/[\x00-\x1f\x7f]/.test(value)
}

function publicNode({ tokenHash, sequence, deviceKey, requiresDeviceProof, legacyDeviceAuthExplicit, deltaSyncReadyAt, ...node }) {
  return node
}

function authenticateNode(tx, nodeId, hash, request) {
  const node = tx.get('node:' + nodeId)
  assert(node && node.tokenHash === hash && node.revokedAt == null, 401, 'invalid_node')
  const raw = request.headers.get('x-wick-sequence') ?? ''
  const seq = Number(raw)
  assert(/^[1-9]\d{0,15}$/.test(raw) && Number.isSafeInteger(seq), 400, 'invalid_sequence')
  assert(seq > node.sequence, 409, 'replayed_sequence')
  node.sequence = seq
  return node
}

function audit(tx, operation, target, current, reference) {
  const seq = (tx.get('audit:seq') ?? 0) + 1
  // Old audit rows are pruned; the sequence persists across restarts.
  if (seq > maxRecords) tx.remove(auditKey(seq - maxRecords))
  tx.put('audit:seq', seq)
  tx.put(auditKey(seq), { operation, target, reference: reference ?? null, at: current })
}
const auditKey = (seq) => 'event:' + String(seq).padStart(16, '0')

function pruneExpired(tx, prefix, current, expiryKey) {
  const records = tx.list(prefix, maxRecords + 1)
  let active = 0
  for (const [key, record] of records) {
    if (record[expiryKey] <= current) tx.remove(key)
    else active++
  }
  return active
}

const syncKey = (id) => 'sync-now:' + id

// On by default once the proof-v1 machine ingress is configured; set
// GATE_DELTA_SYNC_REQUESTS="false" to turn it off. Any other value is off.
function deltaSyncEnabled(env) {
  return [undefined, 'true'].includes(env.GATE_DELTA_SYNC_REQUESTS) && gateMachineEnabled(env)
}

function deltaSyncReady(node, current) {
  return node?.revokedAt === null && node.requiresDeviceProof === true &&
    Number.isSafeInteger(node.deltaSyncReadyAt) && node.deltaSyncReadyAt <= current &&
    current - node.deltaSyncReadyAt < syncReadinessWindow
}

function publicSyncRequest(job) {
  return { id: job.id, kind: 'delta', expiresAt: job.expiresAt }
}

async function requestDeltaSync(store, nodeId, request, env, now) {
  assert(deltaSyncEnabled(env), 503, 'delta_sync_unavailable')
  exact(await json(request), [])
  const current = now()
  return store.atomic((tx) => {
    const node = tx.get('node:' + nodeId)
    assert(node && node.revokedAt == null, 404, 'node_unavailable')
    assert(deltaSyncReady(node, current), 409, 'delta_sync_not_ready')
    const key = syncKey(nodeId)
    const previous = tx.get(key)
    if (previous?.result == null && previous?.expiresAt > current) {
      return reply({ syncRequest: publicSyncRequest(previous) }, 200)
    }
    assert(!previous || current - (previous.completedAt ?? previous.issuedAt) >= syncRequestCooldown,
      429, 'delta_sync_cooldown')
    const job = {
      id: crypto.randomUUID(), issuedAt: current, expiresAt: current + syncRequestLifetime,
      deliveredAt: null, completedAt: null, result: null,
    }
    tx.put(key, job)
    audit(tx, 'sync.requested', nodeId, current, job.id)
    return reply({ syncRequest: publicSyncRequest(job) }, 202)
  })
}

function heartbeatSync(tx, node, body, current, enabled) {
  if (Object.hasOwn(body, 'deltaSyncReady')) {
    assert(typeof body.deltaSyncReady === 'boolean', 400, 'invalid_sync_readiness')
  }
  const receipt = body.syncReceipt
  if (Object.hasOwn(body, 'syncReceipt')) {
    assert(receipt && typeof receipt === 'object' && !Array.isArray(receipt), 400, 'invalid_sync_receipt')
    exact(receipt, ['id', 'result'])
    assert(identifier(receipt.id) && syncResults.has(receipt.result), 400, 'invalid_sync_receipt')
  }
  if (!enabled || body.deltaSyncReady !== true) delete node.deltaSyncReadyAt
  else node.deltaSyncReadyAt = current
  if (!enabled) return {}

  const key = syncKey(node.id)
  const job = tx.get(key)
  let syncReceiptStatus
  if (receipt) {
    if (!job || job.id !== receipt.id || job.deliveredAt === null || job.expiresAt <= current) {
      syncReceiptStatus = 'expired'
    } else {
      assert(job.result === null || job.result === receipt.result, 409, 'conflicting_sync_receipt')
      if (job.result === null) {
        job.result = receipt.result
        job.completedAt = current
        tx.put(key, job)
        audit(tx, 'sync.' + receipt.result, node.id, current, job.id)
      }
      syncReceiptStatus = 'recorded'
    }
  }
  let syncRequest
  if (body.deltaSyncReady === true && job?.result === null && job.expiresAt > current) {
    if (job.deliveredAt === null) {
      job.deliveredAt = current
      tx.put(key, job)
    }
    syncRequest = publicSyncRequest(job)
  }
  return { ...(syncRequest && { syncRequest }), ...(syncReceiptStatus && { syncReceiptStatus }) }
}

async function createPairing(store, request, now) {
  const body = await json(request)
  exact(body, ['label', 'fingerprint'])
  assert(displayLabel(body.label), 400, 'invalid_label')
  assert(isToken(body.fingerprint), 400, 'invalid_fingerprint')
  const ticket = token()
  const hash = await digest(ticket)
  const current = now()
  const expiresAt = current + 5 * 60_000
  store.atomic((tx) => {
    assert(pruneExpired(tx, 'pairing:', current, 'expiresAt') < maxRecords, 429, 'registry_limit')
    tx.put('pairing:' + hash, { label: body.label, fingerprint: body.fingerprint, expiresAt })
    audit(tx, 'pairing.created', null, current)
  })
  return reply({ ticket, expiresAt }, 201)
}

async function enroll(store, request, env, now) {
  const body = await json(request)
  exact(body, ['ticket', 'platform', 'fingerprint', 'publicKey', 'proof'])
  assert(isToken(body.ticket) && ['linux', 'android', 'darwin', 'windows'].includes(body.platform) &&
    isToken(body.fingerprint), 400, 'invalid_enrollment')
  assert(await verifyEnrollment(body, env.WORKSPACE_ID), 401, 'invalid_device_proof')
  const secret = token()
  const [ticketHash, tokenHash] = await Promise.all([digest(body.ticket), digest(secret)])
  const current = now()
  const node = store.atomic((tx) => {
    const ticketKey = 'pairing:' + ticketHash
    const pairing = tx.get(ticketKey)
    assert(pairing && pairing.expiresAt > current && pairing.fingerprint === body.fingerprint,
      401, 'invalid_pairing')
    assert(activeNodes(tx).length < maxRecords, 429, 'registry_limit')
    const node = {
      id: crypto.randomUUID(), label: pairing.label, platform: body.platform,
      fingerprint: body.fingerprint, tokenHash, sequence: 0, createdAt: current,
      deviceKey: { kty: 'EC', crv: 'P-256', x: body.publicKey.x, y: body.publicKey.y },
      requiresDeviceProof: needsDeviceProof(env),
      legacyDeviceAuthExplicit: !needsDeviceProof(env),
      lastSeen: null, revokedAt: null, version: null,
    }
    tx.put('node:' + node.id, node)
    tx.remove(ticketKey)
    audit(tx, 'node.enrolled', node.id, current)
    return publicNode(node)
  })
  return reply({ node, token: secret, workspace: env.WORKSPACE_ID }, 201)
}

async function createCommand(store, nodeId, request, env, now, sign) {
  const body = await json(request)
  exact(body, ['kind', 'connectorId'], ['revision'])
  const needsRevision = requiresRevision.has(body.kind)
  assert(commandKinds.has(body.kind) && identifier(body.connectorId) &&
    (needsRevision ? identifier(body.revision) : !Object.hasOwn(body, 'revision')), 400, 'invalid_command')
  const current = now()
  const prefix = 'command:' + nodeId + ':'
  const receipts = 'receipt:' + nodeId + ':'
  const orderKey = 'command-order:' + nodeId
  const command = {
    id: crypto.randomUUID(), workspace: env.WORKSPACE_ID, nodeId,
    kind: body.kind, connectorId: body.connectorId, revision: body.revision ?? null,
    issuedAt: current, expiresAt: current + 120_000,
  }
  // Signing is async. Commit the signed ordinal only if it still follows the
  // persisted counter. Neither a lost race nor a signer failure queues work.
  for (let attempt = 0; attempt < 8; attempt++) {
    const node = store.get('node:' + nodeId)
    assert(node && node.revokedAt == null, 404, 'node_unavailable')
    const previous = store.get(orderKey) ?? 0
    const order = previous + 1
    assert(Number.isSafeInteger(order) && order > 0, 503, 'registry_unavailable')
    const proposal = { ...command, order }
    try {
      proposal.signature = await sign(proposal, env, request)
    } catch (err) {
      // A refused owner proof is not an outage: the owner must sign in to
      // Access again. Every other signer failure stays a generic 503.
      if (err instanceof SignerRefused) throw new Problem(401, 'owner_reauth_required')
      throw err
    }
    const committed = store.atomic((tx) => {
      const node = tx.get('node:' + nodeId)
      assert(node && node.revokedAt == null, 404, 'node_unavailable')
      const at = now()
      assert(command.expiresAt > at, 409, 'expired_command')
      const pending = pruneExpired(tx, prefix, at, 'expiresAt')
      const recorded = pruneExpired(tx, receipts, at, 'expiresAt')
      // Each accepted command reserves its future result slot until expiry.
      assert(pending + recorded < maxRecords, 429, 'registry_limit')
      if ((tx.get(orderKey) ?? 0) !== previous) return false
      tx.put(orderKey, order)
      tx.put(prefix + proposal.id, proposal)
      audit(tx, 'command.queued', nodeId, at, proposal.id)
      return true
    })
    if (committed) return reply({ command: proposal }, 201)
  }
  throw new Problem(409, 'command_order_busy')
}

function activeNodes(tx) {
  const active = []
  // Legacy registries counted revoked records within the same 200-slot cap.
  // Move legacy tombstones before applying the new active-only capacity.
  for (const [key, node] of tx.list('node:', maxRecords)) {
    if (node.revokedAt != null) {
      tx.put('revoked-node:' + node.id, node)
      tx.remove(key)
    } else active.push(node)
  }
  return active
}

const revokeComplete = (tx, node, now) => audit(tx, "node.revocation_complete", node, now)

export async function revoke(store, env, actor, nodeId, current, schedule) {
  // Arm before the tombstone/write and again afterwards to close the
  // alarm-delivery window for an immediately due or pre-existing alarm.
  if (schedule) await schedule(current + 1000)
  const node = store.atomic((tx) => {
    const key = 'node:' + nodeId
    const archived = 'revoked-node:' + nodeId
    const node = tx.get(archived) ?? tx.get(key)
    assert(node, 404, 'node_unavailable')
    if (node.revokedAt == null) {
      node.revokedAt = current
      node.tokenHash = null
      delete node.deltaSyncReadyAt
      tx.remove(syncKey(node.id))
      for (const [key] of tx.list('command:' + nodeId + ':')) tx.remove(key)
      audit(tx, 'node.revoked', nodeId, current)
    }
    tx.put(archived, node)
    tx.remove(key)
    enqueueRevocation(tx, env.WORKSPACE_ID, actor, nodeId, current)
    return node
  })
  try {
    if (schedule) await schedule(current + 1000)
  } catch {
    // Pending remains durable; owner readback must not report success.
  }
  await runRevocation(store, env, nodeId, () => current, revokeComplete)
  const pending = pendingRevocation(store, env.WORKSPACE_ID, nodeId)
  return reply({node:publicNode(node),propagation:pending.length ? "pending" : "complete",pending},pending.length ? 503 : 200)
}

function nodeWork(tx, node, operation, body, current, machineHeartbeat, deltaEnabled) {
  const prefix = 'command:' + node.id + ':'
  if (operation === 'heartbeat') {
    exact(body, ['version'], machineHeartbeat ? ['deltaSyncReady', 'syncReceipt'] : [])
    assert(displayLabel(body.version), 400, 'invalid_version')
    node.lastSeen = current
    node.version = body.version
    const sync = machineHeartbeat ? heartbeatSync(tx, node, body, current, deltaEnabled) : {}
    return { node: publicNode(node), ...sync }
  }
  if (operation === 'poll') {
    exact(body, [])
    return { commands: tx.list(prefix, maxRecords).map(([, command]) => command)
      .filter((command) => command.expiresAt > current && Number.isSafeInteger(command.order) && command.order > 0)
      .sort((a, b) => a.order - b.order).slice(0, 25) }
  }
  exact(body, ['commandId', 'result'])
  assert(identifier(body.commandId) && ['applied', 'rejected', 'failed'].includes(body.result), 400, 'invalid_ack')
  const receipts = 'receipt:' + node.id + ':'
  const receiptKey = receipts + body.commandId
  const previous = tx.get(receiptKey)
  if (previous && previous.expiresAt > current) {
    assert(previous.result === body.result, 409, 'conflicting_ack')
    return { outcome: 'recorded' }
  }
  const command = tx.get(prefix + body.commandId)
  assert(command && command.expiresAt > current, 404, 'command_unavailable')
  // Acknowledging swaps a pending entry for a receipt without increasing
  // capacity. Do not evict receipts or reject accepted v2 commands at ACK.
  // Pre-v2 pending entries did not reserve slots; bound only those legacy ACKs.
  if (!Number.isSafeInteger(command.order) || command.order <= 0) {
    assert(pruneExpired(tx, receipts, current, 'expiresAt') < maxRecords, 429, 'registry_limit')
  }
  tx.put(receiptKey, { result: body.result, expiresAt: current + 300_000 })
  tx.remove(prefix + body.commandId)
  audit(tx, 'command.' + body.result, node.id, current, command.id)
  return { outcome: 'recorded' }
}

async function nodeRequest(store, id, op, request, env, now, machineHeartbeat) {
  const auth = request.headers.get('authorization') ?? ''
  const secret = auth.startsWith('Bearer ') ? auth.slice(7) : null
  assert(isToken(secret), 401, 'invalid_node')
  const enrolled = store.get('node:' + id)
  const proofRequired = needsDeviceProof(env, enrolled)
  const [hash, parsed] = await Promise.all([digest(secret), json(request, proofRequired)])
  if (proofRequired) {
    assert(enrolled?.tokenHash === hash && enrolled.revokedAt == null &&
      await verifyDeviceProof(enrolled, env.WORKSPACE_ID, request, hash, parsed.raw), 401, 'invalid_node')
  }
  const current = now()
  return store.atomic((tx) => {
    const node = authenticateNode(tx, id, hash, request)
    // Verify that the proof was checked for the same registered device key.
    // Authorization, replay update and the action are then atomic.
    if (needsDeviceProof(env, node)) {
      assert(proofRequired && node.fingerprint === enrolled?.fingerprint &&
        node.deviceKey?.x === enrolled?.deviceKey?.x && node.deviceKey?.y === enrolled?.deviceKey?.y, 401, 'invalid_node')
      node.requiresDeviceProof = true
      delete node.legacyDeviceAuthExplicit
    }
    const verifiedMachine = machineHeartbeat && gateMachineEnabled(env) && proofRequired
    const result = nodeWork(tx, node, op, proofRequired ? parsed.value : parsed, current, verifiedMachine, deltaSyncEnabled(env))
    tx.put('node:' + node.id, node)
    return reply(result)
  })
}

// DASHBOARD_MODE: "manage" (default) or "readonly". Readonly refuses every
// owner write here, server-side; the dashboard only mirrors it. Any other
// value is a configuration error and fails closed.
export function dashboardMode(env) {
  const mode = env.DASHBOARD_MODE ?? 'manage'
  return mode === 'manage' || mode === 'readonly' ? mode : null
}

export async function handle(request, env, store, options = {}) {
  const now = options.now ?? Date.now
  const owner = options.owner ?? verifyOwner
  const sign = options.sign ?? signRegistryCommand
  try {
    const path = new URL(request.url).pathname
    assert(identifier(env.WORKSPACE_ID) && proofModeValid(env) && dashboardMode(env), 503, 'workspace_not_configured')
    const route = nodePath.exec(path)
    if (request.method === 'POST' && path === '/v1/enroll') return await enroll(store, request, env, now)
    if (request.method === 'POST' && route && nodeOperations.has(route[2])) {
      return await nodeRequest(store, route[1], route[2], request, env, now, options.machineHeartbeat === true)
    }
    const actor = await owner(request, env)
    assert(actor, 401, 'owner_required')
    if (request.method === 'GET' && path === '/v1/nodes') {
      const current = now()
      const nodes = store.atomic((tx) => activeNodes(tx).map((node) => {
        const safe = publicNode(node)
        if (dashboardMode(env) !== 'manage') return safe
        // Always report a status so the owner sees why Sync now is or is
        // not available, instead of a button that silently never appears.
        if (!deltaSyncEnabled(env)) return { ...safe, syncNow: { status: 'unavailable' } }
        if (!deltaSyncReady(node, current)) return { ...safe, syncNow: { status: 'not_ready' } }
        const job = tx.get(syncKey(node.id))
        const status = job?.expiresAt > current ? (job.result ?? 'pending') : 'ready'
        return { ...safe, syncNow: { status } }
      }))
      const pendingRevocations = pendingRevocationCount(store)
      return reply({ nodes, mode: dashboardMode(env), ...(pendingRevocations ? {pendingRevocations} : {}) })
    }
    const revocation = /^\/v1\/nodes\/([a-zA-Z0-9_-]{1,64})\/revocation$/.exec(path)
    if (request.method === 'GET' && revocation) {
      const id = revocation[1]
      const node = store.get("revoked-node:" + id) ?? store.get("node:" + id)
      assert(node, 404, "node_unavailable")
      if (node.revokedAt == null) return reply({node:publicNode(node),propagation:"active"})
      const pending = pendingRevocation(store,env.WORKSPACE_ID,id)
      return reply({node:publicNode(node),propagation:pending.length ? "pending" : "complete",pending})
    }
    if (request.method === 'GET' && path === '/v1/audit') {
      return reply({ events: store.list('event:', maxRecords).reverse().map(([, event]) => event) })
    }
    if (request.method === 'POST') {
      assert(sameOriginMutation(request, env), 403, 'origin_required')
      assert(dashboardMode(env) === 'manage', 403, 'read_only')
      if (path === '/v1/pairings') return await createPairing(store, request, now)
      if (route?.[2] === 'sync-now') {
        assert(request.url === new URL(request.url).origin + path, 400, 'invalid_sync_path')
        return await requestDeltaSync(store, route[1], request, env, now)
      }
      if (route?.[2] === 'commands') return await createCommand(store, route[1], request, env, now, sign)
      if (route?.[2] === 'revoke') {
        exact(await json(request), [])
        return await revoke(store, env, actor, route[1], now(), options.scheduleRevocation)
      }
    }
    return reply({ error: 'not_found' }, 404)
  } catch (err) {
    if (err instanceof Problem) return reply({ error: err.code }, err.status)
    // Do not return storage, key-import or request payload details.
    return reply({ error: 'registry_unavailable' }, 503)
  }
}

const privateNodeAuth = "/__wick-private/enrolled-sync"
async function syncIdentity(request, env, store, activeOnly, signed) {
  try {
    const workspace = request.headers.get("x-wick-workspace")
    const nodeId = request.headers.get("x-wick-node")
    assert(request.method === "POST" && env.ENROLLED_SYNC_STAGING === "true" &&
      proofModeValid(env) && workspace === env.WORKSPACE_ID && identifier(nodeId), 401, "invalid_node")
    const enrolled = store.get("node:" + nodeId)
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
    if (signed) {
      const { raw, value } = await json(request, true, MAX_SYNC_INTENT_BYTES)
      assert(enrolled.tokenHash === hash && value.workspace === workspace && value.actor_node === nodeId &&
        await verifyDeviceProof(enrolled, workspace, request, hash, raw), 401, "invalid_node")
    }
    return store.atomic((tx) => {
      const node = authenticateNode(tx,nodeId,hash,request)
      if (signed) {
        assert(node.fingerprint === enrolled.fingerprint &&
          node.deviceKey?.x === enrolled.deviceKey.x && node.deviceKey?.y === enrolled.deviceKey.y, 401, "invalid_node")
        node.requiresDeviceProof = true
        delete node.legacyDeviceAuthExplicit
      } else {
        assert(!needsDeviceProof(env, node), 401, "invalid_node")
      }
      tx.put("node:" + nodeId,node)
      return reply({workspace, nodeId})
    })
  } catch {
    return reply({error:"invalid_node"},401)
  }
}

export class Registry {
  constructor(ctx, env) {
    this.env = env
    this.storage = ctx.storage
    this.store = new SQLiteStore(ctx.storage)
  }
  fetch(request) {
    const pathname = new URL(request.url).pathname
    if (pathname.startsWith(GATE_MACHINE_PREFIX + '/')) {
      const route = gateMachineRequest(request, this.env, true)
      if (!route) return reply({error:'not_found'},404)
      if (!gateMachineEnabled(this.env) || request.headers.get('x-wick-gate-machine-workspace') !== this.env.WORKSPACE_ID) {
        return reply({error:'machine_unavailable'},503)
      }
      // Restore the exact wire path that is covered by the existing device
      // proof. This dispatch never invokes an owner or command operation.
      const url = new URL(request.url)
      url.pathname = route.path
      return handle(new Request(url, request), this.env, this.store, { machineHeartbeat: route.operation === 'heartbeat' })
    }
    const signed = pathname === SYNC_PROOF_PATH || pathname === SYNC_PROOF_PATH + "/live"
    if (signed || pathname === privateNodeAuth || pathname === privateNodeAuth + "/live") {
      return syncIdentity(request, this.env, this.store, pathname.endsWith("/live"), signed)
    }
    return handle(request, this.env, this.store, {
      scheduleRevocation: (time) => scheduleRevocationAlarm(this.storage,time),
    })
  }
  async alarm() {
    await alarmRun(this.store,this.env,this.storage,Date.now,revokeComplete)
  }
}

export default {
  fetch(request, env) {
    if (new URL(request.url).pathname.startsWith("/__wick-private/")) return reply({error:"not_found"},404)
    if (!identifier(env.WORKSPACE_ID) || !env.REGISTRY) return reply({ error: 'workspace_not_configured' }, 503)
    return env.REGISTRY.get(env.REGISTRY.idFromName(env.WORKSPACE_ID)).fetch(request)
  },
}
