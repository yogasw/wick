import { expect, test } from '@playwright/test'
const H = (c: string) => c.repeat(64)
function fixture(now: number) {
  const sec = Math.floor(now / 1000),
    summary = {
      operationId: H('a'),
      proposalSHA256: H('b'),
      sourceNode: 'kilo',
      validatorNode: 'light',
      validatorMode: 'detached-r2-restore-v1',
      role: 'source',
      status: 'active',
      issuedAt: sec - 20,
      expiresAt: sec + 600,
      prior: {
        baselineManifestSHA256: H('c'),
        baselineCurrentReceiptSHA256: H('d'),
        headGeneration: 4,
        headReceiptSHA256: H('e'),
        baselineKeyEpoch: 1,
        baselinePolicyEpoch: 1,
      },
      target: { snapshotId: 'rb-' + H('a'), generation: 1, keyEpoch: 3, policyEpoch: 3 },
      committed: {
        manifestSHA256: H('f'),
        receiptSHA256: H('1'),
        validatedAt: sec - 10,
        activatedAt: sec - 9,
      },
    },
    next = {
      sourceNode: 'kilo',
      manifestDigest: H('f'),
      receiptDigest: H('1'),
      keyEpoch: 3,
      policyEpoch: 3,
    }
  const base = {
      platform: 'linux',
      fingerprint: 'A'.repeat(43),
      createdAt: now - 10000,
      lastSeen: now - 1000,
      revokedAt: null,
      version: 'fixture',
      heartbeatStatus: 'current',
    },
    infrastructure = {
      workerName: 'gate-test',
      dashboardOrigin: 'https://gate.example.test',
      deviceOrigin: null,
      workspaceId: 'lab',
      registry: 'responding',
      commandSigner: false,
      kmsRevoker: false,
      snapshotRevoker: false,
      syncRequests: false,
      ownerPolicyStepUp: true,
      rebaselineOwnerSetup: true,
      r2JoinRestore: true,
    }
  const nodes = (successor: unknown = next) => [
    { ...base, id: 'kilo', label: 'Kilo', rebaseline: summary },
    {
      ...base,
      id: 'light',
      label: 'Light node',
      rebaseline: { ...summary, role: 'validator' },
      ...(successor ? { joinSuccessor: successor } : {}),
      logicalJoins: [
        {
          peerId: 'kilo',
          role: 'recipient',
          state: successor ? 'status-unavailable' : 'awaiting-artifact',
          sourceTrustExpiresAt: null,
          resumeAvailable: false,
          match: 'not-verified',
          r2Restore: successor ? 'expired-or-revoked' : 'successor-approved',
        },
      ],
    },
  ]
  return { next, infrastructure, nodes }
}
test('same recipient reviews exact finalized current backup, one passkey, no new pairing or second restore approval', async ({
  page,
}) => {
  const { next, infrastructure, nodes } = fixture(Date.now())
  let candidate: unknown = next,
    prompts = 0,
    commits = 0
  await page.route('**/v1/nodes', (r) =>
    r.fulfill({ json: { nodes: nodes(candidate), mode: 'manage', infrastructure } }),
  )
  await page.route('**/v1/audit', (r) => r.fulfill({ json: { events: [] } }))
  await page.addInitScript(() =>
    Object.defineProperty(navigator.credentials, 'get', {
      value: async () => ({
        type: 'public-key',
        rawId: new Uint8Array([4]).buffer,
        response: {
          clientDataJSON: new Uint8Array([1]).buffer,
          authenticatorData: new Uint8Array([2]).buffer,
          signature: new Uint8Array([3]).buffer,
          userHandle: null,
        },
      }),
    }),
  )
  await page.route('**/v1/pairings/challenge', (r) => {
    prompts++
    expect(r.request().postDataJSON()).toEqual({ successorNode: 'light' })
    const issuedAt = Date.now()
    return r.fulfill({
      json: {
        issuedAt,
        expiresAt: issuedAt + 300000,
        nonce: 'A'.repeat(43),
        options: {
          challenge: 'A'.repeat(43),
          rpId: '127.0.0.1',
          allowCredentials: [{ type: 'public-key', id: 'BA' }],
          userVerification: 'required',
          timeout: 45000,
        },
        manifestDigest: next.manifestDigest,
        receiptDigest: next.receiptDigest,
        keyEpoch: next.keyEpoch,
        restoreExpiresAt: issuedAt + 4 * 60 * 60_000,
      },
    })
  })
  await page.route('**/v1/pairings', (r) => {
    commits++
    expect(r.request().postDataJSON()).toMatchObject({ mode: 'successor', successorNode: 'light' })
    candidate = null
    return r.fulfill({ json: { status: 'awaiting-recovery-proof', nodeId: 'light' } })
  })
  await page.goto('/#devices')
  const source = page.getByRole('article', { name: 'Device Kilo' }),
    recipient = page.getByRole('article', { name: 'Device Light node' })
  await expect(
    source.getByRole('button', { name: 'Review current backup restore for Kilo' }),
  ).toHaveCount(0)
  await recipient
    .getByRole('button', { name: 'Review current backup restore for Light node' })
    .click()
  const region = recipient.getByRole('region', { name: 'Current backup restore review' })
  await expect(region).toBeFocused()
  await expect(region).toContainText('No new pairing or automatic live install')
  await region.getByRole('button', { name: 'Approve current backup restore' }).click()
  await expect(
    recipient.getByRole('button', { name: 'Review current backup restore for Light node' }),
  ).toHaveCount(0)
  await expect(recipient.getByRole('button', { name: 'Resume R2 restore' })).toHaveCount(0)
  await expect(recipient.getByRole('button', { name: 'Continue Join from R2' })).toHaveCount(0)
  expect([prompts, commits]).toEqual([1, 1])
})
test('stale or readonly or incompatible successor summary never shows owner action', async ({
  page,
}) => {
  const start = Date.now(),
    { next, infrastructure, nodes } = fixture(start)
  await page.clock.install({ time: new Date(start) })
  let mode = 'manage',
    candidate: unknown = next,
    reads = 0
  await page.route('**/v1/nodes', (r) => {
    reads++
    return r.fulfill({ json: { nodes: nodes(candidate), mode, infrastructure } })
  })
  await page.route('**/v1/audit', (r) => r.fulfill({ json: { events: [] } }))
  await page.goto('/#devices')
  const recipient = page.getByRole('article', { name: 'Device Light node' }),
    action = recipient.getByRole('button', { name: 'Review current backup restore for Light node' })
  await expect(action).toBeVisible()
  await page.clock.fastForward(360000)
  await expect(action).toHaveCount(0)
  expect(reads).toBe(1)
  mode = 'readonly'
  await page.reload()
  await expect(action).toHaveCount(0)
  mode = 'manage'
  candidate = { ...next, keyEpoch: 1 }
  await page.reload()
  await expect(action).toHaveCount(0)
})


