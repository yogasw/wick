// Actual local named WorkspaceRecoveryRewrapper + SQLite Join-policy DO.
// Synthetic signed permits, current/archived source evidence and encrypted
// custody. No deployed routes, real databases/keys, R2 or provider calls.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdtemp, mkdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { build } from 'esbuild';
import { XWing } from '@hpke/hybridkem-x-wing';
const dir = await mkdtemp(join(tmpdir(), 'wick-historical-join-rewrap-')),
  port = Number(process.env.WORKERD_TEST_PORT ?? '19871');
let proc, closed;
try {
  await mkdir(join(dir, 'state'));
  const entry = `
  import { DurableObject, WorkerEntrypoint } from 'cloudflare:workers';
  import { SQLiteStore } from './worker/src/store.ts';
  import { bytes, encode } from './worker/src/auth.ts';
  import {
    createJoinR2RestorePolicy,
    verifyWorkspaceRestoreSignature
  } from './sync/join-r2-restore-policy.ts';
  import { physicalHex } from './sync/physical-delta-policy.ts';
  import { XWing } from '@hpke/hybridkem-x-wing';
  import { CipherSuite, HkdfSha256, Aes256Gcm } from '@hpke/core';
  export { WorkspaceRecoveryRewrapper } from './kms/workspace-recovery-rewrap.ts';
  const H = (c) => c.repeat(64),
    eq = (a, b) => JSON.stringify(a) === JSON.stringify(b),
    enc = new TextEncoder(),
    domain = 'wick/control-plane/chunk-keyset-wrap/v1\\0',
    kem = new XWing(),
    suite = new CipherSuite({ kem, kdf: new HkdfSha256(), aead: new Aes256Gcm() });
  const info = (s) =>
    enc.encode(
      domain +
        'recipient\\0' +
        JSON.stringify([
          domain,
          s.workspace,
          s.dataset,
          s.sender,
          s.receiver,
          s.keyId,
          s.keyEpoch,
          s.recoveryFingerprint
        ])
    );
  function varint(n) {
    const a = [];
    do {
      a.push(n >= 128 ? (n & 127) | 128 : n);
      n >>>= 7;
    } while (n);
    return a;
  }
  async function seal(s, pub, plain) {
    const key = await kem.deserializePublicKey(pub),
      v = await suite.seal({ recipientPublicKey: key, info: info(s) }, plain),
      payload = new Uint8Array(v.enc.byteLength + v.ct.byteLength);
    payload.set(new Uint8Array(v.enc));
    payload.set(new Uint8Array(v.ct), v.enc.byteLength);
    const head = [0x12, ...varint(payload.length)],
      out = new Uint8Array(head.length + payload.length);
    out.set(head);
    out.set(payload, head.length);
    return out;
  }
  async function open(s, wire, key) {
    let n = 0,
      shift = 0,
      o = 1,
      b;
    do {
      b = wire[o++];
      n |= (b & 127) << shift;
      shift += 7;
    } while (b & 128);
    if (wire[0] !== 0x12 || o + n !== wire.length) throw Error('frame');
    const p = wire.slice(o);
    return new Uint8Array(
      await suite.open(
        { recipientKey: key, info: info(s), enc: p.slice(0, kem.encSize) },
        p.slice(kem.encSize)
      )
    );
  }
  export class FixtureJoin extends DurableObject {
    constructor(ctx, env) {
      super(ctx, env);
      this.store = new SQLiteStore(ctx.storage);
    }
    state() {
      return this.store.get('fixture');
    }
    currentEvidence() {
      const r = this.state();
      return r && !r.archived ? r.evidence : null;
    }
    activeRebaselineJoinPin(i) {
      const r = this.state();
      if (!r || !eq(i, r.intent) || !['active', 'badactive', 'transition', 'changed-schema', 'bad-prior'].includes(this.env.MODE)) return null;
      return {
        ...r.activePin,
        ...(this.env.MODE === 'badactive' ? { schemaDigest: H('0') } : {}),
        ...(this.env.MODE === 'bad-prior' ? { priorSchemaDigest: H('0') } : {})
      };
    }
    async readWorkspaceRestore(i, sig) {
      const r = this.state();
      if (
        !r ||
        !eq(i, r.intent) ||
        !(await verifyWorkspaceRestoreSignature(i, sig, 'lab', H('a'), this.env.JOIN_SIGNING_JWK))
      )
        throw Error('bad read intent');
      this.store.atomic((tx) => tx.put('reads', (tx.get('reads') ?? 0) + 1));
      if (this.env.MODE === 'revoked') this.store.put('fixture', { ...r, live: false });
      if (this.env.MODE === 'changed-schema')
        this.store.put('fixture', {
          ...r,
          activePin: { ...r.activePin, schemaDigest: H('0') }
        });
      if (this.env.MODE === 'changedreceipt')
        this.store.put('fixture', { ...r, evidence: { ...r.evidence, receiptDigest: H('0') } });
      return bytes(r.opaque);
    }
    async policy() {
      const e = this.env,
        signing = await crypto.subtle.importKey(
          'jwk',
          JSON.parse(e.JOIN_SIGNING_JWK),
          { name: 'ECDSA', namedCurve: 'P-256' },
          false,
          ['sign']
        );
      return createJoinR2RestorePolicy({
        store: this.store,
        workspace: 'lab',
        graphId: H('a'),
        now: Date.now,
        workspaceRecoveryEnabled: true,
        verifyOwner: async (i, p) => p === 'synthetic-owner' && eq(i, this.state()?.intent),
        signPermit: async (body) =>
          encode(
            new Uint8Array(
              await crypto.subtle.sign({ name: 'ECDSA', hash: 'SHA-256' }, signing, enc.encode(body))
            )
          ),
        verifiedPossession: async (d, r) =>
          this.state()?.live === true &&
          eq(r, this.state()?.recipient) &&
          eq(d, this.state()?.decision),
        authenticatePoll: async (w, n, c) =>
          w === 'lab' && c === n && ['source', 'recipient'].includes(n),
        live: async (w, n) =>
          w === 'lab' && this.state()?.live === true && ['source', 'recipient'].includes(n),
        sourceEvidence: async () => this.currentEvidence(),
        historicalSourceEvidence: async (i, sig) => {
          const r = this.state();
          return r?.archived &&
            r.live &&
            eq(i, r.intent) &&
            (await verifyWorkspaceRestoreSignature(i, sig, 'lab', H('a'), e.JOIN_SIGNING_JWK))
            ? r.evidence
            : null;
        },
        authenticate: async (p, c) => p.actor === c,
        committedChunk: async () => false,
        rewrapWorkspace: (...a) => e.REWRAPPER.rewrap(...a)
      });
    }
    async historicalWorkspaceRewrap(...a) {
      return (await this.policy()).historicalWorkspaceRewrap(...a);
    }
    async run() {
      const mode = this.env.MODE,
        now = Date.now(),
        newKey = ['active', 'badactive', 'transition', 'changed-schema', 'bad-prior'].includes(mode),
        transition = ['transition', 'changed-schema', 'bad-prior'].includes(mode),
        recipientPair = await kem.generateKeyPairDerand(crypto.getRandomValues(new Uint8Array(32))),
        recipientPub = new Uint8Array(await kem.serializePublicKey(recipientPair.publicKey)),
        recipientFP = await physicalHex(recipientPub),
        pub = bytes(this.env.WORKSPACE_RECOVERY_PUBLIC),
        rkms = this.env.WORKSPACE_RECOVERY_FINGERPRINT,
        plain = crypto.getRandomValues(new Uint8Array(84));
      const scope = {
        purpose: 'workspace-recovery',
        workspace: 'lab',
        dataset: 'all',
        sender: 'source',
        receiver: 'workspace-recovery',
        keyId: newKey ? 'rb-data-' + H('1') : 'old',
        keyEpoch: newKey ? 3 : 1,
        recoveryFingerprint: rkms
      };
      const ciphertext = await seal(scope, pub, plain),
        envelopeDigest = await physicalHex(ciphertext);
      const i = {
        kind: 'r2-existing-baseline',
        workspace: 'lab',
        graphId: H('a'),
        ticketHash: encode(crypto.getRandomValues(new Uint8Array(32))),
        sourceNode: 'source',
        recipientNode: 'recipient',
        sourceRecoveryFingerprint: H('b'),
        recipientFingerprint: encode(crypto.getRandomValues(new Uint8Array(32))),
        recipientRecoveryFingerprint: recipientFP,
        dataset: 'all',
        manifestDigest: H('c'),
        receiptDigest: H('d'),
        generation: 1,
        keyEpoch: scope.keyEpoch,
        policyEpoch: newKey ? 3 : 1,
        expiresAt: now + 120000,
        workspaceRecoveryFingerprint: rkms,
        workspaceRecoveryEnvelopeSHA256: envelopeDigest,
        workspaceRecoveryKeyId: scope.keyId
      };
      const decision = {
        workspace: i.workspace,
        graphId: i.graphId,
        ticketHash: i.ticketHash,
        sourceNode: i.sourceNode,
        dataset: i.dataset,
        manifestDigest: i.manifestDigest,
        receiptDigest: i.receiptDigest,
        generation: i.generation,
        keyEpoch: i.keyEpoch,
        strategy: 'logical-merge',
        expiresAt: now - 1000,
        signature: 'fixture'
      };
      const recipient = {
        nodeId: i.recipientNode,
        fingerprint: i.recipientFingerprint,
        recoveryFingerprint: recipientFP,
        recoveryPublic: encode(recipientPub)
      };
      const evidence = {
        workspace: i.workspace,
        graphId: i.graphId,
        sourceNode: i.sourceNode,
        dataset: i.dataset,
        generation: i.generation,
        keyEpoch: i.keyEpoch,
        policyEpoch: i.policyEpoch,
        manifestDigest: i.manifestDigest,
        receiptDigest: i.receiptDigest,
        recoveryFingerprint: i.sourceRecoveryFingerprint,
        workspaceRecoveryFingerprint: rkms,
        workspaceRecoveryEnvelopeSHA256: envelopeDigest,
        workspaceRecoveryKeyId: scope.keyId
      };
      const activePin = {
        workspace: i.workspace,
        sourceNode: i.sourceNode,
        graphId: i.graphId,
        manifestDigest: i.manifestDigest,
        receiptDigest: i.receiptDigest,
        keyId: scope.keyId,
        keyEpoch: i.keyEpoch,
        policyEpoch: i.policyEpoch,
        recoveryFingerprint: i.sourceRecoveryFingerprint,
        schemaDigest: H(transition ? 'f' : 'e'),
        ...(transition ? { priorSchemaDigest: H('e') } : {}),
        workspaceRecoveryFingerprint: rkms,
        workspaceRecoveryEnvelopeSHA256: envelopeDigest
      };
      this.store.put('fixture', {
        intent: i,
        decision,
        recipient,
        evidence,
        activePin,
        opaque: encode(ciphertext),
        archived: false,
        live: true
      });
      const api = await this.policy();
      await api.approve(i, decision, recipient, 'synthetic-owner');
      if (['cas-pending', 'settled', 'revoked', 'changedreceipt'].includes(mode))
        this.store.put('fixture', { ...this.state(), archived: true });
      const sourcePermit = await api.poll('source', 'source');
      if (!sourcePermit || sourcePermit.envelopeCommitted) throw Error('source got artifact');
      let result,
        denied = false;
      try {
        result = await api.poll('recipient', 'recipient');
      } catch {
        denied = true;
      }
      const shouldDeny = ['badactive', 'revoked', 'changedreceipt', 'changed-schema', 'bad-prior'].includes(mode);
      if (denied !== shouldDeny) throw Error('unexpected result ' + mode + ' ' + denied);
      if (!denied) {
        if (
          !result?.envelopeCommitted ||
          result.schemaDigest !== H(transition ? 'f' : 'e') ||
          !eq(await api.poll('recipient', 'recipient'), result)
        )
          throw Error('artifact retry');
        const opaque = await api.readEnvelope(
          {
            actor: 'recipient',
            action: 'read-envelope',
            ticketHash: i.ticketHash,
            manifestDigest: i.manifestDigest,
            recipientNode: i.recipientNode,
            envelopeDigest: result.envelopeDigest
          },
          'recipient'
        );
        const restored = await open(
          { ...scope, purpose: 'snapshot', receiver: 'recipient', recoveryFingerprint: recipientFP },
          opaque,
          recipientPair.privateKey
        );
        if (!eq(Array.from(restored), Array.from(plain))) throw Error('decrypt mismatch');
        restored.fill(0);
      }
      const reads = this.store.get('reads') ?? 0,
        artifacts = this.store.list('join-restore:opaque-envelope:', 2).length,
        leases = this.store.list('join-restore:historical-rewrap:', 2).length;
      plain.fill(0);
      return { denied, reads, artifacts, leases };
    }
  }
  export class FixtureSource extends WorkerEntrypoint {
    evidence() {
      return this.env.JOIN_REGISTRY.getByName('lab').currentEvidence();
    }
  }
  export class Probe extends WorkerEntrypoint {
    run() {
      return this.env.JOIN_REGISTRY.getByName('lab').run();
    }
  }
  `;
  const bundle = await build({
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
  await writeFile(join(dir, 'security.mjs'), bundle.outputFiles[0].text);
  await writeFile(
    join(dir, 'front.mjs'),
    `export default{async fetch(r,e){return Response.json(await e[new URL(r.url).pathname.slice(1)].run());}}`
  );
  const signer = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, [
      'sign',
      'verify'
    ]),
    jwk = JSON.stringify(await crypto.subtle.exportKey('jwk', signer.privateKey)),
    kem = new XWing(),
    seed = crypto.getRandomValues(new Uint8Array(32)),
    pub = new Uint8Array(
      await kem.serializePublicKey((await kem.generateKeyPairDerand(seed)).publicKey)
    );
  const seedText = Buffer.from(seed).toString('base64url'),
    publicText = Buffer.from(pub).toString('base64url'),
    fp = Buffer.from(await crypto.subtle.digest('SHA-256', pub)).toString('hex');
  seed.fill(0);
  const txt = (n: string, v: string) => `(name="${n}",text=${JSON.stringify(v)})`,
    svc = (n: string, s: string, e: string) =>
      `(name="${n}",service=(name="${s}",entrypoint="${e}"))`,
    durable = (n: string) => `(name="${n}",durableObjectNamespace=(className="FixtureJoin"))`;
  const worker = (name: string, module: string, bindings: string[], extra = '') =>
    `(name="${name}",worker=(compatibilityDate="2026-12-17",modules=[(name="${module}.mjs",esModule=embed "${module}.mjs")],bindings=[${bindings.join(',')}]${extra}))`;
  const modes = [
    'current',
    'cas-pending',
    'settled',
    'active',
    'badactive',
    'transition',
    'changed-schema',
    'bad-prior',
    'revoked',
    'changedreceipt'
  ];
  const services = modes.map((name) =>
    worker(
      name,
      'security',
      [
        txt('MODE', name),
        txt('WORKSPACE_ID', 'lab'),
        txt('JOIN_GRAPH_ID', 'a'.repeat(64)),
        txt('JOIN_SIGNING_JWK', jwk),
        txt('REBASELINE_OWNER_APPROVAL_ENABLED', 'true'),
        txt('WORKSPACE_RECOVERY_RELEASE_ENABLED', 'true'),
        txt('WORKSPACE_RECOVERY_PRIVATE', seedText),
        txt('WORKSPACE_RECOVERY_PUBLIC', publicText),
        txt('WORKSPACE_RECOVERY_FINGERPRINT', fp),
        txt(
          'BASELINE_POLICY_DEVICE_PIN',
          JSON.stringify({
            node_id: 'source',
            graph_id: 'a'.repeat(64),
            key_id: 'old',
            recovery_fingerprint: 'b'.repeat(64),
            expected_schema: 'e'.repeat(64)
          })
        ),
        durable('JOIN_REGISTRY'),
        durable('KEY_ENVELOPE_REGISTRY'),
        durable('OWNER_POLICY_STEPUP_STATE'),
        svc('REWRAPPER', name, 'WorkspaceRecoveryRewrapper'),
        svc('JOIN_SOURCE_BASELINE_EVIDENCE', name, 'FixtureSource')
      ],
      `,durableObjectNamespaces=[(className="FixtureJoin",uniqueKey="historical-join-${name}",enableSql=true)],durableObjectStorage=(localDisk="disk")`
    )
  );
  services.push(
    worker(
      'front',
      'front',
      modes.map((n) => svc(n, n, 'Probe'))
    ),
    '(name="disk",disk=(path="state",writable=true))'
  );
  await writeFile(
    join(dir, 'config.capnp'),
    'using Workerd=import "/workerd/workerd.capnp";\nconst config:Workerd.Config=(services=[' +
      services.join(',') +
      '],sockets=[(name="test",address="127.0.0.1:' +
      port +
      '",http=(),service="front")]);'
  );
  proc = spawn(process.env.WORKERD_BIN ?? 'workerd', ['serve', 'config.capnp', 'config'], {
    cwd: dir
  });
  closed = once(proc, 'close');
  let logs = '',
    timer;
  const ready = new Promise((resolve) => {
    const f = (b) => {
      logs += b;
      if (logs.includes('Listening on')) resolve();
    };
    proc.stdout.on('data', f);
    proc.stderr.on('data', f);
  });
  try {
    await Promise.race([
      ready,
      closed.then(() => {
        throw Error(logs);
      }),
      new Promise((_, reject) => {
        timer = setTimeout(() => reject(Error(logs)), 10000);
      })
    ]);
  } finally {
    clearTimeout(timer);
  }
  for (const name of modes) {
    const r = await fetch('http://127.0.0.1:' + port + '/' + name, {
      signal: AbortSignal.timeout(30000)
    });
    assert.equal(r.status, 200, logs + '\n' + (await r.clone().text()));
    const denied = ['badactive', 'revoked', 'changedreceipt', 'changed-schema', 'bad-prior'].includes(name);
    assert.deepEqual(
      await r.json(),
      { denied, reads: ['badactive', 'bad-prior'].includes(name) ? 0 : 1, artifacts: denied ? 0 : 1, leases: 0 },
      name
    );
  }
  console.log(
    'PASS: actual local Workerd named RKMS rewrap + SQLite Join policy; reentrant exact historical recipient reservation and active successor pin, real synthetic XWing recipient decrypt; altered/revoked deny'
  );
} finally {
  proc?.kill();
  await closed?.catch(() => {});
  await rm(dir, { recursive: true, force: true });
}
