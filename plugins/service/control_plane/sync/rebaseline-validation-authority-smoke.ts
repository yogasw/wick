// Test only: actual local Workerd SQLite Durable Object executing the shared
// actual private RKMS XWing rewrap against generated fixture keys. No real
// R2 bucket, network endpoint, deployed entrypoint, keys or owner data.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdtemp, mkdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { build } from 'esbuild';
import { fileURLToPath } from 'node:url';

const cwd = await mkdtemp(join(tmpdir(), 'wick-rebaseline-validation-'));
const port = Number(process.env.WORKERD_TEST_PORT ?? '19869');
let proc, closed;
try {
  await mkdir(join(cwd, 'state'));
  const entry = `
 import {DurableObject} from "cloudflare:workers";
 import {SQLiteStore} from "./worker/src/store.ts";
 import {runRebaselineValidationAuthorityFixture} from "./sync/rebaseline-validation-authority-fixture.ts";
 import {rewrapStagedWorkspaceForValidator} from "./kms/workspace-recovery-rewrap.ts";
 export class ValidationFixture extends DurableObject {
   async run(){return runRebaselineValidationAuthorityFixture(new SQLiteStore(this.ctx.storage),rewrapStagedWorkspaceForValidator);}
 }
 export default {async fetch(request,env){return Response.json(await env.FIXTURE.getByName("fixture").run());}};
 `;
  const bundled = await build({
    stdin: {
      contents: entry,
      resolveDir: fileURLToPath(new URL('../', import.meta.url)),
      loader: 'ts'
    },
    bundle: true,
    platform: 'browser',
    external: ['cloudflare:workers', 'node:crypto', 'crypto'],
    format: 'esm',
    write: false
  });
  await writeFile(join(cwd, 'front.mjs'), bundled.outputFiles[0].text);
  const mods = '(name="front.mjs",esModule=embed "front.mjs")';
  const services = [
    `(name="front",worker=(compatibilityDate="2026-12-17",modules=[${mods}],bindings=[(name="FIXTURE",durableObjectNamespace=(className="ValidationFixture"))],` +
      `durableObjectNamespaces=[(className="ValidationFixture",uniqueKey="fixture-rebaseline-validation",enableSql=true)],durableObjectStorage=(localDisk="disk")))`,
    '(name="disk",disk=(path="state",writable=true))'
  ];
  await writeFile(
    join(cwd, 'config.capnp'),
    'using Workerd=import "/workerd/workerd.capnp";\nconst config:Workerd.Config=(services=[' +
      services.join(',') +
      '],sockets=[(name="test",address="127.0.0.1:' +
      port +
      '",http=(),service="front")]);'
  );
  proc = spawn(process.env.WORKERD_BIN ?? 'workerd', ['serve', 'config.capnp', 'config'], { cwd });
  closed = once(proc, 'close');
  let output = '',
    timer;
  const ready = new Promise((resolve) => {
    const f = (buf) => {
      output += buf;
      if (output.includes('Listening on')) resolve();
    };
    proc.stdout.on('data', f);
    proc.stderr.on('data', f);
  });
  try {
    await Promise.race([
      ready,
      closed.then(() => {
        throw Error(output);
      }),
      new Promise((_, reject) => {
        timer = setTimeout(() => reject(Error(output)), 10000);
      })
    ]);
  } finally {
    clearTimeout(timer);
  }
  for (const decision of ['grant']) {
    const r = await fetch('http://127.0.0.1:' + port + '/' + decision, {
      signal: AbortSignal.timeout(30000)
    });
    assert.equal(r.status, 200, output + '\n' + (await r.clone().text()));
    assert.deepEqual(await r.json(), { passed: true, actualRewrap: true, providerReads: 3 });
  }
  console.log(
    'PASS: actual local Workerd SQLite DO, signed staged-only validator grant + actual PQ RKMS recipient rewrap, exact proof and revocation races'
  );
} finally {
  proc?.kill();
  await closed?.catch(() => {});
  await rm(cwd, { recursive: true, force: true });
}
