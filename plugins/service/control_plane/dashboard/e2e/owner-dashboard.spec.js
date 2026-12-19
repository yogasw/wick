import AxeBuilder from '@axe-core/playwright';
import { expect, test } from '@playwright/test';

test.use({ baseURL: 'http://127.0.0.1:4175' });

const node = {
  id: 'fixture-live-node', label: 'Registry fixture', platform: 'android',
  fingerprint: 'z'.repeat(43), createdAt: 1_760_000_000_000,
  lastSeen: null, revokedAt: null, version: null,
};

test('explicit owner view shows only confirmed node and audit API data', async ({ page }) => {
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
  await expect(page.getByText('Mode demo')).toHaveCount(0);
  await expect(page.getByText('not-for-ui')).toHaveCount(0);
  await expect(page.getByRole('button', { name: /pairing|setujui|backup/i })).toHaveCount(0);
  expect(methods).toEqual(['GET', 'GET']);
  const { violations } = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa']).analyze();
  expect(violations.map(({ id }) => id)).toEqual([]);
});

test('gate owner authorization and clear old rows without showing demo fallback', async ({ page }) => {
  let deny = false;
  await page.route('**/v1/nodes', (route) => route.fulfill({ json: { nodes: [node] } }));
  await page.route('**/v1/audit', (route) => route.fulfill(deny ? { status: 401 } : { json: { events: [] } }));
  await page.goto('/');
  await expect(page.getByText('Registry fixture')).toBeVisible();
  deny = true;
  await page.getByRole('button', { name: 'Muat ulang' }).click();
  await expect(page.getByRole('alert')).toContainText('Akses pemilik diperlukan');
  await expect(page.getByText('Registry fixture')).toHaveCount(0);
  await expect(page.getByText('Mode demo')).toHaveCount(0);
  deny = false;
  await page.getByRole('button', { name: 'Muat ulang' }).click();
  await expect(page.getByText('Registry fixture')).toBeVisible();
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
  expect(followed).toBe(false);
});
