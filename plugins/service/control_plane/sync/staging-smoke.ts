// Standalone integration smoke: WORKERD_BIN=/path/to/workerd node staging-smoke.ts
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { writeModule } from "../tools/worker-module.ts";

const port = Number(process.env.WORKERD_TEST_PORT ?? "18761");
assert.ok(Number.isInteger(port) && port > 1023 && port <= 65535, "invalid Workerd test port");
// Exercise storage with an authenticated opaque fixture. This is not a
// SQLite restore and is not decrypted by the Worker.
const marker = Buffer.from("wick-snapshot-v1\0");
const storageScope = { workspace:"fixture", dataset:"connectors", source_node:"node-a", generation:1, key_version:2 };
const key = await crypto.subtle.generateKey({name:"AES-GCM",length:256},false,["encrypt"]);
const iv = crypto.getRandomValues(new Uint8Array(12));
const sealed = await crypto.subtle.encrypt({
  name:"AES-GCM", iv, additionalData:Buffer.concat([marker,Buffer.from(JSON.stringify(storageScope))]),
},key,new TextEncoder().encode("synthetic ciphertext transfer fixture"));
const fixture = Buffer.concat([marker,iv,Buffer.from(sealed)]);
const scope = {
  action:"put", ...storageScope, actor_node:"node-a",
  digest:Buffer.from(await crypto.subtle.digest("SHA-256",fixture)).toString("hex"), byteLength:fixture.byteLength,
};
const signing = await crypto.subtle.generateKey({name:"RSASSA-PKCS1-v1_5",hash:"SHA-256",modulusLength:2048,publicExponent:Uint8Array.of(1,0,1)},true,["sign","verify"]);
const jwk = {...await crypto.subtle.exportKey("jwk",signing.publicKey),kid:"fixture"};
const base64 = (v) => Buffer.from(v).toString("base64url");
const claims = {iss:"https://fixture.cloudflareaccess.com",sub:"owner",email:"owner@example.test",type:"app",aud:["fixture"],exp:Math.floor(Date.now()/1000)+90};
const body = [{alg:"RS256",kid:"fixture"},claims].map((x)=>base64(JSON.stringify(x))).join(".");
const jwt = body+"."+base64(await crypto.subtle.sign("RSASSA-PKCS1-v1_5",signing.privateKey,new TextEncoder().encode(body)));
const {byteLength: _size, ...readScope} = scope;
const receiveScope = {...readScope, action:"get",actor_node:"node-b"};
const vars = {WORKSPACE_ID:"fixture",SYNC_STAGING_ENABLED:"true",SYNC_STAGING_INTENTS:JSON.stringify([scope,receiveScope]),
  SYNC_STAGING_POLICY_KEY:base64(crypto.getRandomValues(new Uint8Array(32))), ACCESS_AUDIENCE:"fixture",ACCESS_OWNER_SUB:"owner",ACCESS_TEAM_URL:claims.iss};
const program = (fn) => fn.toString();
const runner = async (env) => {
  const payload = Uint8Array.from(fixture).buffer;
  const first = await env.COORD.putAndPublish(jwt,intent,payload);
  if (!first.created || first.digest !== intent.digest) throw new Error("first CAS did not publish");
  if ((await env.COORD.putAndPublish(jwt,intent,payload)).created) throw new Error("retry advanced head");
  const returned = await env.COORD.get(jwt,receive);
  if (!(returned instanceof ArrayBuffer) || new Uint8Array(returned).length !== payload.byteLength ||
      new Uint8Array(returned).some((byte,i) => byte !== new Uint8Array(payload)[i])) {
    throw new Error("receiver did not read exact uploaded fixture");
  }
  async function denies(call) {
    try { await call(); } catch { return true; }
    return false;
  }
  if (!await denies(() => env.COORD.get(jwt,{...receive,actor_node:"node-c"}))) throw new Error("wrong receiver read");
  if (!await denies(() => env.COORD.get(jwt,{...receive,key_version:receive.key_version+1}))) throw new Error("wrong key version read");
  await env.ISSUER.revokeNode(receive.workspace,receive.actor_node);
  if (!await denies(() => env.COORD.get(jwt,receive))) throw new Error("revoked receiver read");
  if ((await env.COORD.putAndPublish(jwt,intent,payload)).created) throw new Error("receiver revoke moved source head");
  await env.ISSUER.revokeNode(intent.workspace,intent.actor_node);
  let denied = false;
  try { await env.COORD.putAndPublish(jwt,intent,payload); } catch { denied = true; }
  if (!denied) throw new Error("revoked actor obtained storage");
  return Response.json({ passed: true });
};

