import assert from 'node:assert/strict'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { bytes, digest, encode, enrollmentInput, signingInput, token, verifyOwner } from '../src/auth.ts'
import registryWorker,{handle,Registry} from '../src/index.ts'
import { deviceProofInput } from '../src/device-proof.ts'
import { SQLiteStore } from '../src/store.ts'
import {createPrivateDatabaseJoinAuthority} from '../../sync/database-join-authority.ts'
import {readJoin} from '../src/database-join.ts'

class StorageFixture {
  constructor() {
    this.db = new DatabaseSync(':memory:')
    this.sql = {
      exec: (query, ...params) => ({
        toArray: this.db.prepare(query).columns().length > 0
          ? () => this.db.prepare(query).all(...params)
          : (this.db.prepare(query).run(...params), () => []),
      }),
    }
  }

  transactionSync(fn) {
    this.db.exec('BEGIN IMMEDIATE')
    try {
      const res = fn()
      this.db.exec('COMMIT')
      return res
    } catch (err) {
      this.db.exec('ROLLBACK')
      throw err
    }
  }
}

const origin = 'https://dashboard.example.test'
const addr = 'https://edge.example.test'
const defaultEnv = { WORKSPACE_ID: 'test-workspace', DASHBOARD_ORIGIN: origin }
function request(path, body, headers = {}) {
  return new Request(addr + path, {
    method: body === undefined ? 'GET' : 'POST',
    headers: { 'content-type': 'application/json', ...headers },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
}

async function testFixture(config = {NODE_REQUEST_AUTH:"legacy"}) {
  const keys = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify'])
  const env = { ...defaultEnv, COMMAND_SIGNING_MODE:"legacy", ...config, COMMAND_SIGNING_JWK: JSON.stringify(await crypto.subtle.exportKey('jwk', keys.privateKey)) }
  const storage = new StorageFixture()
  let store = new SQLiteStore(storage)
  let now = 1_700_000_000_000
  const realOwner = { 'x-fixture-owner': 'owner', origin }
  const fixtureOwner=async(req:Request)=>req.headers.get('x-fixture-owner') === 'owner' ? 'owner' : null
  const options:import('../src/index.ts').HandleOptions = { now: () => now, owner: fixtureOwner, freshOwner:fixtureOwner }
  const call = (path, body, headers) => handle(request(path, body, headers), env, store, options)
  const owner = (path, body, headers = {}) => call(path, body, { ...realOwner, ...headers })
  const deviceKeys = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify'])
  const publicKey = await crypto.subtle.exportKey('jwk', deviceKeys.publicKey)
  const fingerprint = await digest(JSON.stringify({ crv: 'P-256', kty: 'EC', x: publicKey.x, y: publicKey.y }))
  const createPair = async () => {
    const r = await owner('/v1/pairings', { label: 'Kilo fixture', fingerprint })
    assert.equal(r.status, 201)
    return r.json()
  }
  const enroll = async (ticket, fp = fingerprint, override = {}) => {
    const proof = encode(new Uint8Array(await crypto.subtle.sign({ name: 'ECDSA', hash: 'SHA-256' },
      deviceKeys.privateKey, enrollmentInput(env.WORKSPACE_ID, ticket, fp, 'linux'))))
    return call('/v1/enroll', { ticket, fingerprint: fp, platform: 'linux', publicKey, proof, ...override })
  }
  return { owner, call, createPair, enroll, keys, deviceKeys, env, storage, options,
    storeRef: () => store,
    restart: () => { store = new SQLiteStore(storage) }, advance: (ms) => { now += ms } }
}

test('auth separation, origin guard, fingerprint binding, one-time enrollment and restart', async () => {
  const f = await testFixture()
  assert.equal((await f.call('/v1/nodes', undefined, { 'cf-access-authenticated-user-email': 'owner@example.test' })).status, 401)
  assert.equal((await f.owner('/v1/pairings', { label: 'this is not safe' }, { origin: 'https://other.example' })).status, 403)
  const { ticket } = await f.createPair()
  assert.equal((await f.enroll(ticket, token())).status, 401)
  assert.equal((await f.enroll(ticket, undefined, { platform: 'windows' })).status, 401)
  const responses = await Promise.all([f.enroll(ticket), f.enroll(ticket)])
  assert.deepEqual(responses.map((r) => r.status).sort(), [201, 401])
  const { node, token: bearer } = await responses.find((r) => r.ok).json()
  f.restart()
  const listText = await (await f.owner('/v1/nodes')).text()
  assert.ok(listText.includes(node.id))
  assert.ok(!listText.includes('tokenHash') && !listText.includes(bearer) && !listText.includes(ticket))
  const heartbeat = (seq) => f.call('/v1/nodes/' + node.id + '/heartbeat', { version: '1.0-fixture' },
    { authorization: 'Bearer ' + bearer, 'x-wick-sequence': String(seq) })
  // Two requests with the same sequence are accepted at most once.
  assert.deepEqual((await Promise.all([heartbeat(1), heartbeat(1)])).map((r) => r.status).sort(), [200, 409])
  f.restart()
  assert.equal((await heartbeat(1)).status, 409)
  assert.equal((await heartbeat(2)).status, 200)
  assert.equal((await f.owner('/v1/nodes/' + node.id + '/revoke', {})).status, 200)
  assert.equal((await heartbeat(3)).status, 401)
  assert.equal((await f.owner('/v1/nodes/' + node.id + '/revoke', {})).status, 200)
  const { events } = await (await f.owner('/v1/audit')).json()
  assert.equal(events.filter((event) => event.operation === 'node.revoked').length, 1)
})

test('commands are scoped, signed, expiring, allowlisted and acknowledged', async () => {
  const f = await testFixture()
  const { ticket } = await f.createPair()
  const a = await (await f.enroll(ticket)).json()
  const p2 = await f.createPair()
  const b = await (await f.enroll(p2.ticket)).json()
  const base = '/v1/nodes/' + a.node.id
  for (const bad of [
    { kind: 'shell.run', connectorId: 'abc' },
    { kind: 'connector.add', connectorId: 'abc' },
    { kind: 'connector.pause', connectorId: 'abc', script: 'not-allowed' },
  ]) assert.equal((await f.owner(base + '/commands', bad)).status, 400)
  const action = { kind: 'connector.configure', connectorId: 'obsidian', revision: 'r2' }
  const { command } = await (await f.owner(base + '/commands', action)).json()
  const verify = (obj) => crypto.subtle.verify(
    { name: 'ECDSA', hash: 'SHA-256' }, f.keys.publicKey, bytes(command.signature), signingInput(obj),
  )
  assert.ok(await verify(command))
  assert.ok(!await verify({ ...command, nodeId: b.node.id }))
  assert.ok(!await verify({ ...command, revision: 'other' }))
  const requestForA = (path, seq, body = {}, bearer = a.token) => f.call(base + path, body,
    { authorization: 'Bearer ' + bearer, 'x-wick-sequence': String(seq) })
  assert.equal((await requestForA('/poll', 1, {}, b.token)).status, 401)
  const { commands } = await (await requestForA('/poll', 1)).json()
  assert.deepEqual(commands, [command])
  assert.equal((await requestForA('/ack', 2, { commandId: command.id, result: 'applied' })).status, 200)
  assert.deepEqual((await (await requestForA('/poll', 3)).json()).commands, [])
  assert.equal((await requestForA('/ack', 4, { commandId: command.id, result: 'applied' })).status, 200)
  assert.equal((await requestForA('/ack', 5, { commandId: command.id, result: 'failed' })).status, 409)
  const { command: second } = await (await f.owner(base + '/commands', action)).json()
  f.advance(120_001)
  assert.deepEqual((await (await requestForA('/poll', 6)).json()).commands, [])
  assert.equal((await requestForA('/ack', 7, { commandId: second.id, result: 'applied' })).status, 404)
})

test('expiration and actual stream length fail closed', async () => {
  const f = await testFixture()
  const { ticket } = await f.createPair()
  f.advance(300_001)
  assert.equal((await f.enroll(ticket)).status, 401)
  const oversized = await f.owner('/v1/pairings', { label: 'x'.repeat(9000) }, { 'content-length': '16' })
  assert.equal(oversized.status, 413)
})

test('revocation racing with signing prevents queueing and stale delivery', async () => {
  const f = await testFixture()
  const { ticket } = await f.createPair()
  const a = await (await f.enroll(ticket)).json()
  const base = '/v1/nodes/' + a.node.id
  let release
  const signing = new Promise((resolve) => { release = resolve })
  let reached
  const entered = new Promise((resolve) => { reached = resolve })
  const headers = { 'x-fixture-owner': 'owner', origin }
  const pending = handle(request(base + '/commands', { kind: 'connector.pause', connectorId: 'test' }, headers),
    f.env, new SQLiteStore(f.storage), {
      ...f.options, sign: async () => { reached(); await signing; return 'fixture-signature' },
    })
  await entered
  await f.owner(base + '/revoke', {})
  release()
  assert.equal((await pending).status, 404)
})

test('Cloudflare Access verifier rejects wrong audience, issuer, subject, algorithm and expiry', async () => {
  const keys = await crypto.subtle.generateKey({
    name: 'RSASSA-PKCS1-v1_5', modulusLength: 2048, publicExponent: Uint8Array.from([1, 0, 1]), hash: 'SHA-256',
  }, true, ['sign', 'verify'])
  const team = 'https://unit-test.cloudflareaccess.com'
  const env = { ACCESS_TEAM_URL: team, ACCESS_OWNER_SUB: 'owner', ACCESS_AUDIENCE: 'dashboard' }
  const jwk = { ...await crypto.subtle.exportKey('jwk', keys.publicKey), kid: 'hello' }
  const now = 1_700_000_000_000
  const checks = { fetchKeys: async (issuer) => { assert.equal(issuer, team); return [jwk] }, now: () => now }
  async function fixtureJwt(overrides, header = { alg: 'RS256', kid: 'hello' }) {
    const text = new TextEncoder()
    const claims = { iss: team, sub: 'owner', aud: ['dashboard'], email: 'owner@example.test', type: 'app',
      exp: now / 1000 + 60, ...overrides }
    const signed = [header, claims].map((p) => encode(text.encode(JSON.stringify(p)))).join('.')
    const signature = await crypto.subtle.sign('RSASSA-PKCS1-v1_5', keys.privateKey, text.encode(signed))
    return signed + '.' + encode(new Uint8Array(signature))
  }
  const check = (jwt) => verifyOwner(request('/v1/nodes', undefined, { 'cf-access-jwt-assertion': jwt }), env, checks)
  const valid = await fixtureJwt({})
  assert.equal(await check(valid), 'owner')
  for (const bad of [{ aud: ['unrelated'] }, { iss: 'https://other.cloudflareaccess.com' },
    { sub: 'someone-else' }, { exp: now / 1000 }, { nbf: now / 1000 + 30 }, { type: 'service' }]) {
    assert.equal(await check(await fixtureJwt(bad)), null)
  }
  assert.equal(await check(await fixtureJwt({}, { alg: 'none', kid: 'hello' })), null)
  const edited = valid.split('.')
  edited[2] = (edited[2][0] === 'x' ? 'a' : 'x') + edited[2].slice(1)
  assert.equal(await check(edited.join('.')), null)
})

async function commandFixture() {
  const f = await testFixture()
  const { ticket } = await f.createPair()
  const { node, token: bearer } = await (await f.enroll(ticket)).json()
  const path = '/v1/nodes/' + node.id
  let seq = 0
  const nodeCall = (op, body) => f.call(path + '/' + op, body,
    { authorization: 'Bearer ' + bearer, 'x-wick-sequence': String(++seq) })
  const queue = (revision) => f.owner(path + '/commands',
    { kind: 'connector.configure', connectorId: 'test', revision })
  const ack = (command, result = 'applied') => nodeCall('ack', {commandId: command.id, result})
  async function poll() {
    const res = await nodeCall('poll', {})
    assert.equal(res.status, 200)
    return (await res.json()).commands
  }
  return { ...f, queue, ack, poll }
}

test('capacity reserves ACKs for pending and received commands, even with concurrent admission', async () => {
  const f = await commandFixture()
  for (let i = 1; i <= 198; i++) {
    const res = await f.queue('r' + i)
    assert.equal(res.status, 201)
    const { command } = await res.json()
    assert.equal((await f.ack(command)).status, 200)
  }
  const results = await Promise.all([199, 200, 201, 202].map((n) => f.queue('r' + n)))
  assert.deepEqual(results.map((r) => r.status).sort(), [201, 201, 429, 429])
  const pending = await f.poll()
  assert.equal(pending.length, 2)
  assert.deepEqual(pending.map((cmd) => cmd.order), [199, 200])
  assert.equal((await f.ack(pending[0])).status, 200)
  f.restart()
  assert.equal((await f.ack(pending[0])).status, 200, 'retry after lost ACK response')
  assert.equal((await f.ack(pending[0], 'failed')).status, 409)
  assert.equal((await f.queue('still-full')).status, 429)
  f.advance(119_999)
  assert.equal((await f.ack(pending[1], 'failed')).status, 200, 'last instant within TTL')
  assert.deepEqual(await f.poll(), [])
  f.advance(180_002)
  assert.equal((await f.ack(pending[0])).status, 404, 'expired receipt is not resurrected')
  assert.equal((await f.ack(pending[1], 'failed')).status, 200, 'different receipt retains its own TTL')
  const next = await f.queue('has-room')
  assert.equal(next.status, 201)
  assert.equal((await next.json()).command.order, 201)
})

test('signed commit order survives equal or backward time, repeated poll, paging and restart', async () => {
  const f = await commandFixture()
  const accepted = []
  for (let i = 1; i <= 32; i++) {
    if (i === 30) f.advance(-50)
    const res = await f.queue('rev' + i)
    assert.equal(res.status, 201)
    accepted.push((await res.json()).command)
  }
  f.restart()
  const first = await f.poll()
  assert.deepEqual(first, accepted.slice(0, 25))
  assert.deepEqual(await f.poll(), first, 'unacknowledged entries repeat unchanged')
  for (const cmd of first) assert.equal((await f.ack(cmd)).status, 200)
  f.restart()
  const second = await f.poll()
  assert.deepEqual(second, accepted.slice(25))
  for (const cmd of second) assert.equal((await f.ack(cmd)).status, 200)
  assert.deepEqual(await f.poll(), [])
  const last = second.at(-1)
  assert.equal(last.revision, 'rev32')
  assert.equal(last.order, 32)
  const verify = (candidate) => crypto.subtle.verify({ name: 'ECDSA', hash: 'SHA-256' },
    f.keys.publicKey, bytes(last.signature), signingInput(candidate))
  assert.ok(await verify(last))
  assert.ok(!await verify({ ...last, order: 31 }))
})

async function proofFixture(config) {
  const f = await testFixture(config)
  const {ticket} = await f.createPair()
  const {node, token:bearer} = await (await f.enroll(ticket)).json()
  const path = '/v1/nodes/' + node.id + '/heartbeat'
  const body = {version:'fixture'}
  async function beat(sequence, signed = false) {
    const headers = {authorization:'Bearer ' + bearer, 'x-wick-sequence':String(sequence)}
    if (signed) {
      const input = await deviceProofInput(f.env.WORKSPACE_ID,node.id,'POST',path,String(sequence),
        await digest(bearer),new TextEncoder().encode(JSON.stringify(body)))
      headers['x-wick-device-proof'] = encode(new Uint8Array(await crypto.subtle.sign(
        {name:'ECDSA',hash:'SHA-256'}, f.deviceKeys.privateKey, input)))
    }
    return f.call(path,body,headers)
  }
  return {...f,node,beat}
}

test('omitted management auth defaults to proof, and proof enrollment cannot downgrade to legacy', async () => {
  const f = await proofFixture({})
  const store = new SQLiteStore(f.storage)
  const record = () => store.get('node:' + f.node.id)
  assert.equal(record().requiresDeviceProof,true)
  assert.equal(record().legacyDeviceAuthExplicit,false)
  assert.equal((await f.beat(99)).status,401)
  assert.equal((await f.beat(1,true)).status,200)
  f.env.NODE_REQUEST_AUTH = 'legacy'
  f.restart()
  assert.equal((await f.beat(98)).status,401)
  assert.equal((await f.beat(2,true)).status,200)
  for (const mode of ['', 'false', 'proof-vl', null, false]) {
    f.env.NODE_REQUEST_AUTH = mode
    assert.equal((await f.beat(3,true)).status,503)
    assert.equal((await f.owner('/v1/nodes')).status,503)
  }
})

test('explicit legacy compatibility cannot downgrade an upgraded or pre-policy device', async () => {
  const f = await proofFixture({NODE_REQUEST_AUTH:'legacy'})
  const store = new SQLiteStore(f.storage)
  const key = 'node:' + f.node.id
  assert.equal((await f.beat(1)).status,200)
  delete f.env.NODE_REQUEST_AUTH
  assert.equal((await f.beat(97)).status,401)
  assert.equal((await f.beat(2,true)).status,200)
  f.env.NODE_REQUEST_AUTH = 'legacy'
  assert.equal((await f.beat(96)).status,401)
  const oldRow = store.get(key)
  delete oldRow.legacyDeviceAuthExplicit
  delete oldRow.deviceKey
  oldRow.requiresDeviceProof = false
  store.put(key,oldRow)
  assert.equal((await f.beat(3)).status,401)
})

test('a legacy key alone does not enable queue admission or emit a command event', async () => {
  const f = await testFixture()
  const { ticket } = await f.createPair()
  const enrolled = await f.enroll(ticket)
  assert.equal(enrolled.status, 201)
  const { node } = await enrolled.json()
  const route = '/v1/nodes/' + node.id + '/commands'
  const action = { kind: 'connector.pause', connectorId: 'fixture' }
  delete f.env.COMMAND_SIGNING_MODE
  assert.equal((await f.owner(route, action)).status, 503)
  const { events } = await (await f.owner('/v1/audit')).json()
  assert.ok(!events.some((event) => event.operation === 'command.queued'))
  f.env.COMMAND_SIGNING_MODE = 'legacy'
  const accepted = await f.owner(route, action)
  assert.equal(accepted.status, 201)
  const { command } = await accepted.json()
  assert.equal(command.order, 1)
  // Authenticated admission is not an independent assertion of owner intent.
  for (const field of ['ownerIntent', 'approval', 'authorizedToExecute']) {
    assert.ok(!Object.hasOwn(command, field))
  }
})

test('DASHBOARD_MODE readonly refuses every owner write but keeps reads and devices working', async () => {
  const manage = await testFixture()
  const { ticket } = await manage.createPair()
  assert.equal((await manage.enroll(ticket)).status, 201)
  const listed = await (await manage.owner('/v1/nodes')).json()
  assert.equal(listed.mode, 'manage')
  const node = listed.nodes[0]

  // Same registry, switched to readonly by configuration only.
  const ro = { ...manage, env: { ...manage.env, DASHBOARD_MODE: 'readonly' } }
  const call = (path, body, headers = {}) => handle(request(path, body, { 'x-fixture-owner': 'owner', origin, ...headers }),
    ro.env, manage.storeRef(), manage.options)
  const read = await call('/v1/nodes')
  assert.equal(read.status, 200)
  assert.equal((await read.json()).mode, 'readonly')
  assert.equal((await call('/v1/audit')).status, 200)
  for (const [path, body] of [
    ['/v1/pairings', { label: 'blocked', fingerprint: token() }],
    ['/v1/nodes/' + node.id + '/revoke', {}],
    ['/v1/nodes/' + node.id + '/commands', { kind: 'connector.pause', connectorId: 'demo', revision: null }],
  ]) {
    const res = await call(path, body)
    assert.equal(res.status, 403, path)
    assert.deepEqual(await res.json(), { error: 'read_only' }, path)
  }
  const after = await (await call('/v1/nodes')).json()
  assert.equal(after.nodes[0].revokedAt, null)

  // An unknown mode is a configuration error and fails closed, reads included.
  const bad = await handle(request('/v1/nodes', undefined, { 'x-fixture-owner': 'owner', origin }),
    { ...manage.env, DASHBOARD_MODE: 'admin' }, manage.storeRef(), manage.options)
  assert.equal(bad.status, 503)
})

test('owner receives only verified live pairing settings before a device exists', async () => {
  const machine = 'https://devices.example.test'
  const configured = { NODE_REQUEST_AUTH: 'proof-v1', GATE_MACHINE_INGRESS_ENABLED: 'true', GATE_MACHINE_ORIGIN: machine, WORKSPACE_ID: 'actual-workspace' }
  const f = await testFixture(configured)
  const response = await f.owner('/v1/nodes')
  assert.equal(response.status, 200)
  assert.deepEqual((await response.json()).pairingSetup, { deviceOrigin: machine, workspaceId: 'actual-workspace' })
  const denied = await f.call('/v1/nodes')
  assert.equal(denied.status, 401)
  assert.ok(!(await denied.text()).includes('actual-workspace'))
  for (const overrides of [{ GATE_MACHINE_INGRESS_ENABLED: 'false' }, { GATE_MACHINE_ORIGIN: origin }, { GATE_MACHINE_ORIGIN: 'http://devices.example.test' }]) {
    const other = await testFixture({ ...configured, ...overrides })
    assert.equal((await (await other.owner('/v1/nodes')).json()).pairingSetup, undefined)
  }
})

test('Gate-first invitation is owner-only, expires, and binds the first verified device exactly once', async () => {
  const f = await testFixture({ NODE_REQUEST_AUTH: "proof-v1", GATE_MACHINE_INGRESS_ENABLED: "true", GATE_MACHINE_ORIGIN: addr })
  const input = {label: 'New device', mode: 'invite'}
  assert.equal((await f.call('/v1/pairings', input)).status, 401)
  assert.equal((await f.owner('/v1/pairings', input, {origin: 'https://evil.example'})).status, 403)
  assert.equal((await f.owner('/v1/pairings', {...input, fingerprint: token()})).status, 400)
  assert.equal((await f.owner('/v1/pairings', {label: 'New device'})).status, 400)
  const create = async () => {
    const response = await f.owner('/v1/pairings', input)
    assert.equal(response.status, 201)
    assert.equal(response.headers.get('cache-control'), 'no-store')
    const { pairingToken, expiresAt, pairingId } = await response.json()
    assert.ok(pairingToken.startsWith('wickpair1.'))
    const payload = JSON.parse(Buffer.from(pairingToken.slice('wickpair1.'.length), 'base64url').toString())
    assert.deepEqual(payload, {origin: addr, workspace: f.env.WORKSPACE_ID, ticket: payload.ticket, expiresAt})
    assert.equal(payload.ticket.length, 43)
    assert.equal(typeof pairingId, 'string')
    return {ticket: payload.ticket, pairingId, expiresAt}
  }
  const expired = await create()
  const getStatus = async id => (await f.owner('/v1/pairings/' + id)).json()
  assert.equal((await f.call('/v1/pairings/' + expired.pairingId)).status, 401)
  assert.equal((await getStatus(expired.pairingId)).status, 'waiting')
  f.advance(300_001)
  assert.equal((await f.enroll(expired.ticket)).status, 401)
  assert.equal((await getStatus(expired.pairingId)).status, 'expired')
  const {ticket,pairingId,expiresAt} = await create()
  assert.equal((await getStatus(pairingId)).status, 'waiting')
  assert.equal((await f.enroll(ticket, undefined, {proof: token()})).status, 401)
  const results = await Promise.all([f.enroll(ticket), f.enroll(ticket)])
  assert.deepEqual(results.map(r => r.status).sort(), [201, 401])
  const {node, token: bearer} = await results.find(r => r.ok).json()
  assert.equal(node.label, input.label)
  const paired = await getStatus(pairingId)
  assert.equal(paired.status, 'paired')
  assert.equal(paired.node.id,node.id)
  assert.equal(paired.expiresAt,expiresAt)
  assert.equal(paired.pairingId,pairingId)
  assert.ok(!JSON.stringify(paired).includes(ticket) && !JSON.stringify(paired).includes(bearer))
  const path = '/v1/nodes/' + node.id + '/heartbeat'
  const heartbeat = {version:'actual-build'}
  const signed = await deviceProofInput(f.env.WORKSPACE_ID, node.id, 'POST', path, '1', await digest(bearer), new TextEncoder().encode(JSON.stringify(heartbeat)))
  const proof = encode(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},f.deviceKeys.privateKey,signed)))
  const beat = await f.call(path,heartbeat,{authorization:'Bearer '+bearer,'x-wick-sequence':'1','x-wick-device-proof':proof})
  assert.equal(beat.status,200)
  const connected = await getStatus(pairingId)
  assert.equal(connected.status,'connected')
  assert.equal(connected.node.version,'actual-build')
  assert.equal(connected.node.id,node.id)
  assert.equal((await getStatus(expired.pairingId)).status,'expired')
  assert.equal(f.storeRef().get('node:' + node.id).requiresDeviceProof, true)
  const nodes = await (await f.owner('/v1/nodes')).text()
  assert.ok(!nodes.includes(ticket))
  const legacy = await testFixture()
  assert.equal((await legacy.owner('/v1/pairings', input)).status, 503)
})

