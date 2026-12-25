import {expect,test} from '@playwright/test';

test('backup card measures verified throughput and stays compact on mobile',async({page})=>{
 const started=Date.now()-60000;
 let sample=0,complete=false;
 await page.setViewportSize({width:360,height:800});
 await page.route('**/v1/**',route=>{
  const path=new URL(route.request().url()).pathname;
  if(path==='/v1/nodes')return route.fulfill({json:{nodes:[{id:'fixture',label:'Backup fixture',platform:'linux',fingerprint:'a'.repeat(43),createdAt:started,lastSeen:started,revokedAt:null,version:'1.0'}]}});
  if(path==='/v1/audit')return route.fulfill({json:{events:[]}});
  if(path==='/v1/storage/progress'){
   const n=complete?4:1+sample,checkedAt=started+60000+sample*10000;sample++;
   return route.fulfill({json:{status:'configured',checkedAt,rows:[{nodeId:'fixture',generation:1,totalChunks:4,stagedChunks:n,promotedChunks:n,verifiedChunks:n,cipherBytes:4*1048576,verifiedBytes:n*1048576,startedAt:started,updatedAt:checkedAt,receiptCommitted:complete}]}});
  }
  return route.fulfill({json:{status:'unavailable'}});
 });
 await page.goto('/#storage');
 const card=page.getByRole('region',{name:'Encrypted backup progress'});
 await expect(card.getByText('25.0%')).toBeVisible();
 await expect(card.getByText('Verified speed',{exact:true})).toBeVisible();
 await card.getByRole('button',{name:'Refresh progress'}).click();
 await expect(card.getByText('50.0%')).toBeVisible();
 await expect(card.getByText('838.9 Kbps')).toBeVisible();
 await expect(card.getByRole('progressbar',{name:'Verified encrypted bytes'})).toHaveAttribute('value',String(2*1048576));
 expect(await page.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth)).toBe(true);
 await card.locator('summary').click();
 await expect(card.getByText('Temporary storage')).toBeVisible();
 complete=true;
 await card.getByRole('button',{name:'Refresh progress'}).click();
 await expect(card.getByText('100.0%')).toBeVisible();
 await expect(card.getByText('Complete',{exact:true})).toBeVisible();
});

test('backup refresh shows pending feedback and keeps one request in flight', async ({page}) => {
  let progressRequests = 0;
  let releaseRefresh: () => void = () => {};
  const holdRefresh = new Promise<void>(resolve => { releaseRefresh = resolve; });
  await page.route('**/v1/nodes', route => route.fulfill({json: {nodes: []}}));
  await page.route('**/v1/storage/progress', async route => {
    progressRequests++;
    if (progressRequests === 2) await holdRefresh;
    await route.fulfill({json: {status: 'configured', checkedAt: Date.now(), rows: []}});
  });
  await page.goto('/#storage');
  const card = page.getByRole('region', {name: 'Encrypted backup progress'});
  const refresh = card.getByRole('button', {name: 'Refresh progress'});
  await expect(card.getByText('No current authorized backup transfer', {exact: false})).toBeVisible();
  await expect(card.getByText('Auto-refresh checks every 30 seconds', {exact: false})).toContainText(
    'every 120 seconds when idle',
  );
  expect(progressRequests).toBe(1);
  await refresh.click();
  try {
    await expect(card.getByRole('button', {name: 'Refreshing…'})).toBeDisabled();
    expect(progressRequests).toBe(2);
  } finally {
    releaseRefresh();
  }
  await expect(refresh).toBeEnabled();
  expect(progressRequests).toBe(2);
});
