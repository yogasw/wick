import AxeBuilder from '@axe-core/playwright';
import { expect, test } from '@playwright/test';

test('device list shows heartbeat-derived states, exact last ping and collapsed raw info on mobile', async ({ page }, testInfo) => {
  const now = Date.now();
  const fixture = {
    id: 'online', label: 'Kilo', platform: 'linux', fingerprint: 'f'.repeat(43),
    createdAt: now - 7_200_000, lastSeen: now - 2_000,
    revokedAt: null, version: '1.21.0', heartbeatStatus: 'current',
    syncNow: {status: 'published'},
    nativeRuntime: {physicalDelta:'cycle-verified',r2Restore:'off',logicalSync:'off',observedAt:now-2_000},
  };
  const nodes = [
    fixture,
    {...fixture,id:'stale',label:'Light node',platform:'android',lastSeen:now-600_000,heartbeatStatus:'stale',syncNow:{status:'not_ready'}},
    {...fixture,id:'offline',label:'Notebook',platform:'windows',lastSeen:now-90_000_000,heartbeatStatus:'stale'},
    {...fixture,id:'unknown',label:'New device',platform:'darwin',lastSeen:null,heartbeatStatus:'never',version:null},
    {...fixture,id:'revoked',label:'Archived',revokedAt:now,heartbeatStatus:'revoked'},
  ];
  const infrastructure={workerName:'gate-test',dashboardOrigin:'https://gate.example.test',deviceOrigin:null,
    workspaceId:'fixture',registry:'responding',commandSigner:false,kmsRevoker:false,snapshotRevoker:false,
    syncRequests:true,physicalOwnerSetup:true};
  await page.route('**/v1/nodes', route => route.fulfill({json:{nodes,mode:'manage',infrastructure}}));
  await page.route('**/v1/owner/policy/physical?*', route => route.fulfill({json:{proposal:null,status:'not-configured'}}));
  await page.route('**/v1/audit', route => route.fulfill({json:{events:[]}}));
  await page.setViewportSize({width:320,height:820});
  await page.goto('/#devices');
  const row = (label: string) => page.getByRole('article',{name:'Device '+label});
  await expect(row('Kilo').getByText('Online',{exact:true})).toBeVisible();
  await expect(row('Light node').getByText('Stale',{exact:true})).toBeVisible();
  await expect(row('Notebook').getByText('Offline estimate',{exact:true})).toBeVisible();
  await expect(row('New device').getByText('Unknown',{exact:true})).toBeVisible();
  await expect(row('Archived').getByText('Access revoked',{exact:true})).toBeVisible();
  await expect(row('Kilo').getByText('Linux · 1.21.0')).toBeVisible();
  await expect(row('Kilo').locator('time')).toHaveAttribute('datetime', new Date(fixture.lastSeen).toISOString());
  await expect(row('Kilo').getByText('Node reports successful sync check',{exact:true})).toBeVisible();
  await expect(row('New device').getByText('Never',{exact:true})).toBeVisible();
  await page.screenshot({ path: testInfo.outputPath('device-list-320.png'), fullPage:true });
  const info = row('Kilo').getByRole('button',{name:'Technical info for Kilo'});
  await expect(row('Kilo').getByText(fixture.fingerprint,{exact:true})).toBeHidden();
  await info.click();
  await expect(row('Kilo').getByText(fixture.fingerprint,{exact:true})).toBeVisible();
  await expect(row('Kilo').getByText('No round-trip latency was measured.',{exact:false})).toBeVisible();
  await info.click();
  await expect(row('Kilo').getByText(fixture.fingerprint,{exact:true})).toBeHidden();
  await expect(row('Archived').getByRole('button',{name:'Manage device Archived'})).toHaveCount(0);
  await row('Kilo').getByRole('button',{name:'Manage device Kilo'}).click();
  await expect(row('Kilo').getByRole('button',{name:'Sync now Kilo'})).toBeEnabled();
  await row('Light node').getByRole('button',{name:'Manage device Light node'}).click();
  await expect(row('Kilo').getByRole('button',{name:'Sync now Kilo'})).toHaveCount(0);
  await expect(row('Light node').getByRole('button',{name:'Sync now Light node'})).toBeDisabled();
  expect(await page.evaluate(()=>document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  const { violations } = await new AxeBuilder({page}).withTags(['wcag2a','wcag2aa','wcag21aa']).analyze();
  expect(violations.map(({id})=>id)).toEqual([]);
  await page.locator('.dock-profile summary').click();
  await page.getByLabel('Theme').selectOption('midnight');
  await page.getByLabel('Theme').press('Escape');
  await page.screenshot({ path: testInfo.outputPath('device-list-dark-320.png'), fullPage:true });
  expect(await page.evaluate(()=>document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
});
