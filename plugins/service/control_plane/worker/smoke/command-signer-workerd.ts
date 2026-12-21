import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { writeModule } from '../../tools/worker-module.ts'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { bytes, digest, encode, enrollmentInput, signingInput } from '../src/auth.ts'

const team = 'https://fixture.cloudflareaccess.com'
const origin = 'https://dashboard.example'
const workspace = 'signer-fixture'
const [access, signer, device] = await Promise.all([
  crypto.subtle.generateKey({ name: 'RSASSA-PKCS1-v1_5', modulusLength: 2048,
    publicExponent: new Uint8Array([1, 0, 1]), hash: 'SHA-256' }, true, ['sign', 'verify']),
  ...Array.from({ length: 2 }, () => crypto.subtle.generateKey(
    { name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify'])),
])
const publicAccess = { ...await crypto.subtle.exportKey('jwk', access.publicKey), kid: 'synthetic' }
const encodeJSON = (value) => encode(new TextEncoder().encode(JSON.stringify(value)))
const common = { WORKSPACE_ID: workspace, ACCESS_TEAM_URL: team, ACCESS_AUDIENCE: 'fixture-app',
  ACCESS_OWNER_SUB: 'fixture-owner', DASHBOARD_ORIGIN: origin }
const q = JSON.stringify
const textBindings = (values) => Object.entries(values).map(([name, value]) => `(name=${q(name)},text=${q(value)})`)
const modules = (...names) => names.map((name) => `(name=${q(name)},esModule=embed ${q(name)})`).join(',')
const date = '2026-12-17'
assert.match(date, /^\d{4}-\d{2}-\d{2}$/)
const missingBinding = process.argv.includes('--missing-binding')
const signerJWK = q(await crypto.subtle.exportKey('jwk', signer.privateKey))
const management = [...textBindings(missingBinding ? { ...common, COMMAND_SIGNING_JWK: signerJWK } : common),
  '(name="REGISTRY",durableObjectNamespace=(className="Registry"))',
  ...(missingBinding ? [] : ['(name="COMMAND_SIGNER",service=(name="signer",entrypoint="PrivateCommandSigner"))'])].join(',')
const isolated = textBindings({ ...common, COMMAND_SIGNER_ENABLED: 'true',
  COMMAND_SIGNING_JWK: signerJWK }).join(',')
const port = Number(process.env.WORKERD_SIGNER_TEST_PORT || 18772)
assert.ok(Number.isInteger(port) && port > 1023 && port < 65536)
const config = `
using Workerd=import "/workerd/workerd.capnp";
const config :Workerd.Config=(
  services=[
    (name="management",worker=(compatibilityDate=${q(date)},globalOutbound="fixture",
      modules=[${modules('index.mjs', 'auth.mjs', 'store.mjs', 'device-proof.mjs','revocation.mjs')}],
      bindings=[${management}],durableObjectNamespaces=[(className="Registry",uniqueKey="command-signer-test",enableSql=true)],
      durableObjectStorage=(localDisk="state"))),
    (name="signer",worker=(compatibilityDate=${q(date)},globalOutbound="fixture",
      modules=[${modules('private-command-signer.mjs', 'command-signer.mjs', 'auth.mjs')}],
      bindings=[${isolated}])),
    (name="fixture",worker=(compatibilityDate=${q(date)},modules=[${modules('jwks.mjs')}])),
    (name="state",disk=(path="state",writable=true)),
    (name="front",worker=(compatibilityDate=${q(date)},modules=[${modules('front.mjs')}],
      bindings=[(name="MGMT",service=(name="management")),(name="SIGNER_HTTP",service=(name="signer"))])),
  ], sockets=[(name="http",address="127.0.0.1:${port}",http=(),service="front")]);
`
const dir = await mkdtemp(join(tmpdir(), 'wick-signer-smoke-'))
let child
let exit
try {
  await mkdir(join(dir, 'state'))
  for (const name of ['index.mjs', 'auth.mjs', 'store.mjs', 'device-proof.mjs','revocation.mjs', 'private-command-signer.mjs', 'command-signer.mjs']) {
    await writeModule(new URL('../src/' + name.replace(/\.mjs$/u, '.ts'), import.meta.url), join(dir, name))
  }
  await writeFile(join(dir, 'flow.capnp'), config)
  await writeFile(join(dir, 'jwks.mjs'), `export default { fetch() { return Response.json(${q({ keys: [publicAccess] })}) } }`)
  await writeFile(join(dir, 'front.mjs'), `export default { fetch(req, env) {
    return new URL(req.url).pathname === '/fixture-signer-http' ? env.SIGNER_HTTP.fetch(req) : env.MGMT.fetch(req)
  } }`)
  child = spawn(process.env.WORKERD_BIN || 'workerd', ['serve', 'flow.capnp', 'config'], { cwd: dir })
  exit = once(child, 'close')
  let output = ''
  const ready = new Promise((resolve) => {
    const append = (data) => { output += data; if (output.includes('Listening on')) resolve() }
    child.stdout.on('data', append)
    child.stderr.on('data', append)
  })
  let timer
  try {
    await Promise.race([ready, exit.then(([code]) => { throw new Error(`Workerd exited ${code}: ${output}`) }),
      new Promise((_, reject) => { timer = setTimeout(() => reject(new Error('Workerd failed to start: ' + output)), 6000) })])
  } finally { clearTimeout(timer) }

  async function ownerToken(age) {
    const seconds = Math.floor(Date.now() / 1000)
    const prefix = [encodeJSON({ alg: 'RS256', kid: publicAccess.kid }), encodeJSON({
      iss: team, aud: [common.ACCESS_AUDIENCE], sub: common.ACCESS_OWNER_SUB,
      email: 'synthetic@example.test', type: 'app', iat: seconds - age, exp: seconds + 120,
    })].join('.')
    return prefix + '.' + encode(new Uint8Array(await crypto.subtle.sign(
      'RSASSA-PKCS1-v1_5', access.privateKey, new TextEncoder().encode(prefix))))
  }
  async function request(path, body, jwt) {
    const headers = body === undefined ? {} : { 'content-type': 'application/json' }
    if (jwt) Object.assign(headers, { 'cf-access-jwt-assertion': jwt, origin })
    return fetch('http://127.0.0.1:' + port + path, {
      method: body === undefined ? 'GET' : 'POST', headers,
      body: body === undefined ? undefined : q(body), signal: AbortSignal.timeout(5000),
    })
  }
  const fresh = await ownerToken(0)
  const stale = await ownerToken(61)
  // The primary Registry and signer disagree deliberately on whether a signed
  // but older owner session is sufficient for producing a command signature.
  assert.equal((await request('/v1/nodes', undefined, stale)).status, 200)
  assert.equal((await request('/fixture-signer-http', {}, fresh)).status, 404)

  const publicKey = await crypto.subtle.exportKey('jwk', device.publicKey)
  const { crv, kty, x, y } = publicKey
  const fingerprint = await digest(q({ crv, kty, x, y }))
  const pair = await request('/v1/pairings', { label: 'fixture laptop', fingerprint }, fresh)
  assert.equal(pair.status, 201)
  const { ticket } = await pair.json()
  const platform = 'linux'
  const proof = encode(new Uint8Array(await crypto.subtle.sign({ name: 'ECDSA', hash: 'SHA-256' },
    device.privateKey, enrollmentInput(workspace, ticket, fingerprint, platform))))
  const enrolled = await request('/v1/enroll', { platform, fingerprint, ticket, proof, publicKey })
  assert.equal(enrolled.status, 201)
  const { node } = await enrolled.json()
  const path = '/v1/nodes/' + node.id + '/commands'
  const proposal = { kind: 'connector.pause', connectorId: 'synthetic' }
  // The signer refuses the stale session as owner_reauth: the owner must sign
  // in again (401). Without a signer binding there is nobody to ask (503).
  assert.equal((await request(path, proposal, stale)).status, missingBinding ? 503 : 401)
  const queued = await request(path, proposal, fresh)
  if (missingBinding) {
    assert.equal(queued.status, 503)
    const audit = await request('/v1/audit', undefined, fresh)
    const { events } = await audit.json()
    assert.ok(!events.some((event) => event.operation === 'command.queued'))
    console.log('PASS: default Registry with a stray signing key and no binding cannot queue a command')
  } else {
    assert.equal(queued.status, 201, JSON.stringify(await queued.clone().json()))
    const { command } = await queued.json()
    assert.equal(command.order, 1, 'signer refusal must not increment the accepted order')
    assert.equal(command.nodeId, node.id)
    const verify = (value) => crypto.subtle.verify({ name: 'ECDSA', hash: 'SHA-256' },
      signer.publicKey, bytes(command.signature), signingInput(value))
    assert.equal(await verify(command), true)
    assert.equal(await verify({ ...command, order: 2 }), false)
    console.log('PASS: Registry without a signing key, independent Workerd signer RPC, stale Access denial, signed v2 queue, no public signer route')
  }
} finally {
  if (child) { child.kill(); await exit.catch(() => {}) }
  await rm(dir, { recursive: true, force: true })
}

