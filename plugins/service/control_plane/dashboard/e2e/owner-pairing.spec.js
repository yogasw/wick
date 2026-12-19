import AxeBuilder from '@axe-core/playwright';
import { expect, test } from '@playwright/test';

test.use({ baseURL: 'http://127.0.0.1:4176' });

const fingerprint = 'p'.repeat(43);
const ticket = 'T'.repeat(43);

async function registry(page, pairing) {
  const posts = [];
  await page.route('**/v1/nodes', (route) => route.fulfill({ json: { nodes: [] } }));
  await page.route('**/v1/audit', (route) => route.fulfill({ json: { events: [] } }));
  await page.route('**/v1/pairings', async (route) => {
    expect(route.request().method()).toBe('POST');
    expect(route.request().headers().authorization).toBeUndefined();
    posts.push(route.request().postDataJSON());
    await route.fulfill(pairing());
  });
  return posts;
}

test('owner pairs a device: one POST, ticket shown once with a countdown', async ({ page }) => {
  const posts = await registry(page, () => ({ status: 201, json: { ticket, expiresAt: Date.now() + 300_000 } }));
  await page.goto('/');
  await expect(page.getByText('Belum ada node terdaftar.')).toBeVisible();
  const create = page.getByRole('button', { name: 'Buat kode pairing' });
  await expect(create).toBeDisabled();
  await page.getByLabel('Label perangkat').fill('Laptop A');
  await page.getByLabel('Sidik jari dari perangkat').fill('short');
  await expect(page.getByText('harus tepat 43')).toBeVisible();
  await expect(create).toBeDisabled();
  await page.getByLabel('Sidik jari dari perangkat').fill(' ' + fingerprint + ' ');
  await expect(create).toBeEnabled();
  await create.click();
  await expect(page.getByLabel('Kode pairing')).toHaveText(ticket);
  await expect(page.locator('.countdown')).toHaveText(/^[45]:\d\d$/);
  expect(posts).toEqual([{ label: 'Laptop A', fingerprint }]);
  const { violations } = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa']).analyze();
  expect(violations.map(({ id }) => id)).toEqual([]);
  await page.getByRole('button', { name: 'Buat kode baru' }).click();
  await expect(page.getByLabel('Kode pairing')).toHaveCount(0);
  await expect(page.getByLabel('Label perangkat')).toHaveValue('');
});

test('pairing limit is explained and no ticket is shown', async ({ page }) => {
  await registry(page, () => ({ status: 429, json: { error: 'registry_limit' } }));
  await page.goto('/');
  await page.getByLabel('Label perangkat').fill('Laptop A');
  await page.getByLabel('Sidik jari dari perangkat').fill(fingerprint);
  await page.getByRole('button', { name: 'Buat kode pairing' }).click();
  await expect(page.getByRole('alert')).toContainText('Terlalu banyak kode pairing');
  await expect(page.getByLabel('Kode pairing')).toHaveCount(0);
});

test('offline is announced and the registry reloads when the connection returns', async ({ page, context }) => {
  let reads = 0;
  await page.route('**/v1/nodes', (route) => { reads++; return route.fulfill({ json: { nodes: [] } }); });
  await page.route('**/v1/audit', (route) => route.fulfill({ json: { events: [] } }));
  await page.goto('/');
  await expect(page.getByText('Belum ada node terdaftar.')).toBeVisible();
  await context.setOffline(true);
  await expect(page.getByRole('alert')).toContainText('sedang offline');
  await expect(page.getByRole('button', { name: 'Buat kode pairing' })).toBeDisabled();
  await context.setOffline(false);
  await expect(page.getByRole('alert')).toHaveCount(0);
  await expect.poll(() => reads).toBe(2);
});

test('mobile shows a bottom navigation with pairing', async ({ page }) => {
  await registry(page, () => ({ status: 500 }));
  await page.setViewportSize({ width: 360, height: 780 });
  await page.goto('/');
  const nav = page.getByRole('navigation', { name: 'Navigasi registry (seluler)' });
  await expect(nav).toBeVisible();
  await nav.getByRole('link', { name: 'Pasangkan' }).click();
  await expect(page.getByRole('heading', { name: 'Pasangkan perangkat' })).toBeInViewport();
});
