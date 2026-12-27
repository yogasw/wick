import {expect,test} from '@playwright/test';

test('Gate leaves idle inventory manual; Audit loads on visit; rate limit does not retry idle reads',async({page})=>{
  await page.clock.install();
  let nodes=0,audit=0,limited=false;
  await page.route('**/v1/nodes',r=>{
    nodes++;
    return r.fulfill(limited?{status:429}:{json:{nodes:[],mode:'manage'}});
  });
  await page.route('**/v1/audit',r=>{audit++;return r.fulfill({json:{events:[]}});});
  await page.goto('/#devices');
  await expect(page.getByRole('link',{name:'Pairing guide'})).toBeVisible();
  expect(nodes).toBe(1);expect(audit).toBe(0);
  await page.clock.fastForward(60_000);
  expect(nodes).toBe(1);
  await page.evaluate(()=>{Object.defineProperty(document,'hidden',{configurable:true,value:true});document.dispatchEvent(new Event('visibilitychange'));});
  await page.clock.fastForward(180_000);
  expect(nodes).toBe(1);
  await page.evaluate(()=>{Object.defineProperty(document,'hidden',{configurable:true,value:false});document.dispatchEvent(new Event('visibilitychange'));});
  await page.clock.fastForward(30_001);
  expect(nodes).toBe(1);
  await page.getByRole('button',{name:'Refresh devices'}).click();
  await expect.poll(()=>nodes).toBe(2);
  await page.getByRole('navigation',{name:'Workspace'}).getByRole('link',{name:'Audit',exact:true}).click();
  await expect.poll(()=>audit).toBe(1);
  await page.clock.fastForward(300_000);
  expect(nodes).toBe(2);expect(audit).toBe(1);
  limited=true;
  await page.getByRole('navigation',{name:'Workspace'}).getByRole('link',{name:'Devices',exact:true}).click();
  await expect(page.getByText('Previous status is not verified.',{exact:false})).toBeVisible();
  expect(nodes).toBe(3);
  await page.clock.fastForward(300_000);
  expect(nodes).toBe(3);
});
