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
  for (const p of ['worker/smoke/workerd.ts','worker/smoke/command-signer-workerd.ts',
    'worker/smoke/revoke-fanout-fixture.ts','sync/authority-smoke.ts','sync/staging-smoke.ts',
    'sync/enrolled-proof-smoke.ts','kms/session-proof.smoke.ts','kms/worker.smoke.ts','kms/interop/run.ts']) {
    const source = read(p);
    const dates = [...source.matchAll(/compatibilityDate\s*(?:=|:)\s*"([^"]+)"/g)].map(m => m[1]);
    if (p.endsWith('command-signer-workerd.ts')) {
      dates.push(source.match(/^const date = '([^']+)'/m)?.[1]);
    }
    assert.ok(dates.length > 0, p);
    assert.ok(dates.every(date => date === pinned), p);
  }
});

test('worker entry modules export only handlers, as workerd requires', async () => {
  const mod = await import('../src/index.ts');
  for (const [name, value] of Object.entries(mod)) {
    assert.ok(typeof value === 'function' || (name === 'default' && typeof value === 'object' && value !== null),
      `index.ts exports ${name} (${typeof value})`);
  }
  // These two import cloudflare:workers, so check their source instead.
  for (const entry of ['src/gate.ts', 'src/sync-identity.ts', 'src/private-command-signer.ts']) {
    const source = readFileSync(new URL('../' + entry, import.meta.url), 'utf8');
    assert.doesNotMatch(source, /^export\s+(const|let|var)\s/m, entry);
  }
});
