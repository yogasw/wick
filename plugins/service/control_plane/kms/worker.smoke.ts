import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { Miniflare } from "miniflare";
import { workerModule } from "../tools/worker-module.ts";

const root = fileURLToPath(new URL(".", import.meta.url));
const compatibilityDate = "2026-12-17";
const gateway = `
  export default { async fetch(request, env) {
    const { operation, actor, input } = await request.json();
    return Response.json(await env.KMS.apply(operation, actor, input));
  } };
`;

function worker(name, content, env, modules = {}) {
  const exports = name === "kms"
    ? { ApprovalState: { type: "durable-object", storage: "sqlite" } }
    : undefined;
  return {
    config: {
      name, compatibilityDate, env, exports,
      manifest: {
        mainModule: "worker.mjs", modulesRoot: root,
        modules: { "worker.mjs": { type: "esm", contents: content }, ...modules },
      },
    },
  };
}

function read(name) {
  return workerModule(new URL(name.replace(/\.mjs$/u, ".ts"), import.meta.url));
}

const mf = new Miniflare({
  workers: [
    worker("kms", read("worker.mjs"), {
      APPROVAL_STATE: { type: "durable-object", worker: "kms", exportName: "ApprovalState" },
    }, { "approvals.mjs": { type: "esm", contents: read("approvals.mjs") } }),
    worker("owner", gateway, {
      KMS: { type: "worker", worker: "kms", exportName: "OwnerApprovalRPC" },
    }),
    worker("management", gateway, {
      KMS: { type: "worker", worker: "kms", exportName: "ManagementNodeRevoker" },
    }),
    worker("node", gateway, {
      KMS: { type: "worker", worker: "kms", exportName: "NodeApprovalRPC" },
    }),
  ],
});

async function send(worker, operation, actor, input) {
  const response = await worker.fetch("https://fixture.internal/", {
    method: "POST", body: JSON.stringify({ operation, actor, input }),
  });
  return response.json();
}

try {
  const recipient = "a".repeat(64);
  const bundle = "b".repeat(64);
  const session = "c".repeat(64);
  const owner = { workspace: "lab", subject: "owner" };
  const node = { workspace: "lab", subject: "paired", recipient };
  const register = { node: "paired", recipient, bundles: { core: bundle } };
  const bindings = { scope: "core", bundle, recipient, session };
  const o = await mf.getWorker("owner");
  const n = await mf.getWorker("node");
  const management = await mf.getWorker("management");

  const caps = await mf.dispatchFetch("https://kms.example/v1/capabilities");
  assert.equal((await caps.json()).remote_unlock, false);
  const publicRoute = await mf.dispatchFetch("https://kms.example/approve", { method: "POST" });
  assert.equal(publicRoute.status, 404);
  assert.equal((await send(n, "register", { ...node, role: "owner" }, register)).error, "invalid_request");
  assert.deepEqual((await send(o, "register", owner, register)).result, { node: "paired", generation: 1 });
  const { result: request } = await send(n, "request", node, bindings);
  assert.equal(request.status, "pending");
  const exact = { ...bindings, id: request.id };
  const decision = { ...exact, node: "paired", decision: "approved" };
  assert.equal((await send(n, "decide", { ...node, role: "owner" }, decision)).error, "invalid_request");
  assert.equal((await send(o, "decide", owner, decision)).result.status, "approved");
  assert.deepEqual(await send(n, "consume", node, exact), { error: "invalid_request" });
  const ns = await mf.getDurableObjectNamespace("APPROVAL_STATE", "kms");
  const stub = ns.get(ns.idFromName("lab"));
  assert.equal((await stub.apply("consume", { ...node, role: "node" }, exact)).error, "invalid_request");
  assert.equal((await send(o, "inspect", owner, { id: exact.id })).result.status, "approved");
  const dead = { node: "future-node", permanent: true };
  assert.deepEqual(await send(management, "decide", owner, decision), { error: "invalid_request" });
  assert.deepEqual(await send(management, "revoke", owner, { node: dead.node }), { error: "invalid_request" });
  // Management's revoker echoes the workspace so the registry fan-out can
  // match the acknowledgement to its own workspace before marking it done.
  assert.deepEqual((await send(management, "revoke", owner, dead)).result,
    { node: dead.node, revoked: true, workspace: owner.workspace });
  assert.deepEqual(await send(o, "register", owner, { ...register, node: dead.node }), { error: "node_permanently_revoked" });
  console.log("Worker/SQLite Durable Object RPC smoke passed");
} finally {
  await mf.dispose();
}

