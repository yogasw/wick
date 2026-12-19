import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {test} from 'node:test';

test('deploy manifests and actual runtime harnesses share a pinned date and no public routes', () => {
  const read = (path) => readFileSync(new URL('../../' + path, import.meta.url), 'utf8');
  const pinned = '2026-12-17';
  for (const p of ['worker/wrangler.toml','worker/wrangler.command-signer.toml','kms/wrangler.toml']) {
    const f = read(p);
    assert.equal(f.match(/^compatibility_date\s*=\s*"([^"]+)"$/m)?.[1], pinned, p);
    assert.match(f, /^workers_dev\s*=\s*false$/m, p);
    assert.match(f, /^preview_urls\s*=\s*false$/m, p);
    assert.doesNotMatch(f, /^\s*(routes?\s*=|\[\[routes\]\])/m, p);
  }
  for (const p of ['worker/smoke/workerd.mjs','worker/smoke/command-signer-workerd.mjs',
    'worker/smoke/revoke-fanout-fixture.mjs','sync/authority-smoke.mjs','sync/staging-smoke.mjs',
    'sync/enrolled-proof-smoke.mjs','kms/session-proof.smoke.mjs','kms/worker.smoke.mjs','kms/interop/run.mjs']) {
    const source = read(p);
    const dates = [...source.matchAll(/compatibilityDate\s*(?:=|:)\s*"([^"]+)"/g)].map(m => m[1]);
    if (p.endsWith('command-signer-workerd.mjs')) {
      dates.push(source.match(/^const date = '([^']+)'/m)?.[1]);
    }
    assert.ok(dates.length > 0, p);
    assert.ok(dates.every(date => date === pinned), p);
  }
});
