import assert from 'node:assert/strict'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { bytes, digest, encode, enrollmentInput, signingInput, token, verifyOwner } from '../src/auth.ts'
import registryWorker,{handle,Registry} from '../src/index.ts'
import { deviceProofInput } from '../src/device-proof.ts'
import { SQLiteStore } from '../src/store.ts'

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


import { parseDeviceBuild, deviceTargets, versionStatus, renderInstallScript, installTokenDenial, newInstallTokenRecord, INSTALL_TEMPLATE, installLLMText } from '../src/device-repair.ts'

test('build report is parsed tolerantly and compared with targets', () => {
  const b = parseDeviceBuild({ coreVersion: '0.1.9', coreCommit: 'abc1234', pluginCommit: 'DEADBEEF', capabilities: ['repair', 'x y', 'repair'], extra: 1 }, 5)
  assert.deepEqual(b, { coreVersion: '0.1.9', coreCommit: 'abc1234', pluginCommit: null, capabilities: ['repair'], observedAt: 5 })
  assert.equal(parseDeviceBuild('nope', 1), null)
  const t = deviceTargets({ TARGET_CORE_REF: 'v0.1.9', TARGET_PLUGIN_REF: 'abc12345', TARGET_REPO: 'https://git.example.test/org/repo.git' } as any)
  assert.deepEqual(t, { coreRef: 'v0.1.9', pluginRef: 'abc12345', repo: 'https://git.example.test/org/repo.git' })
  assert.deepEqual(deviceTargets({ TARGET_CORE_REF: 'main; rm -rf /', TARGET_REPO: 'http://insecure.example.test/x' } as any), { coreRef: null, pluginRef: null, repo: null })
  assert.equal(versionStatus(null, t), 'unsupported')
  assert.equal(versionStatus({ ...b!, pluginCommit: 'abc12345ff' }, t), 'match')
  assert.equal(versionStatus({ ...b!, pluginCommit: 'fff0000' }, t), 'update')
  assert.equal(versionStatus({ ...b!, coreVersion: '0.1.8', pluginCommit: 'abc12345' }, t), 'update')
  assert.equal(versionStatus(b, { coreRef: null, pluginRef: null, repo: null }), 'match')
})