test('owner infrastructure reports current Gate endpoints and binding presence without secrets', async () => {
  const f = await testFixture({ NODE_REQUEST_AUTH: 'proof-v1', GATE_MACHINE_INGRESS_ENABLED: 'true', GATE_MACHINE_ORIGIN: addr, GATE_WORKER_NAME: 'my-gate-worker', COMMAND_SIGNER: {}, GATE_DELTA_SYNC_REQUESTS: 'false' });
  assert.equal((await f.call('/v1/nodes')).status,401);
  const data=await (await f.owner('/v1/nodes')).json();
  assert.deepEqual(data.infrastructure,{workerName:'my-gate-worker',dashboardOrigin:origin,deviceOrigin:addr,workspaceId:f.env.WORKSPACE_ID,registry:'responding',commandSigner:true,kmsRevoker:false,snapshotRevoker:false,syncRequests:false,syncReadyDevices:0,authorityIntegration:"not_linked",storageMetadata:false});
  assert.ok(!JSON.stringify(data.infrastructure).includes('COMMAND_SIGNING_JWK'));
  const old=await testFixture();
  const meta=(await (await old.owner('/v1/nodes')).json()).infrastructure;
  assert.equal(meta.workerName,null);
  assert.equal(meta.deviceOrigin,null);
});

