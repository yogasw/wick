import assert from 'node:assert/strict';
import test from 'node:test';
import {parseNativeRuntime, parseNativeRuntimeState} from './native-runtime-observation.ts';

const base = {physicalDelta: 'off', r2Restore: 'off', logicalSync: 'off'};

test('legacySync is optional and tolerant', () => {
  assert.deepEqual(parseNativeRuntime(base), base);
  assert.deepEqual(parseNativeRuntime({...base, legacySync: 'off'}), {...base, legacySync: 'off'});
  assert.deepEqual(parseNativeRuntime({...base, legacySync: 'on'}), {...base, legacySync: 'on'});
  // Unknown value: dropped, the rest of the observation still counts.
  assert.deepEqual(parseNativeRuntime({...base, legacySync: 'maybe'}), base);
  assert.deepEqual(parseNativeRuntimeState({...base, legacySync: 'off', observedAt: 5}), {...base, legacySync: 'off', observedAt: 5});
});

test('other unknown keys are still rejected', () => {
  assert.equal(parseNativeRuntime({...base, extra: 'x'}), null);
  assert.equal(parseNativeRuntime({physicalDelta: 'off', r2Restore: 'off', legacySync: 'off'}), null);
});