test('unavailable Join status is a read-only retry, not an owner action required', async ({page}) => {
  const {infrastructure,nodes}=fixture(Date.now())
  const source=nodes()[0], recipient=nodes()[1]
  const statusOnly=[{...source,rebaseline:undefined},{
    ...recipient,rebaseline:undefined,joinSuccessor:undefined,
    logicalJoins:[{peerId:'kilo',role:'recipient',state:'status-unavailable',
      sourceTrustExpiresAt:null,resumeAvailable:false,match:'not-verified',r2Restore:null}]
  }]
  let reads=0,mutations=0
  await page.route('**/v1/nodes', route=>{
    expect(route.request().method()).toBe('GET')
    reads++
    return route.fulfill({json:{nodes:statusOnly,mode:'manage',infrastructure}})
  })
  await page.route('**/v1/audit', route=>route.fulfill({json:{events:[]}}))
  await page.route('**/v1/pairings/**',route=>{mutations++;return route.fulfill({status:403})})
  await page.goto('/#devices')
  const card=page.getByRole('article',{name:'Device Light node'})
  await expect(card.getByText('Join status unavailable.',{exact:false})).toBeVisible()
  await expect(card.getByText('Action required',{exact:true})).toHaveCount(0)
  await expect(page.locator('#dock-device-approval-description')).toHaveCount(0)
  await expect(card.getByRole('button',{name:'Retry status',exact:true})).toBeVisible()
  const before=reads
  await card.getByRole('button',{name:'Retry status',exact:true}).click()
  await expect.poll(()=>reads).toBeGreaterThan(before)
  expect(mutations).toBe(0)
})
