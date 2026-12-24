import assert from "node:assert/strict";
import { readFileSync, mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Miniflare } from "miniflare";
import { build } from "esbuild";
const working = process.cwd();
const built = await build({entryPoints:["worker.ts"], bundle:true, platform:"browser", external:["node:crypto","crypto"], format:"esm", write:false});
const config = mkdtempSync(join(tmpdir(), "wick-interop-"));
const previousConfig = process.env.XDG_CONFIG_HOME;
let mf;
try {
  process.env.XDG_CONFIG_HOME = config;
  mkdirSync(join(config, "cloudflare", "dev-registry"), { recursive: true });
  mf = new Miniflare({workers:[{config:{
  name:"fixture",compatibilityDate:"2026-12-17",compatibilityFlags:["nodejs_compat","webcrypto_modern_algorithms"],env:{FIXTURE_R2:{type:"r2",name:"rkms-existing-format-fixture"}},
  manifest:{mainModule:"worker.mjs",modulesRoot:working,modules:{"worker.mjs":{type:"esm",contents:built.outputFiles[0].text}}},
}}]});
  const response = await mf.dispatchFetch("https://synthetic.local/vectors", {method:"POST",body:readFileSync(0,"utf8")});
  if (!response.ok) throw new Error("Worker fixture failed: " + await response.text());
  const result = await response.json();
  assert.equal(result.kemId, 0x647a);
  assert.equal(result.encSize, 1120);
  assert.equal(result.privateKeySize, 32);
  console.error("Workerd rewrapped both Go bundle contexts and the unchanged existing R2 snapshot keyset; source key not available.");
  process.stdout.write(JSON.stringify(result));
} finally {
  try { await mf?.dispose(); } finally {
    if (previousConfig === undefined) delete process.env.XDG_CONFIG_HOME;
    else process.env.XDG_CONFIG_HOME = previousConfig;
    rmSync(config, { recursive: true, force: true });
  }
}
