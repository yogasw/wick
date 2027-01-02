import AxeBuilder from '@axe-core/playwright';
import { expect, test } from '@playwright/test';


const ticket = 'T'.repeat(43);
const pairingSetup = {deviceOrigin:'https://devices.example.test',workspaceId:'exact-workspace'};

async function registry(page, pairing) {
  const posts = [];
  await page.route('**/v1/nodes', (route) => route.fulfill({ json: { nodes: [], pairingSetup } }));
  await page.route('**/v1/audit', (route) => route.fulfill({ json: { events: [] } }));
  await page.route('**/v1/pairings/pair-id', route => route.fulfill({json:{pairingId:'pair-id',expiresAt:Date.now()+300_000,status:'waiting'}}));
  await page.route('**/v1/pairings', async (route) => {
    expect(route.request().method()).toBe('POST');
    expect(route.request().headers().authorization).toBeUndefined();
    posts.push(route.request().postDataJSON());
    await route.fulfill(pairing());
  });
  return posts;
}

test('owner pairs a device: one POST, ticket shown once with a countdown', async ({ page }) => {
  const expiresAt = Date.now() + 300_000;
  const pairingToken = 'wickpair1.' + Buffer.from(JSON.stringify({origin:pairingSetup.deviceOrigin,workspace:pairingSetup.workspaceId,ticket,expiresAt})).toString('base64url');
  const posts = await registry(page, () => ({ status: 201, json: { pairingToken, expiresAt, pairingId:"pair-id",serverTime:expiresAt-300000 } }));
  await page.goto('/#devices/pair');
  await expect(page.getByRole('heading', { name: 'Device setup' })).toBeVisible();
  const create = page.getByRole('button', { name: 'Generate pairing token' });
  await expect(create).toBeDisabled();
  await page.getByLabel('Device label').fill('Laptop A');
  await expect(page.getByLabel('Device fingerprint')).toHaveCount(0);
  await expect(create).toBeEnabled();
  await create.click();
  await expect(page.getByLabel('Pairing token')).toHaveText(pairingToken);
  await expect(page.locator('.countdown')).toHaveText(/^[45]:\d\d$/);
  expect(posts).toEqual([{ label: 'Laptop A', mode: 'invite' }]);
  const { violations } = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa']).analyze();
  expect(violations.map(({ id }) => id)).toEqual([]);
  await page.getByRole('button', { name: 'Generate a new token' }).click();
  await expect(page.getByLabel('Pairing token')).toHaveCount(0);
  await expect(page.getByLabel('Device label')).toHaveValue('');
});

test('pairing limit is explained and no ticket is shown', async ({ page }) => {
  await registry(page, () => ({ status: 429, json: { error: 'registry_limit' } }));
  await page.goto('/#devices/pair');
  await page.getByLabel('Device label').fill('Laptop A');
  await page.getByRole('button', { name: 'Generate pairing token' }).click();
  await expect(page.getByRole('alert')).toContainText('Too many active pairing codes');
  await expect(page.getByLabel('Pairing token')).toHaveCount(0);
});

test('offline is announced and the registry reloads when the connection returns', async ({ page, context }) => {
  let reads = 0;
  await page.route('**/v1/nodes', (route) => { reads++; return route.fulfill({ json: { nodes: [], pairingSetup } }); });
  await page.route('**/v1/audit', (route) => route.fulfill({ json: { events: [] } }));
  await page.goto('/#devices/pair');
  await expect(page.getByRole('heading', { name: 'Device setup' })).toBeVisible();
  await context.setOffline(true);
  await expect(page.getByRole('alert')).toContainText('are offline');
  await expect(page.getByRole('button', { name: 'Generate pairing token' })).toBeDisabled();
  await context.setOffline(false);
  await expect(page.getByRole('alert')).toHaveCount(0);
  await expect.poll(() => reads).toBe(2);
});

