import assert from 'node:assert/strict';
import test from 'node:test';
import { routeFromHash } from '../src/owner-navigation.ts';

test('route only accepts bounded workspace fragments', () => {
  assert.equal(routeFromHash(''), 'overview');
  assert.equal(routeFromHash('#home'), 'overview');
  assert.equal(routeFromHash('#overview'), 'overview');
  assert.equal(routeFromHash('#devices'), 'devices');
  assert.equal(routeFromHash('#devices/pair'), 'devices/pair');
  assert.equal(routeFromHash('#devices/mapping'), 'devices/mapping');
  assert.equal(routeFromHash('#storage'), 'storage');
  assert.equal(routeFromHash('#security'), 'security');
  assert.equal(routeFromHash('#audit'), 'audit');
  assert.equal(routeFromHash('#workers'), 'workers');
  assert.equal(routeFromHash('#//example.invalid'), 'overview');
});
