// Test only: actual local Workerd SQLite Durable Object executing the shared
// immutable R2 adapter against synthetic conditional provider I/O. No real
// R2 bucket, network endpoint, deployed entrypoint, keys or owner data.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdtemp, mkdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { writeWorkerModules } from '../tools/worker-module.ts';

const cwd = await mkdtemp(join(tmpdir(), 'wick-rebaseline-envelope-replica-'));
const port = Number(process.env.WORKERD_TEST_PORT ?? '19868');
let proc, closed;
try {
  await mkdir(join(cwd, 'state'));
  const names = await writeWorkerModules(cwd, [
    'sync/key-envelope-storage-fixture',
    'worker/src/store'
  ]);
  await writeFile(
    join(cwd, 'front.mjs'),
    `
 import {DurableObject} from "cloudflare:workers";
 import {SQLiteStore} from "./worker/src/store.mjs";
 import {runRebaselineEnvelopeReplicaFixture} from "./sync/key-envelope-storage-fixture.mjs";
 export class MirrorFixture extends DurableObject {
   async run(decision){return runRebaselineEnvelopeReplicaFixture(new SQLiteStore(this.ctx.storage),decision);}
 }
 export default {async fetch(request,env){const decision=new URL(request.url).pathname.slice(1);return Response.json(await env.FIXTURE.getByName(decision).run(decision==="freeze"?undefined:decision));}};
 `
  );
  const mods = ['front', ...names]
    .map((n) => `(name="${n}.mjs",esModule=embed "${n}.mjs")`)
    .join(',');
  const services = [
    `(name="front",worker=(compatibilityDate="2026-12-17",modules=[${mods}],bindings=[(name="FIXTURE",durableObjectNamespace=(className="MirrorFixture"))],` +
      `durableObjectNamespaces=[(className="MirrorFixture",uniqueKey="fixture-rebaseline-mirror",enableSql=true)],durableObjectStorage=(localDisk="disk")))`,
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
  for (const decision of ['freeze', 'commit', 'abort', 'revoke']) {
    const r = await fetch('http://127.0.0.1:' + port + '/' + decision, {
      signal: AbortSignal.timeout(30000)
    });
    assert.equal(r.status, 200, output + '\n' + (await r.clone().text()));
    assert.deepEqual(await r.json(), { passed: true, objects: 6 });
  }
  console.log(
    'PASS: actual local Workerd SQLite DO, signed stage + immutable synthetic R2 adapter, provider races and historical Join custody'
  );
} finally {
  proc?.kill();
  await closed?.catch(() => {});
  await rm(cwd, { recursive: true, force: true });
}
