import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { test } from 'node:test'
import { bytes, encode, SignerRefused, signingInput, signRegistryCommand } from '../src/auth.mjs'
import { signPrivateCommand } from '../src/command-signer.mjs'

const origin = 'https://dashboard.example'
const team = 'https://tenant.cloudflareaccess.com'
const now = 1_765_000_000_000
const issued = now / 1000
const utf8 = new TextEncoder()
const P256 = { name: 'ECDSA', namedCurve: 'P-256' }
const signer = { name: 'ECDSA', hash: 'SHA-256' }
const access = { name: 'RSASSA-PKCS1-v1_5', modulusLength: 2048,
  publicExponent: new Uint8Array([1, 0, 1]), hash: 'SHA-256' }
const command = {
  id: '220577ed-d239-4f6e-b3ac-6e6a7aae10c2',
  workspace: 'workspace', nodeId: 'node123', kind: 'connector.configure', connectorId: 'demo-connector',
  revision: 'v1', issuedAt: now, expiresAt: now + 120_000, order: 1,
}

async function fixture() {
  const [device, accessKeys] = await Promise.all([
    crypto.subtle.generateKey(P256, true, ['sign', 'verify']),
    crypto.subtle.generateKey(access, true, ['sign', 'verify']),
  ])
  const jwk = { ...await crypto.subtle.exportKey('jwk', accessKeys.publicKey), kid: 'fixture' }
  const env = {
    ACCESS_TEAM_URL: team, ACCESS_OWNER_SUB: 'test-owner', ACCESS_AUDIENCE: 'dashboard',
    DASHBOARD_ORIGIN: origin, WORKSPACE_ID: command.workspace, COMMAND_SIGNER_ENABLED: 'true',
    COMMAND_SIGNING_JWK: JSON.stringify(await crypto.subtle.exportKey('jwk', device.privateKey)),
  }
  const verify = (data, signature) => crypto.subtle.verify(signer, device.publicKey, bytes(signature), signingInput(data))
  const options = { now: () => now, fetchKeys: async () => [jwk] }
  async function proof(claims = {}) {
    const head = { alg: 'RS256', kid: 'fixture' }
    const payload = { iss: team, sub: env.ACCESS_OWNER_SUB, aud: [env.ACCESS_AUDIENCE],
      email: 'synthetic@example.test', type: 'app', exp: issued + 180, iat: issued, ...claims }
    const prefix = [head, payload].map((value) => encode(utf8.encode(JSON.stringify(value)))).join('.')
    const signed = await crypto.subtle.sign(access, accessKeys.privateKey, utf8.encode(prefix))
    return { jwt: prefix + '.' + encode(new Uint8Array(signed)), origin }
  }
  return { env, verify, options, proof }
}

test('private signer independently verifies fresh Access owner and only signs the v2 command domain', async () => {
  const f = await fixture()
  const proof = await f.proof()
  const signature = await signPrivateCommand(command, proof, f.env, f.options)
  assert.equal(signature.length, 86)
  assert.equal(await f.verify(command, signature), true)
  assert.equal(await f.verify({ ...command, order: 2 }, signature), false)
  assert.equal(await f.verify({ ...command, revision: 'v2' }, signature), false)

  for (const diff of [
    { workspace: 'other' }, { order: 0 }, { order: Number.MAX_SAFE_INTEGER + 1 }, { id: 'fake-id' },
    { kind: 'credential.export' }, { kind: 'connector.remove' }, { kind: 'connector.pause', revision: '' },
    { issuedAt: now - 5001 }, { expiresAt: now + 120_001 }, { expiresAt: now },
    { signature }, { credentials: 'synthetic-not-a-secret' }, { revision: null }, { nodeId: '../node' },
  ]) {
    assert.equal(await signPrivateCommand({ ...command, ...diff }, proof, f.env, f.options), null, JSON.stringify(diff))
  }
  assert.equal(await signPrivateCommand(command, { ...proof, origin: 'https://other.example' }, f.env, f.options), null)
  assert.equal(await signPrivateCommand(command, { ...proof, passkey: true }, f.env, f.options), null)
  assert.equal(await signPrivateCommand(command, proof, { ...f.env, COMMAND_SIGNER_ENABLED: 'false' }, f.options), null)
  const reauth = { refused: 'owner_reauth' }
  assert.deepEqual(await signPrivateCommand(command, { ...proof, jwt: proof.jwt.slice(0, proof.jwt.lastIndexOf('.') + 1) + (proof.jwt[proof.jwt.lastIndexOf('.') + 1] === 'A' ? 'B' : 'A') + proof.jwt.slice(proof.jwt.lastIndexOf('.') + 2) }, f.env, f.options), reauth)
  // An Access key outage is not a reason to send the owner to sign in again.
  assert.equal(await signPrivateCommand(command, proof, f.env, { ...f.options, fetchKeys: async () => { throw new Error('down') } }), null)

  for (const claims of [
    { iat: issued - 60 }, { iat: issued + 1 }, { iat: undefined }, { iat: String(issued) },
    { sub: 'other' }, { aud: ['other'] }, { iss: 'https://another.cloudflareaccess.com' },
    { exp: issued }, { type: 'service' },
  ]) {
    assert.deepEqual(await signPrivateCommand(command, await f.proof(claims), f.env, f.options), reauth, JSON.stringify(claims))
  }
})

