import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  acknowledgeWake,
  clearWake,
  consumeWakeTicket,
  markWake,
  notifyWake,
  prepareWakeTicket,
  retainWakeTicket,
  runWakeAlarm,
  notifyOwnerApproval,
  recordOwnerWake
} from '../src/wake.ts'
import { gateMachineRequest } from '../src/index.ts'
import type { NodeRecord, Store } from '../src/types.ts'

function fixture() {
  const rows = new Map<string, unknown>()
  const store: Store = {
    get: (key) => structuredClone(rows.get(key)) as never,
    put: (key, value) => rows.set(key, structuredClone(value)),
    remove: (key) => {
      rows.delete(key)
    },
    list: (prefix, limit = 1000) =>
      [...rows.entries()]
        .filter(([key]) => key.startsWith(prefix))
        .sort(([a], [b]) => a.localeCompare(b))
        .slice(0, limit) as never,
    atomic: (work) => work(store)
  }
  const node = (id: string): NodeRecord => ({
    id,
    label: id,
    platform: 'linux',
    fingerprint: 'F'.repeat(43),
    tokenHash: 'T'.repeat(43),
    sequence: 0,
    createdAt: 1,
    lastSeen: null,
    revokedAt: null,
    version: null,
    deviceKey: { kty: 'EC', crv: 'P-256', x: 'X', y: 'Y' },
    requiresDeviceProof: true
  })
  store.put('node:a', node('a'))
  store.put('node:b', node('b'))
  let alarm: number | null = null
  const sockets = new Map<string, Socket[]>()
  const context = {
    storage: {
      getAlarm: async () => alarm,
      setAlarm: async (time: number) => {
        alarm = time
      }
    },
    getWebSockets: (tag: string) => sockets.get(tag) ?? []
  } as unknown as DurableObjectState
  return {
    rows,
    store,
    context,
    sockets,
    clearAlarm: () => {
      alarm = null
    },
    alarm: () => alarm
  }
}
class Socket {
  attachment: unknown
  frames: string[] = []
  closed = false
  send(value: string) {
    if (this.closed) throw Error('closed')
    this.frames.push(value)
  }
  deserializeAttachment() {
    return structuredClone(this.attachment)
  }
  serializeAttachment(value: unknown) {
    this.attachment = structuredClone(value)
  }
  close() {
    this.closed = true
  }
}
function ws(s: Socket) {
  return s as unknown as WebSocket
}
async function attach(f: ReturnType<typeof fixture>, node = 'a') {
  const t = await prepareWakeTicket(),
    now = Date.now()
  assert.equal(retainWakeTicket(f.store, node, t.hash, now), now + 30_000)
  const attachment = consumeWakeTicket(f.store, node, t.hash, now)
  assert.ok(attachment)
  const s = new Socket()
  s.serializeAttachment(attachment)
  f.sockets.set('wake:' + node, [s])
  return s
}