const cwd = await mkdtemp(join(tmpdir(), "wick-grant-authority-smoke-"));
let proc;
let stopped;
try {
  await mkdir(join(cwd, "state"));
  await mkdir(join(cwd,"worker/src"),{recursive:true});
  for (const name of ["auth.mjs","device-proof.mjs","revocation.mjs"]) {
    await writeModule(new URL("../worker/src/"+name.replace(/\.mjs$/u,".ts"),import.meta.url),join(cwd,"worker/src",name));
  }
  for (const source of ["authority-entrypoint.mjs", "authority.mjs", "ciphertext-store.mjs", "staging-adapter.mjs", "staging-entrypoint.mjs", "manifest-index.mjs", "staging-manifest.mjs"]) {
    await writeModule(new URL(source.replace(/\.mjs$/u, ".ts"), import.meta.url), join(cwd, source));
  }
  await writeFile(join(cwd,"jwks.mjs"),"export default { fetch() { return Response.json("+JSON.stringify({keys:[jwk]})+"); } }");
  await writeFile(join(cwd,"storage.mjs"),`
import {WorkerEntrypoint} from "cloudflare:workers";
import {createCiphertextStore} from "./ciphertext-store.mjs";
const objects = new Map();
const bucket = {async get(key) {
  const row = objects.get(key);
  return row && {...row,body:new Blob([row.bytes]).stream()};
}, async put(key, bytes, opts) {
  if (objects.has(key)) return null;
  const row={bytes:bytes.slice(),size:bytes.length,customMetadata:opts.customMetadata,
    checksums:{sha256:await crypto.subtle.digest("SHA-256",bytes)}};
  objects.set(key,row);
  return row;
}};
export class Store extends WorkerEntrypoint {
  service() { return createCiphertextStore({bucket,authorize:req=>this.env.VERIFIER.authorizeSnapshot(req)}); }
  async put(...args) { return this.service().put(...args); }
  async get(...args) { return this.service().get(...args); }
  async verifyStoredPut(...args) { return this.service().verifyStoredPut(...args); }
}`);
  const stagingModules = ["staging-entrypoint.mjs","staging-adapter.mjs","ciphertext-store.mjs","manifest-index.mjs","staging-manifest.mjs"].map((n) => '(name="sync/'+n+'",esModule=embed "'+n+'")');
  for (const name of ["auth.mjs","device-proof.mjs","revocation.mjs"]) {
    stagingModules.push('(name="worker/src/'+name+'",esModule=embed "worker/src/'+name+'")');
  }
  const bindings = Object.entries(vars).map(([k,v])=>"(name="+JSON.stringify(k)+",text="+JSON.stringify(v)+")");
  await writeFile(join(cwd, "harness.mjs"), [
    "const fixture = " + JSON.stringify([...fixture]) + ";",
    "const intent = " + JSON.stringify(scope) + ";",
    "const receive = " + JSON.stringify(receiveScope) + ";",
    "const jwt = " + JSON.stringify(jwt) + ";",
    "const run = " + program(runner) + ";",
    "export default { async fetch(_request,env) { return run(env); } };",
  ].join("\n"));
  await writeFile(join(cwd, "smoke.capnp"), [
    'using Workerd = import "/workerd/workerd.capnp";',
    "const config :Workerd.Config = (services = [",
    '(name = "harness", worker = (compatibilityDate = "2026-12-17",',
    'modules = [(name = "harness.mjs", esModule = embed "harness.mjs")], bindings = [',
    '(name="ISSUER", service=(name="authority",entrypoint="SnapshotGrantIssuer")),',
    '(name="COORD", service=(name="coordinator",entrypoint="StagingSnapshotCoordinator"))])),',
    '(name = "authority", worker = (compatibilityDate = "2026-12-17", modules = [',
    ...["authority-entrypoint.mjs", "authority.mjs", "ciphertext-store.mjs"].map((name) =>
      "(name=" + JSON.stringify(name) + ",esModule=embed " + JSON.stringify(name) + "),"),
    '],bindings = [(name="GRANT_REGISTRY",durableObjectNamespace=(className="SyncGrantRegistry")),',
    '(name="SYNC_POLICY",service=(name="policy",entrypoint="StagingSnapshotPolicy"))],',
    'durableObjectNamespaces=[(className="SyncGrantRegistry",uniqueKey="fixture-authority",enableSql=true)],',
    'durableObjectStorage=(localDisk="disk"))),',
    '(name="policy",worker=(compatibilityDate="2026-12-17",modules=['+stagingModules.join(",")+'],bindings=['+bindings.join(",")+'])),',
    '(name="coordinator",worker=(compatibilityDate="2026-12-17",globalOutbound="jwks",modules=['+stagingModules.join(",")+'],bindings=['+bindings.join(",")+
      ',(name="SNAPSHOT_ISSUER",service=(name="authority",entrypoint="SnapshotGrantIssuer")),(name="CIPHERTEXT",service=(name="storage",entrypoint="Store")),(name="STAGING_MANIFESTS",durableObjectNamespace=(className="StagingManifestRegistry"))],durableObjectNamespaces=[(className="StagingManifestRegistry",uniqueKey="fixture-manifests",enableSql=true)],durableObjectStorage=(localDisk="disk"))),',
    '(name="storage",worker=(compatibilityDate="2026-12-17",modules=[(name="storage.mjs",esModule=embed "storage.mjs"),(name="ciphertext-store.mjs",esModule=embed "ciphertext-store.mjs")],bindings=[(name="VERIFIER",service=(name="authority",entrypoint="SnapshotGrantVerifier"))])),',
    '(name="jwks",worker=(compatibilityDate="2026-12-17",modules=[(name="jwks.mjs",esModule=embed "jwks.mjs")])),',
    '(name = "disk",disk=(path="state",writable=true))],',
    'sockets=[(name="test",address="127.0.0.1:' + port + '",http=(),service="harness")]);',
  ].join("\n"));
  proc = spawn(process.env.WORKERD_BIN ?? "workerd", ["serve", "smoke.capnp", "config"], { cwd });
  stopped = once(proc, "close");
  let output = "";
  const ready = new Promise((resolve) => {
    const onData = (chunk) => {
      output += chunk.toString();
      if (output.includes("Listening on")) resolve();
    };
    proc.stdout.on("data", onData);
    proc.stderr.on("data", onData);
  });
  let timer;
  try {
    await Promise.race([
      ready,
      stopped.then(([status]) => { throw new Error("Workerd stopped: " + status + "\n" + output); }),
      new Promise((_, reject) => {
        timer = setTimeout(() => reject(new Error("Workerd startup timeout\n" + output)), 5000);
      }),
    ]);
  } finally {
    clearTimeout(timer);
  }
  const response = await fetch("http://127.0.0.1:" + port, { signal: AbortSignal.timeout(8000) });
  assert.equal(response.status, 200, output);
  assert.deepEqual(await response.json(), { passed: true });
  console.log("PASS: private Workerd coordinator, synthetic Access/JWKS, scoped policy RPC, SQLite grant, scoped two-node ciphertext exchange, CAS and revoke");
} finally {
  proc?.kill();
  await stopped?.catch(() => {});
  await rm(cwd, { recursive: true, force: true });
}
