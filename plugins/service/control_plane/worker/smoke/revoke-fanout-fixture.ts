// Synthetic Workerd glue only; the three registries use the real source files.
import { writeFile } from "node:fs/promises";
import { writeModule } from "../../tools/worker-module.ts";
import { join } from "node:path";
import assert from "node:assert/strict";

const mods = (names) => names.map((name) =>
  '(name=' + JSON.stringify(name) + ',esModule=embed ' + JSON.stringify(name) + ')').join(',');

export const managementBindings = [
  '(name="SNAPSHOT_REVOKER",service=(name="snap",entrypoint="SnapshotNodeRevoker"))',
  '(name="KMS_REVOKER",service=(name="fault",entrypoint="FirstFailure"))',
];
export const frontBindings = [
  '(name="ISSUER",service=(name="snap",entrypoint="SnapshotGrantIssuer"))',
  '(name="VERIFY",service=(name="snap",entrypoint="SnapshotGrantVerifier"))',
  '(name="KOWNER",service=(name="kms",entrypoint="OwnerApprovalRPC"))',
  '(name="KNODE",service=(name="kms",entrypoint="NodeApprovalRPC"))',
];
export const services = [
  '(name="snap",worker=(compatibilityDate="2026-12-17",modules=[' +
    mods(['authority-entrypoint.mjs','authority.mjs','ciphertext-store.mjs']) + '],bindings=[' +
    '(name="GRANT_REGISTRY",durableObjectNamespace=(className="SyncGrantRegistry")),' +
    '(name="SYNC_POLICY",service=(name="policy",entrypoint="Policy"))],' +
    'durableObjectNamespaces=[(className="SyncGrantRegistry",uniqueKey="verify-grants-fixture",enableSql=true)],' +
    'durableObjectStorage=(localDisk="state")))',
  '(name="kms",worker=(compatibilityDate="2026-12-17",modules=[' +
    mods(['kms-worker.mjs','approvals.mjs']) + '],bindings=[' +
    '(name="APPROVAL_STATE",durableObjectNamespace=(className="ApprovalState"))],' +
    'durableObjectNamespaces=[(className="ApprovalState",uniqueKey="verify-kms-fixture",enableSql=true)],' +
    'durableObjectStorage=(localDisk="state")))',
  '(name="policy",worker=(compatibilityDate="2026-12-17",modules=['+mods(['policy.mjs'])+']))',
  '(name="fault",worker=(compatibilityDate="2026-12-17",modules=['+mods(['fault.mjs'])+'],bindings=[' +
    '(name="KMS",service=(name="kms",entrypoint="ManagementNodeRevoker"))]))',
];

export async function writeFixture(cwd) {
  for (const name of ['authority-entrypoint.mjs','authority.mjs','ciphertext-store.mjs']) {
    await writeModule(new URL('../../sync/'+name.replace(/\.mjs$/u,'.ts'),import.meta.url),join(cwd,name));
  }
  await writeModule(new URL('../../kms/worker.ts',import.meta.url),join(cwd,'kms-worker.mjs'));
  await writeModule(new URL('../../kms/approvals.ts',import.meta.url),join(cwd,'approvals.mjs'));
  await writeFile(join(cwd,'policy.mjs'),`
    import { WorkerEntrypoint } from 'cloudflare:workers';
    export class Policy extends WorkerEntrypoint {
      async authorizeSnapshotIssue(intent, reference) {
        if (reference !== "A".repeat(43)) return null;
        return {...intent,expires_at:Date.now()+30000};
      }
    }
  `);
  await writeFile(join(cwd,'fault.mjs'),`
    import { WorkerEntrypoint } from 'cloudflare:workers';
    let attempts = 0;
    export class FirstFailure extends WorkerEntrypoint {
      async apply(...args) {
        if (++attempts === 1) return {error:"fixture_unavailable"};
        return this.env.KMS.apply(...args);
      }
    }
  `);
}

export const frontRoute = `
  // Loopback fixture only. No fixture routes exist in any production Worker.
  if (new URL(request.url).pathname === "/fixture-fanout") {
    const {mode,workspace,node,ref,id} = await request.json();
    const digest="a".repeat(64), recipient="b".repeat(64), bundle="c".repeat(64), session="d".repeat(64);
    const owner={workspace,subject:"test-owner"}, device={workspace,subject:node,recipient};
    const binding={scope:"core",bundle,recipient,session};
    if (mode==="seed") {
      const intent={action:"get",workspace,actor_node:node,source_node:"producer",
        dataset:"all",generation:1,key_version:1,digest};
      const grant=await env.ISSUER.issueSnapshot(intent,"A".repeat(43));
      const registered=await env.KOWNER.apply("register",owner,{node,recipient,bundles:{core:bundle}});
      if (!registered.result) throw Error("fixture KMS registration failed");
      const pending=await env.KNODE.apply("request",device,binding);
      const approved=await env.KOWNER.apply("decide",owner,{...binding,id:pending.result.id,node,decision:"approved"});
      return Response.json({ref:grant.grantReference,id:approved.result.id});
    }
    return Response.json({grant:await env.VERIFY.authorizeSnapshot({action:"get",grantReference:ref,digest}),
      approval:await env.KOWNER.apply("inspect",owner,{id})});
  }
`;

export async function exerciseFanout(call,owner,workspace,node) {
  const input = {workspace,node};
  const seeded = (await call('/fixture-fanout',{...input,mode:'seed'})).body;
  const read = async () => (await call('/fixture-fanout',{...input,...seeded,mode:'read'})).body;
  const before = await read();
  assert.equal(before.grant.workspace,workspace);
  assert.equal(before.approval.result.status,'approved');
  const path='/v1/nodes/'+node;
  const partial=await owner(path+'/revoke',{});
  assert.equal(partial.status,503);
  assert.deepEqual(partial.body.pending,['kms']);
  const during=await read();
  assert.equal(during.grant,null);
  assert.equal(during.approval.result.status,'approved');
  const status=await owner(path+'/revocation',null);
  assert.equal(status.body.propagation,'pending');
  assert.deepEqual(status.body.pending,['kms']);
  let complete;
  for (let attempt=0; attempt<50; attempt++) {
    await new Promise((resolve) => setTimeout(resolve,100));
    complete = await owner(path+'/revocation',null);
    if (complete.body.propagation === 'complete') break;
  }
  assert.equal(complete.status,200);
  assert.equal(complete.body.propagation,'complete');
  const after=await read();
  assert.equal(after.grant,null);
  assert.equal(after.approval.error,'node_inactive');
}
