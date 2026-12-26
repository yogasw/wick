import { expect, test, type Page } from '@playwright/test';

const workspace='test-workspace';
const kilo={id:'kilo',label:'Kilo',platform:'linux',fingerprint:'a'.repeat(43),createdAt:Date.now()-60_000,lastSeen:Date.now(),revokedAt:null,version:'fixture'};
const light={...kilo,id:'light-node',label:'Light node'};
const pairingSetup={workspaceId:workspace,deviceOrigin:'https://device.example.test'};
const infrastructure={workerName:'gate-test',dashboardOrigin:'https://gate.example.test',deviceOrigin:pairingSetup.deviceOrigin,workspaceId:workspace,registry:'responding',commandSigner:true,kmsRevoker:true,snapshotRevoker:false,syncRequests:false,ownerPolicyStepUp:true,workspaceRecoveryDeposit:true};
const proposal={scope:{purpose:'workspace-recovery',workspace,dataset:'db',sender:kilo.id,receiver:'workspace-recovery',keyId:'key',keyEpoch:1,recoveryFingerprint:'b'.repeat(64),envelopeSHA256:'c'.repeat(64)},enabled:true,expectedRevision:0};

async function registry(page:Page,mode:'manage'|'readonly'='manage'){
  await page.route('**/v1/nodes',route=>route.fulfill({json:{nodes:[kilo,light],pairingSetup,mode,infrastructure}}));
  await page.route('**/v1/audit',route=>route.fulfill({json:{events:[]}}));
}
test('device recovery approval is exact, singular, and reflects independent R2 verification',async({page})=>{
  await page.setViewportSize({width:360,height:820});
  await registry(page);
  let status='original-not-mirrored',challenges=0,commits=0;
  await page.route('**/v1/owner/policy/workspace-recovery?*',route=>{
    const node=new URL(route.request().url()).searchParams.get('node');
    return route.fulfill({json:node===kilo.id?{proposal,status}:{proposal:null,status:'not-configured'}});
  });
  await page.addInitScript(()=>{
    Object.defineProperty(navigator.credentials,'get',{value:async()=>({
      type:'public-key',rawId:new Uint8Array([4]).buffer,response:{clientDataJSON:new Uint8Array([1]).buffer,authenticatorData:new Uint8Array([2]).buffer,signature:new Uint8Array([3]).buffer,userHandle:null},
    })});
  });
  await page.route('**/v1/owner/policy/challenge',route=>{
    expect(route.request().postDataJSON()).toEqual({kind:'envelope',proposal});challenges++;
    return route.fulfill({json:{challenge:'A'.repeat(43),rpId:'127.0.0.1',allowCredentials:[{type:'public-key',id:'BA'}],userVerification:'required',timeout:45_000}});
  });
  await page.route('**/v1/owner/policy/commit',route=>{
    const data=route.request().postDataJSON();
    expect(data.kind).toBe('envelope');expect(data.proposal).toEqual(proposal);commits++;status='approved';
    return route.fulfill({json:{revision:1}});
  });
  await page.goto('/#devices');
  const card=page.getByRole('article',{name:'Device Kilo'});
  await expect(card.getByText('Action required',{exact:true})).toHaveCount(0);
  await page.getByRole('button',{name:'Manage device Kilo'}).click();
  const panel=page.getByRole('region',{name:'R2 workspace recovery · Kilo'});
  await expect(panel.getByText('Original recovery copy not verified in R2')).toBeVisible();
  const approve=panel.getByRole('button',{name:'Approve R2 recovery with passkey'});
  await expect(approve).toHaveCount(0);
  status='ready';await panel.getByRole('button',{name:'Recheck recovery'}).click();
  await expect(approve).toBeEnabled();
  await expect(card.getByText('Action required',{exact:true})).toBeVisible();
  await expect(card.getByRole('button',{name:'Review R2 recovery for Kilo'})).toBeVisible();
  await expect(panel.getByText('b'.repeat(12)+'…'+'b'.repeat(8))).toBeVisible();
  await panel.getByText('Recovery fingerprints').click();
  await expect(panel.getByText(proposal.scope.recoveryFingerprint,{exact:true})).toBeVisible();
  await approve.click();
  await expect(panel.getByText('Approved · waiting for device upload')).toBeVisible();
  await expect(approve).toHaveCount(0);
  await expect(card.getByText('Action required',{exact:true})).toHaveCount(0);
  await page.reload();
  await page.getByRole('button',{name:'Manage device Kilo'}).click();
  await expect(panel.getByText('Approved · waiting for device upload')).toBeVisible();
  await expect(approve).toHaveCount(0);
  status='awaiting-replica';await panel.getByRole('button',{name:'Recheck recovery'}).click();
  await expect(panel.getByText('Replica not verified yet')).toBeVisible();
  status='verified';await panel.getByRole('button',{name:'Recheck recovery'}).click();
  await expect(panel.getByText('Encrypted R2 recovery verified')).toBeVisible();
  await expect(approve).toHaveCount(0);
  expect(await page.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth)).toBe(true);
  await page.getByRole('button',{name:'Manage device Light node'}).click();
  const other=page.getByRole('region',{name:'R2 workspace recovery · Light node'});
  await expect(other.getByText('No recovery proposal')).toBeVisible();
  await expect(other.getByRole('button',{name:'Approve R2 recovery with passkey'})).toHaveCount(0);
  expect(challenges).toBe(1);expect(commits).toBe(1);
});
test('read-only owner cannot approve recovery',async({page})=>{
  await registry(page,'readonly');
  await page.route('**/v1/owner/policy/workspace-recovery?*',route=>route.fulfill({json:{proposal,status:'ready'}}));
  await page.goto('/#devices');
  await page.getByRole('button',{name:'Manage device Kilo'}).click();
  const panel=page.getByRole('region',{name:'R2 workspace recovery · Kilo'});
  await expect(panel.getByText('Approval pending')).toBeVisible();
  await expect(panel.getByRole('button',{name:'Approve R2 recovery with passkey'})).toHaveCount(0);
});

