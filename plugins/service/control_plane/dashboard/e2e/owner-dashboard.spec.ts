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
  await page.goto('/#devices');
  await expect(page.getByRole('heading', { name: 'Registry fixture' })).toBeVisible();
  await expect(page.getByText('Node paired')).toHaveCount(0);
  await page.getByRole('navigation', { name: 'Workspace' }).getByRole('link', { name: 'Audit', exact: true }).click();
  await expect(page.getByText('Node paired')).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Registry fixture' })).toHaveCount(0);
  await expect(page.getByText('not-for-ui')).toHaveCount(0);
  await expect(page.getByRole('button', { name: /approve|backup/i })).toHaveCount(0);
  expect(methods).toEqual(['GET', 'GET']);
  const { violations } = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa']).analyze();
  expect(violations.map(({ id }) => id)).toEqual([]);
});

test('gate owner authorization and clear old rows', async ({ page }) => {
  let deny = false;
  await page.route('**/v1/nodes', (route) => route.fulfill({ json: { nodes: [node] } }));
  await page.route('**/v1/audit', (route) => route.fulfill(deny ? { status: 401 } : { json: { events: [] } }));
  await page.goto('/#devices');
  await expect(page.getByRole('heading', { name: 'Registry fixture' })).toBeVisible();
  deny = true;
  await page.getByRole('button', { name: 'Refresh devices' }).click();
  await expect(page.getByRole('alert')).toContainText('Owner access required');
  await expect(page.getByRole('heading', { name: 'Registry fixture' })).toHaveCount(0);
  deny = false;
  await page.getByRole('button', { name: 'Refresh devices' }).click();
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
  await expect(page.getByRole('alert')).toContainText('Owner access required');
  await expect(page.getByRole('button', { name: 'Sign in again' })).toBeVisible();
  expect(followed).toBe(false);
});

test('readonly mode from the Worker hides pairing and revoke', async ({ page }) => {
  await page.route('**/v1/nodes', (route) => route.fulfill({ json: { nodes: [node], mode: 'readonly' } }));
  await page.route('**/v1/audit', (route) => route.fulfill({ json: { events: [] } }));
  await page.goto('/#devices');
  await expect(page.getByRole('heading', { name: 'Registry fixture' })).toBeVisible();
  await expect(page.locator('.dock-profile summary')).toHaveAccessibleName('Account');
  await page.locator('.dock-profile summary').click();
  await expect(page.getByText('Viewer profile', { exact: true })).toBeVisible();
  await expect(page.getByRole('button', { name: /Revoke access|Create pairing code/ })).toHaveCount(0);
  await expect(page.getByRole('link', { name: 'Pair device' })).toHaveCount(0);
});

test('Sign out ends the Access session through the logout path', async ({ page }) => {
  await page.route('**/v1/nodes', (route) => route.fulfill({ json: { nodes: [node] } }));
  await page.route('**/v1/audit', (route) => route.fulfill({ json: { events: [] } }));
  let loggedOut = false;
  await page.route('**/cdn-cgi/access/logout', (route) => {
    loggedOut = true;
    return route.fulfill({ contentType: 'text/html', body: '<p>signed out</p>' });
  });
  await page.goto('/#devices');
  await expect(page.getByRole('heading', { name: 'Registry fixture' })).toBeVisible();
  await page.locator('.dock-profile summary').click();
  await page.getByRole('button', { name: 'Sign out' }).click();
  await expect(page).toHaveURL(/\/cdn-cgi\/access\/logout$/);
  expect(loggedOut).toBe(true);
});