test('R2 usage uses only the owner-authorized private metadata capability', async () => {
  const checkedAt = 1_700_000_000_000
  let reads=0
  const f = await testFixture({NODE_REQUEST_AUTH:'proof-v1', STORAGE_METADATA:{async usage(){reads++;return {bucketName:'fixture-bucket',bytes:185,objects:2,complete:true,checkedAt}}}})
  assert.equal((await f.call('/v1/storage/status')).status,401)
  assert.equal(reads,0)
  assert.equal((await f.owner('/v1/storage/status?path=arbitrary')).status,400)
  assert.equal(reads,0)
  assert.deepEqual(await (await f.owner('/v1/storage/status')).json(),{status:'configured',bucketName:'fixture-bucket',bytes:185,objects:2,complete:true,checkedAt})
  const overview=await (await f.owner('/v1/nodes')).json()
  assert.equal(overview.infrastructure.storageMetadata,true)
  assert.equal(reads,1)
  const noBinding=await testFixture()
  assert.deepEqual(await (await noBinding.owner('/v1/storage/status')).json(),{status:'unconfigured'})
  const malformed=await testFixture({STORAGE_METADATA:{usage:async()=>({bucketName:'fixture-bucket',bytes:0,objects:0,complete:true,checkedAt,privateNames:['leak']})}})
  assert.deepEqual(await (await malformed.owner('/v1/storage/status')).json(),{status:'unavailable'})
  const broken=await testFixture({STORAGE_METADATA:{usage:async()=>{throw Error('private provider error')}}})
  assert.deepEqual(await (await broken.owner('/v1/storage/status')).json(),{status:'unavailable'})
})

test('R2 temporary metadata is independent, owner-only and cannot alias destination', async () => {
  const checkedAt = 1_700_000_000_000
  const primary = {bucketName:'fixture-primary',bytes:20,objects:2,complete:true,checkedAt}
  const temporary = {bucketName:'fixture-temporary',bytes:5,objects:1,complete:true,checkedAt}
  let tempReads=0
  const f=await testFixture({STORAGE_METADATA:{usage:async()=>primary,temporaryUsage:async()=>{tempReads++;return temporary}}})
  assert.equal((await f.call('/v1/storage/status')).status,401)
  assert.equal(tempReads,0)
  assert.deepEqual(await (await f.owner('/v1/storage/status')).json(),{status:'configured',...primary,temporary:{status:'configured',...temporary}})
  const broken=await testFixture({STORAGE_METADATA:{usage:async()=>{throw Error('provider failed')},temporaryUsage:async()=>temporary}})
  assert.deepEqual(await (await broken.owner('/v1/storage/status')).json(),{status:'unavailable',temporary:{status:'configured',...temporary}})
  const absent=await testFixture({STORAGE_METADATA:{usage:async()=>primary,temporaryUsage:async()=>null}})
  assert.deepEqual(await (await absent.owner('/v1/storage/status')).json(),{status:'configured',...primary,temporary:{status:'unconfigured'}})
  const alias=await testFixture({STORAGE_METADATA:{usage:async()=>primary,temporaryUsage:async()=>primary}})
  assert.deepEqual(await (await alias.owner('/v1/storage/status')).json(),{status:'configured',...primary,temporary:{status:'unavailable'}})
  const bad=await testFixture({STORAGE_METADATA:{usage:async()=>primary,temporaryUsage:async()=>({...temporary,keys:['secret']})}})
  assert.deepEqual(await (await bad.owner('/v1/storage/status')).json(),{status:'configured',...primary,temporary:{status:'unavailable'}})
})

test('owner authority status allows exact production graph evidence, never raw provider records', async () => {
  let reads=0
  const graphId="a".repeat(64)
  let value:any={version:1,workspaceId:defaultEnv.WORKSPACE_ID,graphId,mode:"production",status:"linked"}
  const f=await testFixture({SYNC_AUTHORITY_STATUS_MODE:"production",SYNC_AUTHORITY_GRAPH_ID:graphId,SYNC_AUTHORITY_STATUS:{async readiness(){reads++;return value}}})
  assert.equal((await f.call('/v1/nodes')).status,401)
  assert.equal(reads,0)
  const read=async()=> (await (await f.owner('/v1/nodes')).json()).infrastructure
  assert.equal((await read()).authorityIntegration,"linked")
  value={...value,status:"verified"}
  const verified=await read();assert.equal(verified.authorityIntegration,"verified")
  assert.ok(!JSON.stringify(verified).includes(graphId))
  for(const bad of [{...value,workspaceId:"foreign"},{...value,graphId:"b".repeat(64)},{...value,mode:"development"},{...value,objects:["private"]}]){
    value=bad;assert.equal((await read()).authorityIntegration,"not_verified")
  }
  const noMode=await testFixture({SYNC_AUTHORITY_GRAPH_ID:graphId,SYNC_AUTHORITY_STATUS:{async readiness(){throw Error("must not call")}}})
  assert.equal((await (await noMode.owner('/v1/nodes')).json()).infrastructure.authorityIntegration,"not_verified")
})

test('backup progress is owner-only, validates graph and filters non-enrolled devices', async()=>{
 const graphId="a".repeat(64),row={nodeId:"unknown",generation:1,totalChunks:2,stagedChunks:2,promotedChunks:1,verifiedChunks:1,cipherBytes:1048577,verifiedBytes:1048576,startedAt:1000,updatedAt:2000,receiptCommitted:false};
 let reads=0,value:any={version:1,workspaceId:defaultEnv.WORKSPACE_ID,graphId,mode:"production",rows:[row]};
 const f=await testFixture({SYNC_AUTHORITY_STATUS_MODE:"production",SYNC_AUTHORITY_GRAPH_ID:graphId,SYNC_AUTHORITY_STATUS:{async readiness(){return null},async backupProgress(){reads++;return value}}});
 assert.equal((await f.call('/v1/storage/progress')).status,401);
 assert.equal((await f.owner('/v1/storage/progress?scope=foreign')).status,400);
 assert.equal(reads,0);
 let body=await (await f.owner('/v1/storage/progress')).json();
 assert.equal(body.status,"configured");assert.deepEqual(body.rows,[]);
 for(const invalid of [{...value,graphId:"b".repeat(64)},{...value,rows:[{...row,verifiedChunks:3}]},{...value,rows:[{...row,privateObjectKey:"secret"}]}]){
  value=invalid;assert.deepEqual(await (await f.owner('/v1/storage/progress')).json(),{status:"unavailable"});
 }
});

test('database join cannot silently issue an independent pairing invitation', async () => {
  const f = await testFixture({NODE_REQUEST_AUTH:"proof-v1",GATE_MACHINE_INGRESS_ENABLED:"true",GATE_MACHINE_ORIGIN:addr})
  const input = {label:'Fresh device',mode:'invite',database:'join'}
  assert.equal((await f.call('/v1/pairings',input)).status,401)
  const denied = await f.owner('/v1/pairings',input)
  assert.equal(denied.status,409)
  assert.equal((await denied.json()).error,'database_join_unavailable')
  assert.equal((await f.owner('/v1/pairings',{...input,database:'unknown'})).status,400)
  assert.equal((await f.owner('/v1/pairings',{...input,database:'new'})).status,201)
})

