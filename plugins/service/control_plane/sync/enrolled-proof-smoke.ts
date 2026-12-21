// Local-only two-device proof and grant acceptance. The test harness HTTP
// relay and in-memory R2 double are never part of a deployment.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { writeModule } from "../tools/worker-module.ts";
import { fileURLToPath } from "node:url";
import { digest, encode, enrollmentInput, token } from "../worker/src/auth.ts";

const port = Number(process.env.WORKERD_TEST_PORT ?? "18764");
assert.ok(Number.isInteger(port) && port > 1023 && port <= 65535);
const origin = "http://127.0.0.1:" + port;
const w = "enrolled-fixture";
const dashboard = "https://dashboard.example.test";
const issuer = "https://fixture.cloudflareaccess.com";
const ec = {name:"ECDSA",namedCurve:"P-256"};
const rsa = {name:"RSASSA-PKCS1-v1_5",hash:"SHA-256",modulusLength:2048,publicExponent:Uint8Array.of(1,0,1)};
const owner = await crypto.subtle.generateKey(rsa,true,["sign","verify"]);
const jwk = {...await crypto.subtle.exportKey("jwk",owner.publicKey),kid:"fixture"};
const claims = {iss:issuer,sub:"fixture-owner",email:"fixture@example.test",type:"app",aud:[w],exp:Math.floor(Date.now()/1000)+300};
const headerBody = [{alg:"RS256",kid:jwk.kid}, claims].map((x) => Buffer.from(JSON.stringify(x)).toString("base64url")).join(".");
const jwt = headerBody + "." + encode(new Uint8Array(await crypto.subtle.sign(rsa.name,owner.privateKey,Buffer.from(headerBody))));
const cwd = await mkdtemp(join(tmpdir(),"wick-enrolled-proof-"));
const q = JSON.stringify;
const vars = (entries) => Object.entries(entries).map(([key,value]) => "(name="+q(key)+",text="+q(value)+")");
const modules = (entries) => entries.map(([name,file]) => "(name="+q(name)+",esModule=embed "+q(file)+")").join(",");
const files = (directory, names) => names.map((name) => [directory+"/"+name,directory+"/"+name]);
const service = (name, target, entrypoint) => "(name="+q(name)+",service=(name="+q(target)+(entrypoint?",entrypoint="+q(entrypoint):"")+"))";
const ns = (name, klass) => "(name="+q(name)+",durableObjectNamespace=(className="+q(klass)+"))";
const db = (klass,key) => 'durableObjectNamespaces=[(className='+q(klass)+',uniqueKey='+q(key)+',enableSql=true)],durableObjectStorage=(localDisk="disk")';
const work = (name,mods,bind,extra = "") => '(name='+q(name)+',worker=(compatibilityDate="2026-12-17",modules=['+
  modules(mods)+'],bindings=['+bind.join(",")+']'+(extra?","+extra:"")+'))';
const common = {WORKSPACE_ID:w,ENROLLED_SYNC_STAGING:"true"};
const stageKey = token();
let proc, stopped;