test('reports only an unconnected R2 destination and keeps it separate from Devices', async ({ page }) => {
  let deny = false;
  let devices = [];
  await page.setViewportSize({ width: 360, height: 820 });
  await page.route('**/v1/nodes', route => route.fulfill({ json: { nodes: devices } }));
  await page.route('**/v1/audit', route => route.fulfill(deny ? { status: 401 } : { json: { events: [] } }));
  await page.goto('/#storage');
  const storage = page.getByRole('region', { name: 'No R2 destination connected' });
  await expect(storage).toBeVisible();
  await expect(storage).toContainText('Storage usage is unavailable');
  await expect(storage.getByRole('link', { name: /Open bucket/ })).toHaveCount(0);
  await expect(page.getByText(/test uploads|wick-controlplane-staging-20261218|\bKilo\b/i)).toHaveCount(0);
  await page.getByRole('link', { name: 'Set up a device' }).click();
  await expect(page.getByRole('heading', { name: 'No devices paired' })).toBeVisible();
  await expect(page.getByText('Device list checked:', { exact: false })).toBeVisible();
  devices = [{ ...node, label: 'West office server' }];
  await page.getByRole('button', { name: 'Refresh devices' }).click();
  await expect(page.getByRole('heading', { name: 'West office server' })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'No devices paired' })).toHaveCount(0);
  await expect(page.getByText(/\bKilo\b/i)).toHaveCount(0);
  deny = true;
  await page.goto('/#storage');
  await page.reload();
  await expect(page.getByRole('alert')).toContainText('Owner access required');
  await expect(storage).toHaveCount(0);
});

