import { expect, test } from '@playwright/test';

test('expired refresh shows owner steps and never sends a reauthorization request in demo', async ({ page }) => {
  const mutations = [];
  page.on('request', (request) => {
    if (!['GET', 'HEAD'].includes(request.method())) mutations.push(request.method());
  });
  await page.goto('/#connector');
  const card = page.getByRole('region', { name: 'Perlu otorisasi ulang (demo)' });
  await expect(card).toBeVisible();
  await card.getByText('Lihat langkah pemulihan untuk pemilik').click();
  await expect(card.getByText('Jangan masukkan token', { exact: false })).toBeVisible();
  await expect(card.getByRole('button')).toHaveCount(0);
  expect(mutations).toEqual([]);
});