for (const updates of [{GATE_PHYSICAL_MIRROR_ENABLED:'true'}] as Record<string,unknown>[]) test('one-token database join durably binds verified recovery key and queues only exact private authorization ('+Object.keys(updates)[0]+')', async () => {
  const f=await testFixture({NODE_REQUEST_AUTH:'proof-v1',GATE_MACHINE_INGRESS_ENABLED:'true',GATE_MACHINE_ORIGIN:addr,
    GATE_DATABASE_JOIN_ENABLED:'true',GATE_JOIN_CHALLENGE_INGRESS_ENABLED:'true',JOIN_REVOKER:{revokeNode(){}},LOGICAL_REVOKER:{revokeNode(){}},ENROLLED_SYNC_CHUNK_IDENTITY:'true',...updates,DATABASE_JOIN_CHALLENGE:{challengeSource(){},challengeRecipient(){},offerChallenge(){},answerChallenge(){}},SYNC_AUTHORITY_STATUS_MODE:'production',SYNC_AUTHORITY_GRAPH_ID:'a'.repeat(64),
    GATE_CHUNK_INGRESS_ENABLED:'true',GATE_KEY_ENVELOPE_INGRESS_ENABLED:'true',
    CHUNK_COORDINATOR:{},CHUNK_RECIPIENT_COORDINATOR:{},KEY_ENVELOPE_PUBLISHER:{},KEY_ENVELOPE_RECIPIENT:{}})
  f.options.machineHeartbeat=true
  const sourceTicket=await f.createPair()
  const source=await (await f.enroll(sourceTicket.ticket)).json()
  const beat=async (node,bearer,keys,seq,body)=>{
    const path='/v1/nodes/'+node.id+'/heartbeat'
    const input=await deviceProofInput(f.env.WORKSPACE_ID,node.id,'POST',path,String(seq),await digest(bearer),new TextEncoder().encode(JSON.stringify(body)))
    const proof=encode(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},keys.privateKey,input)))
    return f.call(path,body,{authorization:'Bearer '+bearer,'x-wick-sequence':String(seq),'x-wick-device-proof':proof})
  }
  assert.equal((await beat(source.node,source.token,f.deviceKeys,1,{version:'source'})).status,200)
  const signedKeys=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify'])
  let issues=0,queues=0,failQueue=true
  let mergeReady=false
  const authority=createPrivateDatabaseJoinAuthority({
    store:new SQLiteStore(new StorageFixture()),graphId:'a'.repeat(64),
    signingKey:signedKeys.privateKey,verificationKey:signedKeys.publicKey,now:f.options.now,
    strategyReady:async strategy=>strategy==='empty-bootstrap'||mergeReady,
    verifyOwner:async(intent,proof)=>{
      assert.equal(intent.sourceNode,source.node.id)
      return proof.jwt==='fixture-verified-owner'&&proof.origin===origin
    },
    verifiedSource:async intent=>intent.sourceNode===source.node.id ?
      {manifestDigest:'b'.repeat(64),receiptDigest:'c'.repeat(64),generation:7,keyEpoch:2}:null,
    authenticateChallenge:async()=>false,
    verifyRecipient:async(decision,recipient)=>{
      const registry=new Registry({storage:f.storage} as any,f.env as any)
      const response=await registry.fetch(new Request('https://internal.invalid/__wick-private/database-join/verify-recipient',{method:'POST',headers:{'content-type':'application/json'},body:JSON.stringify({decision,recipient})}))
      return response.ok&&(await response.json() as any).verified===true
    }
  })
  f.env.DATABASE_JOIN_AUTHORITY={
    readiness:()=>authority.readiness(),
    async issue(intent,proof){issues++;return authority.issue(intent,proof)},
    async queueJoin(decision,recipient){
      queues++
      if(failQueue)throw Error('transient private authority outage')
      return authority.queueJoin(decision,recipient)
    }
  }
  // Wake is an advisory postcommit notification only; exact five-minute
  // invitation and durable claim/possession authority are unchanged.
  f.env.GATE_DEVICE_WAKE_ENABLED='true'
  const wakeCalls:string[][]=[]
  f.options.wake={prepare:async()=>{},send:async(...nodes)=>{wakeCalls.push(nodes)}}
  const revision=(node:string)=>f.storeRef().get<number>('wake-revision:'+node)??0
  const invite={label:'new recipient',mode:'invite',database:'join',sourceNode:source.node.id,dataset:'database',strategy:'logical-merge'}
  assert.equal((await f.owner('/v1/pairings',invite)).status,401)
  assert.equal((await f.owner('/v1/pairings',{...invite,strategy:'overwrite'}, {'cf-access-jwt-assertion':'fixture-verified-owner'})).status,400)
  assert.equal((await f.owner('/v1/pairings',invite,{'cf-access-jwt-assertion':'fixture-verified-owner'})).status,409)
  assert.equal(issues,0)
  mergeReady=true
  // A signed, otherwise valid Access token older than 60 seconds cannot
  // inherit freshness from a custom owner authenticator. This exercises
  // the default freshness verifier, not a mocked rejection.
  const accessTeam='https://join-freshness-fixture.cloudflareaccess.com'
  const accessKeys=await crypto.subtle.generateKey({
    name:'RSASSA-PKCS1-v1_5',modulusLength:2048,publicExponent:Uint8Array.from([1,0,1]),hash:'SHA-256',
  },true,['sign','verify'])
  Object.assign(f.env,{ACCESS_TEAM_URL:accessTeam,ACCESS_OWNER_SUB:'owner',ACCESS_AUDIENCE:'dashboard'})
  const seconds=Math.floor(f.options.now()/1000)
  const claims={iss:accessTeam,sub:'owner',aud:['dashboard'],email:'owner@example.test',type:'app',iat:seconds-60,exp:seconds+600}
  const encoder=new TextEncoder()
  const signed=[{alg:'RS256',kid:'fixture'},claims].map(x=>encode(encoder.encode(JSON.stringify(x)))).join('.')
  const jwt=signed+'.'+encode(new Uint8Array(await crypto.subtle.sign('RSASSA-PKCS1-v1_5',accessKeys.privateKey,encoder.encode(signed))))
  const authRequest=request('/v1/pairings',invite,{'cf-access-jwt-assertion':jwt,origin})
  const jwk={...await crypto.subtle.exportKey('jwk',accessKeys.publicKey),kid:'fixture'}
  assert.equal(await verifyOwner(authRequest,f.env,{now:f.options.now,fetchKeys:async()=>[jwk]}),'owner')
  delete f.options.freshOwner
  const defaultStale=await f.owner('/v1/pairings',invite,{'cf-access-jwt-assertion':jwt})
  assert.equal(defaultStale.status,409)
  assert.equal((await defaultStale.json()).error,'owner_reauth_required')
  assert.equal(issues,0)
  f.options.freshOwner=async()=>null
  const stale=await f.owner('/v1/pairings',invite,{'cf-access-jwt-assertion':'fixture-verified-owner'})
  assert.equal(stale.status,409)
  assert.equal((await stale.json()).error,'owner_reauth_required')
  assert.equal(issues,0)
  assert.equal(revision(source.node.id),0)
  assert.deepEqual(wakeCalls,[])
  f.options.freshOwner=f.options.owner
  let issued=await f.owner('/v1/pairings',invite,{'cf-access-jwt-assertion':'fixture-verified-owner'})
  assert.equal(issued.status,201)
  const pack=await issued.json()
  const payload=JSON.parse(Buffer.from(pack.pairingToken.slice('wickpair1.'.length),'base64url').toString())
  assert.deepEqual(Object.keys(payload),['origin','workspace','ticket','expiresAt'])
  assert.equal(payload.expiresAt-f.options.now(),24*60*60_000) // join-policy JOIN_STEP_TTL_MS
  assert.equal(revision(source.node.id),1)
  assert.deepEqual(wakeCalls,[[source.node.id]])
  assert.equal(issues,1)
  assert.equal((await f.enroll(payload.ticket)).status,409) // source fingerprint cannot claim own join
  const keys=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify'])
  const publicKey=await crypto.subtle.exportKey('jwk',keys.publicKey)
  const fingerprint=await digest(JSON.stringify({crv:'P-256',kty:'EC',x:publicKey.x,y:publicKey.y}))
  const proof=encode(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},keys.privateKey,enrollmentInput(f.env.WORKSPACE_ID,payload.ticket,fingerprint,'linux'))))
  const enroll=()=>f.call('/v1/enroll',{ticket:payload.ticket,platform:'linux',fingerprint,publicKey,proof})
  const enrolled=await enroll()
  assert.equal(enrolled.status,201)
  const recipient=await enrolled.json()
  assert.equal(revision(source.node.id),2)
  assert.equal(revision(recipient.node.id),0)
  assert.equal((await enroll()).status,401)
  f.restart()
  const publicRecovery=encode(crypto.getRandomValues(new Uint8Array(1216)))
  const body={version:'recipient',joinRecoveryPublic:publicRecovery}
  assert.equal((await beat(recipient.node,recipient.token,f.deviceKeys,1,body)).status,401)
  const first=await beat(recipient.node,recipient.token,keys,1,body)
  assert.equal(first.status,200)
  assert.deepEqual((await first.json()).databaseJoin,{state:'awaiting-authority'})
  assert.equal(queues,1)
  f.restart()
  assert.equal((await beat(recipient.node,recipient.token,keys,1,body)).status,409)
  const wrong={...body,joinRecoveryPublic:encode(crypto.getRandomValues(new Uint8Array(1216)))}
  assert.equal((await beat(recipient.node,recipient.token,keys,2,wrong)).status,409)
  failQueue=false
  const retry=await beat(recipient.node,recipient.token,keys,3,body)
  assert.equal(retry.status,200)
  assert.deepEqual((await retry.json()).databaseJoin,{state:'awaiting-recovery-proof'})
  assert.equal(queues,2)
  assert.equal(revision(source.node.id),3)
  assert.equal(revision(recipient.node.id),1)
  assert.deepEqual(wakeCalls.at(-1),[source.node.id,recipient.node.id])
  const again=await beat(recipient.node,recipient.token,keys,4,body)
  assert.equal(again.status,200)
  assert.deepEqual((await again.json()).databaseJoin,{state:'awaiting-recovery-proof'})
  assert.equal(queues,3)
  assert.equal(revision(source.node.id),3)
  assert.equal(revision(recipient.node.id),1)
  const p=readJoin(f.storeRef(),recipient.node.id)!
  assert.equal((await registryWorker.fetch(new Request('https://internal.invalid/__wick-private/database-join/verify-recipient',{method:'POST',body:JSON.stringify({decision:p.decision,recipient:p.recipient})}),f.env as any)).status,404)
  assert.equal((await f.owner('/v1/nodes')).status,200)
  assert.ok(!(await (await f.owner('/v1/nodes')).text()).includes(publicRecovery))
  const der=async(k:CryptoKey)=>encode(new Uint8Array(await crypto.subtle.exportKey('spki',k)));
  const pubs=await Promise.all([0,1,2].map(async()=>der((await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify'])).publicKey)));
  f.env.GATE_LOGICAL_JOIN_TOKEN_ENABLED='true';f.env.GATE_LOGICAL_MAPPING_SETUP_ENABLED='true';f.env.GATE_OWNER_POLICY_STEPUP_ENABLED='true';f.env.LOGICAL_MAPPING_SETUP={};f.env.LOGICAL_MAPPING_CANDIDATES={};
  const pinBundle={joinPublicDER:await der(signedKeys.publicKey),ownerPublicDER:pubs[0],receiptPublicDER:pubs[1],remotePublicDER:pubs[2]};
  f.env.GATE_JOIN_BOOTSTRAP_PINS=JSON.stringify(pinBundle);
  const joinToken=await f.owner('/v1/pairings',invite,{'cf-access-jwt-assertion':'fixture-verified-owner'});
  assert.equal(joinToken.status,201);const result=await joinToken.json();assert.match(result.pairingToken,/^wickpair2\./);
  const tokenData=JSON.parse(Buffer.from(result.pairingToken.slice('wickpair2.'.length),'base64url').toString());
  assert.deepEqual(Object.keys(tokenData),['origin','workspace','ticket','expiresAt','join']);assert.equal(tokenData.join.decision.ticketHash,await digest(tokenData.ticket));assert.equal(tokenData.join.decision.sourceNode,source.node.id);assert.deepEqual(tokenData.join.pins,pinBundle);
  // The new flow must not use the legacy 60-second authentication check
  // when an exact passkey challenge is configured. It still cannot issue
  // an independent pairing token when the assertion is missing.
  f.env.GATE_JOIN_PASSKEY_REQUIRED='true';
  const nonce='N'.repeat(43);let challengeIntent:any;let challengeLabel:unknown;
  f.env.JOIN_INVITATION_APPROVAL={async begin(){return {error:'join_passkey_not_enrolled'}}};
  const missing=await f.owner('/v1/pairings/challenge',{label:'new recipient',sourceNode:source.node.id},{'cf-access-jwt-assertion':'fixture-verified-owner'});
  assert.equal(missing.status,409);assert.deepEqual(await missing.json(),{error:'join_passkey_not_enrolled'});
  f.env.JOIN_INVITATION_APPROVAL={async begin(){return {error:'private internal detail'}}};
  const hidden=await f.owner('/v1/pairings/challenge',{label:'new recipient',sourceNode:source.node.id},{'cf-access-jwt-assertion':'fixture-verified-owner'});
  assert.equal(hidden.status,409);assert.deepEqual(await hidden.json(),{error:'join_passkey_unavailable'});
  f.env.JOIN_INVITATION_APPROVAL={async begin(i,label,proof){challengeIntent=i;challengeLabel=label;assert.deepEqual(proof,{jwt:'fixture-verified-owner',origin:defaultEnv.DASHBOARD_ORIGIN});return {nonce,options:{challenge:'C'.repeat(43)}}}};
  f.options.freshOwner=async()=>null;
  assert.ok((await f.owner('/v1/pairings',invite,{'cf-access-jwt-assertion':'fixture-verified-owner'})).status>=400);
  const challengeResponse=await f.owner('/v1/pairings/challenge',{label:'new recipient',sourceNode:source.node.id},{'cf-access-jwt-assertion':'fixture-verified-owner'});
  assert.equal(challengeResponse.status,200);const challenge=await challengeResponse.json();
  assert.equal(challenge.nonce,nonce);assert.equal(challengeIntent.ticketHash,await digest(challenge.ticket));assert.equal(challengeLabel,'new recipient');assert.equal(challengeIntent.expiresAt,challenge.expiresAt);assert.equal(challenge.expiresAt-challenge.issuedAt,24*60*60_000);
  // The authority double already verifies the owner proof; explicitly check
  // the exact challenge is forwarded, independent of old Access freshness.
  const issueBefore=f.env.DATABASE_JOIN_AUTHORITY.issue;
  f.env.DATABASE_JOIN_AUTHORITY.issue=async(i,p)=>{assert.equal(i.ticketHash,challengeIntent.ticketHash);assert.equal(i.expiresAt,challengeIntent.expiresAt);assert.deepEqual(p.joinPasskey,{label:'new recipient',nonce,assertion:{fixture:true}});return issueBefore(i,p)};
  const scoped={...invite,dataset:'all',passkey:{ticket:challenge.ticket,expiresAt:challenge.expiresAt,nonce,assertion:{fixture:true}}};
  const completed=await f.owner('/v1/pairings',scoped,{'cf-access-jwt-assertion':'fixture-verified-owner'});
  assert.equal(completed.status,201);const paired=await completed.json();assert.match(paired.pairingToken,/^wickpair2\./);assert.ok(paired.expiresAt>paired.serverTime&&paired.expiresAt-paired.serverTime<=24*60*60_000);
  f.env.DATABASE_JOIN_AUTHORITY.issue=issueBefore;
  f.options.freshOwner=f.options.owner;delete f.env.GATE_JOIN_PASSKEY_REQUIRED;
  f.env.GATE_JOIN_BOOTSTRAP_PINS=JSON.stringify({...pinBundle,joinPublicDER:pubs[0]});assert.equal((await f.owner('/v1/pairings',invite,{'cf-access-jwt-assertion':'fixture-verified-owner'})).status,409);
  // Existing enrolled peer can Resume with one exact owner passkey, never another ticket.
  f.env.GATE_JOIN_PASSKEY_REQUIRED='true';
  f.env.DATABASE_JOIN_AUTHORITY.resumeStatus=async(d,r)=>{assert.equal(d.ticketHash,p.decision.ticketHash);assert.equal(r.nodeId,recipient.node.id);return {state:'resume-required',sourceTrustExpiresAt:d.expiresAt+300000,resumeAvailable:true}};
  let resumeIntent:any;
  f.env.JOIN_INVITATION_APPROVAL={async begin(i,label){resumeIntent=i;assert.equal(label,'Resume Join');return {nonce,options:{challenge:'C'.repeat(43)}}}};
  f.env.DATABASE_JOIN_AUTHORITY.resume=async(i,d,r,proof)=>{assert.deepEqual(i,resumeIntent);assert.equal(d.signature,p.decision.signature);assert.deepEqual(r,p.recipient);assert.equal(proof.joinPasskey?.label,'Resume Join');return {status:'challenged',ticketHash:d.ticketHash,nodeId:r.nodeId,recoveryFingerprint:r.recoveryFingerprint,receiptDigest:d.receiptDigest}};
  const rows=await (await f.owner('/v1/nodes')).json();
  const joined=rows.nodes.find(n=>n.id===recipient.node.id),src=rows.nodes.find(n=>n.id===source.node.id);
  assert.equal(joined.logicalJoins[0].state,'resume-required');assert.equal(joined.logicalJoins[0].resumeAvailable,true);assert.equal(src.logicalJoins[0].resumeAvailable,false);assert.equal(joined.logicalJoins[0].match,'not-verified');
  assert.equal(JSON.stringify(rows).includes(publicRecovery),false);assert.equal(JSON.stringify(rows).includes(p.decision.ticketHash),false);
  const resumeChallenge=await f.owner('/v1/pairings/challenge',{resumeNode:recipient.node.id},{'cf-access-jwt-assertion':'fixture-verified-owner'});
  assert.equal(resumeChallenge.status,200);const rc=await resumeChallenge.json();assert.equal(rc.nonce,nonce);assert.equal(rc.ticket,undefined);
  const resumed=await f.owner('/v1/pairings',{mode:'resume',resumeNode:recipient.node.id,expiresAt:rc.expiresAt,nonce:rc.nonce,assertion:{fixture:true}},{'cf-access-jwt-assertion':'fixture-verified-owner'});
  assert.equal(resumed.status,200);assert.deepEqual(await resumed.json(),{status:'awaiting-recovery-proof',nodeId:recipient.node.id});
  assert.equal(readJoin(f.storeRef(),recipient.node.id)?.decision.signature,p.decision.signature);
  f.env.DATABASE_JOIN_AUTHORITY.queueJoin=async(dec,rec)=>({status:'expired',ticketHash:dec.ticketHash,nodeId:rec.nodeId,recoveryFingerprint:rec.recoveryFingerprint,receiptDigest:dec.receiptDigest});
  const expired=await beat(recipient.node,recipient.token,keys,5,body);assert.equal((await expired.json()).databaseJoin.state,'expired');
  f.env.DATABASE_JOIN_AUTHORITY.queueJoin=async(dec,rec)=>({status:'challenged',ticketHash:dec.ticketHash,nodeId:rec.nodeId,recoveryFingerprint:rec.recoveryFingerprint,receiptDigest:dec.receiptDigest});
  const retried=await beat(recipient.node,recipient.token,keys,6,body);assert.equal((await retried.json()).databaseJoin.state,'awaiting-recovery-proof');
  // A valid signed invitation may still expire while advisory scheduling
  // is waiting. The original Join step window (join-policy JOIN_STEP_TTL_MS,
  // 24h) must not be extended.
  delete f.env.GATE_JOIN_PASSKEY_REQUIRED
  f.env.GATE_JOIN_BOOTSTRAP_PINS=JSON.stringify(pinBundle)
  const previousRevision=revision(source.node.id)
  const previousWakeCount=wakeCalls.length
  f.options.wake.prepare=async()=>{f.advance(24*60*60_000+1)}
  const late=await f.owner('/v1/pairings',invite,{'cf-access-jwt-assertion':'fixture-verified-owner'})
  assert.equal(late.status,409)
  assert.equal(revision(source.node.id),previousRevision)
  assert.equal(wakeCalls.length,previousWakeCount)
  f.advance(-300_001)
  f.options.wake.prepare=async()=>{}
  await f.owner('/v1/nodes/'+source.node.id+'/revoke',{})
  assert.equal((await beat(recipient.node,recipient.token,keys,7,body)).status,409)
})

test('owner match recheck is exact, durable, idempotent and requires approved live pair',async()=>{
 const f=await testFixture(),store=f.storeRef();
 const source='source-r2',recipient='recipient-r2',ticketHash='T'.repeat(43);
 const live=(id)=>({id,revokedAt:null,requiresDeviceProof:true,lastSeen:f.options.now()});
 store.put('node:'+source,live(source));store.put('node:'+recipient,live(recipient));
 store.put('database-join:'+recipient,{decision:{workspace:f.env.WORKSPACE_ID,sourceNode:source,ticketHash},enrolledNodeId:recipient,enrolledFingerprint:'r'.repeat(43),recipient:{nodeId:recipient},state:'awaiting-artifact'});
 f.env.GATE_LOGICAL_MATCH_ENABLED='true';
 let approved=false;
 f.env.LOGICAL_MAPPING_CANDIDATES={summary:async()=>({source:approved?'approved':'waiting-catalog',recipient:'approved'}),matchSummary:async()=>({state:'not-verified',components:[],checkedAt:f.options.now()})};
 const body={sourceNode:source,recipientNode:recipient};
 assert.equal((await f.call('/v1/join-match/recheck',body,{origin})).status,401);
 assert.equal((await f.owner('/v1/join-match/recheck',{...body,sourceNode:'wrong'})).status,409);
 assert.equal((await f.owner('/v1/join-match/recheck',body)).status,409);
 approved=true;const a=await f.owner('/v1/join-match/recheck',body);assert.equal(a.status,202);
 const j=await a.json();assert.deepEqual(j,{status:'waiting-for-fresh-evidence',requestedAt:f.options.now()});
 f.advance(1000);assert.deepEqual(await (await f.owner('/v1/join-match/recheck',body)).json(),j);
 assert.equal(f.storeRef().get('join-match-recheck:'+recipient).ticketHash,ticketHash);
 f.advance(31_000);const b=await (await f.owner('/v1/join-match/recheck',body)).json();assert.ok(b.requestedAt>j.requestedAt);
 store.put('node:'+source,{...live(source),revokedAt:f.options.now()});
 assert.equal((await f.owner('/v1/join-match/recheck',body)).status,409);
});


test('owner lists exact approved backup recovery identities, not key material or unverified epochs',async()=>{
 const f=await testFixture(),store=f.storeRef(),env=f.env as any;
 const source='source-key',recipient='recipient-key',keyEpoch=2,sourceRecoveryFingerprint='a'.repeat(64),recipientRecoveryFingerprint='b'.repeat(64),recoveryIdentity={sourceRecoveryFingerprint,recipientRecoveryFingerprint,keyEpoch};
 const live=id=>({id,revokedAt:null,requiresDeviceProof:true,lastSeen:f.options.now()});
 store.put('node:'+source,live(source));store.put('node:'+recipient,live(recipient));
 const decision={sourceNode:source,workspace:env.WORKSPACE_ID,ticketHash:'T'.repeat(43),keyEpoch},claimed={nodeId:recipient,recoveryFingerprint:recipientRecoveryFingerprint,recoveryPublic:'PRIVATE_FIXTURE_DO_NOT_FORWARD'};
 store.put('database-join:'+recipient,{decision,recipient:claimed,enrolledNodeId:recipient,enrolledFingerprint:'r'.repeat(43),state:'awaiting-artifact'});
 let status:any={state:'envelope-ready',recoveryIdentity:{...recoveryIdentity,recoveryPublic:'PRIVATE_FIXTURE_DO_NOT_FORWARD'},permit:'PRIVATE_FIXTURE_DO_NOT_FORWARD'};
 Object.assign(env,{GATE_DATABASE_JOIN_ENABLED:'true',GATE_JOIN_CHALLENGE_INGRESS_ENABLED:'true',ENROLLED_SYNC_CHUNK_IDENTITY:'true',NODE_REQUEST_AUTH:'proof-v1',SYNC_AUTHORITY_GRAPH_ID:'a'.repeat(64),SYNC_AUTHORITY_STATUS_MODE:'production',GATE_CHUNK_INGRESS_ENABLED:'true',GATE_KEY_ENVELOPE_INGRESS_ENABLED:'true',GATE_JOIN_R2_RESTORE_ENABLED:'true',GATE_JOIN_PASSKEY_REQUIRED:'true',JOIN_REVOKER:{revokeNode(){}},DATABASE_JOIN_AUTHORITY:{readiness(){},issue(){},queueJoin(){},async resumeStatus(){return {state:'awaiting-artifact',sourceTrustExpiresAt:null,resumeAvailable:false}}},DATABASE_JOIN_CHALLENGE:{challengeSource(){},challengeRecipient(){},offerChallenge(){},answerChallenge(){}},CHUNK_COORDINATOR:{},CHUNK_RECIPIENT_COORDINATOR:{},KEY_ENVELOPE_PUBLISHER:{},KEY_ENVELOPE_RECIPIENT:{},JOIN_INVITATION_APPROVAL:{},JOIN_R2_SOURCE_EVIDENCE:{},JOIN_R2_ENVELOPE:{},JOIN_R2_CHUNK_READER:{},JOIN_R2_RESTORE_OWNER:{async status(d,r){assert.deepEqual(d,decision);assert.deepEqual(r,claimed);return status;}}});
 assert.equal((await f.call('/v1/nodes')).status,401);
 const rows=await (await f.owner('/v1/nodes')).json();
 assert.equal(JSON.stringify(rows).includes('PRIVATE_FIXTURE_DO_NOT_FORWARD'),false);
 for(const node of rows.nodes)assert.deepEqual(node.logicalJoins[0].recoveryIdentity,recoveryIdentity);
 for(const bad of [{...recoveryIdentity,keyEpoch:3},{...recoveryIdentity,sourceRecoveryFingerprint:'untrusted'},{...recoveryIdentity,recipientRecoveryFingerprint:'c'.repeat(64)}]){
  status={state:'envelope-ready',recoveryIdentity:bad};
  for(const node of (await (await f.owner('/v1/nodes')).json()).nodes)assert.equal(node.logicalJoins[0].recoveryIdentity,undefined);
 }
 status={state:'expired-or-revoked',recoveryIdentity};
 for(const node of (await (await f.owner('/v1/nodes')).json()).nodes)assert.equal(node.logicalJoins[0].recoveryIdentity,undefined);
 // Workspace release must not offer an impossible passkey ceremony before
 // the exact existing backup deposit has been committed.
 Object.assign(decision,{dataset:'all',graphId:env.SYNC_AUTHORITY_GRAPH_ID,manifestDigest:'d'.repeat(64),receiptDigest:'e'.repeat(64),generation:1});
 Object.assign(claimed,{fingerprint:'C'.repeat(43)});
 store.put('database-join:'+recipient,{decision,recipient:claimed,enrolledNodeId:recipient,enrolledFingerprint:'r'.repeat(43),state:'awaiting-artifact'});
 env.GATE_WORKSPACE_RECOVERY_RELEASE_ENABLED='true';
 status={state:'not-started'};
 // A stalled private read may not hide the paired nodes or imply consent.
 const restoreStatus=env.JOIN_R2_RESTORE_OWNER.status;
 let release:()=>void;
 const waiting=new Promise<void>(r=>{release=r});
 env.JOIN_R2_RESTORE_OWNER.status=async (...args)=>{await waiting;return restoreStatus(...args)};
 const before=performance.now();
 try {
  const delayed=await f.owner('/v1/nodes');
  assert.equal(delayed.status,200);
  assert.ok(performance.now()-before<9000,'owner read exceeded dashboard budget');
  const rows=await delayed.json();
  assert.equal(rows.nodes.length,2);
  for(const n of rows.nodes){
   assert.equal(n.logicalJoins[0].state,'awaiting-artifact');
   assert.equal(n.logicalJoins[0].resumeAvailable,false);
   assert.equal(n.logicalJoins[0].mapping,null);
   assert.equal(n.logicalJoins[0].match,'not-verified');
   assert.equal(n.logicalJoins[0].r2Restore,'restore-evidence-unavailable');
   assert.equal(n.logicalJoins[0].r2RestoreReason,'restore-status-timeout');
  }
  assert.equal((await f.owner('/v1/audit')).status,200);
  assert.equal((await f.call('/v1/nodes')).status,401);
 } finally { env.JOIN_R2_RESTORE_OWNER.status=restoreStatus;release!() }
 const evidence={...decision,recoveryFingerprint:sourceRecoveryFingerprint,policyEpoch:1};
 env.JOIN_R2_SOURCE_EVIDENCE={async evidence(){return evidence}};
 for(const node of (await (await f.owner('/v1/nodes')).json()).nodes)assert.equal(node.logicalJoins[0].r2Restore,'workspace-recovery-pending');
 Object.assign(evidence,{workspaceRecoveryFingerprint:'f'.repeat(64),workspaceRecoveryEnvelopeSHA256:'1'.repeat(64),workspaceRecoveryKeyId:'fixture-key'});
 // For the no-permit case, an unrelated stalled mapping read must not hide
 // verified restore approval. Evidence and restore status are each read once.
 let restores=0,evidenceReads=0;
 env.DATABASE_JOIN_AUTHORITY.resumeStatus=async()=>({state:'awaiting-artifact',sourceTrustExpiresAt:null,resumeAvailable:false});
 env.JOIN_R2_RESTORE_OWNER.status=async(...args)=>{restores++;return restoreStatus(...args)};
 env.JOIN_R2_SOURCE_EVIDENCE.evidence=async()=>{evidenceReads++;return evidence};
 let doneMapping:()=>void;
 const stalledMapping=new Promise<void>(r=>{doneMapping=r});
 env.LOGICAL_MAPPING_CANDIDATES={async summary(){await stalledMapping;return null}};
 const slowStart=performance.now();
 try{
  const response=await f.owner('/v1/nodes');
  assert.equal(response.status,200);
  for(const node of (await response.json()).nodes){
   assert.equal(node.logicalJoins[0].r2Restore,'not-started');
   assert.equal(node.logicalJoins[0].mapping,null);
  }
  assert.equal(restores,1);assert.equal(evidenceReads,1);
  assert.ok(performance.now()-slowStart<9000);
 }finally{delete env.LOGICAL_MAPPING_CANDIDATES;doneMapping!()}
 // A modern private authority reports no permit from its exact claim
 // transaction. If the separate status RPC is stalled, no call is sent at
 // all; one source evidence check still derives the live approval action.
 const legacyResume=env.DATABASE_JOIN_AUTHORITY.resumeStatus;
 let unexpectedStatusReads=0,hintedEvidenceReads=0;
 env.DATABASE_JOIN_AUTHORITY.resumeStatus=async()=>({state:'awaiting-artifact',sourceTrustExpiresAt:null,resumeAvailable:false,restoreNoPermit:true});
 let unblockRestore:()=>void;
 const blockedRestore=new Promise<void>(resolve=>{unblockRestore=resolve});
 env.JOIN_R2_RESTORE_OWNER.status=async()=>{unexpectedStatusReads++;await blockedRestore;return {state:'not-started'}};
 env.JOIN_R2_SOURCE_EVIDENCE.evidence=async()=>{hintedEvidenceReads++;return evidence};
 let unblockMapping:()=>void;
 const blockedMapping=new Promise<void>(resolve=>{unblockMapping=resolve});
 env.LOGICAL_MAPPING_CANDIDATES={async summary(){await blockedMapping;return null}};
 try{
  const response=await f.owner('/v1/nodes');
  assert.equal(response.status,200);
  const rows=await response.json();
  for(const node of rows.nodes){
   assert.equal(node.logicalJoins[0].r2Restore,'not-started');
   assert.equal(node.logicalJoins[0].restoreNoPermit,undefined);
  }
  assert.equal(unexpectedStatusReads,0);
  assert.equal(hintedEvidenceReads,1);
  assert.equal((await f.call('/v1/nodes')).status,401);
 }finally{unblockRestore!();unblockMapping!();delete env.LOGICAL_MAPPING_CANDIDATES}
 // Existing exact row observation may explain an unavailable status but
 // cannot bypass the private status check or supply renewal scope.
 env.DATABASE_JOIN_AUTHORITY.resumeStatus=async()=>({state:'awaiting-artifact',sourceTrustExpiresAt:null,resumeAvailable:false,restoreNoPermit:true,restoreRowObservation:'recorded-expired'});
 let recordedReads=0;
 env.JOIN_R2_RESTORE_OWNER.status=async()=>{recordedReads++;throw Error('PRIVATE_FIXTURE_DO_NOT_FORWARD')};
 for(const node of (await (await f.owner('/v1/nodes')).json()).nodes){
  assert.equal(node.logicalJoins[0].r2Restore,'restore-evidence-unavailable');
  assert.equal(node.logicalJoins[0].r2RestoreRowObservation,'recorded-expired');
  assert.equal(node.logicalJoins[0].renewalScope,undefined);
 }
 assert.equal(recordedReads,1);
 env.DATABASE_JOIN_AUTHORITY.resumeStatus=async()=>({state:'awaiting-artifact',sourceTrustExpiresAt:null,resumeAvailable:false,restoreRowObservation:'PRIVATE_FIXTURE_DO_NOT_FORWARD'});
 for(const node of (await (await f.owner('/v1/nodes')).json()).nodes)assert.equal(node.logicalJoins[0].r2RestoreRowObservation,undefined);
 env.DATABASE_JOIN_AUTHORITY.resumeStatus=async()=>({state:'awaiting-artifact',sourceTrustExpiresAt:null,resumeAvailable:false,restoreRowObservation:'recorded-expired'});
 env.JOIN_R2_RESTORE_OWNER.status=async()=>({state:'resume-required',renewalScope:{private:'PRIVATE_FIXTURE_DO_NOT_FORWARD'}});
 for(const node of (await (await f.owner('/v1/nodes')).json()).nodes){
  assert.equal(node.logicalJoins[0].r2Restore,'resume-required');
  assert.equal(node.logicalJoins[0].r2RestoreRowObservation,undefined);
  assert.equal(node.logicalJoins[0].renewalScope,undefined);
 }
 // A non-literal hint cannot suppress the bounded legacy status lookup.
 let fallbackReads=0;
 env.DATABASE_JOIN_AUTHORITY.resumeStatus=async()=>({state:'awaiting-artifact',sourceTrustExpiresAt:null,resumeAvailable:false,restoreNoPermit:'true'});
 env.JOIN_R2_RESTORE_OWNER.status=async()=>{fallbackReads++;return {state:'not-started'}};
 assert.equal((await (await f.owner('/v1/nodes')).json()).nodes[0].logicalJoins[0].r2Restore,'not-started');
 assert.equal(fallbackReads,1);
 // An authority refusal or revoked claim cannot expose the observation.
 env.DATABASE_JOIN_AUTHORITY.resumeStatus=async()=>{throw Error('unavailable')};
 for(const node of (await (await f.owner('/v1/nodes')).json()).nodes)assert.equal(node.logicalJoins[0].r2Restore,undefined);
 assert.equal(fallbackReads,1);
 env.DATABASE_JOIN_AUTHORITY.resumeStatus=legacyResume;
 env.JOIN_R2_RESTORE_OWNER.status=restoreStatus;
 // Missing private resume observation cannot derive a restore action.
 const resumeStatus=env.DATABASE_JOIN_AUTHORITY.resumeStatus;
 delete env.DATABASE_JOIN_AUTHORITY.resumeStatus;
 for(const node of (await (await f.owner('/v1/nodes')).json()).nodes){
  assert.equal(node.logicalJoins[0].state,'status-unavailable');
  assert.equal(node.logicalJoins[0].r2Restore,undefined);
  assert.equal(node.logicalJoins[0].resumeAvailable,false);
 }
 env.DATABASE_JOIN_AUTHORITY.resumeStatus=resumeStatus;
 // Revoke the source between the first snapshot and the last private RPC.
 // Neither the stale origin nor action may survive into the owner response.
 const sourceRow=store.get('node:'+source);
 env.GATE_WICK_ADMIN_ORIGINS=JSON.stringify({[source]:'https://wick.example.test'});
 env.LOGICAL_MAPPING_CANDIDATES={async summary(){store.put('node:'+source,{...sourceRow,revokedAt:f.options.now()});return null}};
 const revokedRows=(await (await f.owner('/v1/nodes')).json()).nodes;
 assert.ok(!revokedRows.some(n=>n.id===source&&n.wickAdminOrigin));
 for(const node of revokedRows)if(node.logicalJoins?.length)assert.equal(node.logicalJoins[0].state,'status-unavailable');
 store.put('node:'+source,sourceRow);delete env.LOGICAL_MAPPING_CANDIDATES;
 const nonce='N'.repeat(43),headers={'cf-access-jwt-assertion':'owner-fixture'};
 let challengeIntent:any;
 env.JOIN_INVITATION_APPROVAL={async begin(i){challengeIntent=i;return {nonce,options:{fixture:true}}}};
 env.JOIN_R2_RESTORE_OWNER.approve=async(i)=>{assert.deepEqual(i,challengeIntent);return {status:'approved'}};
 const challenge=()=>f.owner('/v1/join-r2/challenge',{recipientNode:recipient},headers);
 const accept=async(q)=>f.owner('/v1/join-r2/approve',{recipientNode:recipient,expiresAt:q.expiresAt,nonce,assertion:{fixture:true}},headers);
 env.GATE_WORKSPACE_RECOVERY_RELEASE_ENABLED='false';
 const original=await challenge();assert.equal(original.status,200);const sourceIntent=(await original.json()).intent;
 assert.equal(Object.hasOwn(sourceIntent,'workspaceRecoveryFingerprint'),false);
 const {expiresAt:_,...sourceScope}=sourceIntent;
 // Expired, exact claimed prior scope: a stalled legacy status lookup must
 // not prevent the one bounded current evidence check. Old code times out.
 const currentResume=env.DATABASE_JOIN_AUTHORITY.resumeStatus;
 const currentStatus=env.JOIN_R2_RESTORE_OWNER.status;
 const currentEvidence=env.JOIN_R2_SOURCE_EVIDENCE.evidence;
 f.advance(4*60*60_000+1);
 let legacyReads=0,releaseLegacy:()=>void;
 const legacyWait=new Promise<void>(resolve=>{releaseLegacy=resolve});
 let provideCandidate=false,provideEvidence=false;
 let modernEvidence:unknown;
 const exactEvidence={workspace:evidence.workspace,sourceNode:evidence.sourceNode,dataset:evidence.dataset,
  graphId:evidence.graphId,manifestDigest:evidence.manifestDigest,receiptDigest:evidence.receiptDigest,
  generation:evidence.generation,keyEpoch:evidence.keyEpoch,policyEpoch:evidence.policyEpoch,
  recoveryFingerprint:evidence.recoveryFingerprint,workspaceRecoveryFingerprint:evidence.workspaceRecoveryFingerprint,
  workspaceRecoveryEnvelopeSHA256:evidence.workspaceRecoveryEnvelopeSHA256,workspaceRecoveryKeyId:evidence.workspaceRecoveryKeyId};
 modernEvidence=exactEvidence;
 env.DATABASE_JOIN_AUTHORITY.resumeStatus=async()=>({
  state:'awaiting-artifact',sourceTrustExpiresAt:null,resumeAvailable:false,
  restoreRowObservation:'recorded-expired',
  ...(provideCandidate?{restoreRenewalCandidate:Object.fromEntries(Object.entries(sourceScope).reverse())}:{}),
  ...(provideEvidence?{restoreSourceEvidence:modernEvidence}:{}),
 });
 env.JOIN_R2_SOURCE_EVIDENCE.evidence=async()=>{await new Promise(resolve=>setTimeout(resolve,200));return evidence};
 env.JOIN_R2_RESTORE_OWNER.status=async()=>{legacyReads++;await legacyWait;return {state:'resume-required',renewalScope:sourceScope}};
 try{
  // Same expired row and blocked second status on both reads.
  // Legacy response exhausts its shared deadline; candidate wins with
  // a bounded, delayed, fresh source evidence read.
  for(const node of (await (await f.owner('/v1/nodes')).json()).nodes){
   assert.equal(node.logicalJoins[0].r2Restore,'restore-evidence-unavailable');
   assert.equal(node.logicalJoins[0].r2RestoreReason,'restore-status-timeout');
  }
  assert.equal(legacyReads,1);
  provideCandidate=true;
  for(const node of (await (await f.owner('/v1/nodes')).json()).nodes){
   assert.equal(node.logicalJoins[0].r2Restore,'resume-required');
   assert.equal(node.logicalJoins[0].renewalScope,undefined);
   assert.equal(node.logicalJoins[0].restoreRenewalCandidate,undefined);
  }
  assert.equal(legacyReads,1);
  const policy=evidence.policyEpoch;
  evidence.policyEpoch=policy+1;
  for(const node of (await (await f.owner('/v1/nodes')).json()).nodes){
   assert.equal(node.logicalJoins[0].r2Restore,'restore-evidence-unavailable');
   assert.equal(node.logicalJoins[0].r2RestoreReason,'restore-intent-invalid');
  }
  evidence.policyEpoch=policy;
  // A modern same-claim source observation must not call the second slow
  // evidence provider at all. No extra action on stale/malformed evidence.
  provideEvidence=true;
  let duplicateCalls=0;
  env.JOIN_R2_SOURCE_EVIDENCE.evidence=async()=>{duplicateCalls++;await legacyWait;return evidence};
  for(const node of (await (await f.owner('/v1/nodes')).json()).nodes){
   assert.equal(node.logicalJoins[0].r2Restore,'resume-required');
   assert.equal(node.logicalJoins[0].restoreSourceEvidence,undefined);
  }
  assert.equal(duplicateCalls,0);
  for(const bad of [null,{...exactEvidence,policyEpoch:policy+1},{...exactEvidence,receiptDigest:'0'.repeat(64)},
    {...exactEvidence,workspaceRecoveryEnvelopeSHA256:undefined},{...exactEvidence,workspaceRecoveryFingerprint:exactEvidence.recoveryFingerprint},
    {...exactEvidence,extra:'PRIVATE_EVIDENCE'}]){
   modernEvidence=bad;
   for(const node of (await (await f.owner('/v1/nodes')).json()).nodes)
    assert.equal(node.logicalJoins[0].r2Restore,'restore-evidence-unavailable');
  }
  assert.equal(duplicateCalls,0);
 }finally{
  releaseLegacy!();
  env.DATABASE_JOIN_AUTHORITY.resumeStatus=currentResume;
  env.JOIN_R2_RESTORE_OWNER.status=currentStatus;
  env.JOIN_R2_SOURCE_EVIDENCE.evidence=currentEvidence;
 }

 status={state:'resume-required',renewalScope:Object.fromEntries(Object.entries(sourceScope).reverse())};
 const beforeToggle=await challenge();assert.equal(beforeToggle.status,200);
 env.GATE_WORKSPACE_RECOVERY_RELEASE_ENABLED='true';
 const resumed=await challenge();assert.equal(resumed.status,200);const renewed=await resumed.json();
 assert.deepEqual(renewed.intent,{...sourceScope,expiresAt:renewed.expiresAt});assert.equal((await accept(renewed)).status,200);
 for(const row of (await (await f.owner('/v1/nodes')).json()).nodes)assert.equal(row.logicalJoins[0].renewalScope,undefined);
 status={state:'resume-required'};assert.equal((await challenge()).status,409);
 status={state:'resume-required',renewalScope:{...sourceScope,policyEpoch:9}};assert.equal((await challenge()).status,409);
 status={state:'expired-or-revoked'};assert.equal((await challenge()).status,409);
 status={state:'not-started'};
 const fresh=await challenge();assert.equal(fresh.status,200);const freshIntent=(await fresh.json()).intent;
 assert.equal(freshIntent.workspaceRecoveryFingerprint,evidence.workspaceRecoveryFingerprint);
 const {expiresAt:__,...workspaceScope}=freshIntent;
 status={state:'resume-required',renewalScope:workspaceScope};
 env.GATE_WORKSPACE_RECOVERY_RELEASE_ENABLED='false';assert.equal((await challenge()).status,409);
 env.GATE_WORKSPACE_RECOVERY_RELEASE_ENABLED='true';assert.equal((await challenge()).status,200);
 status={state:'not-started'};
 const workspaceFingerprint=evidence.workspaceRecoveryFingerprint;delete evidence.workspaceRecoveryFingerprint;
 assert.equal((await challenge()).status,409);evidence.workspaceRecoveryFingerprint=workspaceFingerprint;
 status={state:'resume-required',renewalScope:sourceScope};
 store.put('node:'+source,{...live(source),revokedAt:f.options.now()});assert.equal((await challenge()).status,409);
 store.put('node:'+source,live(source));status={state:'not-started'};
 // An owner may distinguish exact pinned evidence mismatch from a private
 // timeout without exposing any digest, exception, key, or new grant method.
 async function assertRestoreUnavailable(reason:string){
  const res=await f.owner('/v1/nodes');
  assert.equal(res.status,200);
  const rows=await res.json();
  assert.equal(JSON.stringify(rows).includes('PRIVATE_EVIDENCE_EXCEPTION'),false);
  for(const node of rows.nodes){
   assert.equal(node.logicalJoins[0].r2Restore,'restore-evidence-unavailable');
   assert.equal(node.logicalJoins[0].r2RestoreReason,reason);
   assert.equal(node.logicalJoins[0].recoveryIdentity,undefined);
  }
 }
 evidence.manifestDigest='0'.repeat(64);
 await assertRestoreUnavailable('source-evidence-mismatch');
 evidence.manifestDigest=decision.manifestDigest;
 const priorKey=evidence.workspaceRecoveryKeyId;
 evidence.workspaceRecoveryKeyId='invalid key';
 await assertRestoreUnavailable('restore-intent-invalid');
 evidence.workspaceRecoveryKeyId=priorKey;
 env.JOIN_R2_SOURCE_EVIDENCE.evidence=async()=>{throw Error('PRIVATE_EVIDENCE_EXCEPTION')};
 await assertRestoreUnavailable('source-evidence-unavailable');
 let resolveEvidence:()=>void;
 const blockedEvidence=new Promise<void>(resolve=>{resolveEvidence=resolve});
 env.JOIN_R2_SOURCE_EVIDENCE.evidence=async()=>{await blockedEvidence;return evidence};
 const evidenceStart=performance.now();
 try{
  await assertRestoreUnavailable('source-evidence-timeout');
  assert.ok(performance.now()-evidenceStart<9000);
 }finally{resolveEvidence!()}
 env.JOIN_R2_SOURCE_EVIDENCE.evidence=async()=>evidence;
 env.JOIN_R2_RESTORE_OWNER.status=async()=>{throw Error('PRIVATE_EVIDENCE_EXCEPTION')};
 await assertRestoreUnavailable('restore-status-unavailable');
 env.JOIN_R2_RESTORE_OWNER.status=restoreStatus;
 for(const node of (await (await f.owner('/v1/nodes')).json()).nodes){
  assert.equal(node.logicalJoins[0].r2Restore,'not-started');
  assert.equal(node.logicalJoins[0].r2RestoreReason,undefined);
 }
});


test('proof-bound native runtime observations do not enable legacy Sync Now or assert a match', async () => {
  const f=await testFixture({NODE_REQUEST_AUTH:'proof-v1',GATE_MACHINE_INGRESS_ENABLED:'true',GATE_MACHINE_ORIGIN:addr,GATE_DELTA_SYNC_REQUESTS:'false'});
  f.options.machineHeartbeat=true;
  const {ticket}=await f.createPair();
  const {node,token:bearer}=await (await f.enroll(ticket)).json();
  const path='/v1/nodes/'+node.id+'/heartbeat';
  const observation={physicalDelta:'off',r2Restore:'waiting-scratch',logicalSync:'waiting-restore'};
  const send=async(seq,body,sign=true)=>{
    const data=await deviceProofInput(f.env.WORKSPACE_ID,node.id,'POST',path,String(seq),await digest(bearer),new TextEncoder().encode(JSON.stringify(body)));
    const proof=encode(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},f.deviceKeys.privateKey,data)));
    return f.call(path,body,{authorization:'Bearer '+bearer,'x-wick-sequence':String(seq),...(sign?{'x-wick-device-proof':proof}:{})});
  }
  assert.equal((await send(1,{version:'fixture',nativeRuntime:observation},false)).status,401);
  assert.equal((await send(2,{version:'fixture',nativeRuntime:{...observation,extra:'not permitted'}})).status,400);
  assert.equal((await send(3,{version:'fixture',nativeRuntime:observation})).status,200);
  const read=async()=> (await (await f.owner('/v1/nodes')).json()).nodes[0];
  assert.deepEqual((await read()).nativeRuntime,{...observation,observedAt:f.options.now()});
  assert.equal((await read()).syncNow.status,'unavailable');
  assert.equal((await read()).logicalJoins,undefined);
  const observedAt=(await read()).nativeRuntime.observedAt;
  f.advance(360000);
  assert.equal((await send(4,{version:'fixture'})).status,200);
  assert.equal((await read()).nativeRuntime.observedAt,observedAt);
  // A non-machine endpoint may not publish even well-formed observations.
  f.options.machineHeartbeat=false;
  assert.equal((await send(5,{version:'fixture',nativeRuntime:observation})).status,400);
});


