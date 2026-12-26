// Synthetic actual Workerd named RPC + SQLite approval state. The independent
// legacy verifier's real WebAuthn signature/counter is tested in unit fixtures.
import assert from 'node:assert/strict';
import {spawn} from 'node:child_process';
import {once} from 'node:events';
import {mkdtemp,mkdir,writeFile,rm} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import {join,posix} from 'node:path';
import {workerModule} from '../tools/worker-module.ts';
import {encode} from '../worker/src/auth.ts';
const dir=await mkdtemp(join(tmpdir(),'wick-join-passkey-')),port=Number(process.env.WORKERD_TEST_PORT??'19883');
let proc,closed;
try{
 const seen=new Set<string>();async function walk(p:string){if(seen.has(p))return;seen.add(p);const n=p.replace(/\.ts$/,'.mjs');await mkdir(join(dir,posix.dirname(n)),{recursive:true});const s=workerModule(new URL('../'+p,import.meta.url));await writeFile(join(dir,n),s);for(const m of s.matchAll(/(?:from\s*|import\s*)["'](\.{1,2}\/[^"']+\.mjs)["']/g))await walk(posix.normalize(posix.join(posix.dirname(p),m[1])).replace(/\.mjs$/,'.ts'))}
 await walk('sync/owner-policy-stepup-entrypoint.ts');await mkdir(join(dir,'state'));
 const kp=await crypto.subtle.generateKey({name:'RSASSA-PKCS1-v1_5',modulusLength:2048,publicExponent:new Uint8Array([1,0,1]),hash:'SHA-256'},true,['sign','verify']);
 const jwk={...await crypto.subtle.exportKey('jwk',kp.publicKey),kid:'fixture'},origin='https://gate.example.test',team='https://fixture.cloudflareaccess.com',workspace='lab',now=Math.floor(Date.now()/1000);
 const enc=(x:unknown)=>encode(new TextEncoder().encode(JSON.stringify(x)));
 const signed=enc({alg:'RS256',kid:'fixture'})+'.'+enc({iss:team,sub:'owner',email:'owner@example.test',aud:['app'],type:'app',iat:now-180,exp:now+300});
 const jwt=signed+'.'+encode(new Uint8Array(await crypto.subtle.sign('RSASSA-PKCS1-v1_5',kp.privateKey,new TextEncoder().encode(signed))));
 await writeFile(join(dir,'fixture.mjs'),`import {WorkerEntrypoint} from 'cloudflare:workers';
 export default {fetch(){return Response.json({keys:[${JSON.stringify(jwk)}]})}};
 export class Legacy extends WorkerEntrypoint{
  beginJoin(intent,nonce,proof){if(proof.origin!==${JSON.stringify(origin)})return null;return {challenge:'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA',rpId:'gate.example.test',allowCredentials:[{type:'public-key',id:'YQ'}],userVerification:'required',timeout:45000};}
  finishJoin(intent,nonce,proof,a){return proof.origin===${JSON.stringify(origin)}&&a.intent===intent&&a.nonce===nonce;}
 }`);
 await writeFile(join(dir,'front.mjs'),`export default {async fetch(req,env){const proof={jwt:${JSON.stringify(jwt)},origin:${JSON.stringify(origin)}},i={workspace:'lab',sourceNode:'kilo',dataset:'all',strategy:'logical-merge',graphId:'a'.repeat(64),ticketHash:'A'.repeat(43),expiresAt:Date.now()+280000},c=await env.CHALLENGE.begin(i,'Fresh Wick',proof);if(!c)throw Error('stale valid access denied');const buf=await crypto.subtle.digest('SHA-256',new TextEncoder().encode(JSON.stringify(['wick:join-invitation-passkey:v1',i.workspace,i.sourceNode,i.dataset,i.strategy,i.graphId,i.ticketHash,i.expiresAt,'Fresh Wick']))),intent=btoa(String.fromCharCode(...new Uint8Array(buf))).replaceAll('+','-').replaceAll('/','_').replace(/=+$/,'');const p={...proof,joinPasskey:{label:'Fresh Wick',nonce:c.nonce,assertion:{intent,nonce:c.nonce}}};if(await env.AUTH.consumeSigner(i,p))throw Error('sign before approval');if(await env.AUTH.consume({...i,sourceNode:'other'},p))throw Error('changed source');const results=await Promise.all([env.AUTH.consume(i,p),env.AUTH.consume(i,p)]);if(results.filter(Boolean).length!==1)throw Error('replay');if(!await env.AUTH.consumeSigner(i,p)||await env.AUTH.consumeSigner(i,p))throw Error('signer replay');return Response.json({passed:true});}}`);
 const mods=(ns:string[])=>ns.map(n=>`(name="${n}",esModule=embed "${n}")`).join(',');
 const vals={WORKSPACE_ID:workspace,DASHBOARD_ORIGIN:origin,ACCESS_TEAM_URL:team,ACCESS_AUDIENCE:'app',ACCESS_OWNER_SUB:'owner',LEGACY_GATE_OWNER_EMAIL:'owner@example.test',JOIN_PASSKEY_REQUIRED:'true',JOIN_GRAPH_ID:'a'.repeat(64),OWNER_POLICY_STEPUP_ENABLED:'true',OWNER_POLICY_PASSKEY_MODE:'legacy-gate'};
 const bindings=Object.entries(vals).map(([name,text])=>`(name="${name}",text=${JSON.stringify(text)})`).concat('(name="OWNER_POLICY_STEPUP_STATE",durableObjectNamespace=(className="OwnerPolicyStepUpState"))','(name="LEGACY_GATE_PASSKEY_POLICY",service=(name="fixture",entrypoint="Legacy"))');
 const cfg='using Workerd=import "/workerd/workerd.capnp";\nconst config:Workerd.Config=(services=[(name="security",worker=(compatibilityDate="2026-12-17",globalOutbound="fixture",modules=['+mods([...seen].map(n=>n.replace(/\.ts$/,'.mjs')))+'],bindings=['+bindings.join(',')+'],durableObjectNamespaces=[(className="OwnerPolicyStepUpState",uniqueKey="synthetic-join-passkey",enableSql=true)],durableObjectStorage=(localDisk="disk"))),(name="disk",disk=(path="state",writable=true)),(name="fixture",worker=(compatibilityDate="2026-12-17",modules=['+mods(['fixture.mjs'])+'])),(name="front",worker=(compatibilityDate="2026-12-17",modules=['+mods(['front.mjs'])+'],bindings=[(name="CHALLENGE",service=(name="security",entrypoint="JoinInvitationApproval")),(name="AUTH",service=(name="security",entrypoint="JoinInvitationAuthorization"))]))],sockets=[(name="test",address="127.0.0.1:'+port+'",http=(),service="front")]);';
 await writeFile(join(dir,'test.capnp'),cfg);
 proc=spawn(process.env.WORKERD_BIN??'workerd',['serve','test.capnp','config'],{cwd:dir});closed=once(proc,'close');let logs='';proc.stdout.on('data',b=>logs+=b);proc.stderr.on('data',b=>logs+=b);
 for(let k=0;k<100&&!logs.includes('Listening on');k++)await new Promise(r=>setTimeout(r,100));
 const response=await fetch('http://127.0.0.1:'+port,{signal:AbortSignal.timeout(30000)});assert.equal(response.status,200,logs+'\n'+await response.clone().text());assert.equal((await response.json() as {passed:boolean}).passed,true);
 console.log('PASS Workerd private passkey approval RPC, existing SQLite DO, stale valid Access, exact source, one-use issuance and signing');
}finally{proc?.kill();await closed?.catch(()=>{});await rm(dir,{recursive:true,force:true})}
