import { expect,test } from '@playwright/test';
import {canonicalPhysicalOwnerProposal,physicalProposalDigest} from '../../sync/physical-owner-contract.ts';
const workspace='test-workspace',node='kilo',sec=Math.floor(Date.now()/1000);
const graph='a'.repeat(64),recovery='b'.repeat(64),hash='d'.repeat(64),ownerFP='A'.repeat(43),receipt='B'.repeat(43);
const trust={format:'wick-control-plane-baseline-trust-v1',workspace,node_id:node,owner_fingerprint:ownerFP,graph_id:graph,receipt_fingerprint:receipt,receipt_public_path:'/state/receipt.der',recovery_fingerprint:recovery,recovery_private_path:'/local/recovery.key',issued_at:sec-10,expires_at:sec+1000,request_interval_millis:4000,custody_mode:'same-node-local',local_loss_accepted:true};
const source={format:'wick-control-plane-local-baseline-policy-v1',workspace,node_id:node,revision:'first',issued_at:sec-10,expires_at:sec+900,allow_backup:true,allow_restore:true,capture:{Source:'/source/wick.sqlite',Scratch:'/scratch/backup',SpoolPath:'/spool/backup.bin',Scope:{Workspace:workspace,Sender:node,Receiver:node,SnapshotID:'first',Dataset:'all',KeyID:'key',PlainBytes:0},Generation:1,KeyEpoch:1,GraphID:graph,PolicyEpoch:1,ExpectedSchema:'c'.repeat(64),MaxPlainBytes:8<<20,SpoolQuotaBytes:10<<20,ScratchQuotaBytes:16<<20},wrapped_key_ref:'key',recovery_fingerprint:recovery,receipt_fingerprint:receipt,transport_endpoint:'https://device.example.test/v1/chunks',restore_cipher_dir:'/restore/bytes',recovery_target:'/recovery/target',graph_id:graph,remote_policy_epoch:1,envelope_sha256:hash,source_device:1,source_inode:2,custody_mode:'same-node-local',local_loss_accepted:true};
const signature=Buffer.from([0x30,6,2,1,1,2,1,1]).toString('base64');
const remote={chain:{workspace,sender:node,receiver:node,dataset:'sqlite-db',keyId:'delta',keyEpoch:1,graphId:graph,rootReceiptSHA256:'c'.repeat(64),policyEpoch:1},baselineManifestSHA256:'d'.repeat(64),baselineKeyId:'key',baselineKeyEpoch:1,baselinePolicyEpoch:1,recoveryFingerprint:recovery,baselineEnvelopeSHA256:hash,deltaEnvelopeSHA256:'e'.repeat(64),maxCipherBytes:1<<20,issuedAt:sec,expiresAt:sec+3600};
const proposal=canonicalPhysicalOwnerProposal({trust,trust_signature:signature,source_signature:signature,policy:{format:'wick-control-plane-physical-provisioning-v1',remote,source,receipt_public_path:trust.receipt_public_path,local_wrapped_sha256:'f'.repeat(64),journal_dir:'/state/physical-chain',max_changed_bytes:4096,request_interval_millis:4000}},workspace,sec);
test('exact physical owner approval, automatic prepared resume and no repeat prompt',async({page})=>{
  const device={id:node,label:'Kilo',platform:'linux',fingerprint:'a'.repeat(43),createdAt:Date.now()-60000,lastSeen:Date.now(),revokedAt:null,version:'fixture'};
  const pairingSetup={workspaceId:workspace,deviceOrigin:'https://device.example.test'};
  const infrastructure={workerName:'gate-test',dashboardOrigin:'https://gate.example.test',deviceOrigin:pairingSetup.deviceOrigin,workspaceId:workspace,registry:'responding',commandSigner:true,kmsRevoker:true,snapshotRevoker:false,syncRequests:false,ownerPolicyStepUp:true,physicalOwnerSetup:true};
  let status='awaiting-owner',prompts=0,resumes=0,commits=0;
  const proposalSHA256=await physicalProposalDigest(proposal);
  await page.setViewportSize({width:360,height:800});
  await page.route('**/v1/nodes',r=>r.fulfill({json:{nodes:[device],pairingSetup,mode:'manage',infrastructure}}));
  await page.route('**/v1/audit',r=>r.fulfill({json:{events:[]}}));
  await page.route('**/v1/owner/policy/physical?*',r=>r.fulfill({json:{proposal,status}}));
  await page.addInitScript(()=>{Object.defineProperty(navigator.credentials,'get',{value:async()=>({type:'public-key',rawId:new Uint8Array([4]).buffer,response:{clientDataJSON:new Uint8Array([1]).buffer,authenticatorData:new Uint8Array([2]).buffer,signature:new Uint8Array([3]).buffer,userHandle:null}})});});
  await page.route('**/v1/owner/policy/challenge',r=>{
    expect(r.request().postDataJSON()).toEqual({kind:'physical',proposal});prompts++;
    return r.fulfill({json:{challenge:'A'.repeat(43),rpId:'127.0.0.1',allowCredentials:[{type:'public-key',id:'BA'}],userVerification:'required',timeout:45000}});
  });
  await page.route('**/v1/owner/policy/commit',r=>{
    expect(r.request().postDataJSON()).toMatchObject({kind:'physical',proposal});commits++;status='prepared';
    return r.fulfill({status:503,json:{error:'temporarily_unavailable'}});
  });
  await page.route('**/v1/owner/policy/resume',r=>{
    expect(r.request().postDataJSON()).toEqual({kind:'physical',proposal});resumes++;status='approved';
    return r.fulfill({json:{status,proposalSHA256}});
  });
  await page.goto('/#devices');
  await page.getByRole('button',{name:'Manage device Kilo'}).click();
  const button=page.getByRole('button',{name:'Approve with passkey',exact:true});
  await expect(button).toBeEnabled();
  await button.click();
  await expect(page.getByText('Policy approved',{exact:true})).toBeVisible();
  await expect(button).toHaveCount(0);
  await page.reload();
  await page.getByRole('button',{name:'Manage device Kilo'}).click();
  await expect(page.getByText('Policy approved',{exact:true})).toBeVisible();
  expect([prompts,commits,resumes]).toEqual([1,1,1]);
  expect(await page.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth)).toBe(true);
});
