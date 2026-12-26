// Local test-only production-shaped named Join/RKMS/Envelope graph. Actual
// JoinAuthorityRegistry SQLite DO and WorkspaceRecoveryRewrapper capability;
// generated fixture identities and deliberately inert owner/chunk services.
// No real Cloudflare state, route, provider, secret, bucket or owner data.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdtemp, mkdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { build } from 'esbuild';
import { XWing } from '@hpke/hybridkem-x-wing';
const dir = await mkdtemp(join(tmpdir(), 'wick-rebaseline-validation-wiring-')),
  port = Number(process.env.WORKERD_TEST_PORT ?? '19870');
let proc, closed;
const b64 = (b: Uint8Array) => Buffer.from(b).toString('base64url');
const hash = async (b: Uint8Array) =>
  Buffer.from(await crypto.subtle.digest('SHA-256', b)).toString('hex');
try {
  await mkdir(join(dir, 'state'));
  const entry = `
 import {DurableObject,WorkerEntrypoint} from 'cloudflare:workers';
 import {SQLiteStore} from './worker/src/store.ts';
 import {machineFetch} from './worker/src/machine-ingress.ts';
 import {canonicalNativePreparedEnvelopes,nativeRebaselineCandidateDigest} from './sync/rebaseline-candidate-authority.ts';
 import {decodeRebaselineRPC} from './sync/rebaseline-rpc.ts';
 export {BaselinePolicyDelivery} from './sync/owner-policy-stepup-entrypoint.ts';
 export {JoinAuthorityRegistry,PrivateJoinR2Envelope} from './sync/database-join-entrypoint.ts';
 export {WorkspaceRecoveryRewrapper} from './kms/workspace-recovery-rewrap.ts';
 export {KeyEnvelopeRegistry} from './sync/key-envelope-entrypoint.ts';
 export class FixtureState extends DurableObject {
  constructor(ctx,env){super(ctx,env);this.store=new SQLiteStore(ctx.storage);}
  count(){return this.store.get('provider')??0;}
  candidateCount(){return this.store.get('candidate')??0;}
  rebaselineReady(){return this.env.TEST_SOURCE_READY==="true";}
  async enrollRebaseline(raw,cred){
   const candidate=canonicalNativePreparedEnvelopes(decodeRebaselineRPC(raw,32768),'lab','1'.repeat(64),Math.floor(Date.now()/1000));
   const c=decodeRebaselineRPC(cred,4096);
   if(c.nodeId!=='source'||c.token!=='fixture'||c.sequence!==1||c.proof!=='A'.repeat(86))throw Error('wrong proof fixture');
   this.store.atomic(tx=>tx.put('candidate',(tx.get('candidate')??0)+1));
   return {status:'awaiting-owner',proposalSHA256:await nativeRebaselineCandidateDigest(candidate)};
  }
  fail(){this.store.atomic(tx=>tx.put('provider',(tx.get('provider')??0)+1));throw Error('unexpected provider call');}
  rebaselineCurrent(){return this.fail();}
  readStagedRebaselineEvidence(){return this.fail();}
  stagedValidationFence(){return this.fail();}
  readStagedRebaselineChunk(){return this.fail();}
 }
 export class FixtureIdentity extends WorkerEntrypoint {
  verifyOwner(){throw Error('unexpected owner operation');}
  verifyRecipient(){return false;}
  strategyReady(){return false;}
  verifiedSource(){return null;}
  consume(){return false;}
  evidence(){return null;}
  committedChunk(){return false;}
  isProofRegisteredAndNotRevoked(w,n){return w==='lab'&&['source','validator'].includes(n);}
  async rebaselineValidatorIdentity(w,s,n,g){return w==='lab'&&s==='source'&&n==='validator'&&g==='1'.repeat(64)?{nodeId:n,recoveryFingerprint:this.env.TEST_RECOVERY_FP,recoveryPublic:this.env.TEST_RECOVERY_PUBLIC,proofPublicJWK:JSON.parse(this.env.TEST_PROOF_PUBLIC),live:true}:null;}
  authenticateIntent(w,n,t,seq,p,i){return w==='lab'&&n==='validator'&&t==='fixture'&&seq===1&&p==='A'.repeat(86)&&JSON.parse(i).actor_node===n?{workspace:w,nodeId:n}:null;}
  recordRebaselineAssignment(){throw Error('unexpected grant notification');}
  clearRebaselineAssignment(){throw Error('unexpected grant notification');}
 }
 export class Probe extends WorkerEntrypoint {
  async run(){
   const e=this.env,j=e.JOIN_REGISTRY.getByName('lab'),f=e.CHUNK_PROGRESS.getByName('lab'),v='validator';
   const deny=async(fn)=>{try{await fn();return false;}catch{return true;}};
   const poll={action:'rebaseline_validation_poll',workspace:'lab',actor_node:v,operationId:'a'.repeat(64),validatorNode:v};
   const cred={nodeId:v,token:'fixture',sequence:1,proof:'A'.repeat(86)};
   const ready=await j.rebaselineReady(),kmsReady=await e.WORKSPACE_RECOVERY_REWRAPPER.rebaselineReady();
   const missing=ready?JSON.parse(await e.ENVELOPE.rebaselineValidation('poll',JSON.stringify(poll),JSON.stringify(cred))).permit===null:await deny(()=>e.ENVELOPE.rebaselineValidation('poll',JSON.stringify(poll),JSON.stringify(cred)));
   const self=await deny(()=>e.ENVELOPE.rebaselineValidation('poll',JSON.stringify({...poll,actor_node:'source',validatorNode:'source'}),JSON.stringify({...cred,nodeId:'source'})));
   const invalid=await deny(()=>e.ENVELOPE.rebaselineValidation('poll',JSON.stringify(poll),JSON.stringify({...cred,token:'wrong'})));
   const badRoute=await deny(()=>e.ENVELOPE.rebaselineValidation('generic_read',JSON.stringify(poll),JSON.stringify(cred)));
   const prepare=await deny(()=>j.prepare({}));
   const rewrap=await deny(()=>e.WORKSPACE_RECOVERY_REWRAPPER.rewrapRebaseline({},{}));
   const now=Math.floor(Date.now()/1000),op='a'.repeat(64),graph='1'.repeat(64);
   const H=c=>c.repeat(64);
   const candidate={preparation:{format:'wick-control-plane-rebaseline-preparation-v1',
     operationId:op,workspace:'lab',sourceNode:'source',graphId:graph,priorManifestSHA256:H('b'),
     priorPhysicalProvisionSHA256:H('c'),priorChain:{workspace:'lab',sender:'source',receiver:'source',
     dataset:'sqlite-db',keyId:'old-delta',keyEpoch:1,graphId:graph,rootReceiptSHA256:H('d'),policyEpoch:1},
     priorHead:{generation:1,receiptSHA256:H('d')},snapshotId:'rb-'+op,keyId:'rb-data-'+op,
     keyEpoch:2,policyEpoch:2,deltaKeyId:'rb-delta-'+op,deltaKeyEpoch:2,
     localRecoveryFingerprint:H('e'),workspaceRecoveryFingerprint:H('f'),issuedAt:now-1,expiresAt:now+300},
     localEnvelopeSHA256:H('2'),workspaceEnvelopeSHA256:H('3'),deltaEnvelopeSHA256:H('4'),deltaLocalWrappedSHA256:H('5')};
   const reversed=Object.fromEntries(Object.entries(candidate).reverse()),oldOrderDenied=await deny(()=>canonicalNativePreparedEnvelopes(reversed,'lab',graph,now));
   const h=await nativeRebaselineCandidateDigest(candidate),intent={action:'propose_rebaseline_candidate',workspace:'lab',actor_node:'source',candidateSHA256:h};
   const sourceCred={nodeId:'source',token:'fixture',sequence:1,proof:'A'.repeat(86)};
   const edge={...e,DASHBOARD_ORIGIN:'https://owner.example',GATE_MACHINE_ORIGIN:'https://machine.example',
     GATE_MACHINE_INGRESS_ENABLED:'true',NODE_REQUEST_AUTH:'proof-v1',ENROLLED_SYNC_CHUNK_IDENTITY:'true',
     GATE_OWNER_POLICY_STEPUP_ENABLED:'true',GATE_REBASELINE_OWNER_SETUP_ENABLED:e.REBASELINE_OWNER_APPROVAL_ENABLED,
     GATE_MACHINE_RATE_LIMITER:{limit:()=>({success:true})},JOIN_R2_ENVELOPE:e.ENVELOPE};
   const b64=v=>btoa(JSON.stringify(v)).replaceAll('+','-').replaceAll('/','_').replace(/=+$/,'');
   const request=(i,body=candidate)=>new Request('https://machine.example/v1/device/rebaseline-source/propose',
     {method:'POST',headers:{'cf-connecting-ip':'192.0.2.1','content-type':'application/json','content-length':String(JSON.stringify(body).length),
       'Wick-Chunk-Intent':b64(i),'Wick-Chunk-Credential':b64(sourceCred)},body:JSON.stringify(body)});
   const sourceResponse=await machineFetch(request(intent),edge);
   const sourceBadOrder=await machineFetch(request(Object.fromEntries(Object.entries(intent).reverse())),edge);
   const sourceBadDigest=await machineFetch(request({...intent,candidateSHA256:H('6')}),edge);
   const sourceBadCandidate=await machineFetch(request(intent,reversed),edge);
   const validator=await machineFetch(new Request('https://machine.example/v1/device/rebaseline-validation/poll',
      {method:'POST',headers:{'cf-connecting-ip':'192.0.2.1','Wick-Rebaseline-Validation-Intent':b64(poll),
       'Wick-Rebaseline-Validation-Credential':b64(cred)}}),edge);
   return {ready,kmsReady,missing,self,invalid,badRoute,prepare,rewrap,privateProviderCalls:await f.count(),
     sourceStatus:sourceResponse.status,sourceBadOrder:sourceBadOrder.status,sourceBadDigest:sourceBadDigest.status,
     sourceBadCandidate:sourceBadCandidate.status,validatorStatus:validator.status,oldOrderDenied,
     candidateCount:await f.candidateCount()};
  }
 }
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
  await writeFile(join(dir, 'security.mjs'), bundled.outputFiles[0].text);
  await writeFile(
    join(dir, 'front.mjs'),
    `export default{async fetch(r,e){const name=new URL(r.url).pathname.slice(1);return Response.json(await e[name].run());}}`
  );
  const [signer, owner, proof] = await Promise.all(
    [0, 1, 2].map(() =>
      crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify'])
    )
  );
  const priv = JSON.stringify(await crypto.subtle.exportKey('jwk', signer.privateKey)),
    onlyPublic = async (key: CryptoKey) => {
      const { kty, crv, x, y } = await crypto.subtle.exportKey('jwk', key);
      return JSON.stringify({ kty, crv, x, y });
    };
  const ownerPin = await onlyPublic(owner.publicKey),
    proofPublic = await onlyPublic(proof.publicKey),
    kem = new XWing(),
    seed = crypto.getRandomValues(new Uint8Array(32)),
    wrongSeed = crypto.getRandomValues(new Uint8Array(32));
  const pub = new Uint8Array(
      await kem.serializePublicKey((await kem.generateKeyPairDerand(seed)).publicKey)
    ),
    recipient = new Uint8Array(
      await kem.serializePublicKey(
        (await kem.generateKeyPairDerand(crypto.getRandomValues(new Uint8Array(32)))).publicKey
      )
    );
  const pubFp = await hash(pub),
    recipientFP = await hash(recipient),
    seedText = b64(seed),
    wrongSeedText = b64(wrongSeed);
  seed.fill(0);
  wrongSeed.fill(0);
  const text = (name: string, value: string) => `(name="${name}",text=${JSON.stringify(value)})`,
    binding = (name: string, service: string, entrypoint: string) =>
      `(name="${name}",service=(name="${service}",entrypoint="${entrypoint}"))`,
    durable = (name: string, cls: string) =>
      `(name="${name}",durableObjectNamespace=(className="${cls}"))`;
  const worker = (name: string, module: string, bindings: string[], extra = '') =>
    `(name="${name}",worker=(compatibilityDate="2026-12-17",modules=[(name="${module}.mjs",esModule=embed "${module}.mjs")],bindings=[${bindings.join(',')}]${extra}))`;
  const variants = ['off', 'partial', 'wrongkey', 'on'];
  const services = variants.map((name) => {
    const flags = [
      text('WORKSPACE_ID', 'lab'),
      text('JOIN_GRAPH_ID', '1'.repeat(64)),
      text('SYNC_AUTHORITY_GRAPH_ID', '1'.repeat(64)),
      text('TEST_SOURCE_READY',name==='on'?'true':'false'),
      text('JOIN_MODE', 'reviewed'),
      text('JOIN_SIGNING_JWK', priv),
      text('JOIN_R2_RESTORE_ENABLED', 'true'),
      text('OWNER_POLICY_STEPUP_ENABLED', 'true'),
      text('JOIN_PASSKEY_REQUIRED', 'true'),
      text('WORKSPACE_RECOVERY_DEPOSIT_ENABLED', 'true'),
      text('WORKSPACE_RECOVERY_RELEASE_ENABLED', 'true'),
      text('WORKSPACE_RECOVERY_PRIVATE', name === 'wrongkey' ? wrongSeedText : seedText),
      text('WORKSPACE_RECOVERY_PUBLIC', b64(pub)),
      text('WORKSPACE_RECOVERY_FINGERPRINT', pubFp),
      text('TEST_RECOVERY_FP', recipientFP),
      text('TEST_RECOVERY_PUBLIC', b64(recipient)),
      text('TEST_PROOF_PUBLIC', proofPublic),
      text('REBASELINE_SOURCE_NODE_ID', 'source'),
      text('REBASELINE_VALIDATOR_NODE_ID', 'validator'),
      ...(name === 'off' ? [] : [text('REBASELINE_OWNER_APPROVAL_ENABLED', 'true')]),
      ...(name === 'partial' ? [] : [text('PHYSICAL_DELTA_POLICY_PUBLIC_JWK', ownerPin)])
    ];
    const binds = [
      ...flags,
      ...[
        'JOIN_OWNER_POLICY',
        'JOIN_SOURCE_CUSTODY',
        'JOIN_RECIPIENT_IDENTITY',
        'SYNC_NODE_IDENTITY',
        'JOIN_INVITATION_AUTHORIZATION',
        'JOIN_SOURCE_BASELINE_EVIDENCE',
        'JOIN_R2_CHUNK_EVIDENCE'
      ].map((n) => binding(n, name, 'FixtureIdentity')),
      durable('JOIN_REGISTRY', 'JoinAuthorityRegistry'),
      durable('OWNER_POLICY_STEPUP_STATE', 'FixtureState'),
      durable('CHUNK_PROGRESS', 'FixtureState'),
      durable('KEY_ENVELOPE_REGISTRY', 'KeyEnvelopeRegistry'),
      binding('ENVELOPE', name, 'PrivateJoinR2Envelope'),
      binding('BASELINE_POLICY_DELIVERY',name,'BaselinePolicyDelivery'),
      binding('WORKSPACE_RECOVERY_REWRAPPER', name, 'WorkspaceRecoveryRewrapper')
    ];
    const classes = ['JoinAuthorityRegistry', 'FixtureState', 'KeyEnvelopeRegistry']
      .map(
        (cls) => `(className="${cls}",uniqueKey="validation-wiring-${name}-${cls}",enableSql=true)`
      )
      .join(',');
    return worker(
      name,
      'security',
      binds,
      `,durableObjectNamespaces=[${classes}],durableObjectStorage=(localDisk="disk")`
    );
  });
  services.push(
    worker(
      'front',
      'front',
      variants.map((n) => binding(n, n, 'Probe'))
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
  for (const name of variants) {
    const r = await fetch('http://127.0.0.1:' + port + '/' + name, {
      signal: AbortSignal.timeout(30000)
    });
    assert.equal(r.status, 200, logs + '\n' + (await r.clone().text()));
    assert.deepEqual(
      await r.json(),
      {
        ready: name === 'on',
        kmsReady: name === 'on',
        missing: true,
        self: true,
        invalid: true,
        badRoute: true,
        prepare: true,
        rewrap: true,
        privateProviderCalls: 0,
        sourceStatus: name==='off'?404:name==='on'?200:403,
        sourceBadOrder: name==='off'?404:403,
        sourceBadDigest: name==='off'?404:403,
        sourceBadCandidate: name==='off'?404:403,
        validatorStatus: name==='off'?404:name==='on'?200:403,
        oldOrderDenied:true,
        candidateCount: name==='on'?1:0
      },
      name
    );
  }
  console.log(
    'PASS: actual Gate source ingress → Security → Owner fixture DO: exact candidate 200, altered order/digest denied; named Join/SQLite + RKMS validator poll, default-off/partial/wrong-key deny, no provider I/O'
  );
} finally {
  proc?.kill();
  await closed?.catch(() => {});
  await rm(dir, { recursive: true, force: true });
}