test('security is isolated from R2 and the dock profile holds account controls', async ({ page }) => {
  await page.route('**/v1/nodes', (route) => route.fulfill({ json: { nodes: [] } }));
  await page.route('**/v1/audit', (route) => route.fulfill({ json: { events: [] } }));
  await page.goto('/#security');
  await expect(page.getByRole('heading', { name: 'Security', exact: true })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Hybrid post-quantum encryption' })).toBeVisible();
  await expect(page.getByText('Check on Wick', { exact: true })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Remote key management (KMS)' })).toBeVisible();
  await expect(page.getByText('Remote unlock not enabled', { exact: true })).toBeVisible();
  await expect(page.getByRole('link', { name: /Open bucket/ })).toHaveCount(0);
  await expect(page.getByRole('main').getByRole('button', { name: 'Sign out' })).toHaveCount(0);
  const profile = page.locator('.dock-profile');
  const owner = profile.locator('summary');
  await owner.click();
  await expect(profile.getByRole('button', { name: 'Sign out' })).toBeVisible();
  await profile.getByLabel('Theme').selectOption('midnight');
  await profile.getByLabel('Theme').press('Escape');
  await expect(owner).toBeFocused();
  await expect(profile.getByRole('button', { name: 'Sign out' })).toBeHidden();
  await expect(page.locator('.gate-shell')).toHaveAttribute('data-theme', 'midnight');
  await page.reload();
  await expect(page.locator('.gate-shell')).toHaveAttribute('data-theme', 'midnight');
  const { violations } = await new AxeBuilder({ page }).withTags(['wcag2a','wcag2aa','wcag21aa']).analyze();
  expect(violations.map(({ id }) => id)).toEqual([]);
});


test('Home owns the Gate mark and the account popover fits above the dock at 320px and 360px', async ({ page }) => {
  await page.route('**/v1/nodes', route => route.fulfill({ json: { nodes: [], mode: 'manage' } }));
  await page.route('**/v1/audit', route => route.fulfill({ json: { events: [] } }));
  await page.goto('/#home');
  const brand = page.getByRole('heading', { name: 'Wick Gate', exact: true });
  await expect(brand.locator('.mark')).toBeVisible();
  const dock = page.getByRole('navigation', { name: 'Workspace' });
  const profile = page.locator('.dock-profile');
  const owner = profile.locator('summary');
  await expect(owner).toHaveAccessibleName('Account');
  await expect(owner.getByText('Account', { exact: true })).toBeVisible();
  for (const width of [320, 360, 1280]) {
    await page.setViewportSize({ width, height: 760 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
    const hits = [...await dock.getByRole('link').all(), owner];
    expect(hits).toHaveLength(6);
    for (const target of hits) {
      const box = await target.boundingBox();
      expect(box.width).toBeGreaterThanOrEqual(44);
      expect(box.height).toBeGreaterThanOrEqual(44);
      expect(box.x).toBeGreaterThanOrEqual(0);
      expect(box.x + box.width).toBeLessThanOrEqual(width);
    }
    const accountIcon = await owner.locator('svg').boundingBox();
    const homeIcon = await dock.getByRole('link', { name: 'Home' }).locator('svg').boundingBox();
    expect(Math.abs(accountIcon.y - homeIcon.y)).toBeLessThan(1);
    await owner.click();
    const menu = profile.locator('.profile-menu');
    await expect(menu.getByLabel('Theme')).toBeVisible();
    const bounds = await menu.boundingBox();
    const avatar = await owner.boundingBox();
    expect(bounds.x).toBeGreaterThanOrEqual(0);
    expect(bounds.x + bounds.width).toBeLessThanOrEqual(width);
    expect(bounds.y).toBeGreaterThanOrEqual(0);
    expect(bounds.y + bounds.height).toBeLessThan(avatar.y);
    await page.getByRole('heading', { name: 'Wick Gate', exact: true }).click();
    await expect(menu).toBeHidden();
  }
  await owner.focus();
  await page.keyboard.press('Enter');
  await expect(profile.getByRole('button', { name: 'Sign out' })).toBeVisible();
  await profile.getByLabel('Theme').press('Escape');
  await expect(owner).toBeFocused();
  await expect(profile.getByRole('button', { name: 'Sign out' })).toBeHidden();
  await dock.getByRole('link', {name:'Devices'}).click();
  await expect(page.locator('main .mark')).toHaveCount(0);
  await expect(brand).toHaveCount(0);
  await expect(owner).toBeVisible();
});

test('deployment without enrollment points to Devices but does not issue unusable codes', async ({ page }) => {
  test.skip(process.env.TEST_ENROLLMENT !== 'false', 'Runs against the owner-only deployment profile');
  await page.setViewportSize({ width: 360, height: 820 });
  await page.route('**/v1/nodes', route => route.fulfill({ json: { nodes: [], mode: 'manage' } }));
  await page.route('**/v1/audit', route => route.fulfill({ json: { events: [] } }));
  await page.goto('/#storage');
  await page.getByRole('link', { name: 'Set up a device' }).click();
  await expect(page.getByRole('heading', { name: 'Pairing is not available here yet' })).toBeVisible();
  await page.getByRole('link', { name: 'Pairing guide' }).click();
  await expect(page.getByRole('heading', { name: 'Pairing is not available here yet' })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Create pairing code' })).toHaveCount(0);
  const { violations } = await new AxeBuilder({ page }).withTags(['wcag2a','wcag2aa','wcag21aa']).analyze();
  expect(violations.map(({ id }) => id)).toEqual([]);
});

test('Home summarizes actual Gate worker roles and links to detail pages', async ({page}) => {
  const setup={deviceOrigin:'https://devices.example.test',workspaceId:'real-workspace'};
  const infrastructure={workerName:'real-gate-worker',dashboardOrigin:'https://gate.example.test',deviceOrigin:setup.deviceOrigin,workspaceId:setup.workspaceId,registry:'responding',commandSigner:false,kmsRevoker:false,snapshotRevoker:false,syncRequests:false};
  await page.route('**/v1/nodes', route=>route.fulfill({json:{nodes:[{...node,lastSeen:Date.now(),version:'real-build'}],pairingSetup:setup,infrastructure}}));
  await page.route('**/v1/audit', route=>route.fulfill({json:{events:[]}}));
  await page.setViewportSize({width:360,height:820});
  await page.goto('/');
  const overview=page.getByLabel('Workspace summary');
  await expect(overview.getByText('1 paired',{exact:true})).toBeVisible();
  await expect(overview.getByText('1 of 3 configured')).toBeVisible();
  await expect(page.getByRole('heading',{name:'real-gate-worker'})).toBeVisible();
  await expect(page.getByText(setup.deviceOrigin,{exact:true})).toBeVisible();
  expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBe(360);
  await overview.getByRole('link',{name:/R2 Storage/}).click();
  await expect(page.getByRole('heading',{name:'R2 Storage',exact:true})).toBeVisible();
  await page.getByRole('navigation',{name:'Workspace'}).getByRole('link',{name:'Home',exact:true}).click();
  await overview.getByRole('link',{name:/Wick devices/}).click();
  await expect(page.getByRole('heading',{name:'Devices',exact:true})).toBeVisible();
  await expect(page.getByRole('heading',{name:'Gate connection',exact:true})).toHaveCount(0);
});

test('Workers card opens a dedicated guide with live status and copyable agent checklist',async({page})=>{
  const setup={deviceOrigin:'https://devices.example.test',workspaceId:'real-workspace'};
  const infrastructure={workerName:'real-gate-worker',dashboardOrigin:'https://gate.example.test',deviceOrigin:setup.deviceOrigin,workspaceId:setup.workspaceId,registry:'responding',commandSigner:false,kmsRevoker:false,snapshotRevoker:false,syncRequests:false};
  await page.route('**/v1/nodes',route=>route.fulfill({json:{nodes:[node],pairingSetup:setup,infrastructure}}));
  await page.route('**/v1/audit',route=>route.fulfill({json:{events:[]}}));
  await page.goto('/#home');
  await page.getByRole('link',{name:/Cloudflare Workers/}).click();
  await expect(page).toHaveURL(/#workers$/);
  await expect(page.getByRole('heading',{name:'Cloudflare Workers',exact:true})).toBeVisible();
  await expect(page.getByRole('heading',{name:'Private command signer',exact:true})).toBeVisible();
  await expect(page.getByText('Not linked',{exact:true})).toHaveCount(2);
  await expect(page.getByText('real-gate-worker',{exact:true})).toBeVisible();
  await expect(page.getByRole('button',{name:'Copy agent brief'})).toBeVisible();
  await page.getByText('Preview agent instructions',{exact:true}).click();
  await expect(page.locator('.agent-brief')).toContainText('Private command signer: Not linked');
  await expect(page.getByRole('navigation',{name:'Workspace'}).getByRole('link')).toHaveCount(5);
  await page.getByRole('link',{name:'← Home'}).click();
  await expect(page.getByRole('heading',{name:'Wick Gate',exact:true})).toBeVisible();
});

test('R2 page offers actual setup guidance even when a device is already paired',async({page})=>{
  await page.route('**/v1/nodes', route=>route.fulfill({json:{nodes:[{...node,lastSeen:Date.now(),version:'actual'}]}}));
  await page.route('**/v1/audit', route=>route.fulfill({json:{events:[]}}));
  await page.goto('/#storage');
  await expect(page.getByRole('heading',{name:'No R2 destination connected'})).toBeVisible();
  await expect(page.getByText('1 paired',{exact:true})).toBeVisible();
  await expect(page.getByRole('link',{name:'Set up a device'})).toHaveCount(0);
  const help=page.getByRole('button',{name:'R2 setup help'});
  await expect(help).toHaveAttribute('aria-expanded','false');
  await expect(page.getByRole('heading',{name:'Connect R2 — setup guide'})).toBeHidden();
  await help.click();
  await expect(help).toHaveAttribute('aria-expanded','true');
  await expect(page.getByRole('heading',{name:'Connect R2 — setup guide'})).toBeVisible();
  await expect(page.getByText('Not ready for manual activation.')).toBeVisible();
  await expect(page.getByText(/R2 does not have a staging or production setting/)).toBeVisible();
  await expect(page.getByText('Owner — choose a private backup bucket.')).toBeVisible();
  await page.getByText('Manual binding reference (after the services are installed)').click();
  await expect(page.getByText('SnapshotGrantVerifier',{exact:true})).toBeVisible();
  await expect(page.getByRole('button',{name:'Copy R2 setup brief'})).toBeVisible();
  await page.getByText('Preview agent instructions',{exact:true}).click();
  await expect(page.locator('.agent-brief')).toContainText('SYNC_AUTHORITY');
  await help.click();
  await expect(help).toHaveAttribute('aria-expanded','false');
  await expect(page.getByRole('button',{name:'Copy R2 setup brief'})).toBeHidden();
});
