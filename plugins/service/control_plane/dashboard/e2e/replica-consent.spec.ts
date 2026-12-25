import {expect, test} from '@playwright/test';

test('mapping review discloses portable credential scope and denies an unauthorized approval', async ({page}) => {
  const workspaceId = 'exact-workspace';
  const deviceOrigin = 'https://devices.example.test';
  const now = Date.now();
  const nodes = [
    {id: 'settings-node', label: 'Settings node'},
    {id: 'labels-node', label: 'Labels node'},
  ].map(node => ({
    ...node, platform: 'linux', fingerprint: 'f'.repeat(43),
    createdAt: now - 1_000, lastSeen: now, revokedAt: null, version: 'fixture',
  }));
  const candidates = nodes.map((node, index) => ({
    proposal: {approval: {
      node: node.id, workspace: workspaceId,
      recordKeys: [{dataset: index === 0 ? 'connector-setting' : 'connector', id: 'a'.repeat(64)}],
    }},
  }));
  await page.route('**/v1/nodes', route => route.fulfill({json: {
    nodes,
    pairingSetup: {deviceOrigin, workspaceId},
    infrastructure: {
      workerName: 'gate-test', dashboardOrigin: 'https://gate.example.test',
      deviceOrigin, workspaceId, registry: 'responding', commandSigner: true,
      kmsRevoker: true, snapshotRevoker: false, syncRequests: false,
      logicalMappingSetup: true, ownerPolicyStepUp: true,
    },
  }}));
  await page.route('**/v1/audit', route => route.fulfill({json: {events: []}}));
  await page.route('**/v1/owner/policy/mappings', route => route.fulfill({json: {candidates}}));
  let challenges = 0;
  let commits = 0;
  await page.route('**/v1/owner/policy/challenge', route => {
    challenges++;
    expect(route.request().postDataJSON()).toEqual({
      kind: 'logical-mapping', proposal: candidates[0].proposal,
    });
    return route.fulfill({status: 403, json: {error: 'owner_stepup_denied'}});
  });
  await page.route('**/v1/owner/policy/commit', route => {
    commits++;
    return route.fulfill({status: 403, json: {error: 'owner_stepup_denied'}});
  });
  await page.goto('/#devices/mapping');
  const review = page.getByRole('button', {name: 'Review scope'});
  await review.nth(1).click();
  await expect(page.getByRole('heading', {name: 'Approve Labels node'})).toBeVisible();
  await expect(page.getByText('Approved connector settings may include', {exact: false})).toHaveCount(0);
  await page.getByRole('button', {name: 'Cancel', exact: true}).click();

  await review.nth(0).click();
  await expect(page.getByRole('heading', {name: 'Approve Settings node'})).toBeVisible();
  await expect(page.getByText('Approved connector settings may include', {exact: false})).toContainText(
    'encrypted for the approved devices and never displayed here',
  );
  await expect(page.getByText('OAuth accounts require a fresh sign-in', {exact: false})).toContainText(
    'Refresh tokens, sessions, device-local secrets and access controls stay local',
  );
  const approve = page.getByRole('button', {name: 'Approve setup'});
  await expect(approve).toBeDisabled();
  expect(challenges).toBe(0);
  await page.getByRole('checkbox', {name: 'I approve this exact device and record scope.'}).check();
  await approve.click();
  await expect(page.getByText('Approval unavailable or cancelled. Refresh status before retrying.')).toBeVisible();
  expect(challenges).toBe(1);
  expect(commits).toBe(0);
});
