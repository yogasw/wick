import { readFileSync } from "node:fs";
import assert from "node:assert/strict";
import { Miniflare } from "miniflare";
const main = `
import { DurableObject } from "cloudflare:workers";
import { Approvals } from "./approvals.mjs";
import { consumeWithSessionProof, sessionTranscript } from "./session-proof.mjs";
export class State extends DurableObject {
  async exercise() {
    const owner = {role:"owner",workspace:"lab",subject:"owner"};
    const node = {role:"node",workspace:"lab",subject:"node",recipient:"a".repeat(64)};
    const state = new Approvals("lab",this.ctx.storage);
    const keys = await crypto.subtle.generateKey("Ed25519",false,["sign","verify"]);
    const sessionPublicKey = crypto.getRandomValues(new Uint8Array(1216));
    const hash = new Uint8Array(await crypto.subtle.digest("SHA-256",sessionPublicKey));
    const session = Array.from(hash,v=>v.toString(16).padStart(2,"0")).join("");
    const fields = {scope:"core",recipient:node.recipient,bundle:"b".repeat(64),session};
    await state.register(owner,{node:node.subject,recipient:node.recipient,bundles:{core:fields.bundle}});
    const {id} = await state.request(node,fields);
    await state.decide(owner,{...fields,id,node:node.subject,decision:"approved"});
    const binding = {...fields,id};
    const signature = new Uint8Array(await crypto.subtle.sign("Ed25519",keys.privateKey,sessionTranscript(node,binding)));
    const input = {...binding,signature,sessionPublicKey};
    const bad = await Promise.allSettled([consumeWithSessionProof(state,node,{...input,signature:new Uint8Array(64)},keys.publicKey)]);
    const status = (await state.inspect(owner,{id})).status;
    const calls = await Promise.allSettled(Array.from({length:12},()=>consumeWithSessionProof(state,node,input,keys.publicKey)));
    return {before:status,bad:bad[0].status,consumed:calls.filter(x=>x.status==="fulfilled").length};
  }
}
export default { async fetch(request,env) {
  return Response.json(await env.STATE.get(env.STATE.idFromName("lab")).exercise());
}};
`;
const modules = { "worker.mjs": { type:"esm", contents: main } };
for (const name of ["approvals.mjs","session-proof.mjs"]) {
  modules[name] = { type:"esm", contents:readFileSync(new URL(name,import.meta.url),"utf8") };
}
const mf = new Miniflare({workers:[{config:{
  name:"sessionproof",compatibilityDate:"2026-12-10",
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