test('owner device links require exact deployment pins and never leak on machine responses',async()=>{
 const f=await testFixture(),env=f.env as any;
 const {ticket}=await f.createPair();const enrolled=await (await f.enroll(ticket)).json();
 const id=enrolled.node.id;
 const link='https://wick.example.test';
 env.GATE_WICK_ADMIN_ORIGINS=JSON.stringify({[id]:link});
 const owner=await (await f.owner('/v1/nodes')).json();
 assert.equal(owner.nodes[0].wickAdminOrigin,link);
 assert.equal((await f.call('/v1/nodes')).status,401);
 for(const invalid of ['http://wick.example.test','https://wick.example.test/','https://wick.example.test:8443','https://user@wick.example.test','https://wick.example.test/path','https://wick.example.test?x=1','https://wick.example.test#x','https://127.0.0.1','https://wick.local',origin]){
  env.GATE_WICK_ADMIN_ORIGINS=JSON.stringify({[id]:invalid});
  assert.equal((await (await f.owner('/v1/nodes')).json()).nodes[0].wickAdminOrigin,undefined);
 }
 env.GATE_WICK_ADMIN_ORIGINS=JSON.stringify({'unknown-node':link});
 assert.equal((await (await f.owner('/v1/nodes')).json()).nodes[0].wickAdminOrigin,undefined);
 env.GATE_WICK_ADMIN_ORIGINS=JSON.stringify({[id]:link});
 const revoked=f.storeRef().get('node:'+id);f.storeRef().put('node:'+id,{...revoked,revokedAt:f.options.now()});
 const rows=(await (await f.owner('/v1/nodes')).json()).nodes;
 assert.ok(!rows.some(n=>n.id===id&&n.wickAdminOrigin));
});