async function start(scopes = []) {
  const managerFiles = files("worker/src",["sync-identity.mjs","index.mjs","auth.mjs","store.mjs","device-proof.mjs","revocation.mjs","command-signer.mjs"]);
  const syncFiles = files("sync",["enrolled-entrypoint.mjs","staging-adapter.mjs","ciphertext-store.mjs","staging-manifest.mjs","manifest-index.mjs"])
    .concat(files("worker/src",["auth.mjs","device-proof.mjs","revocation.mjs"]));
  const stage = vars({...common,SYNC_STAGING_ENABLED:"true",SYNC_STAGING_POLICY_KEY:stageKey,SYNC_STAGING_INTENTS:q(scopes)})
    .concat(service("SYNC_NODE_IDENTITY","management","RegistrySyncIdentity"));
  const services = [
    work("management",managerFiles,vars({...common,ACCESS_TEAM_URL:issuer,
      ACCESS_AUDIENCE:w,ACCESS_OWNER_SUB:claims.sub,DASHBOARD_ORIGIN:dashboard}).concat(ns("REGISTRY","Registry")),
    'globalOutbound="jwks",'+db("Registry","proof-fixture-management")),
    work("jwks",[["jwks.mjs","jwks.mjs"]],[]),
    work("policy",syncFiles,stage),
    work("coord",syncFiles,stage.concat(service("SNAPSHOT_ISSUER","authority","SnapshotGrantIssuer"),
      service("CIPHERTEXT","storage","FixtureCiphertext"))),
    work("authority",files("sync",["authority-entrypoint.mjs","authority.mjs","ciphertext-store.mjs"]),
      [ns("GRANT_REGISTRY","SyncGrantRegistry"),service("SYNC_POLICY","policy","EnrolledSnapshotPolicy")],
      db("SyncGrantRegistry","proof-fixture-grants")),
    work("storage",[["storage.mjs","storage.mjs"], ...files("sync",["ciphertext-store.mjs"])],
      [service("VERIFIER","authority","SnapshotGrantVerifier")]),
    work("front",[["front.mjs","front.mjs"]],[service("MGMT","management"),service("COORD","coord","EnrolledSnapshotCoordinator"),
      service("IDENTITY","management","RegistrySyncIdentity")]),
    '(name="disk",disk=(path="sqlite",writable=true))',
  ];
  await writeFile(join(cwd,"fixture.capnp"),'using Workerd=import "/workerd/workerd.capnp";\n'+
    'const config :Workerd.Config=(services=['+services.join(",")+'],sockets=[(name="local",address="127.0.0.1:'+
    port+'",http=(),service="front")]);');
  proc = spawn(process.env.WORKERD_BIN ?? "workerd",["serve","fixture.capnp","config"],{cwd});
  stopped = once(proc,"close");
  let output = "";
  const ready = new Promise((resolve) => {
    function onData(chunk) {
      output += chunk.toString();
      if (output.includes("Listening on")) resolve();
    }
    proc.stdout.on("data",onData);
    proc.stderr.on("data",onData);
  });
  let timer;
  try {
    await Promise.race([ready,stopped.then(([code]) => {throw new Error("Workerd fixture exited: "+code+"\n"+output);}),
      new Promise((_,reject) => {timer=setTimeout(() => reject(new Error("fixture startup timeout\n"+output)),5000);})]);
  } finally { clearTimeout(timer); }
}

async function stop() {
  proc?.kill();
  await stopped?.catch(() => {});
  proc = undefined;
  stopped = undefined;
}

async function post(path,data,headers = {}) {
  return fetch(origin+path,{method:"POST",body:q(data),headers:{"content-type":"application/json",...headers},
    signal:AbortSignal.timeout(5000)});
}

async function runGo(test, fixtureEnv) {
  const go = spawn(process.env.WICK_GO_BIN ?? "go",["test","-count=1","-run","^"+test+"$","./plugins/service/control_plane/internal/nodeclient"],
    {cwd:fileURLToPath(new URL("../../../../",import.meta.url)),env:{...process.env,...fixtureEnv},
      stdio:["ignore","inherit","inherit"]});
  const [code] = await once(go,"close");
  assert.equal(code,0,"Go SQLite and Workerd fixture test: "+test);
}

async function enroll(label) {
  const key = await crypto.subtle.generateKey(ec,true,["sign","verify"]);
  const publicKey = await crypto.subtle.exportKey("jwk",key.publicKey);
  const fingerprint = await digest(q({crv:"P-256",kty:"EC",x:publicKey.x,y:publicKey.y}));
  const paired = await post("/v1/pairings",{label,fingerprint},{"cf-access-jwt-assertion":jwt,origin:dashboard});
  assert.equal(paired.status,201);
  const {ticket} = await paired.json(), platform = "linux";
  const proof = encode(new Uint8Array(await crypto.subtle.sign({name:"ECDSA",hash:"SHA-256"},key.privateKey,
    enrollmentInput(w,ticket,fingerprint,platform))));
  const enrolled = await post("/v1/enroll",{ticket,fingerprint,platform,publicKey,proof});
  assert.equal(enrolled.status,201);
  const data = await enrolled.json();
  return {NodeID:data.node.id,Token:data.token,D:(await crypto.subtle.exportKey("jwk",key.privateKey)).d};
}

