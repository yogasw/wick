import assert from 'node:assert/strict';
import {test} from 'node:test';
import {existsSync} from 'node:fs';
import {storageSources, storageSetupBrief} from '../src/storage-setup.js';

test('R2 setup guide references real storage and authority contracts',()=>{
  for (const item of storageSources) assert.ok(existsSync(new URL('../../'+item.path,import.meta.url)),item.path);
});
test('R2 setup brief distinguishes paired devices from an unconfigured destination and keeps live sync off',()=>{
  const brief=storageSetupBrief({workerName:'current-gate',workspaceId:'actual',syncRequests:false,secret:'never-show'},3);
  for (const value of ['Paired Wick installations reported by the registry: 3','Sync requests: disabled','SNAPSHOT_BUCKET','SYNC_AUTHORITY','SYNC_POLICY','approval before provisioning','upload no real Wick data']) assert.ok(brief.includes(value),value);
  assert.ok(!brief.includes('never-show'));
});
