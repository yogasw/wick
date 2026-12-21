import assert from "node:assert/strict";
import { Miniflare } from "miniflare";
import { workerModule } from "../tools/worker-module.ts";
const main = String.raw`
import { DurableObject } from "cloudflare:workers";
import { Approvals } from "./approvals.mjs";
import { consumeWithSessionProof, managementFingerprintToKMS, sessionTranscript } from "./session-proof.mjs";
export class State extends DurableObject {
  async exercise() {
    const owner = {role:"owner",workspace:"lab",subject:"owner"};
    const keys = await crypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, true,["sign","verify"]);
    const { x, y } = await crypto.subtle.exportKey("jwk", keys.publicKey);
    const jwk = {kty:"EC",crv:"P-256",x,y};
    const tmp = new Uint8Array(await crypto.subtle.digest("SHA-256",
      new TextEncoder().encode(JSON.stringify({ crv: "P-256", kty: "EC", x, y }))));
    const managementDigest = btoa(String.fromCharCode(...tmp)).replace(/=+$/u,"").replace(/\+/gu,"-").replace(/\//gu,"_");
    const recipient = managementFingerprintToKMS(managementDigest);
    const node = {role:"node",workspace:"lab",subject:"node",recipient};
    const state = new Approvals("lab",this.ctx.storage);
    const sessionPublicKey = crypto.getRandomValues(new Uint8Array(1216));
    const hash = new Uint8Array(await crypto.subtle.digest("SHA-256",sessionPublicKey));
    const session = Array.from(hash,v=>v.toString(16).padStart(2,"0")).join("");
    const fields = {scope:"core",recipient:node.recipient,bundle:"b".repeat(64),session};
    await state.register(owner,{node:node.subject,recipient:node.recipient,bundles:{core:fields.bundle}});
    const {id} = await state.request(node,fields);
    await state.decide(owner,{...fields,id,node:node.subject,decision:"approved"});
    const binding = {...fields,id};
    const signature = new Uint8Array(await crypto.subtle.sign({ name: "ECDSA", hash: "SHA-256" },keys.privateKey,sessionTranscript(node,binding)));
    const input = {...binding,signature,sessionPublicKey};
    const bad = await Promise.allSettled([consumeWithSessionProof(state,node,{...input,signature:new Uint8Array(64)},jwk)]);
    const status = (await state.inspect(owner,{id})).status;
    const calls = await Promise.allSettled(Array.from({length:12},()=>consumeWithSessionProof(state,node,input,jwk)));
    if (calls.every(x=>x.status==="rejected")) throw new Error(String(calls[0].reason));
    return {before:status,bad:bad[0].status,consumed:calls.filter(x=>x.status==="fulfilled").length};
  }
}
export default { async fetch(request,env) {
  return Response.json(await env.STATE.get(env.STATE.idFromName("lab")).exercise());
}};
`;
const modules: Record<string, { type: "esm"; contents: string }> = { "worker.mjs": { type:"esm", contents: main } };
for (const name of ["approvals","session-proof"]) {
  modules[name + ".mjs"] = { type:"esm", contents:workerModule(new URL(name + ".ts",import.meta.url)) };
}
const mf = new Miniflare({workers:[{config:{
  name:"sessionproof",compatibilityDate:"2026-12-17",
  exports:{State:{type:"durable-object",storage:"sqlite"}},
  env:{STATE:{type:"durable-object",worker:"sessionproof",exportName:"State"}},
  manifest:{mainModule:"worker.mjs",modulesRoot:"/",modules},
}}]});
try {
  const result = await mf.dispatchFetch("https://synthetic.local/session-proof");
  assert.equal(result.status,200,await result.clone().text());
  assert.deepEqual(await result.json(),{before:"approved",bad:"rejected",consumed:1});
  console.log("Workerd/SQLite DO: bad proof left approval intact; 12 concurrent replays consumed exactly once.");
} finally {
  await mf.dispose();
}

