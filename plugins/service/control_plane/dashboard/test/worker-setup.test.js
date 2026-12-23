import assert from 'node:assert/strict';
import {test} from 'node:test';
import {existsSync} from 'node:fs';
import {sourceRepository, sourceRoot, workerRoles, roleConfigured, deploymentBrief} from '../src/worker-setup.js';

test('Worker guide references actual repository configuration paths',()=>{
  assert.equal(sourceRepository,'https://github.com/yogasw/wick');
  assert.equal(sourceRoot,'plugins/service/control_plane');
  assert.equal(workerRoles.length,3);
  for (const role of workerRoles) {
    for (const path of [role.config,role.source,role.docs]) {
      assert.ok(existsSync(new URL('../../'+path,import.meta.url)),path);
    }
  }
});

test('agent brief uses current actual role bindings and excludes credentials',()=>{
  const state={workerName:'my-live-gate',dashboardOrigin:'https://gate.example.test',deviceOrigin:'https://device.example.test',workspaceId:'actual',registry:'responding',commandSigner:false,kmsRevoker:true,token:'sensitive-token'};
  assert.equal(roleConfigured('gate',state),true);
  assert.equal(roleConfigured('signer',state),false);
  assert.equal(roleConfigured('kms',state),true);
  assert.equal(roleConfigured('gate',null),null);
  const brief=deploymentBrief(state);
  for (const value of ['my-live-gate','Private command signer: Not linked','KMS / approval Worker: Configured','./deploy.sh --dry-run','do not blindly run','explicitly approved']) assert.ok(brief.includes(value),value);
  assert.ok(!brief.includes('sensitive-token'));
});