test('mobile dock separates workspace pages and keeps pairing under Devices', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 700 });
  await registry(page, () => ({ status: 500 }));
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Wick Gate', exact: true })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Pair your first device' })).toBeVisible();
  await expect(page.getByLabel('Device fingerprint')).toHaveCount(0);
  const nav = page.getByRole('navigation', { name: 'Workspace' });
  await expect(nav).toBeVisible();
  await expect(nav.getByRole('link')).toHaveCount(5);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(320);
  await nav.getByRole('link', { name: 'Devices', exact: true }).focus();
  await page.keyboard.press('Enter');
  await expect(page.getByRole('heading', { name: 'Devices', exact: true })).toBeFocused();
  await expect(nav.getByRole('link', { name: 'Devices' })).toHaveAttribute('aria-current', 'page');
  await expect(page.getByRole('main').getByRole('link', { name: 'Home' })).toBeVisible();
  await page.getByRole('link', { name: 'Pair device', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Pair a device' })).toBeInViewport();
  await expect(nav).toBeVisible();
  await page.getByRole('link', { name: 'All devices' }).click();
  await expect(page.getByLabel('Device fingerprint')).toHaveCount(0);
  await page.setViewportSize({ width: 1280, height: 800 });
  await expect(nav).toBeVisible();
  await expect(page.getByRole('main').getByRole('link', { name: 'Home' })).toHaveCount(0);
});

test('small-screen dock yields when the text keyboard shrinks the visual viewport', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 820 });
  await registry(page, () => ({ status: 500 }));
  await page.goto('/#devices/pair');
  const dock = page.getByRole('navigation', { name: 'Workspace' });
  await expect(dock).toBeVisible();
  await page.getByLabel('Device label').focus();
  await page.evaluate(() => {
    Object.defineProperty(window.visualViewport, 'height', { configurable: true, value: innerHeight - 260 });
    window.visualViewport.dispatchEvent(new Event('resize'));
  });
  await expect(dock).toBeHidden();
  await page.getByLabel('Device label').blur();
  await expect(dock).toBeVisible();
});

test('new invitation polls exact status, hides token when claimed, previews connected device', async ({page}) => {
  const expiresAt = Date.now()+300_000;
  const pairingToken = 'wickpair1.' + Buffer.from(JSON.stringify({origin:pairingSetup.deviceOrigin,workspace:pairingSetup.workspaceId,ticket,expiresAt})).toString('base64url');
  await registry(page, () => ({status:201,json:{pairingToken,pairingId:'pair-id',expiresAt,serverTime:expiresAt-300000}}));
  let checks = 0;
  await page.route('**/v1/pairings/pair-id', route => {
    checks++;
    const node={id:'node-actual',label:'Laptop A',platform:'linux',fingerprint:'f'.repeat(43),createdAt:Date.now(),lastSeen:checks>2?Date.now():null,revokedAt:null,version:checks>2?'actual-build':null};
    return route.fulfill({json:{pairingId:'pair-id',expiresAt,status:checks===1?'waiting':checks===2?'paired':'connected',...(checks>1?{node}:{})}});
  });
  await page.goto('/#devices/pair');
  await page.getByLabel('Device label').fill('Laptop A');
  await page.getByRole('button',{name:'Generate pairing token'}).click();
  await expect(page.getByText('Waiting for device')).toBeVisible();
  await expect(page.getByRole('heading',{name:'Device paired'})).toBeVisible({timeout:10000});
  await expect(page.getByLabel('Pairing token')).toHaveCount(0);
  await expect(page.getByRole('heading',{name:'Device connected'})).toBeVisible({timeout:10000});
  await expect(page.getByText('actual-build',{exact:true})).toBeVisible();
  await expect(page.getByRole('link',{name:'Back to Devices'})).toBeVisible();
});

test('join choice never generates an ordinary token, and install commands contain no token', async ({ page }) => {
  const posts = await registry(page, () => ({ status: 500 }));
  await page.goto('/#devices/pair');
  await page.getByLabel('Device label').fill('Fresh device');
  const create = page.getByRole('button', {name:'Generate pairing token'});
  await expect(create).toBeEnabled();
  await page.getByLabel('Database', {exact:true}).selectOption('join');
  await expect(page.getByText('Joining is not available yet.', {exact:false})).toBeVisible();
  await expect(create).toBeDisabled();
  expect(posts).toEqual([]);
  await page.getByLabel('Database', {exact:true}).selectOption('merge');
  await expect(page.getByText('Merging is not available yet.', {exact:false})).toBeVisible();
  await expect(create).toBeDisabled();
  expect(posts).toEqual([]);
  await expect(page.getByText('curl -fsSL https://yogasw.github.io/wick/install.sh | sh -s -- --with-service control_plane', {exact:true})).toHaveCount(0);
  await page.getByLabel('Wick installation').selectOption('new');
  await expect(page.getByText('curl -fsSL https://yogasw.github.io/wick/install.sh | sh -s -- --with-service control_plane', {exact:true})).toBeVisible();
  await expect(page.getByText('curl -fsSL https://yogasw.github.io/wick/deploy-from-source.sh | bash -s -- --with-service control_plane', {exact:true})).toBeVisible();
  await expect(page.getByLabel('Pairing token')).toHaveCount(0);
  await page.getByLabel('Database', {exact:true}).selectOption('new');
  await expect(create).toBeEnabled();
});