test('wake route accepts only exact dedicated machine HTTPS with explicit flag', () => {
  const env = {
    GATE_MACHINE_INGRESS_ENABLED: 'true',
    GATE_DEVICE_WAKE_ENABLED: 'true',
    GATE_MACHINE_ORIGIN: 'https://device.example.test',
    DASHBOARD_ORIGIN: 'https://gate.example.test',
    NODE_REQUEST_AUTH: 'proof-v1',
    WORKSPACE_ID: 'fixture'
  }
  const make = (path: string, method = 'POST', origin = env.GATE_MACHINE_ORIGIN, upgrade = false) =>
    new Request(origin + path, { method, headers: upgrade ? { upgrade: 'websocket' } : {} })
  assert.equal(gateMachineRequest(make('/v1/nodes/a/wake-ticket'), env)?.operation, 'wake-ticket')
  assert.equal(
    gateMachineRequest(make('/v1/nodes/a/wake', 'GET', env.GATE_MACHINE_ORIGIN, true), env)
      ?.operation,
    'wake'
  )
  for (const req of [
    make('/v1/nodes/a/wake', 'GET'),
    make('/v1/nodes/a/wake', 'POST'),
    make('/v1/nodes/a/wake-ticket', 'GET'),
    make('/v1/nodes/a/wake-ticket?token=x'),
    make('/v1/nodes/a/wake', 'GET', env.DASHBOARD_ORIGIN, true)
  ])
    assert.equal(gateMachineRequest(req, env), null)
  assert.equal(
    gateMachineRequest(make('/v1/nodes/a/wake-ticket'), {
      ...env,
      GATE_DEVICE_WAKE_ENABLED: undefined
    }),
    null
  )
})
test('one-use ticket hashed, exact identity, stale/wrong node/rotated/revoked denied', async () => {
  const f = fixture(),
    t = await prepareWakeTicket(),
    now = Date.now()
  assert.equal(retainWakeTicket(f.store, 'a', t.hash, now), now + 30_000)
  assert.ok(!JSON.stringify([...f.rows.values()]).includes(t.secret))
  assert.equal(consumeWakeTicket(f.store, 'b', t.hash, now), null)
  assert.equal(consumeWakeTicket(f.store, 'a', 'X'.repeat(43), now), null)
  assert.equal(consumeWakeTicket(f.store, 'a', t.hash, now + 30_000), null)
  assert.ok(consumeWakeTicket(f.store, 'a', t.hash, now + 29_999))
  assert.equal(consumeWakeTicket(f.store, 'a', t.hash, now), null)
  const node = f.store.get<NodeRecord>('node:a')!
  assert.equal(retainWakeTicket(f.store, 'a', t.hash, now), now + 30_000)
  f.store.put('node:a', { ...node, tokenHash: 'N'.repeat(43) })
  assert.equal(consumeWakeTicket(f.store, 'a', t.hash, now), null)
  f.store.put('node:a', { ...node, revokedAt: now })
  assert.equal(retainWakeTicket(f.store, 'a', t.hash, now), null)
  clearWake(f.store, 'a')
  assert.ok(![...f.rows.keys()].some((k) => k.startsWith('wake-')))
})
test('lost ACK retry, coalesce to latest, stale ACK cannot clear, no idle alarm', async () => {
  const f = fixture(),
    s = await attach(f)
  notifyWake(f.context, f.store, 'a')
  assert.deepEqual(s.frames, ['{"revision":0}'])
  await runWakeAlarm(f.context, f.store, true, Date.now)
  assert.equal(f.alarm(), null)
  markWake(f.store, false, 'a')
  assert.equal(f.rows.get('wake-revision:a'), undefined)
  markWake(f.store, true, 'a')
  notifyWake(f.context, f.store, 'a')
  notifyWake(f.context, f.store, 'a')
  assert.deepEqual(s.frames, ['{"revision":0}', '{"revision":1}'])
  const first = f.rows.get('wake-pending:a') as { due: number }
  await runWakeAlarm(f.context, f.store, true, () => first.due)
  assert.equal(s.frames.at(-1), '{"revision":1}')
  assert.equal(s.frames.length, 3)
  // Simulate hibernation: attachment and SQLite survive process memory.
  const hibernated = new Socket()
  hibernated.serializeAttachment(s.deserializeAttachment())
  f.sockets.set('wake:a', [hibernated])
  markWake(f.store, true, 'a')
  notifyWake(f.context, f.store, 'a')
  assert.deepEqual(hibernated.frames, ['{"revision":2}'])
  acknowledgeWake(f.store, ws(hibernated), '{"ack":1}')
  assert.equal((f.rows.get('wake-pending:a') as { revision: number }).revision, 2)
  acknowledgeWake(f.store, ws(hibernated), '{"ack":2}')
  acknowledgeWake(f.store, ws(hibernated), '{"ack":2}')
  assert.equal(f.rows.has('wake-pending:a'), false)
  f.clearAlarm()
  await runWakeAlarm(f.context, f.store, true, Date.now)
  assert.equal(f.alarm(), null)
  assert.equal(f.rows.get('wake-revision:a'), 2)
  assert.equal(hibernated.closed, false)
})
test('future ACK, revoked attachment and exhausted retry close; reconnect catches up', async () => {
  const f = fixture(),
    s = await attach(f)
  markWake(f.store, true, 'a')
  notifyWake(f.context, f.store, 'a')
  acknowledgeWake(f.store, ws(s), '{"ack":99}')
  assert.equal(s.closed, true)
  assert.ok(f.rows.has('wake-pending:a'))
  const next = await attach(f)
  notifyWake(f.context, f.store, 'a')
  assert.deepEqual(next.frames, ['{"revision":1}'])
  for (let i = 0; i < 4; i++) {
    const pending = f.rows.get('wake-pending:a') as { due: number }
    f.clearAlarm()
    await runWakeAlarm(f.context, f.store, true, () => pending.due)
  }
  assert.equal(next.closed, true)
  assert.equal(next.frames.length, 4)
  assert.equal(f.rows.has('wake-pending:a'), false)
  const replay = await attach(f)
  notifyWake(f.context, f.store, 'a')
  assert.deepEqual(replay.frames, ['{"revision":1}'])
  const n = f.store.get<NodeRecord>('node:a')!
  f.store.put('node:a', { ...n, revokedAt: Date.now() })
  markWake(f.store, true, 'a')
  notifyWake(f.context, f.store, 'a')
  assert.equal(replay.closed, true)
  assert.equal(f.rows.get('wake-revision:a'), 1)
})

test('exact private approved event is deduplicated, no arbitrary policy forwarded or wake while disabled', async () => {
  const f = fixture(),
    s = await attach(f)
  const ref = 'a'.repeat(64)
  assert.equal(recordOwnerWake(f.store, 'a', 'physical', ref), true)
  assert.equal(recordOwnerWake(f.store, 'a', 'physical', ref), false)
  assert.equal(recordOwnerWake(f.store, 'missing', 'physical', ref), false)
  assert.equal(recordOwnerWake(f.store, 'a', 'physical', 'bad'), false)
  notifyWake(f.context, f.store, 'a')
  assert.deepEqual(s.frames, ['{"revision":1}'])
  assert.equal(f.rows.get('wake-revision:a'), 1)
  const calls: Request[] = []
  const env = {
    GATE_DEVICE_WAKE_ENABLED: 'true',
    GATE_MACHINE_INGRESS_ENABLED: 'true',
    NODE_REQUEST_AUTH: 'proof-v1',
    WORKSPACE_ID: 'fixture',
    REGISTRY: {
      idFromName: () => '',
      get: () => ({
        fetch: (req: Request) => {
          calls.push(req)
          return Promise.resolve(Response.json({ recorded: true }))
        }
      })
    }
  } as any
  await notifyOwnerApproval({ ...env, GATE_DEVICE_WAKE_ENABLED: 'false' }, 'a', 'physical', ref)
  await notifyOwnerApproval(env, 'a', 'physical', 'bad')
  assert.equal(calls.length, 0)
  await notifyOwnerApproval(env, 'a', 'physical', ref)
  assert.equal(calls.length, 1)
  assert.equal(new URL(calls[0].url).pathname, '/__wick-private/wake/owner-approved')
  assert.deepEqual(await calls[0].json(), {
    workspace: 'fixture',
    node: 'a',
    kind: 'physical',
    reference: ref
  })
})