test('successor owner action changes only active exact same-node claim, preserves old history, no pairing or duplicate passkey',
  async () => {
  const f = await testFixture({ NODE_REQUEST_AUTH: 'proof-v1' }),
    store = f.storeRef(),
    env = f.env as any,
    H = (c: string) => c.repeat(64),
    source = 'kilo',
    node = 'light',
    graphId = H('a'),
    at = f.options.now!()
  const { signJoinSuccessor, successorIssue } = await import('../src/join-successor.ts')
  const keys = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, [
    'sign',
    'verify',
  ])
  const old = {
      workspace: env.WORKSPACE_ID,
      sourceNode: source,
      dataset: 'all',
      strategy: 'logical-merge' as const,
      manifestDigest: H('1'),
      receiptDigest: H('2'),
      generation: 1,
      keyEpoch: 1,
      graphId,
      ticketHash: token(),
      expiresAt: at - 1,
      signature: encode(crypto.getRandomValues(new Uint8Array(64))),
    },
    r = {
      nodeId: node,
      fingerprint: token(),
      recoveryFingerprint: H('3'),
      recoveryPublic: 'fixture',
    }
  const live = (id: string, fp: string) => ({
    id,
    label: id,
    platform: 'linux',
    fingerprint: fp,
    createdAt: at - 1000,
    lastSeen: at,
    revokedAt: null,
    version: null,
    requiresDeviceProof: true,
  })
  store.put('node:' + source, live(source, token()))
  store.put('node:' + node, live(node, r.fingerprint))
  const pending = {
    decision: old,
    enrolledNodeId: node,
    enrolledFingerprint: r.fingerprint,
    recipient: r,
    state: 'awaiting-artifact',
  }
  store.put('database-join:' + node, pending)
  const evidence = {
    workspace: old.workspace,
    sourceNode: source,
    dataset: 'all',
    graphId,
    manifestDigest: H('4'),
    receiptDigest: H('5'),
    generation: 1,
    keyEpoch: 3,
    policyEpoch: 3,
    recoveryFingerprint: H('6'),
    workspaceRecoveryFingerprint: H('7'),
    workspaceRecoveryEnvelopeSHA256: H('8'),
    workspaceRecoveryKeyId: 'rb-data-' + H('9'),
  }
  let approvals = 0,
    issued = 0,
    intent: any,
    recovered: any = null
  Object.assign(env, {
    GATE_REBASELINE_OWNER_SETUP_ENABLED: 'true',
    REBASELINE_SOURCE_NODE_ID: source,
    REBASELINE_VALIDATOR_NODE_ID: node,
    GATE_WORKSPACE_RECOVERY_RELEASE_ENABLED: 'true',
    GATE_DATABASE_JOIN_ENABLED: 'true',
    GATE_JOIN_CHALLENGE_INGRESS_ENABLED: 'true',
    ENROLLED_SYNC_CHUNK_IDENTITY: 'true',
    SYNC_AUTHORITY_GRAPH_ID: graphId,
    SYNC_AUTHORITY_STATUS_MODE: 'production',
    GATE_CHUNK_INGRESS_ENABLED: 'true',
    GATE_KEY_ENVELOPE_INGRESS_ENABLED: 'true',
    GATE_JOIN_PASSKEY_REQUIRED: 'true',
    JOIN_REVOKER: { revokeNode() {} },
    DATABASE_JOIN_CHALLENGE: {
      challengeSource() {},
      challengeRecipient() {},
      offerChallenge() {},
      answerChallenge() {},
    },
    CHUNK_COORDINATOR: {},
    CHUNK_RECIPIENT_COORDINATOR: {},
    KEY_ENVELOPE_PUBLISHER: {},
    KEY_ENVELOPE_RECIPIENT: {},
    JOIN_INVITATION_APPROVAL: {
      async begin(i, label) {
        approvals++
        intent = i
        assert.equal(label, 'Review current backup restore')
        return { nonce: token(), options: { challenge: 'fixture' } }
      },
    },
    DATABASE_JOIN_AUTHORITY: {
      readiness() {},
      issue() {
        throw Error('must not pair')
      },
      queueJoin() {},
      async successorCandidate(d, x) {
        assert.deepEqual(d, old)
        assert.deepEqual(x, r)
        return evidence
      },
      async recoverSuccessor() {
        return recovered
      },
      async issueSuccessor(i, d, x, p) {
        issued++
        assert.deepEqual(i, intent)
        assert.deepEqual(d, old)
        assert.deepEqual(x, r)
        assert.equal(p.joinPasskey.label, 'Review current backup restore')
        const decision = {
          ...successorIssue(i),
          manifestDigest: i.manifestDigest,
          receiptDigest: i.receiptDigest,
          generation: 1,
          keyEpoch: i.keyEpoch,
          signature: encode(crypto.getRandomValues(new Uint8Array(64))),
        }
        return signJoinSuccessor(i, decision, keys.privateKey, at)
      },
    },
  })
  const headers = { 'cf-access-jwt-assertion': 'fixture-verified-owner' }
  assert.equal(
    (await f.owner('/v1/pairings/challenge', { successorNode: source }, headers)).status,
    409,
  )
  const c = await (await f.owner('/v1/pairings/challenge', { successorNode: node }, headers)).json()
  assert.equal(c.manifestDigest, evidence.manifestDigest)
  assert.equal(c.ticket, undefined)
  assert.equal(approvals, 1)
  assert.equal(
    (
      await f.owner(
        '/v1/pairings',
        {
          mode: 'successor',
          successorNode: node,
          expiresAt: c.expiresAt,
          nonce: token(),
          assertion: { fixture: true },
        },
        headers,
      )
    ).status,
    409,
  )
  assert.equal(issued, 0)
  const committed = await f.owner(
    '/v1/pairings',
    {
      mode: 'successor',
      successorNode: node,
      expiresAt: c.expiresAt,
      nonce: c.nonce,
      assertion: { fixture: true },
    },
    headers,
  )
  assert.equal(committed.status, 200)
  assert.deepEqual(await committed.json(), { status: 'awaiting-recovery-proof', nodeId: node })
  assert.equal(issued, 1)
  assert.deepEqual(store.get('database-join-history:' + node + ':' + old.ticketHash), pending)
  assert.equal((store.get('database-join:' + node) as any).recipient.fingerprint, r.fingerprint)
  assert.equal(store.list('node:', 10).length, 2)
  assert.equal(store.list('pairing:', 10).length, 0)
  assert.equal(
    (await f.owner('/v1/pairings/challenge', { successorNode: node }, headers)).status,
    409,
  )
  assert.equal(approvals, 1)
})