for (const mode of ['join', 'merge']) {
  test(mode + ' logical source uses scoped invitation and never ordinary pairing', async ({ page }) => {
    const expiresAt=Date.now()+300_000;
    const sourceNode={id:'source-kilo',label:'Kilo',platform:'linux',fingerprint:'f'.repeat(43),createdAt:Date.now()-1000,lastSeen:Date.now(),revokedAt:null,version:'test-build'};
    const pins={joinPublicDER:'a',ownerPublicDER:'b',receiptPublicDER:'c',remotePublicDER:'d'};
    const join={decision:{workspace:pairingSetup.workspaceId,sourceNode:sourceNode.id,strategy:'logical-merge',dataset:'all',expiresAt},pins};
    const pairingToken='wickpair2.'+Buffer.from(JSON.stringify({origin:pairingSetup.deviceOrigin,workspace:pairingSetup.workspaceId,ticket,expiresAt,join})).toString('base64url');
    const posts=await registry(page,()=>({status:201,json:{pairingToken,expiresAt,pairingId:'pair-id',serverTime:expiresAt-300000}}));
    await page.route('**/v1/nodes',route=>route.fulfill({json:{
      nodes:[sourceNode],pairingSetup,infrastructure:{
        workerName:'gate-test',dashboardOrigin:'https://gate.example.test',deviceOrigin:pairingSetup.deviceOrigin,workspaceId:pairingSetup.workspaceId,
        registry:'responding',commandSigner:true,kmsRevoker:true,snapshotRevoker:false,syncRequests:false,logicalMappingSetup:true,ownerPolicyStepUp:true,logicalJoinToken:true
      }
    }}));
    await page.goto('/#devices/pair');
    await page.getByLabel('Device label').fill('Fresh Wick');
    await page.getByLabel('Database',{exact:true}).selectOption(mode);
    const create=page.getByRole('button',{name:'Generate pairing token'});
    await expect(create).toBeDisabled();
    await expect(page.getByText('This is logical sync, not a full database restore.',{exact:false})).toBeVisible();
    await page.getByLabel('Existing Wick source').selectOption(sourceNode.id);
    await expect(create).toBeEnabled();
    await create.click();
    await expect(page.getByLabel('Pairing token')).toHaveText(pairingToken);
    expect(posts).toEqual([{label:'Fresh Wick',mode:'invite',database:'join',sourceNode:'source-kilo',dataset:'all',strategy:'logical-merge'}]);
  });
}