try {
  await mkdir(join(cwd,"sqlite"));
  await mkdir(join(cwd,"worker/src"),{recursive:true});
  for (const name of ["sync-identity.mjs","index.mjs","auth.mjs","store.mjs","device-proof.mjs","revocation.mjs","command-signer.mjs"]) {
    await writeModule(new URL("../worker/src/"+name.replace(/\.mjs$/u,".ts"),import.meta.url),join(cwd,"worker/src",name));
  }
  await mkdir(join(cwd,"sync"));
  for (const name of ["enrolled-entrypoint.mjs","staging-adapter.mjs","ciphertext-store.mjs","staging-manifest.mjs",
    "manifest-index.mjs","authority-entrypoint.mjs","authority.mjs"]) {
    await writeModule(new URL(name.replace(/\.mjs$/u,".ts"),import.meta.url),join(cwd,"sync",name));
  }
  await writeFile(join(cwd,"jwks.mjs"),"export default {fetch(){return Response.json({keys:"+q([jwk])+"})}}");
  await writeFile(join(cwd,"front.mjs"),`
export default { async fetch(req,env) {
  const path = new URL(req.url).pathname;
  if (path === "/fixture-live") {
    const {workspace,nodeId} = await req.json();
    return new Response(null,{status:await env.IDENTITY.isProofRegisteredAndNotRevoked(workspace,nodeId) ? 204 : 401});
  }
  if (path !== "/fixture-sync") return env.MGMT.fetch(req);
  const {identity,intent,ciphertext} = await req.json();
  try {
    if (intent.action === "get") return new Response(await env.COORD.get(identity,intent));
    const bytes = Uint8Array.from(ciphertext.match(/../g),v=>parseInt(v,16));
    return Response.json(await env.COORD.put(identity,intent,bytes.buffer));
  } catch { return new Response(null,{status:401}); }
}};
`);
  await writeFile(join(cwd,"storage.mjs"),`
import { WorkerEntrypoint } from "cloudflare:workers";
import { createCiphertextStore } from "./sync/ciphertext-store.mjs";
const objects = new Map();
const bucket = {
  async get(key) {
    const record = objects.get(key);
    return record && {...record,body:new Blob([record.bytes]).stream()};
  },
  async put(key,bytes,opts) {
    if (objects.has(key)) return null;
    const record = {bytes:bytes.slice(),size:bytes.byteLength,customMetadata:opts.customMetadata,
      checksums:{sha256:await crypto.subtle.digest("SHA-256",bytes)}};
    objects.set(key,record);
    return record;
  },
};
export class FixtureCiphertext extends WorkerEntrypoint {
  client() { return createCiphertextStore({bucket,authorize:req=>this.env.VERIFIER.authorizeSnapshot(req)}); }
  async put(...args) { return this.client().put(...args); }
  async get(...args) { return this.client().get(...args); }
}
`);
  await start();
  const producer = await enroll("Synthetic source"), receiver = await enroll("Synthetic receiver");
  assert.notEqual(producer.NodeID,receiver.NodeID);
  await stop();
  const fixtureDir = join(cwd,"local-sqlite");
  await mkdir(fixtureDir,{mode:0o700});
  await runGo("TestWorkerdPrepareSQLiteFixture",{WICK_ENROLLED_SQLITE_DIR:fixtureDir,
    WICK_ENROLLED_SQLITE_WORKSPACE:w,WICK_ENROLLED_SQLITE_SOURCE:producer.NodeID});
  const scope = {workspace:w,dataset:"all",source_node:producer.NodeID,generation:1,key_version:1};
  const ciphertext = await readFile(join(fixtureDir,"snapshot.bin"));
  const objDigest = Buffer.from(await crypto.subtle.digest("SHA-256",ciphertext)).toString("hex");
  const put = {action:"put",...scope,actor_node:producer.NodeID,digest:objDigest,byteLength:ciphertext.length};
  const get = {action:"get",...scope,actor_node:receiver.NodeID,digest:objDigest};
  const alternative = {...get,generation:2};
  await start([put,get,alternative]);
  assert.equal((await post("/__wick-private/enrolled-sync/proof",{})).status,404);
  await runGo("TestWorkerdEnrolledProofFixture",{WICK_ENROLLED_PROOF_FIXTURE:q({
    Origin:origin,Workspace:w,Ciphertext:ciphertext.toString("hex"),Directory:fixtureDir,Devices:[producer,receiver],
    Put:put,Get:get,Alternative:alternative,
  })});
  console.log("PASS: real SQLite WAL → Go device proof → private Workerd scoped grant → isolated receiver quarantine/offline restore; no active DB changes");
} finally {
  await stop();
  await rm(cwd,{recursive:true,force:true});
}
