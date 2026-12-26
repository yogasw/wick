import { expect, test } from '@playwright/test';
const H = (v: string) => v.repeat(64);
const ref = { operationId: H('a'), sourceNode: 'kilo', proposalSHA256: H('b') };
function fixture(now: number) {
  const sec = Math.floor(now / 1000);
  const summary = {
    ...ref,
    role: 'source',
    validatorNode: 'light',
    validatorMode: 'detached-r2-restore-v1',
    status: 'awaiting-owner',
    issuedAt: sec - 10,
    expiresAt: sec + 600,
    prior: {
      baselineManifestSHA256: H('c'),
      baselineCurrentReceiptSHA256: H('d'),
      headGeneration: 3,
      headReceiptSHA256: H('e'),
      baselineKeyEpoch: 2,
      baselinePolicyEpoch: 2
    },
    target: { snapshotId: 'rb-' + H('a'), generation: 1, keyEpoch: 4, policyEpoch: 5 }
  };
  const base = {
    platform: 'linux',
    fingerprint: 'f'.repeat(43),
    createdAt: now - 10000,
    lastSeen: now - 1000,
    revokedAt: null,
    version: 'fixture',
    heartbeatStatus: 'current'
  };
  const infrastructure = {
    workerName: 'gate-test',
    dashboardOrigin: 'https://gate.example.test',
    deviceOrigin: null,
    workspaceId: 'fixture',
    registry: 'responding',
    commandSigner: false,
    kmsRevoker: false,
    snapshotRevoker: false,
    syncRequests: false,
    ownerPolicyStepUp: true,
    rebaselineOwnerSetup: true
  };
  const nodes = (status: any = summary) => [
    { ...base, id: 'kilo', label: 'Kilo', rebaseline: status },
    { ...base, id: 'light', label: 'Light node', rebaseline: { ...status, role: 'validator' } }
  ];
  return { summary, infrastructure, nodes };
}
test('one source passkey, validator read-only, response-loss exact status, planned to verified without fake match', async ({
  page
}) => {
  const { summary, infrastructure, nodes } = fixture(Date.now());
  let status: any = summary,
    prompts = 0,
    commits = 0,
    reads = 0;
  await page.setViewportSize({ width: 320, height: 820 });
  await page.route('**/v1/nodes', (r) => {
    reads++;
    return r.fulfill({ json: { nodes: nodes(status), mode: 'manage', infrastructure } });
  });
  await page.route('**/v1/audit', (r) => r.fulfill({ json: { events: [] } }));
  await page.addInitScript(() =>
    Object.defineProperty(navigator.credentials, 'get', {
      value: async () => ({
        type: 'public-key',
        rawId: new Uint8Array([4]).buffer,
        response: {
          clientDataJSON: new Uint8Array([1]).buffer,
          authenticatorData: new Uint8Array([2]).buffer,
          signature: new Uint8Array([3]).buffer,
          userHandle: null
        }
      })
    })
  );
  await page.route('**/v1/owner/policy/challenge', (r) => {
    prompts++;
    expect(r.request().postDataJSON()).toEqual({ kind: 'rebaseline', proposal: ref });
    return r.fulfill({
      json: {
        challenge: 'A'.repeat(43),
        rpId: '127.0.0.1',
        allowCredentials: [{ type: 'public-key', id: 'BA' }],
        userVerification: 'required',
        timeout: 45000
      }
    });
  });
  await page.route('**/v1/owner/policy/commit', (r) => {
    commits++;
    expect(r.request().postDataJSON()).toMatchObject({ kind: 'rebaseline', proposal: ref });
    status = { ...summary, status: 'approved' };
    return r.fulfill({ status: 503, json: { error: 'lost_response' } });
  });
  await page.goto('/#devices');
  const source = page.getByRole('article', { name: 'Device Kilo' }),
    validator = page.getByRole('article', { name: 'Device Light node' });
  await expect(source.getByText('Action required', { exact: true })).toBeVisible();
  await expect(validator.getByText('Action required', { exact: true })).toHaveCount(0);
  await expect(source.getByRole('button', { name: 'Review rebaseline for Kilo' })).toBeVisible();
  await validator.getByRole('button', { name: 'Manage device Light node' }).click();
  await expect(validator.getByRole('region', { name: 'Rebaseline status' })).toContainText(
    'Independent validator · read only'
  );
  await expect(validator.getByRole('button', { name: 'Approve rebaseline' })).toHaveCount(0);
  await source.getByRole('button', { name: 'Review rebaseline for Kilo' }).click();
  const region = source.getByRole('region', { name: 'Rebaseline status' });
  await expect(region).toBeFocused();
  await expect(region.getByText('Planned snapshot', { exact: true })).toBeVisible();
  await expect(region.getByText('Signed receipt', { exact: true })).toHaveCount(0);
  await region.getByRole('button', { name: 'Approve rebaseline' }).click();
  await expect(
    source.locator('.device-metrics').getByText('Approved · awaiting staging', { exact: true })
  ).toBeVisible();
  await expect(source.getByRole('button', { name: 'Review rebaseline for Kilo' })).toHaveCount(0);
  await expect(region.getByRole('button', { name: 'Approve rebaseline' })).toHaveCount(0);
  expect([prompts, commits]).toEqual([1, 1]);
  status = {
    ...summary,
    status: 'active',
    committed: {
      manifestSHA256: H('f'),
      receiptSHA256: H('1'),
      validatedAt: summary.issuedAt + 1,
      activatedAt: summary.issuedAt + 2
    }
  };
  const prior = reads;
  await page.getByRole('button', { name: 'Refresh devices' }).click();
  await expect.poll(() => reads).toBeGreaterThan(prior);
  await expect(region.getByText('Verified snapshot', { exact: true })).toBeVisible();
  await expect(region.getByText('Signed receipt', { exact: true })).toBeVisible();
  await expect(region.getByText('Verified · no live install', { exact: false })).toBeVisible();
  await expect(
    source.locator('.device-metrics').getByText('No Join', { exact: true })
  ).toBeVisible();
  await expect(region.getByRole('button', { name: 'Approve rebaseline' })).toHaveCount(0);
  await page.reload();
  await expect(source.getByRole('button', { name: 'Review rebaseline for Kilo' })).toHaveCount(0);
  expect([prompts, commits]).toEqual([1, 1]);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(
    true
  );
});
test('missing counterpart, default off, read-only, and expired summary do not expose approval', async ({
  page
}) => {
  const { summary, infrastructure, nodes } = fixture(Date.now());
  let response: any = { nodes: [nodes()[0]], mode: 'manage', infrastructure };
  await page.route('**/v1/nodes', (r) => r.fulfill({ json: response }));
  await page.route('**/v1/audit', (r) => r.fulfill({ json: { events: [] } }));
  let prompts = 0;
  await page.route('**/v1/owner/policy/challenge', (r) => {
    prompts++;
    return r.fulfill({ status: 403, json: {} });
  });
  await page.goto('/#devices');
  const source = page.getByRole('article', { name: 'Device Kilo' });
  await expect(
    source.locator('.device-metrics').getByText('Status unavailable · refresh', { exact: true })
  ).toBeVisible();
  await expect(source.getByRole('button', { name: 'Review rebaseline for Kilo' })).toHaveCount(0);
  for (const value of [
    {
      nodes: nodes(),
      mode: 'manage',
      infrastructure: { ...infrastructure, rebaselineOwnerSetup: false }
    },
    { nodes: nodes(), mode: 'readonly', infrastructure },
    {
      nodes: nodes({
        ...summary,
        issuedAt: summary.issuedAt - 800,
        expiresAt: summary.issuedAt - 1
      }),
      mode: 'manage',
      infrastructure
    }
  ]) {
    response = value;
    await page.reload();
    await expect(source).toBeVisible();
    await expect(source.getByRole('button', { name: 'Review rebaseline for Kilo' })).toHaveCount(0);
  }
  expect(prompts).toBe(0);
});
test('unconfirmed commit never retries automatically, explicit refresh resolves current status', async ({
  page
}) => {
  const { summary, infrastructure, nodes } = fixture(Date.now());
  let prompts = 0,
    commits = 0;
  await page.route('**/v1/nodes', (r) =>
    r.fulfill({ json: { nodes: nodes(), mode: 'manage', infrastructure } })
  );
  await page.route('**/v1/audit', (r) => r.fulfill({ json: { events: [] } }));
  await page.addInitScript(() =>
    Object.defineProperty(navigator.credentials, 'get', {
      value: async () => ({
        type: 'public-key',
        rawId: new Uint8Array([4]).buffer,
        response: {
          clientDataJSON: new Uint8Array([1]).buffer,
          authenticatorData: new Uint8Array([2]).buffer,
          signature: new Uint8Array([3]).buffer,
          userHandle: null
        }
      })
    })
  );
  await page.route('**/v1/owner/policy/challenge', (r) => {
    prompts++;
    return r.fulfill({
      json: {
        challenge: 'A'.repeat(43),
        rpId: '127.0.0.1',
        allowCredentials: [{ type: 'public-key', id: 'BA' }],
        userVerification: 'required',
        timeout: 45000
      }
    });
  });
  await page.route('**/v1/owner/policy/commit', (r) => {
    commits++;
    return r.fulfill({ status: 503, json: { error: 'lost_response' } });
  });
  await page.goto('/#devices');
  const source = page.getByRole('article', { name: 'Device Kilo' });
  await source.getByRole('button', { name: 'Review rebaseline for Kilo' }).click();
  const region = source.getByRole('region', { name: 'Rebaseline status' });
  await region.getByRole('button', { name: 'Approve rebaseline' }).click();
  await expect(
    region.getByText('Approval response could not be confirmed. Refresh status before any retry.')
  ).toBeVisible();
  await expect(region.getByRole('button', { name: 'Approve rebaseline' })).toHaveCount(0);
  expect([prompts, commits]).toEqual([1, 1]);
  await expect(page.getByRole('button', { name: 'Refresh devices' })).toBeEnabled();
  await region.getByRole('button', { name: 'Refresh status' }).click();
  await expect(region.getByRole('button', { name: 'Approve rebaseline' })).toBeVisible();
  expect([prompts, commits]).toEqual([1, 1]);
});