test("positive liveness cache: only live is remembered, for a bounded TTL",async()=>{
 const {cachedLive,rememberLive,LIVE_CACHE_MS}=await import("../src/live-cache.ts");
 const t0=1_000_000;
 assert.equal(cachedLive("ws\0node-live",t0),false);
 rememberLive("ws\0node-live",t0);
 assert.equal(cachedLive("ws\0node-live",t0+LIVE_CACHE_MS-1),true);
 assert.equal(cachedLive("ws\0node-live",t0+LIVE_CACHE_MS),false);
 assert.equal(cachedLive("ws\0node-live",t0+1),false,"expired entries are dropped, not revived");
});

test("validator identity cache: one DO read per TTL, concurrent callers share it, denials never cached",async()=>{
 const {cachedIdentity,LIVE_CACHE_MS}=await import("../src/live-cache.ts");
 const t0=2_000_000;let reads=0;
 const live=async()=>{reads++;return {nodeId:"n",live:true};};
 const all=await Promise.all(Array.from({length:15},()=>cachedIdentity("k-live",live,t0)));
 assert.equal(reads,1);assert.ok(all.every(v=>(v as any).live===true));
 await cachedIdentity("k-live",live,t0+LIVE_CACHE_MS-1);assert.equal(reads,1);
 await cachedIdentity("k-live",live,t0+LIVE_CACHE_MS);assert.equal(reads,2,"expired entry reloads");
 let denied=0;const deny=async()=>{denied++;return null;};
 assert.equal(await cachedIdentity("k-deny",deny,t0),null);
 assert.equal(await cachedIdentity("k-deny",deny,t0+1),null);
 assert.equal(denied,2,"a denial is never cached");
 let thrown=0;const boom=async()=>{thrown++;throw new Error("registry down");};
 await assert.rejects(cachedIdentity("k-err",boom,t0),{message:"registry down"});
 await assert.rejects(cachedIdentity("k-err",boom,t0+1),{message:"registry down"});
 assert.equal(thrown,2);
});

