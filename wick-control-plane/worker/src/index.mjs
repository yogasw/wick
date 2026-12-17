import { digest, isToken, sameOriginMutation, signCommand, token, verifyEnrollment, verifyOwner } from './auth.mjs'
import { SQLiteStore } from './store.mjs'

const ID = /^[a-zA-Z0-9_-]{1,64}$/
const nodePath = /^\/v1\/nodes\/([a-zA-Z0-9_-]{1,64})\/(heartbeat|poll|ack|commands|revoke)$/
const nodeOperations = new Set(['heartbeat', 'poll', 'ack'])
const commandKinds = new Set(['connector.add', 'connector.pause', 'connector.configure', 'connector.remove'])
const requiresRevision = new Set(['connector.add', 'connector.configure'])
const expectedBody = 8192
const maxRecords = 200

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

async function json(request) {
  assert((request.headers.get('content-type') ?? '').split(';')[0].trim() === 'application/json', 415, 'json_required')
  assert(request.body, 400, 'invalid_json')
  // Enforce actual byte size even for chunked streams or false Content-Length.
  const reader = request.body.getReader()
  const decoder = new TextDecoder('utf-8', { fatal: true })
  let size = 0
  let text = ''
  try {
    for (;;) {
      const { value, done } = await reader.read()
      if (done) break
      size += value.length
      assert(size <= expectedBody, 413, 'body_too_large')
      text += decoder.decode(value, { stream: true })
    }
    text += decoder.decode()
    const value = JSON.parse(text)
    assert(value && typeof value === 'object' && !Array.isArray(value), 400, 'invalid_json')
    return value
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

function publicNode({ tokenHash, sequence, ...node }) {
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
    assert(tx.list('node:', maxRecords).length < maxRecords, 429, 'registry_limit')
    const node = {
      id: crypto.randomUUID(), label: pairing.label, platform: body.platform,
      fingerprint: body.fingerprint, tokenHash, sequence: 0, createdAt: current,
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
    proposal.signature = await sign(proposal, env)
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

function revoke(store, nodeId, current) {
  return store.atomic((tx) => {
    const node = tx.get('node:' + nodeId)
    assert(node, 404, 'node_unavailable')
    if (node.revokedAt == null) {
      node.revokedAt = current
      node.tokenHash = null
      tx.put('node:' + nodeId, node)
      for (const [key] of tx.list('command:' + nodeId + ':')) tx.remove(key)
      audit(tx, 'node.revoked', nodeId, current)
    }
    return reply({ node: publicNode(node) })
  })
}

function nodeWork(tx, node, operation, body, current) {
  const prefix = 'command:' + node.id + ':'
  if (operation === 'heartbeat') {
    exact(body, ['version'])
    assert(displayLabel(body.version), 400, 'invalid_version')
    node.lastSeen = current
    node.version = body.version
    return { node: publicNode(node) }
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

async function nodeRequest(store, id, op, request, now) {
  const auth = request.headers.get('authorization') ?? ''
  const secret = auth.startsWith('Bearer ') ? auth.slice(7) : null
  assert(isToken(secret), 401, 'invalid_node')
  const [hash, body] = await Promise.all([digest(secret), json(request)])
  const current = now()
  return store.atomic((tx) => {
    const node = authenticateNode(tx, id, hash, request)
    const result = nodeWork(tx, node, op, body, current)
    tx.put('node:' + node.id, node)
    return reply(result)
  })
}

export async function handle(request, env, store, options = {}) {
  const now = options.now ?? Date.now
  const owner = options.owner ?? verifyOwner
  const sign = options.sign ?? signCommand
  try {
    const path = new URL(request.url).pathname
    assert(identifier(env.WORKSPACE_ID), 503, 'workspace_not_configured')
    const route = nodePath.exec(path)
    if (request.method === 'POST' && path === '/v1/enroll') return await enroll(store, request, env, now)
    if (request.method === 'POST' && route && nodeOperations.has(route[2])) {
      return await nodeRequest(store, route[1], route[2], request, now)
    }
    assert(await owner(request, env), 401, 'owner_required')
    if (request.method === 'GET' && path === '/v1/nodes') {
      return reply({ nodes: store.list('node:', maxRecords).map(([, node]) => publicNode(node)) })
    }
    if (request.method === 'GET' && path === '/v1/audit') {
      return reply({ events: store.list('event:', maxRecords).reverse().map(([, event]) => event) })
    }
    if (request.method === 'POST') {
      assert(sameOriginMutation(request, env), 403, 'origin_required')
      if (path === '/v1/pairings') return await createPairing(store, request, now)
      if (route?.[2] === 'commands') return await createCommand(store, route[1], request, env, now, sign)
      if (route?.[2] === 'revoke') {
        exact(await json(request), [])
        return revoke(store, route[1], now())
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
async function syncIdentity(request, env, store, activeOnly) {
  try {
    const workspace = request.headers.get("x-wick-workspace")
    const nodeId = request.headers.get("x-wick-node")
    assert(request.method === "POST" && env.ENROLLED_SYNC_STAGING === "true" &&
      workspace === env.WORKSPACE_ID && identifier(nodeId), 401, "invalid_node")
    if (activeOnly) {
      const node = store.get("node:" + nodeId)
      assert(node && node.revokedAt == null, 401, "invalid_node")
      return reply({workspace, nodeId})
    }
    const token = (request.headers.get("authorization") ?? "").slice(7)
    assert(isToken(token) && request.headers.get("authorization") === "Bearer " + token, 401, "invalid_node")
    const hash = await digest(token)
    return store.atomic((tx) => {
      const node = authenticateNode(tx,nodeId,hash,request)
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
    this.store = new SQLiteStore(ctx.storage)
  }
  fetch(request) {
    const pathname = new URL(request.url).pathname
    if (pathname === privateNodeAuth || pathname === privateNodeAuth + "/live") {
      return syncIdentity(request, this.env, this.store, pathname.endsWith("/live"))
    }
    return handle(request, this.env, this.store)
  }
}

export default {
  fetch(request, env) {
    if (new URL(request.url).pathname.startsWith("/__wick-private/")) return reply({error:"not_found"},404)
    if (!identifier(env.WORKSPACE_ID) || !env.REGISTRY) return reply({ error: 'workspace_not_configured' }, 503)
    return env.REGISTRY.get(env.REGISTRY.idFromName(env.WORKSPACE_ID)).fetch(request)
  },
}
