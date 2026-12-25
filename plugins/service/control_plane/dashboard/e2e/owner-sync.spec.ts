import { expect, test } from '@playwright/test';

const node = {
  id: 'sync-fixture', label: 'Sync Node', platform: 'linux', fingerprint: 's'.repeat(43),
  createdAt: 1_760_000_000_000, lastSeen: 1_760_000_000_000, revokedAt: null, version: '1.0.0',
};

async function registry(page, answer) {
  let status = 'ready';
  const posts = [];
  await page.route('**/v1/nodes', (route) => route.fulfill({ json: { nodes: [{ ...node, syncNow: { status } }] } }));
  await page.route('**/v1/audit', (route) => route.fulfill({ json: { events: [] } }));
  await page.route('**/v1/nodes/sync-fixture/sync-now', (route) => {
    expect(route.request().method()).toBe('POST');
    expect(route.request().headers().authorization).toBeUndefined();
    posts.push(route.request().postDataJSON());
    const reply = answer();
    if (reply.status === 202) status = 'pending';
    return route.fulfill(reply);
  });
  return { posts };
}

test('Sync now sends one empty POST and then shows the request as pending', async ({ page }) => {
  const mock = await registry(page, () => ({ status: 202,
    json: { syncRequest: { id: 'job-1', kind: 'delta', expiresAt: Date.now() + 600_000 } } }));
  await page.goto('/#devices');
  await page.getByRole('button', { name: 'Manage device Sync Node' }).click();
  const button = page.getByRole('button', { name: 'Sync now Sync Node' });
  await expect(page.getByText('Ready to sync changes')).toBeVisible();
  await button.click();
  await expect(page.getByText('Delta sync requested for Sync Node', { exact: false })).toBeVisible();
  await expect(page.getByText('Sync requested', { exact: true })).toBeVisible();
  await expect(button).toBeDisabled();
  expect(mock.posts).toEqual([{}]);
});

for (const [status, error, message] of [
  [409, 'delta_sync_not_ready', 'is not ready for Sync now'],
  [429, 'delta_sync_cooldown', 'A sync was requested recently'],
]) {
  test(`Sync now ${status} explains the refusal without a retry`, async ({ page }) => {
    const mock = await registry(page, () => ({ status, json: { error } }));
    await page.goto('/#devices');
  await page.getByRole('button', { name: 'Manage device Sync Node' }).click();
    await page.getByRole('button', { name: 'Sync now Sync Node' }).click();
    await expect(page.getByText(message, { exact: false })).toBeVisible();
    expect(mock.posts.length).toBe(1);
  });
}

for (const [status, text] of [
  ['unavailable', 'Sync is unavailable in this deployment'],
  ['not_ready', 'Waiting for the device to report sync readiness'],
]) {
  test(`Sync now is unavailable while ${status}`, async ({ page }) => {
    await page.route('**/v1/nodes', (route) => route.fulfill({ json: { nodes: [{ ...node, syncNow: { status } }] } }));
    await page.route('**/v1/audit', (route) => route.fulfill({ json: { events: [] } }));
    let posted = false;
    await page.route('**/v1/nodes/sync-fixture/sync-now', (route) => { posted = true; return route.abort(); });
    await page.goto('/#devices');
  await page.getByRole('button', { name: 'Manage device Sync Node' }).click();
    await expect(page.getByText(text, { exact: false })).toBeVisible();
    if (status === 'unavailable') {
      await expect(page.getByRole('button', { name: 'Sync now Sync Node' })).toHaveCount(0);
      await expect(page.getByRole('link', { name: 'R2 setup guide' })).toBeVisible();
    } else {
      await expect(page.getByRole('button', { name: 'Sync now Sync Node' })).toBeDisabled();
    }
    expect(posted).toBe(false);
  });
}
