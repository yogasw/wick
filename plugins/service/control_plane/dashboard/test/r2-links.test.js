import assert from 'node:assert/strict';
import test from 'node:test';
import { r2BucketLinks } from '../src/r2-links.js';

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
