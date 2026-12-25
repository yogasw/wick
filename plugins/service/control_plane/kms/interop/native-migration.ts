import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { createHash } from "node:crypto";
import { chmodSync, copyFileSync, cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { promisify } from "node:util";

const exec = promisify(execFile);
const digest = (body: Uint8Array) => createHash("sha256").update(body).digest("hex");
const hashFile = (path: string) => digest(readFileSync(path));

// Fixture data and all explicit old-key backups remain in a private,
// disposable directory. No production environment overrides are inherited.
function childEnvironment(dataDir: string, extra: Record<string,string> = {}) {
  const env = Object.fromEntries(Object.entries(process.env).filter(([key]) =>
    !key.startsWith("WICK_") && key !== "DATABASE_URL"));
  return { ...env, WICK_DATA_DIR: dataDir, ...extra };
}
function fileHashes(dir: string): Record<string,string> {
  const hashes: Record<string,string> = {};
  for (const name of readdirSync(dir, {recursive:true, withFileTypes:true})) {
    if (name.isFile()) {
      const path = join(name.parentPath,name.name);
      hashes[path.slice(dir.length+1)] = hashFile(path);
    }
  }
  return hashes;
}

export async function prepareNativeMigration(pub: Uint8Array, recipient: string, keyId: string, keyEpoch: number, signer: CryptoKey) {
  const core = resolve(process.env.WICK_INTEROP_NATIVE!);
  const exchange = resolve(process.env.WICK_INTEROP_EXCHANGE!);
  const root = mkdtempSync(join(tmpdir(),"wick-native-migration-"));
  const source=join(root,"source"), target=join(root,"target"), backup=join(root,"backup"), rollback=join(root,"rollback");
  const sourceCore=join(source,"core"), sourceExchange=join(source,"exchange");
  const targetCore=join(target,"core"), targetExchange=join(target,"exchange");
  const coreDB=join(sourceCore,"core.db"), vault=join(sourceExchange,"vault");
  const targetDB=join(targetCore,"core.db"), targetVault=join(targetExchange,"vault");
  const bootstrap=join(root,"bootstrap.json"), state=join(root,"test-loopback"), credential=join(root,"unused-fixture-credential");
  const runCore=async (action:string,path:string,dataDir:string,extra:Record<string,string>={}) =>
    exec(core,[action,path],{env:childEnvironment(dataDir,extra),timeout:120_000});
  const runExchange=async (mode:string,path:string,extra:Record<string,string>={}) =>
    exec(exchange,["-test.run=^TestDetachedNativeMigrationFixture$","-test.v"],{
      env:childEnvironment(path,{...extra,WICK_INTEROP_EXCHANGE_MODE:mode,WICK_INTEROP_EXCHANGE_DIR:path}),timeout:120_000
    });
  try {
    mkdirSync(source,{mode:0o700});
    await runCore("seed",sourceCore,sourceCore);
    await runExchange("seed",sourceExchange);
    const originalHashes=fileHashes(source);
    cpSync(source,backup,{recursive:true});
    assert.deepEqual(fileHashes(backup),originalHashes);
    const publicFile=join(root,"workspace.public"), proposalFile=join(root,"source-config.json"), output=join(root,"registration.json");
    writeFileSync(publicFile,pub,{mode:0o600});
    writeFileSync(proposalFile,JSON.stringify({
      workspace:"lab",node:"paired",recipient,keyId,keyEpoch,expectedGeneration:0,publicFile,
      coreDatabase:coreDB,corePrivate:join(sourceCore,"pq","private.key"),coreBundle:join(sourceCore,"pq","bundle"),
      exchangeMaster:join(vault,"master.key"),exchangePrivate:join(vault,"pq","private.key"),exchangeBundle:join(vault,"pq","bundle")
    }),{mode:0o600});
    await exec(core,["prepare",proposalFile,output],{env:childEnvironment(sourceCore),timeout:120_000});
    const registration=JSON.parse(readFileSync(output,"utf8"));
    mkdirSync(targetCore,{recursive:true,mode:0o700});
    mkdirSync(targetVault,{recursive:true,mode:0o700});
    copyFileSync(coreDB,targetDB);
    copyFileSync(join(vault,"exchange.db"),join(targetVault,"exchange.db"));
    chmodSync(targetDB,0o600);
    await runCore("sanitize",targetDB,targetCore);
    const pinned=registration.intent.proposal;
    writeFileSync(bootstrap,JSON.stringify({
      format:"wick-workspace-rkms-bootstrap-v1",workspace:"lab",node:"paired",recipient,keyId,keyEpoch,
      signerPublicDER:Buffer.from(await crypto.subtle.exportKey("spki",signer)).toString("base64url"),
      plugin:core,pluginSHA256:hashFile(core),state,credential,bundles:pinned.bundles,
      exchangeBinarySHA256:hashFile(exchange)
    }),{mode:0o600});
    const remote={WICK_KMS_MODE:"workspace-rkms",WICK_KMS_BOOTSTRAP_FILE:bootstrap};
    const assertNoKeys=()=>{
      for(const path of [join(targetCore,"pq","private.key"),join(targetVault,"pq","private.key"),join(targetVault,"master.key")])
        assert.equal(existsSync(path),false,"RKMS-only target persisted managed key");
    };
    let server:ReturnType<typeof createServer>|undefined;
    return {
      registration,
      async serve(release:(scope:string,publicKey:Uint8Array)=>Promise<unknown>){
        server=createServer(async(req,res)=>{
          try {
            const chunks:Buffer[]=[];
            for await(const chunk of req){chunks.push(Buffer.from(chunk));}
            const [scope,wire]=Buffer.concat(chunks).toString().split("\n");
            if(!["core","secure_exchange"].includes(scope)||!wire) throw Error("invalid fixture request");
            const value=await release(scope,Uint8Array.from(Buffer.from(wire,"base64url")));
            res.writeHead(200,{"content-type":"application/json"}).end(JSON.stringify(value));
          } catch {
            res.writeHead(403).end();
          }
        });
        await new Promise<void>(done=>server!.listen(0,"127.0.0.1",done));
        const address=server.address();
        assert.ok(address&&typeof address!=="string");
        writeFileSync(state,"http://127.0.0.1:"+address.port,{mode:0o600});
        writeFileSync(credential,"unused",{mode:0o600});
      },
      async reopen(){
        await runCore("verify",targetDB,targetCore,remote);
        await runExchange("verify",targetExchange,remote);
        assertNoKeys();
      },
      async revoked(){
        const before=fileHashes(target);
        await runCore("locked",targetDB,targetCore,remote);
        await runExchange("locked",targetExchange,remote);
        assertNoKeys();
        assert.deepEqual(fileHashes(target),before,"revoked restart modified DB");
        // Re-open a separate copy of the rollback backup using original local
        // material. Both original and rollback archive must remain unchanged.
        cpSync(backup,rollback,{recursive:true});
        const rollbackCore=join(rollback,"core");
        await runCore("verify",join(rollbackCore,"core.db"),rollbackCore);
        await runExchange("verify",join(rollback,"exchange"));
        assert.deepEqual(fileHashes(source),originalHashes);
        assert.deepEqual(fileHashes(backup),originalHashes);
        console.error("PASS: actual native core and Secure Exchange reopened existing encrypted records in detached RKMS-only storage; revoked restart denied without writes or local key generation; old local rollback copy reopens, source/backup hashes unchanged.");
      },
      async close(){
        if(server) await new Promise<void>(done=>server!.close(()=>done()));
        rmSync(root,{recursive:true,force:true});
      }
    };
  } catch(error) {
    rmSync(root,{recursive:true,force:true});
    throw error;
  }
}