test('backup v2 and two-way changes refuse a revoked device before any presign or commit', async () => {
  const f = await testFixture({NODE_REQUEST_AUTH:'proof-v1'})
  const {ticket} = await f.createPair()
  const {node, token: bearer} = await (await f.enroll(ticket)).json()
  let seq = 0
  const signed = async (path, body) => {
    seq++
    const input = await deviceProofInput(f.env.WORKSPACE_ID, node.id, 'POST', path, String(seq), await digest(bearer), new TextEncoder().encode(JSON.stringify(body)))
    const proof = encode(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'}, f.deviceKeys.privateKey, input)))
    return f.call(path, body, {authorization:'Bearer '+bearer, 'x-wick-sequence':String(seq), 'x-wick-device-proof':proof})
  }
  const paths = ['/v1/nodes/'+node.id+'/backup-v2/presign-put', '/v1/nodes/'+node.id+'/backup-v2/complete',
    '/v1/nodes/'+node.id+'/changes/presign-put', '/v1/nodes/'+node.id+'/changes/commit']
  // Enrolled: authentication passes and storage reports it is not configured.
  for (const path of paths) {
    const live = await signed(path, {})
    assert.notEqual(live.status, 401, path)
  }
  assert.equal((await f.owner('/v1/nodes/'+node.id+'/revoke', {})).status, 200)
  for (const path of paths) {
    const denied = await signed(path, {size: 1, sha256: 'a'.repeat(64)})
    assert.equal(denied.status, 401, path)
    assert.equal((await denied.json()).error, 'invalid_node', path)
  }
})
