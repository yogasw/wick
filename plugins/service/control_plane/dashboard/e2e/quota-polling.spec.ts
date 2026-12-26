import {expect,test} from '@playwright/test';

test('Gate polls only visible inventory, loads audit on visit, and backs off from rate limits',async({page})=>{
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
  await page.clock.fastForward(2);
  await expect.poll(()=>nodes).toBe(2);
  await expect(page.getByRole('link',{name:'Pairing guide'})).toBeVisible();
  await page.getByRole('navigation',{name:'Workspace'}).getByRole('link',{name:'Audit',exact:true}).click();
  await expect.poll(()=>audit).toBe(1);
  expect(nodes).toBe(2);
  await page.getByRole('navigation',{name:'Workspace'}).getByRole('link',{name:'Devices',exact:true}).click();
  limited=true;
  await page.clock.fastForward(120_000);
  await expect(page.getByText('Previous status is not verified.',{exact:false})).toBeVisible();
  expect(nodes).toBe(3);
  await page.clock.runFor(1000);
  await page.clock.fastForward(119_000);
  expect(nodes).toBe(3);
});
