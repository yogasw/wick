import AxeBuilder from '@axe-core/playwright';
import { expect, test } from '@playwright/test';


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
  await page.goto('/#devices/pair');
  await expect(page.getByRole('heading', { name: 'Device setup' })).toBeVisible();
  const create = page.getByRole('button', { name: 'Create pairing code' });
  await expect(create).toBeDisabled();
  await page.getByLabel('Device label').fill('Laptop A');
  await page.getByLabel('Device fingerprint').fill('short');
  await expect(page.getByText('must be exactly 43')).toBeVisible();
  await expect(create).toBeDisabled();
  await page.getByLabel('Device fingerprint').fill(' ' + fingerprint + ' ');
  await expect(create).toBeEnabled();
  await create.click();
  await expect(page.getByLabel('Pairing code')).toHaveText(ticket);
  await expect(page.locator('.countdown')).toHaveText(/^[45]:\d\d$/);
  expect(posts).toEqual([{ label: 'Laptop A', fingerprint }]);
  const { violations } = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa']).analyze();
  expect(violations.map(({ id }) => id)).toEqual([]);
  await page.getByRole('button', { name: 'Create a new code' }).click();
  await expect(page.getByLabel('Pairing code')).toHaveCount(0);
  await expect(page.getByLabel('Device label')).toHaveValue('');
});

test('pairing limit is explained and no ticket is shown', async ({ page }) => {
  await registry(page, () => ({ status: 429, json: { error: 'registry_limit' } }));
  await page.goto('/#devices/pair');
  await page.getByLabel('Device label').fill('Laptop A');
  await page.getByLabel('Device fingerprint').fill(fingerprint);
  await page.getByRole('button', { name: 'Create pairing code' }).click();
  await expect(page.getByRole('alert')).toContainText('Too many active pairing codes');
  await expect(page.getByLabel('Pairing code')).toHaveCount(0);
});

test('offline is announced and the registry reloads when the connection returns', async ({ page, context }) => {
  let reads = 0;
  await page.route('**/v1/nodes', (route) => { reads++; return route.fulfill({ json: { nodes: [] } }); });
  await page.route('**/v1/audit', (route) => route.fulfill({ json: { events: [] } }));
  await page.goto('/#devices/pair');
  await expect(page.getByRole('heading', { name: 'Device setup' })).toBeVisible();
  await context.setOffline(true);
  await expect(page.getByRole('alert')).toContainText('are offline');
  await expect(page.getByRole('button', { name: 'Create pairing code' })).toBeDisabled();
  await context.setOffline(false);
  await expect(page.getByRole('alert')).toHaveCount(0);
  await expect.poll(() => reads).toBe(2);
});

test('mobile menu separates workspace pages and puts pairing under Devices', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 820 });
  await registry(page, () => ({ status: 500 }));
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Workspace overview' })).toBeVisible();
  await expect(page.getByLabel('Device fingerprint')).toHaveCount(0);
  const menu = page.getByRole('button', { name: 'Menu', exact: true });
  await menu.click();
  const nav = page.getByRole('navigation', { name: 'Workspace' });
  await expect(nav).toBeVisible();
  await nav.getByRole('link', { name: 'Devices', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Devices', exact: true })).toBeVisible();
  await expect(nav).toBeHidden();
  await page.getByRole('link', { name: 'Pair a device', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Pair a device' })).toBeInViewport();
  await page.getByRole('link', { name: 'All devices' }).click();
  await expect(page.getByLabel('Device fingerprint')).toHaveCount(0);
});
