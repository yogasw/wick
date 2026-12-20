import AxeBuilder from '@axe-core/playwright';
import { expect, test } from '@playwright/test';


const node = {
  id: 'fixture-live-node', label: 'Registry fixture', platform: 'android',
  fingerprint: 'z'.repeat(43), createdAt: 1_760_000_000_000,
  lastSeen: null, revokedAt: null, version: null,
};

test('owner view shows only confirmed node and audit API data', async ({ page }) => {
  const methods = [];
  await page.setViewportSize({ width: 360, height: 820 });
  await page.route('**/v1/**', async (route) => {
    methods.push(route.request().method());
    expect(route.request().headers().authorization).toBeUndefined();
    const path = new URL(route.request().url()).pathname;
    await route.fulfill({ json: path === '/v1/nodes'
      ? { nodes: [{ ...node, token: 'not-for-ui' }] }
      : { events: [{ operation: 'node.enrolled', target: node.id, reference: null, at: node.createdAt }] } });
  });
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Registry fixture' })).toBeVisible();
  await expect(page.getByText('Node dipasangkan')).toBeVisible();
  await expect(page.getByText('not-for-ui')).toHaveCount(0);
  await expect(page.getByRole('button', { name: /setujui|backup/i })).toHaveCount(0);
  expect(methods).toEqual(['GET', 'GET']);
  const { violations } = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa']).analyze();
  expect(violations.map(({ id }) => id)).toEqual([]);
});

test('gate owner authorization and clear old rows', async ({ page }) => {
  let deny = false;
  await page.route('**/v1/nodes', (route) => route.fulfill({ json: { nodes: [node] } }));
  await page.route('**/v1/audit', (route) => route.fulfill(deny ? { status: 401 } : { json: { events: [] } }));
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Registry fixture' })).toBeVisible();
  deny = true;
  await page.getByRole('button', { name: 'Muat ulang' }).click();
  await expect(page.getByRole('alert')).toContainText('Akses pemilik diperlukan');
  await expect(page.getByRole('heading', { name: 'Registry fixture' })).toHaveCount(0);
  deny = false;
  await page.getByRole('button', { name: 'Muat ulang' }).click();
  await expect(page.getByRole('heading', { name: 'Registry fixture' })).toBeVisible();
});

test('does not follow a cross-origin Access login redirect on background refresh', async ({ page }) => {
  let followed = false;
  await page.route('https://access.example.test/login', async (route) => {
    followed = true;
    await route.abort();
  });
  await page.route('**/v1/nodes', (route) => route.fulfill({
    status: 302, headers: { location: 'https://access.example.test/login' },
  }));
  await page.route('**/v1/audit', (route) => route.fulfill({ json: { events: [] } }));
  await page.goto('/');
  await expect(page.getByRole('alert')).toContainText('Akses pemilik diperlukan');
  await expect(page.getByRole('button', { name: 'Masuk lagi' })).toBeVisible();
  expect(followed).toBe(false);
});

test('readonly mode from the Worker hides pairing and revoke', async ({ page }) => {
  await page.route('**/v1/nodes', (route) => route.fulfill({ json: { nodes: [node], mode: 'readonly' } }));
  await page.route('**/v1/audit', (route) => route.fulfill({ json: { events: [] } }));
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Registry fixture' })).toBeVisible();
  await expect(page.getByText('Baca saja', { exact: true }).first()).toBeVisible();
  await expect(page.getByRole('button', { name: /Cabut akses|Buat kode pairing/ })).toHaveCount(0);
  await expect(page.getByRole('link', { name: /Pasangkan/ })).toHaveCount(0);
});

test('Keluar ends the Access session through the logout path', async ({ page }) => {
  await page.route('**/v1/nodes', (route) => route.fulfill({ json: { nodes: [node] } }));
  await page.route('**/v1/audit', (route) => route.fulfill({ json: { events: [] } }));
  let loggedOut = false;
  await page.route('**/cdn-cgi/access/logout', (route) => {
    loggedOut = true;
    return route.fulfill({ contentType: 'text/html', body: '<p>signed out</p>' });
  });
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Registry fixture' })).toBeVisible();
  await page.getByRole('button', { name: 'Keluar' }).click();
  await expect(page).toHaveURL(/\/cdn-cgi\/access\/logout$/);
  expect(loggedOut).toBe(true);
});
