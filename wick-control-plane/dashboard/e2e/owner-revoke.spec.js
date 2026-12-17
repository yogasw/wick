import { expect, test } from '@playwright/test';

test.use({ baseURL: 'http://127.0.0.1:4176' });

const originalNode = {
  id: 'revoke-fixture', label: 'Review Node', platform: 'android', fingerprint: 'k'.repeat(43),
  createdAt: 1_760_000_000_000, lastSeen: null, revokedAt: null, version: null,
};

async function registry(page, outcome = 'ok') {
  let postCount = 0;
  let reads = 0;
  let node = originalNode;
  await page.route('**/v1/nodes', (route) => {
    reads++;
    return route.fulfill({ json: { nodes: [node] } });
  });
  await page.route('**/v1/audit', (route) => route.fulfill({ json: { events: node.revokedAt === null ? [] : [
    { operation: 'node.revoked', target: node.id, at: node.revokedAt, reference: null },
  ] } }));
  let finish;
  const release = new Promise((resolve) => { finish = resolve; });
  await page.route('**/v1/nodes/revoke-fixture/revoke', async (route) => {
    postCount++;
    expect(route.request().method()).toBe('POST');
    expect(route.request().headers().origin).toBe('http://127.0.0.1:4176');
    expect(route.request().headers().authorization).toBeUndefined();
    expect(route.request().postDataJSON()).toEqual({});
    await release;
    if (outcome === 'deny') return route.fulfill({ status: 403 });
    node = { ...node, revokedAt: node.createdAt + 1000 };
    if (outcome === 'lost') return route.abort('connectionreset');
    await route.fulfill({ json: { node } });
  });
  return { finish, posts: () => postCount, reads: () => reads };
}

test('requires typed confirmation, sends only one revoke, then reloads the node and audit', async ({ page }) => {
  const mock = await registry(page);
  await page.goto('/');
  await page.getByRole('button', { name: 'Cabut akses Review Node' }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog).toContainText('Perintah yang masih antre akan dihapus');
  await expect(dialog.getByRole('button', { name: 'Batal' })).toBeFocused();
  const confirm = dialog.getByRole('button', { name: 'Cabut akses sekarang' });
  await expect(confirm).toBeDisabled();
  const input = dialog.getByRole('textbox');
  await input.fill('incorrect');
  await expect(confirm).toBeDisabled();
  await dialog.getByRole('button', { name: 'Batal' }).click();
  expect(mock.posts()).toBe(0);

  await page.getByRole('button', { name: 'Cabut akses Review Node' }).click();
  await expect(input).toBeEmpty();
  await input.fill(originalNode.id);
  await confirm.click();
  await expect(dialog.getByRole('status')).toContainText('Memproses pencabutan');
  await expect(confirm).toBeDisabled();
  await page.keyboard.press('Escape');
  await expect(dialog).toBeVisible();
  mock.finish();
  await expect(dialog).not.toBeVisible();
  await expect(page.getByText('Registry mengonfirmasi akses Review Node telah dicabut.')).toBeVisible();
  await expect(page.getByText('Akses dicabut', { exact: true })).toBeVisible();
  await expect(page.getByText('Akses node dicabut', { exact: true })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Cabut akses Review Node' })).toHaveCount(0);
  expect(mock.posts()).toBe(1);
  expect(mock.reads()).toBe(2);
});

for (const [outcome, message] of [
  ['deny', 'Pencabutan ditolak'],
  ['lost', 'Hasil pencabutan belum terkonfirmasi'],
]) {
  test(`${outcome} is visible, does not auto-retry, and refreshes actual status`, async ({ page }) => {
    const mock = await registry(page, outcome);
    await page.goto('/');
    await page.getByRole('button', { name: 'Cabut akses Review Node' }).click();
    const dialog = page.getByRole('dialog');
    await dialog.getByRole('textbox').fill(originalNode.id);
    await dialog.getByRole('button', { name: 'Cabut akses sekarang' }).click();
    mock.finish();
    await expect(page.getByRole('alert')).toContainText(message);
    await expect(dialog).not.toBeVisible();
    expect(mock.posts()).toBe(1);
    expect(mock.reads()).toBe(2);
    if (outcome === 'lost') {
      await expect(page.getByText('Akses dicabut', { exact: true })).toBeVisible();
    } else {
      await expect(page.getByRole('button', { name: 'Cabut akses Review Node' })).toBeVisible();
    }
  });
}

test('lost response reads archived node and requires manual retry for pending fences', async ({ page }) => {
  const archived = {...originalNode, revokedAt:originalNode.createdAt + 1000};
  let posts = 0;
  await page.route('**/v1/nodes', (route) => route.fulfill({json:{nodes:posts ? [] : [originalNode]}}));
  await page.route('**/v1/audit', (route) => route.fulfill({json:{events:[]}}));
  await page.route('**/v1/nodes/revoke-fixture/revoke', (route) => {
    posts++;
    return posts === 1 ? route.abort('connectionreset') :
      route.fulfill({json:{node:archived, propagation:'complete', pending:[]}});
  });
  await page.route('**/v1/nodes/revoke-fixture/revocation', (route) =>
    route.fulfill({json:{node:archived,propagation:'pending',pending:['kms']}}));
  await page.goto('/');
  await page.getByRole('button',{name:'Cabut akses Review Node'}).click();
  const confirm = async () => {
    await page.getByRole('dialog').getByRole('textbox').fill(originalNode.id);
    await page.getByRole('button',{name:'Cabut akses sekarang'}).click();
  };
  await confirm();
  await expect(page.getByRole('alert')).toContainText('masih tertunda');
  expect(posts).toBe(1);
  await page.getByRole('button',{name:'Lanjutkan pencabutan'}).click();
  await confirm();
  await expect(page.getByText('Registry, penyimpanan snapshot, dan KMS mengonfirmasi',{exact:false})).toBeVisible();
  expect(posts).toBe(2);
});
