import test from 'node:test';
import assert from 'node:assert/strict';
import {formatVerifiedRate,formatRemaining} from '../src/backup-rate.ts';
test('decimal Mbps and Kbps show measured verified throughput',()=>{
  assert.equal(formatVerifiedRate(32_000),'256.0 Kbps');
  assert.equal(formatVerifiedRate(1_250_000),'10.00 Mbps');
  assert.equal(formatVerifiedRate(0),'Measuring…');
  assert.equal(formatVerifiedRate(NaN),'Measuring…');
  assert.equal(formatRemaining(61),'~2 min');
  assert.equal(formatRemaining(3660),'~1 h 1 min');
});