test('Registry works without a key in private mode and never falls back on binding or proof failures', async () => {
  const f = await fixture()
  const proof = await f.proof()
  const request = new Request('https://dashboard.example/v1/nodes/node123/commands', { headers: {
    'cf-access-jwt-assertion': proof.jwt, origin,
  } })
  let calls = 0
  const env = { COMMAND_SIGNING_MODE: 'private', COMMAND_SIGNER: { async sign(proposal, forwarded) {
    calls++
    assert.deepEqual(forwarded, proof)
    return signPrivateCommand(proposal, forwarded, f.env, f.options)
  } } }
  const signature = await signRegistryCommand(command, env, request)
  assert.equal(await f.verify(command, signature), true)
  assert.equal(calls, 1)
  for (const config of [
    { ...env, COMMAND_SIGNER: undefined, COMMAND_SIGNING_JWK: f.env.COMMAND_SIGNING_JWK },
    { ...env, COMMAND_SIGNING_JWK: f.env.COMMAND_SIGNING_JWK },
    { ...env, COMMAND_SIGNING_MODE: undefined, COMMAND_SIGNING_JWK: f.env.COMMAND_SIGNING_JWK },
    { ...env, COMMAND_SIGNER: { sign: async () => null } },
    { ...env, COMMAND_SIGNER: { sign: async () => 'a'.repeat(86) } },
    { ...env, COMMAND_SIGNER: { sign: async () => { throw new Error('down') } } },
  ]) await assert.rejects(signRegistryCommand(command, config, request))
  assert.equal(calls, 1)
  // Only an owner-proof refusal asks for a new sign-in; null (disabled,
  // misconfigured, clock skew, key outage) stays a signer failure.
  await assert.rejects(signRegistryCommand(command, { ...env, COMMAND_SIGNER: { sign: async () => ({ refused: 'owner_reauth' }) } }, request),
    (err) => err instanceof SignerRefused)
  await assert.rejects(signRegistryCommand(command, { ...env, COMMAND_SIGNER: { sign: async () => null } }, request),
    (err) => !(err instanceof SignerRefused))
  await assert.rejects(signRegistryCommand(command, { ...env, COMMAND_SIGNER: { sign: async () => { throw new Error('down') } } }, request),
    (err) => !(err instanceof SignerRefused))
  await assert.rejects(signRegistryCommand(command, env, new Request('https://dashboard.example/')))
  assert.equal(calls, 1)
})

test('missing or malformed config never enables a local key; legacy must be explicit and unbound', async () => {
  const f = await fixture()
  const key = f.env.COMMAND_SIGNING_JWK
  const proof = await f.proof()
  const request = new Request('https://dashboard.example/v1/nodes/node123/commands', { headers: {
    'cf-access-jwt-assertion': proof.jwt, origin,
  } })
  for (const config of [
    {}, { COMMAND_SIGNING_JWK: key }, { COMMAND_SIGNING_MODE: '', COMMAND_SIGNING_JWK: key },
    { COMMAND_SIGNING_MODE: 'local', COMMAND_SIGNING_JWK: key },
    { COMMAND_SIGNING_MODE: null, COMMAND_SIGNING_JWK: key },
    { COMMAND_SIGNING_MODE: 'legacy' }, { COMMAND_SIGNING_MODE: 'legacy', COMMAND_SIGNING_JWK: '' },
    { COMMAND_SIGNING_MODE: 'legacy', COMMAND_SIGNING_JWK: key, COMMAND_SIGNER: null },
    { COMMAND_SIGNING_MODE: 'legacy', COMMAND_SIGNING_JWK: key, COMMAND_SIGNER: {} },
    { COMMAND_SIGNING_MODE: 'private', COMMAND_SIGNER: {} },
  ]) await assert.rejects(signRegistryCommand(command, config, request))

  const legacy = await signRegistryCommand(command, { COMMAND_SIGNING_MODE: 'legacy', COMMAND_SIGNING_JWK: key }, request)
  assert.equal(await f.verify(command, legacy), true)
  const implicitPrivate = await signRegistryCommand(command, {
    COMMAND_SIGNER: { sign: (proposal, forwarded) => signPrivateCommand(proposal, forwarded, f.env, f.options) },
  }, request)
  assert.equal(await f.verify(command, implicitPrivate), true)
})

test('checked-in Registry manifest selects private mode and does not provision signing trust', async () => {
  const manifest = await readFile(new URL('../wrangler.toml', import.meta.url), 'utf8')
  assert.match(manifest, /^COMMAND_SIGNING_MODE\s*=\s*"private"$/m)
  assert.doesNotMatch(manifest, /COMMAND_SIGNING_JWK|^name\s*=\s*"COMMAND_SIGNER"$/m)
  assert.match(manifest, /^workers_dev\s*=\s*false$/m)
  assert.match(manifest, /^preview_urls\s*=\s*false$/m)
})