test('bounded approval checks rotate to remaining devices and show unchecked state',async({page})=>{
  await page.clock.install();
  await page.setViewportSize({width:360,height:800});
  const devices=Array.from({length:9},(_,i)=>({...kilo,id:'node-'+i,label:'Device '+i}));
  const checks:string[]=[];
  await page.route('**/v1/nodes',route=>route.fulfill({json:{nodes:devices,pairingSetup,mode:'manage',infrastructure}}));
  await page.route('**/v1/audit',route=>route.fulfill({json:{events:[]}}));
  await page.route('**/v1/owner/policy/workspace-recovery?*',route=>{
    const node=new URL(route.request().url()).searchParams.get('node')!;
    checks.push(node);
    return route.fulfill({json:node==='node-8'?{proposal:{...proposal,scope:{...proposal.scope,sender:node}},status:'ready'}:{proposal:null,status:'not-configured'}});
  });
  await page.goto('/#devices');
  const last=page.getByRole('article',{name:'Device Device 8'});
  await expect(last.getByText('Approval status not fully checked')).toBeVisible();
  await expect.poll(()=>checks.length).toBe(8);
  expect(checks).not.toContain('node-8');
  await page.clock.fastForward(120_001);
  expect(checks.length).toBe(8);
  await page.getByRole('button',{name:'Refresh devices'}).click();
  await expect(last.getByText('Action required',{exact:true})).toBeVisible();
  expect(checks).toContain('node-8');
  await expect(last.getByRole('button',{name:'Review R2 recovery for Device 8'})).toBeVisible();
  expect(await page.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth)).toBe(true);
});

test('Devices dock notification follows genuine approvals across tabs and fails closed when status is unknown',async({page})=>{
  await page.clock.install();
  await page.setViewportSize({width:320,height:740});
  let status='ready',registryAvailable=true,reads=0;
  await page.route('**/v1/nodes',r=>registryAvailable?r.fulfill({json:{nodes:[kilo,light],pairingSetup,mode:'manage',infrastructure}}):r.fulfill({status:403,json:{error:'access_required'}}));
  await page.route('**/v1/audit',r=>r.fulfill({json:{events:[]}}));
  await page.route('**/v1/owner/policy/workspace-recovery?*',r=>{
    reads++;
    const id=new URL(r.request().url()).searchParams.get('node');
    return r.fulfill({json:id===kilo.id?{proposal,status}:{proposal:null,status:'not-configured'}});
  });
  await page.goto('/#home');
  const nav=page.getByRole('navigation',{name:'Workspace'}),devices=nav.getByRole('link',{name:'Devices',exact:true});
  const dot=devices.locator('.dock-approval-dot');
  await expect(dot).toBeVisible();
  await expect(devices).toHaveAccessibleDescription('Action required on 1 device');
  await expect(nav.locator('.dock-approval-dot')).toHaveCount(1);
  await expect.poll(()=>reads).toBe(2);
  await nav.getByRole('link',{name:'Security',exact:true}).click();
  await expect(dot).toBeVisible();
  await nav.getByRole('link',{name:'Audit',exact:true}).click();
  await expect(dot).toBeVisible();
  expect(reads).toBe(2); // tab navigation does not restart the status loop
  status='approved';
  await page.clock.fastForward(300_001);
  await expect(dot).toHaveCount(0);
  expect(reads).toBe(2); // outside Devices, expired evidence is not re-polled
  await expect(devices).not.toHaveAccessibleDescription(/Action required/);
  await devices.click();
  await expect.poll(()=>reads).toBe(4);
  await expect(dot).toHaveCount(0);
  status='ready';
  await page.clock.fastForward(360_001);
  await expect(dot).toHaveCount(0);
  await page.getByRole('button',{name:'Refresh devices'}).click();
  await expect(dot).toBeVisible();
  registryAvailable=false;
  await page.clock.fastForward(120_001);
  await page.getByRole('button',{name:'Refresh devices'}).click();
  await expect(dot).toHaveCount(0);
  expect(await page.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth)).toBe(true);
});

test('read-only owner sees no notification for an otherwise pending device approval',async({page})=>{
  let reads=0;
  await registry(page,'readonly');
  await page.route('**/v1/owner/policy/workspace-recovery?*',r=>{reads++;return r.fulfill({json:{proposal,status:'ready'}});});
  await page.goto('/#home');
  const nav=page.getByRole('navigation',{name:'Workspace'});
  await expect(page.getByRole('heading',{name:'Wick Gate',exact:true})).toBeVisible();
  await expect(page.getByText('Registry connected',{exact:true})).toBeVisible();
  await expect(nav.locator('.dock-approval-dot')).toHaveCount(0);
  expect(reads).toBe(0);
  await nav.getByRole('link',{name:'Devices',exact:true}).click();
  await expect(nav.locator('.dock-approval-dot')).toHaveCount(0);
});
