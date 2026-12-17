import assert from 'node:assert/strict';
import { test } from 'node:test';
import { dataset, decide, requestState, selectionPreview } from '../src/model.js';

test('all includes every fixture table and signals review', () => {
  const preview = selectionPreview('all');
  assert.equal(preview.included.length, dataset.length);
  assert.equal(preview.omitted.length, 0);
  assert.equal(preview.needsReview, true);
});

test('default leaves history and unclassified tables out', () => {
  const preview = selectionPreview('exclude');
  assert.equal(preview.omitted.length, 4);
  assert.equal(preview.credentials, true);
});

test('connector selection carries only connector data', () => {
  const preview = selectionPreview('connector');
  assert.equal(preview.included.length, 3);
  assert.ok(preview.included.every((table) => table.group === 'Connector'));
  assert.equal(preview.credentials, true);
});

test('custom includes required definition and default flags contradictory exclusions', () => {
  const preview = selectionPreview('custom', ['connector_accounts']);
  assert.ok(preview.required.has('connectors'));
  assert.equal(preview.included.length, 2);
  assert.equal(selectionPreview('exclude', [], ['connectors']).issues.length, 1);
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
