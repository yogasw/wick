import assert from 'node:assert/strict';
import test from 'node:test';
import { formatR2Bytes, readR2Usage, r2BucketLinks } from '../src/r2-links.js';

const account = 'a'.repeat(32);

test('creates direct console URLs from only the selected environment', () => {
  const links = r2BucketLinks(account, 'fixture-stage', 'fixture-final');
  assert.deepEqual(links.map(({ href }) => href), [
    `https://dash.cloudflare.com/${account}/r2/default/buckets/fixture-stage`,
    `https://dash.cloudflare.com/${account}/r2/default/buckets/fixture-final`,
  ]);
  assert.equal(r2BucketLinks('b'.repeat(32), 'another-stage', '')[0].name, 'another-stage');
});

test('hides missing or invalid account and bucket metadata', () => {
  assert.deepEqual(r2BucketLinks(), []);
  assert.deepEqual(r2BucketLinks('../account', 'fixture-stage', ''), []);
  assert.deepEqual(r2BucketLinks(account, 'a/b', 'javascript:alert(1)'), []);
  assert.deepEqual(r2BucketLinks(account, 'a'.repeat(64), '-invalid'), []);
  assert.equal(r2BucketLinks(account, '', 'fixture-final').length, 1);
});

test('shows exact zero, human-readable sizes, and ignores unusable measurement data', () => {
  const snapshot = '{"fixture-stage":{"bytes":0,"count":0,"at":"2026-12-20T02:42:38Z"}}';
  assert.equal(readR2Usage(snapshot, 'fixture-stage')?.bytes, 0);
  assert.equal(readR2Usage(snapshot, 'another-stage'), null);
  assert.equal(readR2Usage(snapshot, 'toString'), null);
  assert.equal(readR2Usage(snapshot.replace(':0', ':-1'), 'fixture-stage'), null);
  assert.equal(readR2Usage(snapshot.replace('2026-12-20T02:42:38Z', 'not-a-date'), 'fixture-stage'), null);
  assert.equal(formatR2Bytes(0), '0 B');
  assert.equal(formatR2Bytes(34799), '34 KiB');
  assert.equal(formatR2Bytes(2 ** 21), '2 MiB');
  assert.equal(formatR2Bytes(2 ** 30), '1 GiB');
});