test('install script is a fixed template with validated values only', () => {
  const tok = 'A'.repeat(43), targets = { coreRef: '0.1.9', pluginRef: 'abc1234', repo: 'https://git.example.test/org/repo' }
  const s = renderInstallScript({ gate: 'https://gate.example.test/anything?x=1', token: tok, nodeId: 'node-1', targets })
  assert.ok(s.startsWith('#!/usr/bin/env bash'))
  assert.ok(s.includes("readonly GATE='https://gate.example.test'") && s.includes("readonly CORE_REF='0.1.9'") && s.includes("readonly NODE_ID='node-1'"))
  assert.equal(s.replace(/^readonly [A-Z_]+='[^']*'$/gm, '').replace(/\n+/g, '\n'), INSTALL_TEMPLATE.replace('#@VALUES@', '').replace(/\n+/g, '\n'))
  assert.ok(s.includes('REPAIR FAILED:') && s.includes('--low-resource --swap-mib') && s.includes('integrity:'))
  assert.throws(() => renderInstallScript({ gate: 'http://gate.example.test', token: tok, nodeId: 'n', targets }))
  assert.throws(() => renderInstallScript({ gate: 'https://gate.example.test', token: "x'y", nodeId: 'n', targets }))
  assert.throws(() => renderInstallScript({ gate: 'https://gate.example.test', token: tok, nodeId: "n'; id", targets }))
  assert.throws(() => renderInstallScript({ gate: 'https://gate.example.test', token: tok, nodeId: 'n', targets: { ...targets, coreRef: "$(id)" } }))
  const r = newInstallTokenRecord('n', 0)
  assert.equal(installTokenDenial(r, 1), null)
  assert.equal(installTokenDenial(r, 15 * 60_000 + 1), 'install_token_expired')
  assert.equal(installTokenDenial({ ...r, usedAt: 1 }, 2), 'install_token_used')
  assert.equal(installTokenDenial(null, 2), 'install_token_unknown')
  assert.ok(installLLMText('n', 'curl x | sudo bash', targets, 'update').includes('control_plane doctor'))
})

test('owner install token is hashed, single use, bound to the node; repair and revocation retry deny with reasons', async () => {
  const f = await testFixture()
  const { ticket } = await f.createPair()
  const { node } = await (await f.enroll(ticket)).json()
  const base = '/v1/nodes/' + node.id
  const created = await f.owner(base + '/install-token', {})
  assert.equal(created.status, 201)
  const out = await created.json()
  const secret = /\/install\/([A-Za-z0-9_-]{43}) \| sudo bash$/.exec(out.command)![1]!
  assert.equal(out.versionStatus, 'unsupported')
  assert.ok(out.llm.includes(out.command))
  const stored = f.storeRef().list('install-token:', 10)
  assert.equal(stored.length, 1)
  assert.ok(!JSON.stringify(stored).includes(secret))
  assert.equal(stored[0][0], 'install-token:' + await digest(secret))
  assert.equal((await f.call('/install/' + secret + '/report', { state: 'started' })).status, 409)
  const script = await f.call('/install/' + secret)
  assert.equal(script.status, 200)
  assert.match(script.headers.get('x-wick-script-sha256')!, /^[0-9a-f]{64}$/)
  assert.ok((await script.text()).includes("readonly NODE_ID='" + node.id + "'"))
  const again = await f.call('/install/' + secret)
  assert.equal(again.status, 410)
  assert.deepEqual(await again.json(), { error: 'install_token_used' })
  assert.equal((await f.call('/install/' + 'B'.repeat(43))).status, 404)
  assert.equal((await f.call('/install/' + secret + '/report', { state: 'bogus' })).status, 400)
  assert.equal((await f.call('/install/' + secret + '/report', { state: 'completed' })).status, 200)
  f.advance(3 * 60 * 60_000)
  assert.deepEqual(await (await f.call('/install/' + secret + '/report', { state: 'completed' })).json(), { error: 'install_report_expired' })
  const expired = await (await f.owner(base + '/install-token', {})).json()
  f.advance(16 * 60_000)
  assert.deepEqual(await (await f.call('/install/' + /\/install\/([A-Za-z0-9_-]{43})/.exec(expired.command)![1])).json(), { error: 'install_token_expired' })
  assert.deepEqual(await (await f.owner(base + '/repair', {})).json(), { error: 'repair_not_supported' })
  f.storeRef().atomic((tx) => { const n = tx.get('node:' + node.id); n.build = { coreVersion: '1', coreCommit: null, pluginCommit: null, capabilities: ['repair'], observedAt: 1 }; n.lastSeen = null; tx.put('node:' + node.id, n) })
  assert.deepEqual(await (await f.owner(base + '/repair', {})).json(), { error: 'node_offline' })
  const list = await (await f.owner('/v1/nodes')).json()
  assert.equal(list.nodes[0].versionStatus, 'match')
  assert.equal(list.nodes[0].repairSupported, true)
  assert.deepEqual(await (await f.owner(base + '/revocation/retry', {})).json(), { error: 'revocation_unavailable' })
  assert.equal((await f.owner('/v1/nodes/' + node.id + '/revoke', {})).status, 200)
  assert.deepEqual(await (await f.owner(base + '/revocation/retry', {})).json(), { error: 'revocation_not_pending' })
  assert.equal((await f.owner(base + '/install-token', {}, { origin: 'https://other.example' })).status, 403)
  const { events } = await (await f.owner('/v1/audit')).json()
  assert.ok(events.some((e) => e.operation === 'device.install_script_served'))
  assert.ok(!JSON.stringify(events).includes(secret))
})

test('owner ingress passes only the exact install paths without an owner session', async () => {
  const { makeOwnerIngress } = await import('../src/owner-ingress.ts')
  const hits: string[] = []
  const gate = makeOwnerIngress({}, 'fixture', async () => false, { fetch(req: Request) { hits.push(new URL(req.url).pathname); return Response.json({ ok: true }) } })
  const env: any = { DASHBOARD_ORIGIN: origin }
  const tok = 'C'.repeat(43)
  assert.equal((await gate.fetch(new Request(origin + '/install/' + tok), env)).status, 200)
  assert.equal((await gate.fetch(new Request(origin + '/install/' + tok + '/report', { method: 'POST', body: '{}' }), env)).status, 200)
  assert.equal((await gate.fetch(new Request(origin + '/install/' + tok + '?x=1'), env)).status, 404)
  assert.equal((await gate.fetch(new Request(origin + '/install/short'), env)).status, 404)
  assert.equal((await gate.fetch(new Request(origin + '/install/' + tok, { method: 'POST' }), env)).status, 404)
  for (const action of ['install-token', 'repair', 'revocation/retry'])
    assert.equal((await gate.fetch(new Request(origin + '/v1/nodes/n/' + action, { method: 'POST' }), env)).status, 403)
  assert.deepEqual(hits, ['/install/' + tok, '/install/' + tok + '/report'])
})