test('idle rebaseline card never polls, stale action disappears, cancellation makes no commit', async ({
  page
}) => {
  const start = Date.now();
  await page.clock.install({ time: new Date(start) });
  const { infrastructure, nodes } = fixture(start);
  let reads = 0,
    prompts = 0,
    commits = 0;
  await page.route('**/v1/nodes', (r) => {
    reads++;
    return r.fulfill({ json: { nodes: nodes(), mode: 'manage', infrastructure } });
  });
  await page.route('**/v1/audit', (r) => r.fulfill({ json: { events: [] } }));
  await page.addInitScript(() =>
    Object.defineProperty(navigator.credentials, 'get', { value: async () => null })
  );
  await page.route('**/v1/owner/policy/challenge', (r) => {
    prompts++;
    return r.fulfill({
      json: {
        challenge: 'A'.repeat(43),
        rpId: '127.0.0.1',
        allowCredentials: [{ type: 'public-key', id: 'BA' }],
        userVerification: 'required',
        timeout: 45000
      }
    });
  });
  await page.route('**/v1/owner/policy/commit', (r) => {
    commits++;
    return r.fulfill({
      json: { status: 'approved', operationId: ref.operationId, proposalSHA256: ref.proposalSHA256 }
    });
  });
  await page.goto('/#devices');
  const source = page.getByRole('article', { name: 'Device Kilo' });
  const review = source.getByRole('button', { name: 'Review rebaseline for Kilo' });
  await expect(review).toBeVisible();
  expect(reads).toBe(1);
  await page.clock.fastForward(360_000);
  await expect(review).toHaveCount(0);
  expect(reads).toBe(1);
  await page.getByRole('button', { name: 'Refresh devices' }).click();
  await expect(review).toBeVisible();
  expect(reads).toBe(2);
  await review.click();
  const region = source.getByRole('region', { name: 'Rebaseline status' });
  await region.getByRole('button', { name: 'Approve rebaseline' }).click();
  await expect(region.getByText('Passkey cancelled. Existing backup is unchanged.')).toBeVisible();
  expect([prompts, commits]).toEqual([1, 0]);
  await page.clock.fastForward(60_000);
  expect([prompts, commits]).toEqual([1, 0]);
});

