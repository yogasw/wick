import assert from 'node:assert/strict'
import { test } from 'node:test'
import { fetchAccessKeys } from '../src/auth.mjs'

// fetchAccessKeys keeps a module cache per team; each test uses its own team.
function harness(t) {
  let clock = 1_765_000_000_000
  let fetches = 0
  let fail = false
  t.mock.method(Date, 'now', () => clock)
  t.mock.method(globalThis, 'fetch', async () => {
    fetches++
    if (fail) return new Response('down', { status: 503 })
    return Response.json({ keys: [{ kid: 'k' + fetches, kty: 'RSA' }] })
  })
  return {
    advance: (ms) => { clock += ms },
    fetches: () => fetches,
    failNext: () => { fail = true },
  }
}

test('forced refresh inside the floor reuses a still-valid cache', async (t) => {
  const h = harness(t)
  const team = 'https://floor-valid.cloudflareaccess.com'
  assert.equal((await fetchAccessKeys(team, false))[0].kid, 'k1')
  h.advance(1_000)
  assert.equal((await fetchAccessKeys(team, true))[0].kid, 'k1')
  assert.equal(h.fetches(), 1)
})

test('an expired cache is never served, even inside the refresh floor', async (t) => {
  const h = harness(t)
  const team = 'https://floor-expired.cloudflareaccess.com'
  await fetchAccessKeys(team, false)
  h.advance(299_000)
  await fetchAccessKeys(team, true) // forced refresh: k2, floor starts now
  h.advance(300_500) // cache (k2) expired; floor long gone too
  await fetchAccessKeys(team, true)
  assert.equal(h.fetches(), 3)
  // Expire again right after a forced refresh: within the floor the expired
  // set must not come back; the fetch fails closed instead.
  h.advance(300_001)
  h.failNext()
  await assert.rejects(fetchAccessKeys(team, true))
})
