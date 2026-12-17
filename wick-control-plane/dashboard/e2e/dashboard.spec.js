import AxeBuilder from '@axe-core/playwright';
import { expect, test } from '@playwright/test';

for (const width of [360, 390, 768, 1280, 1440]) {
  test(`dataset picker stays usable at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.goto('/#data');
    await expect(page.getByRole('heading', { name: 'Data bersama', exact: true })).toBeVisible();
    await page.getByRole('radio', { name: 'Connector saja' }).check();
    await expect(page.getByText('3 / 10')).toBeVisible();
    await page.locator('input[name=dataset][value=all]').check();
    await expect(page.getByText('10 / 10')).toBeVisible();
    await page.getByRole('radio', { name: 'Pilih sendiri' }).check();
    await page.getByRole('checkbox', { name: 'Pilih Akun connector' }).check();
    await expect(page.getByText('Dependensi', { exact: true })).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
  });
}

test('custom definition never claims credentials are absent and sharing stays disabled', async ({ page }) => {
  await page.goto('/#data');
  await page.getByRole('radio', { name: 'Pilih sendiri' }).check();
  await page.getByRole('checkbox', { name: 'Pilih Definisi connector' }).check();
  await expect(page.getByText('Berpotensi ikut; isi belum diperiksa')).toBeVisible();
  await expect(page.getByText('Pemetaan pemilik akun belum diverifikasi.')).toBeVisible();
  await expect(page.getByText('Pemetaan izin akses belum diverifikasi. Berbagi tetap terkunci.')).toBeVisible();
  await expect(page.getByText('Ada tabel dalam skema yang belum diklasifikasi.', { exact: false })).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Bagikan ke node' })).toBeDisabled();
});

test('mobile navigation and theme retain accessibility', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto('/');
  await page.getByText('Lainnya', { exact: true }).click();
  await page.getByRole('link', { name: 'Data bersama', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Data bersama', exact: true })).toBeFocused();
  for (const theme of ['light', 'dark']) {
    await page.getByLabel('Tema').selectOption(theme);
    const { violations } = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa']).analyze();
    expect(violations.map(({ id }) => id)).toEqual([]);
  }
});

test('approval rejects offline, gates identity, and prevents duplicate decisions', async ({ page }) => {
  await page.goto('/#persetujuan');
  const approve = page.getByRole('button', { name: 'Setujui (demo)' });
  await expect(approve).toBeDisabled();
  await page.getByRole('checkbox', { name: /mencocokkan node/ }).check();
  await page.getByRole('checkbox', { name: 'Koneksi simulasi' }).uncheck();
  await expect(approve).toBeDisabled();
  await page.getByRole('checkbox', { name: 'Koneksi simulasi' }).check();
  await approve.click();
  await expect(page.getByText('Disetujui dalam simulasi')).toBeVisible();
  await expect(approve).toHaveCount(0);
});

test('restore is isolated, review-gated, and recorded in the demo audit', async ({ page }) => {
  await page.goto('/#backup');
  await page.getByRole('button', { name: 'Mulai latihan restore' }).click();
  await page.getByRole('button', { name: 'Lihat perbandingan' }).click();
  const finish = page.getByRole('button', { name: 'Selesaikan simulasi' });
  await expect(finish).toBeDisabled();
  await page.getByRole('checkbox', { name: /meninjau tujuan/ }).check();
  await finish.click();
  await expect(page.getByRole('status').filter({ hasText: 'Latihan restore selesai' })).toBeVisible();
  await page.getByRole('link', { name: 'Audit & keamanan', exact: true }).click();
  await expect(page.getByRole('listitem')).toContainText('Tidak ada data yang ditulis');
});