test('pending rebaseline shows exact six-hour approval deadline and expires without prompting or polling', async ({
  page
}) => {
  const start = Date.now(),
    initial = fixture(start),
    sec = Math.floor(start / 1000);
  await page.clock.install({ time: new Date(start) });
  const { infrastructure, nodes } = initial;
  const deadline = sec + 21600 - 10;
  let status = { ...initial.summary, status: 'staging', issuedAt: sec - 10, expiresAt: deadline };
  let reads = 0,
    prompts = 0;
  await page.route('**/v1/nodes', (r) => {
    reads++;
    return r.fulfill({ json: { nodes: nodes(status), mode: 'manage', infrastructure } });
  });
  await page.route('**/v1/audit', (r) => r.fulfill({ json: { events: [] } }));
  await page.route('**/v1/owner/policy/challenge', (r) => {
    prompts++;
    return r.fulfill({ status: 403, json: { error: 'unexpected_prompt' } });
  });
  await page.goto('/#devices');
  const source = page.getByRole('article', { name: 'Device Kilo' });
  await source.getByRole('button', { name: 'Manage device Kilo' }).click();
  const region = source.getByRole('region', { name: 'Rebaseline status' });
  const formatted = await page.evaluate((t) => new Date(t * 1000).toLocaleString(), deadline);
  await expect(
    region.getByText('Approval window ends ' + formatted + '.', { exact: true })
  ).toBeVisible();
  await expect(region.getByRole('button', { name: 'Approve rebaseline' })).toHaveCount(0);
  await page.clock.fastForward(21601_000);
  await expect(
    region.getByText('Last observed approval window expired ' + formatted + '.', { exact: true })
  ).toBeVisible();
  expect([reads, prompts]).toEqual([1, 0]);
  status = { ...status, status: 'expired' };
  await page.getByRole('button', { name: 'Refresh devices' }).click();
  await expect(
    region.getByText('Approval window expired ' + formatted + '.', { exact: true })
  ).toBeVisible();
  await expect(
    region.getByText(
      'No new transfer or approval is authorized after this deadline. The existing verified backup is retained.',
      { exact: true }
    )
  ).toBeVisible();
  await expect(region.getByRole('button', { name: 'Approve rebaseline' })).toHaveCount(0);
  expect([reads, prompts]).toEqual([2, 0]);
});