test('paired Join waits for catalogs and reviews prepared mapping without reopening pairing', async ({page}) => {
  let stage='waiting-catalog';
  const node={id:'source-kilo',label:'Source',platform:'linux',fingerprint:'f'.repeat(43),createdAt:Date.now()-1000,lastSeen:Date.now(),revokedAt:null,version:'test-build'};
  const recipient={...node,id:'target-wick',label:'Target'};
  await page.route('**/v1/nodes',route=>route.fulfill({json:{
    nodes:[{...node,logicalJoins:[{peerId:recipient.id,role:'source',state:'awaiting-artifact',sourceTrustExpiresAt:null,resumeAvailable:false,match:'not-verified',mapping:{source:stage,recipient:'waiting-catalog',catalogMatch:'waiting',sourceRecords:null,recipientRecords:11,matchedRecords:null}}]},{...recipient,logicalJoins:[{peerId:node.id,role:'recipient',state:'awaiting-artifact',sourceTrustExpiresAt:null,resumeAvailable:false,match:'not-verified',mapping:{source:stage,recipient:'waiting-catalog',catalogMatch:'waiting',sourceRecords:null,recipientRecords:11,matchedRecords:null}}]}],
    pairingSetup,infrastructure:{
      workerName:'gate-test',dashboardOrigin:'https://gate.example.test',deviceOrigin:pairingSetup.deviceOrigin,workspaceId:pairingSetup.workspaceId,
      registry:'responding',commandSigner:true,kmsRevoker:true,snapshotRevoker:false,syncRequests:false,logicalMappingSetup:true,ownerPolicyStepUp:true,logicalJoinToken:true
    }
  }}));
  await page.route('**/v1/audit',route=>route.fulfill({json:{events:[]}}));
  await page.route('**/v1/owner/policy/mappings',route=>route.fulfill({json:{candidates:[]}}));
  await page.goto('/#devices');
  await page.getByRole('button',{name:'Manage device Target'}).click();
  await expect(page.getByRole('article',{name:'Device Target'}).getByText('Mapping: Source Preparing catalog · Recipient Preparing catalog')).toBeVisible();
  await expect(page.getByRole('link',{name:'Review required mapping approvals'})).toHaveCount(0);
  await expect(page.getByText('Waiting for device catalogs.')).toBeVisible();
  stage='awaiting-owner';
  await page.getByRole('button',{name:'Refresh devices'}).click();
  await expect(page.getByRole('link',{name:'Review required mapping approvals'})).toHaveCount(1);
  await page.getByRole('button',{name:'Manage device Source'}).click();
  await page.getByRole('button',{name:'Go to recipient: Target'}).click();
  await expect(page.locator('[id="join:target-wick:source-kilo"]')).toBeFocused();
  await page.getByRole('link',{name:'Review required mapping approvals'}).click();
  await expect(page.getByRole('heading',{name:'Review sync scope'})).toBeVisible();
  await expect(page.getByRole('heading',{name:'Join / combine setup'})).toBeVisible();
  await expect(page.getByRole('button',{name:'Generate pairing token'})).toHaveCount(0);
  await expect(page.getByRole('link',{name:'All devices'})).toBeVisible();
});

