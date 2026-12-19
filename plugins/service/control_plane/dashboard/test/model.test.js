import assert from 'node:assert/strict';
import { test } from 'node:test';
import fixture from '../src/demo-plan.generated.json' with { type: 'json' };
import { dataset, decide, requestState, selectionPreview } from '../src/model.js';

test('fixture covers exactly the displayed synthetic schema', () => {
  assert.deepEqual([...dataset.map(({ id }) => id)].sort(), fixture.tables);
  for (const mode of ['custom', 'exclude']) assert.equal(fixture.modes[mode].length, 2 ** fixture.tables.length);
});

test('all includes every fixture table and signals review', () => {
  const preview = selectionPreview('all');
  assert.equal(preview.included.length, dataset.length);
  assert.equal(preview.omitted.length, 0);
  assert.equal(preview.needsReview, true);
  assert.equal(preview.needsTableClassification, true);
  assert.equal(preview.sensitiveConfiguration, true);
  assert.equal(preview.needsConfigProjection, false);
});

test('default leaves history and unclassified tables out', () => {
  const preview = selectionPreview('exclude');
  assert.equal(preview.omitted.length, 4);
  assert.equal(preview.potentialCredentials, true);
});

test('connector selection carries only connector data', () => {
  const preview = selectionPreview('connector');
  assert.equal(preview.included.length, 3);
  assert.ok(preview.included.every((table) => table.group === 'Connector'));
  assert.equal(preview.potentialCredentials, true);
  assert.equal(preview.needsReview, true);
  assert.equal(preview.needsTableClassification, false);
  assert.equal(preview.needsOwnerMapping, true);
  assert.equal(preview.needsAccessPolicyMapping, true);
  assert.equal(preview.needsConfigProjection, true);
  assert.equal(preview.sensitiveConfiguration, false);
  assert.equal(preview.sharingEnabled, false);
});

test('custom includes required definition and default flags contradictory exclusions', () => {
  const preview = selectionPreview('custom', ['connector_accounts']);
  assert.ok(preview.required.has('connectors'));
  assert.equal(preview.included.length, 2);
  const invalid = selectionPreview('exclude', [], ['connectors']);
  assert.equal(invalid.issues.length, 1);
  assert.equal(invalid.valid, false);
});

test('custom definition alone shows possible credentials but never confirms contents or grants access', () => {
  const p = selectionPreview('custom', ['connectors']);
  assert.equal(p.potentialCredentials, true);
  assert.equal(p.credentialPresence, 'unverified');
  assert.equal(p.needsTableClassification, false);
  assert.equal(p.needsOwnerMapping, true);
  assert.equal(p.needsAccessPolicyMapping, true);
  assert.equal(p.needsConfigProjection, true);
  assert.equal(p.sharingEnabled, false);
});

test('unclassified and sensitive configuration are distinct review reasons', () => {
  const future = selectionPreview('custom', ['future_table']);
  assert.equal(future.credentialPresence, 'unverified');
  assert.equal(future.needsTableClassification, true);
  assert.equal(future.needsOwnerMapping, false);
  const config = selectionPreview('custom', ['configs']);
  assert.equal(config.sensitiveConfiguration, true);
  assert.equal(config.needsTableClassification, false);
  assert.equal(config.sharingEnabled, false);
  assert.equal(selectionPreview('custom', ['no-such-table']).valid, false);
});

test('approval refuses offline, expired, unverified, and duplicate actions', () => {
  const pending = { state: 'pending', expiresAt: 100 };
  assert.equal(decide(pending, true, false, true, 50), pending);
  assert.equal(decide(pending, true, true, false, 50), pending);
  assert.equal(decide(pending, true, true, true, 100), pending);
  assert.equal(requestState(pending, 100), 'expired');
  const approved = decide(pending, true, true, true, 99);
  assert.equal(approved.state, 'approved');
  assert.equal(decide(approved, false, true, true, 99), approved);
  assert.equal(decide(pending, false, false, true, 99).state, 'denied');
});
