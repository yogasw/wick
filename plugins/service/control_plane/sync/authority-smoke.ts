// Standalone integration smoke: WORKERD_BIN=/path/to/workerd node authority-smoke.ts
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { writeModule } from "../tools/worker-module.ts";

const port = Number(process.env.WORKERD_TEST_PORT ?? "18761");
assert.ok(Number.isInteger(port) && port > 1023 && port <= 65535, "invalid Workerd test port");
const scope = {
  action: "put", workspace: "fixture", dataset: "connectors", source_node: "node-a",
  actor_node: "node-a", generation: 4, key_version: 2, digest: "a".repeat(64), byteLength: 75,
};
const policyRef = "A".repeat(43);
const program = (fn) => fn.toString();
const runner = async (env) => {
  let issueUnavailable = false;
  try {
    await env.VERIFIER.issueSnapshot(intent, policyRef);
  } catch {
    issueUnavailable = true;
  }
  if (!issueUnavailable) throw new Error("verifier leaks issuer capability");
  const guess = { action: "put", grantReference: policyRef, digest: intent.digest, byteLength: intent.byteLength };
  if (await env.VERIFIER.authorizeSnapshot(guess) !== null) throw new Error("unguessability failure");
  const issued = await env.ISSUER.issueSnapshot(intent, policyRef);
  const req = { ...guess, grantReference: issued.grantReference };
  const result = await env.VERIFIER.authorizeSnapshot(req);
  if (result?.workspace !== intent.workspace || result?.generation !== intent.generation) {
    throw new Error("scope mismatch");
  }
  if (await env.VERIFIER.authorizeSnapshot({ ...req, byteLength: intent.byteLength + 1 }) !== null) {
    throw new Error("invalid length allowed");
  }
  await env.ISSUER.revokeNode(intent.workspace, intent.actor_node);
  if (await env.VERIFIER.authorizeSnapshot(req) !== null) throw new Error("stale grant survived revoke");
  return Response.json({ passed: true });
};

const cwd = await mkdtemp(join(tmpdir(), "wick-grant-authority-smoke-"));
let proc;
let stopped;
try {
  await mkdir(join(cwd, "state"));
  for (const source of ["authority-entrypoint.mjs", "authority.mjs", "ciphertext-store.mjs"]) {
    await writeModule(new URL(source.replace(/\.mjs$/u, ".ts"), import.meta.url), join(cwd, source));
  }
  await writeFile(join(cwd, "policy.mjs"), [
    'import { WorkerEntrypoint } from "cloudflare:workers";',
    "export class TestPolicy extends WorkerEntrypoint {",
    "async authorizeSnapshotIssue(_intent, ref) {",
    "return ref === " + JSON.stringify(policyRef) + " ? { ..." + JSON.stringify(scope) + ", expires_at: Date.now() + 30000 } : null;",
    "}}",
  ].join("\n"));
  await writeFile(join(cwd, "harness.mjs"), [
    "const intent = " + JSON.stringify(scope) + ";",
    "const policyRef = " + JSON.stringify(policyRef) + ";",
    "const run = " + program(runner) + ";",
    "export default { async fetch(_request,env) { return run(env); } };",
  ].join("\n"));
  await writeFile(join(cwd, "smoke.capnp"), [
    'using Workerd = import "/workerd/workerd.capnp";',
    "const config :Workerd.Config = (services = [",
    '(name = "harness", worker = (compatibilityDate = "2026-12-17",',
    'modules = [(name = "harness.mjs", esModule = embed "harness.mjs")], bindings = [',
    '(name="ISSUER", service=(name="authority",entrypoint="SnapshotGrantIssuer")),',
    '(name="VERIFIER", service=(name="authority",entrypoint="SnapshotGrantVerifier"))])),',
    '(name = "authority", worker = (compatibilityDate = "2026-12-17", modules = [',
    ...["authority-entrypoint.mjs", "authority.mjs", "ciphertext-store.mjs"].map((name) =>
      "(name=" + JSON.stringify(name) + ",esModule=embed " + JSON.stringify(name) + "),"),
    '],bindings = [(name="GRANT_REGISTRY",durableObjectNamespace=(className="SyncGrantRegistry")),',
    '(name="SYNC_POLICY",service=(name="policy",entrypoint="TestPolicy"))],',
    'durableObjectNamespaces=[(className="SyncGrantRegistry",uniqueKey="fixture-authority",enableSql=true)],',
    'durableObjectStorage=(localDisk="disk"))),',
    '(name = "policy",worker=(compatibilityDate="2026-12-17",modules = [(name="policy.mjs",esModule=embed "policy.mjs")])),',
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
  console.log("PASS: private Workerd grant issuance, reduced verifier capability, SQLite lookup and revocation");
} finally {
  proc?.kill();
  await stopped?.catch(() => {});
  await rm(cwd, { recursive: true, force: true });
}