test('existing device continues R2 Join and shows independently verified component counts',async({page})=>{
 const source={id:'source-kilo',label:'Kilo',platform:'linux',fingerprint:'f'.repeat(43),createdAt:Date.now()-1000,lastSeen:Date.now(),revokedAt:null,version:'source'};
 const recipient={...source,id:'light-node',label:'Light node'};
 const fixtures={
  nodes:[source,{...recipient,logicalJoins:[{peerId:source.id,role:'recipient',state:'awaiting-artifact',sourceTrustExpiresAt:null,resumeAvailable:false,match:'not-verified',r2Restore:'not-started',mapping:{source:'waiting-catalog',recipient:'waiting-catalog',catalogMatch:'waiting',sourceRecords:null,recipientRecords:null,matchedRecords:null}}]}],
  pairingSetup,infrastructure:{workerName:'gate-test',dashboardOrigin:'https://gate.example.test',deviceOrigin:pairingSetup.deviceOrigin,workspaceId:pairingSetup.workspaceId,registry:'responding',commandSigner:true,kmsRevoker:true,snapshotRevoker:false,syncRequests:false,logicalMappingSetup:true,ownerPolicyStepUp:true,logicalJoinToken:true,r2JoinRestore:true,logicalMatchEnabled:true}
 };
 await page.route('**/v1/nodes',r=>r.fulfill({json:fixtures}));
 await page.route('**/v1/audit',r=>r.fulfill({json:{events:[]}}));
 let rechecks=0;await page.route('**/v1/join-match/recheck',r=>{
  expect(r.request().postDataJSON()).toEqual({recipientNode:recipient.id,sourceNode:source.id});rechecks++;
  const join=fixtures.nodes[1].logicalJoins[0];
  join.matchRecheck={requestedAt:Date.now(),status:'pending'};join.match='not-verified';delete join.dataMatch;
  return r.fulfill({status:202,json:{status:'waiting-for-fresh-evidence',requestedAt:join.matchRecheck.requestedAt}});
 });
 await page.goto('/#devices');
 await page.getByRole('button',{name:'Manage device Light node'}).click();
 await expect(page.getByText('Data match: Not verified',{exact:false})).toBeVisible();
 await expect(page.getByRole('button',{name:'Request fresh match check'})).toHaveCount(0);
 await page.getByRole('button',{name:'Continue Join from R2'}).click();
 await expect(page.getByRole('group',{name:'Authorize R2 restore'})).toContainText('Restore from Kilo');
 await expect(page.getByRole('button',{name:'Approve with passkey'})).toBeVisible();
 await expect(page.getByRole('button',{name:'Generate pairing token'})).toHaveCount(0);
 await page.getByRole('button',{name:'Cancel',exact:true}).click();
 const join=fixtures.nodes[1].logicalJoins[0];
 join.r2Restore='awaiting-envelope';
 await page.getByRole('button',{name:'Refresh devices'}).click();
 await expect(page.getByText('Restore approved · preparing encrypted recovery envelope')).toBeVisible();
 join.r2Restore='envelope-ready';
 await page.getByRole('button',{name:'Refresh devices'}).click();
 await expect(page.getByText('Recovery envelope ready · waiting for R2 snapshot validation')).toBeVisible();
 join.mapping={source:'approved',recipient:'approved',catalogMatch:'matched',sourceRecords:2,recipientRecords:2,matchedRecords:2};
 join.r2Restore='snapshot-validated';join.recoveryIdentity={sourceRecoveryFingerprint:'a'.repeat(64),recipientRecoveryFingerprint:'b'.repeat(64),keyEpoch:2};join.r2Preview={connectorCount:24,customDefinitionCount:1,verifiedAt:Date.now()};
 join.match='different';join.dataMatch={state:'different',checkedAt:Date.now(),components:[{dataset:'connector',expected:1,matched:1,pending:0,conflicts:0,different:0},{dataset:'connector-setting',expected:1,matched:0,pending:0,conflicts:0,different:1}]};
 await page.getByRole('button',{name:'Refresh devices'}).click();
 await expect(page.getByText('R2 snapshot validation reported', {exact:false})).toBeVisible();
 await expect(page.getByLabel('Approved backup recovery key identities')).toContainText('aaaaaaaaaaaa…aaaaaaaa');
 await expect(page.getByLabel('Approved backup recovery key identities')).toContainText('bbbbbbbbbbbb…bbbbbbbb');
 await expect(page.getByText('Workspace RKMS use is not established by this restore.',{exact:false})).toBeVisible();
 await page.getByText('Full SHA-256 recovery fingerprints').click();
 await expect(page.getByText('a'.repeat(64),{exact:true})).toBeVisible();
 await expect(page.getByText('b'.repeat(64),{exact:true})).toBeVisible();
 await expect(page.getByText('Different / conflict',{exact:false})).toBeVisible();
 await expect(page.getByText('Verified evidence differs within the approved scope.',{exact:false})).toBeVisible();
 await expect(page.getByRole('button',{name:'Request fresh match check'})).toBeVisible();
 await expect(page.getByLabel('Verified component matches')).toContainText('0/1 verified · 1 different');
 await page.getByText('Excluded & local-only data',{exact:true}).click();
 await expect(page.getByLabel('Join scope exclusions')).toContainText('Local only — sign in on this device');
 await expect(page.getByLabel('Join scope exclusions')).toContainText('not copied between devices');
 await expect(page.getByText('Devices configured for match verification report current signed evidence after sync.')).toBeVisible();
 await expect(page.getByRole('button',{name:'Retry match check'})).toHaveCount(0);
 join.match='not-verified';delete join.dataMatch;delete join.matchRecheck;
 await page.getByRole('button',{name:'Refresh devices'}).click();
 await expect(page.getByRole('button',{name:'Request fresh match check'})).toBeVisible();
 await expect(page.getByText('If evidence does not arrive, verify match reporting is enabled on both devices.')).toBeVisible();
 join.matchRecheck={status:'timeout',requestedAt:Date.now()-181_000};
 await page.getByRole('button',{name:'Refresh devices'}).click();
 await page.getByRole('button',{name:'Retry match check'}).click();
 await expect(page.getByRole('button',{name:'Retry match check'})).toHaveCount(0);
 await expect(page.getByText('Waiting for fresh signed evidence from both devices.',{exact:false})).toBeVisible();
 expect(rechecks).toBe(1);
 join.matchRecheck.status='complete';
 join.dataMatch={state:'different',checkedAt:Date.now(),components:[{dataset:'connector',expected:1,matched:1,pending:0,conflicts:0,different:0},{dataset:'connector-setting',expected:1,matched:0,pending:0,conflicts:0,different:1}]};
 join.match='different';await page.getByRole('button',{name:'Refresh devices'}).click();
 await expect(page.getByText('Different / conflict',{exact:false})).toBeVisible();

 // Never report Match merely because the UI receives a contradictory claimed
 // state or initial catalog overlap.
 join.match='match';join.dataMatch.state='match';
 await page.getByRole('button',{name:'Refresh devices'}).click();
 await expect(page.getByText('Data match: Not verified',{exact:false})).toBeVisible();
});
