import test from 'node:test';import assert from 'node:assert/strict';import {createHash} from 'node:crypto';import {DatabaseSync} from 'node:sqlite';
import {createLogicalSync} from './logical-sync.ts';import type {LogicalDeps,Revision} from './logical-sync.ts';import {createLogicalStorage} from './logical-storage.ts';
const sha=(x:string|Uint8Array)=>createHash('sha256').update(x).digest('hex');const graphId='a'.repeat(64),workspace='lab';const key={dataset:'connector',id:'stable-connector'};
const recipient=(node:string,wrap:Uint8Array,deleted=false)=>({node,recoveryFingerprint:(node==='kilo'?'b':'c').repeat(64),grantEpoch:1,envelopeSHA256:deleted?'':sha(wrap),envelopeBytes:wrap.length});
function publication(actor:string,seq:number,parents:string[]|null,body:Uint8Array,wraps:Uint8Array[],deleted=false){const revision:Revision={workspace,key,actor,seq,epoch:1,parents:parents?.slice().sort()??null,deleted,blob_sha:deleted?'':sha(body)};const revisionId=sha('wick/logical-revision/v1\0'+JSON.stringify(revision));const p={graphId,revision,revisionId,cipherBytes:body.length,recipients:[recipient('kilo',wraps[0],deleted),recipient('termux',wraps[1],deleted)]};return {p,raw:JSON.stringify(p),body,wraps};}
const proof=(actor:string,action:string,reference:string)=>JSON.stringify({action,workspace,actor_node:actor,reference});
async function fixture(){const db=new DatabaseSync(':memory:');db.exec('CREATE TABLE state(k TEXT PRIMARY KEY,v TEXT)');const store:any={atomic(fn:any){db.exec('BEGIN IMMEDIATE');try{const r=fn(store);db.exec('COMMIT');return r;}catch(e){db.exec('ROLLBACK');throw e;}},get(k:string){const r=db.prepare('SELECT v FROM state WHERE k=?').get(k) as any;return r?JSON.parse(r.v):undefined;},put(k:string,v:any){db.prepare('INSERT OR REPLACE INTO state VALUES(?,?)').run(k,JSON.stringify(v));},remove(k:string){db.prepare('DELETE FROM state WHERE k=?').run(k);},list(prefix:string,limit:number){return db.prepare('SELECT k,v FROM state WHERE substr(k,1,?)=? LIMIT ?').all(prefix.length,prefix,limit).map((x:any)=>[x.k,JSON.parse(x.v)]);}};
 const objects=new Map<string,Uint8Array>();let writes=0,lose=false,active=true;const storage=createLogicalStorage({async put(k,body,o){assert.equal(o.onlyIf.get('If-None-Match'),'*');assert.equal(o.sha256,sha(body));if(!objects.has(k)){objects.set(k,body.slice());writes++;}if(lose){lose=false;throw Error('lost storage ACK');}return null;},async get(k){const b=objects.get(k);return b?{size:b.length,arrayBuffer:async()=>b.slice().buffer as ArrayBuffer}:null;}},(...args)=>api.authorizeLease(...args),graphId);
 const keys=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);const msg=(s:string)=>new TextEncoder().encode('wick/logical-delivery-receipt/v1\0'+s);const d:LogicalDeps={store,workspace,graphId,authenticate:async(actor,intent,cred)=>['kilo','termux'].includes(actor)&&intent===cred,authorize:async(p,r)=>active&&p.graphId===graphId&&p.revision.key.id===key.id&&['kilo','termux'].includes(r.node),storeBlob:(...a)=>storage.put(...a),readBlob:(...a)=>storage.read(...a),sign:async body=>Buffer.from(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},keys.privateKey,msg(body))).toString('base64url'),verifySignature:async(body,sig)=>crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},keys.publicKey,Buffer.from(sig,'base64url'),msg(body))};let api=createLogicalSync(d);
 return {db,d,objects,api,restart(){api=createLogicalSync(d);return api;},writes:()=>writes,lose(){lose=true},setActive(v:boolean){active=v}};}
const send=(api:ReturnType<typeof createLogicalSync>,x:ReturnType<typeof publication>)=>api.publish(x.raw,x.body,x.wraps,proof(x.p.revision.actor,'logical_publish',sha(x.raw)));
const pull=(api:ReturnType<typeof createLogicalSync>,node:string,after:number)=>api.pull(node,after,proof(node,'logical_pull',String(after)));
const dl=(api:ReturnType<typeof createLogicalSync>,node:string,cursor:number)=>api.download(node,cursor,proof(node,'logical_download',String(cursor)));
const bytes=(x:number)=>new Uint8Array([x,x+1,x+2]);
test('private logical delivery both ways, exact retry, conflict ancestry, tombstone, scoped recipient download',async()=>{
 const f=await fixture(),a=publication('kilo',1,null,bytes(1),[bytes(4),bytes(7)]),b=publication('termux',1,null,bytes(10),[bytes(13),bytes(16)]);let api=f.api;
 f.lose();await assert.rejects(send(api,a));assert.equal(f.writes(),1);api=f.restart();const first=await send(api,a);assert.equal(first.length,2);assert.equal(f.writes(),3);assert.deepEqual(await send(api,a),first);assert.equal(f.writes(),3);
 const second=await send(api,b);assert.equal(second[0].cursor,2);for(const node of ['kilo','termux']){const one=await pull(api,node,0),two=await pull(api,node,1);assert.equal(one?.revision.actor,'kilo');assert.equal(two?.revision.actor,'termux');assert.equal(one?.recipient.node,node);assert.equal(Object.hasOwn(one!,'publication'),false);assert.equal(await f.d.verifySignature(one!.receipt.body,one!.receipt.signature),true);assert.deepEqual(await dl(api,node,1),{content:a.body,envelope:a.wraps[node==='kilo'?0:1]});assert.deepEqual(await dl(api,node,2),{content:b.body,envelope:b.wraps[node==='kilo'?0:1]});assert.equal(await pull(api,node,2),null);}
 const resolution=publication('kilo',2,[a.p.revisionId,b.p.revisionId],bytes(20),[bytes(23),bytes(26)]);await send(api,resolution);
 const tomb=publication('termux',2,[resolution.p.revisionId],new Uint8Array(),[new Uint8Array(),new Uint8Array()],true);await send(api,tomb);assert.deepEqual(await dl(api,'kilo',4),{content:new Uint8Array(),envelope:new Uint8Array()});assert.equal(f.writes(),9);f.db.close();
});
test('wrong proof, hash, parent, fork, artifact and revocation fail closed',async()=>{
 const f=await fixture(),api=f.api,a=publication('kilo',1,null,bytes(1),[bytes(4),bytes(7)]);await assert.rejects(api.publish(a.raw,a.body,a.wraps,'wrong'));await assert.rejects(api.publish(a.raw,bytes(40),a.wraps,proof('kilo','logical_publish',sha(a.raw))));await assert.rejects(send(api,publication('kilo',2,['c'.repeat(64)],bytes(1),[bytes(4),bytes(7)])));assert.equal(f.writes(),0);await send(api,a);
 await assert.rejects(send(api,publication('kilo',1,null,bytes(2),[bytes(4),bytes(7)])));await assert.rejects(api.download('stranger',1,proof('stranger','logical_download','1')));await assert.rejects(pull(api,'termux',5));f.setActive(false);await assert.rejects(dl(api,'termux',1));f.setActive(true);
 const contentKey=[...f.objects.keys()].find(x=>x.endsWith('/content'))!;f.objects.set(contentKey,bytes(50));await assert.rejects(dl(api,'termux',1));api.revoke('termux');await assert.rejects(pull(api,'termux',0));await assert.rejects(send(api,a));f.db.close();
});

test('Gate machine route is opt-in, exact origin only, rate-limited and proof-bound',async()=>{
 const {withMachineIngress}=await import('../worker/src/machine-ingress.ts');const f=await fixture();const machine='https://devices.example.test',owner='https://gate.example.test';let rate=0;const env:any={WORKSPACE_ID:workspace,GATE_MACHINE_ORIGIN:machine,DASHBOARD_ORIGIN:owner,GATE_MACHINE_INGRESS_ENABLED:'true',GATE_LOGICAL_SYNC_INGRESS_ENABLED:'true',NODE_REQUEST_AUTH:'proof-v1',ENROLLED_SYNC_CHUNK_IDENTITY:'true',LOGICAL_DELIVERY:f.api,LOGICAL_REVOKER:{revokeNode(){}},GATE_MACHINE_RATE_LIMITER:{limit:()=>{rate++;return {success:true}}}};const gate=withMachineIngress({fetch:()=>new Response('owner',{status:200})});const a=publication('kilo',1,null,bytes(1),[bytes(4),bytes(7)]);
 const pack=(s:string)=>Buffer.from(s).toString('base64url');const pubBody=JSON.stringify({manifest:a.raw,content:Buffer.from(a.body).toString('base64url'),envelopes:a.wraps.map(x=>Buffer.from(x).toString('base64url'))});
 const request=(op:string,node:string,reference:string,body:string|null=null,origin=machine,extra={})=>{const i=proof(node,'logical_'+op,reference);const c=JSON.stringify({nodeId:node,token:'fixture',sequence:1,proof:'A'.repeat(86)});const headers:any={'cf-connecting-ip':'203.0.113.2','Wick-Logical-Intent':pack(i),'Wick-Logical-Credential':pack(c),...extra};if(body!==null){headers['content-type']='application/json';headers['content-length']=String(Buffer.byteLength(body));}return new Request(origin+'/v1/logical-sync/'+op,{method:'POST',headers,body});};
 // The synthetic identity double still checks exact intent; HTTP credential
 // is an object and must be matched via the actual header's actor/action.
 f.d.authenticate=async(actor,intent,credential)=>!!credential&&typeof credential==='object'&&(credential as any).nodeId===actor&&(credential as any).token==='fixture'&&JSON.parse(intent).actor_node===actor;
 const pub=()=>request('publish','kilo',sha(a.raw),pubBody);
 assert.equal((await gate.fetch(pub(),{...env,GATE_LOGICAL_SYNC_INGRESS_ENABLED:undefined},{} as any)).status,404);assert.equal((await gate.fetch(request('publish','kilo',sha(a.raw),pubBody,owner),env,{} as any)).status,404);assert.equal((await gate.fetch(request('publish','kilo',sha(a.raw),pubBody,machine,{origin:owner}),env,{} as any)).status,403);assert.equal(rate,0);
 const first=await gate.fetch(pub(),env,{} as any);assert.equal(first.status,200);assert.equal((await first.json() as any).receipts.length,2);const p=await gate.fetch(request('pull','termux','0'),env,{} as any);assert.equal(p.status,200);assert.equal((await p.json() as any).delivery.recipient.node,'termux');const d=await gate.fetch(request('download','termux','1'),env,{} as any);assert.deepEqual(await d.json(),{content:Buffer.from(a.body).toString('base64url'),envelope:Buffer.from(a.wraps[1]).toString('base64url')});assert.equal(rate,3);f.db.close();
});

test('private exact apply permits require sole committed global head, independent mapping and current authorization',async()=>{
 const {createApplyPermitIssuer,goJSON}=await import('./logical-apply-permit.ts');
 const f=await fixture(),a=publication('kilo',1,null,bytes(1),[bytes(4),bytes(7)]),b=publication('termux',1,null,bytes(10),[bytes(13),bytes(16)]);let api=f.api;
 const signing=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);
 let expectation=sha('private-mapping-fixture');
 let move:()=>Promise<unknown>=async()=>{};
 const msg=(x:string)=>new TextEncoder().encode('wick/remote-replica-apply/v1\0'+x);
 const issuer=createApplyPermitIssuer({workspace,graph:graphId,currentApply:(...args)=>api.currentApply(...args),expectation:async()=>expectation,sign:async canonical=>{const s=Buffer.from(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},signing.privateKey,msg(canonical))).toString('base64url');await move();return s;},verify:async(c,s)=>crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},signing.publicKey,Buffer.from(s,'base64url'),msg(c))});
 await assert.rejects(issuer.issue(workspace,'termux',1));await send(api,a);
 const p=await issuer.issue(workspace,'termux',1);assert.equal(p.permit.node,'termux');assert.equal(p.permit.sourceNode,'kilo');assert.equal(p.permit.revisionId,a.p.revisionId);
 assert.equal(p.permit.receiptSHA256,sha(goJSON((await pull(api,'termux',0))!.receipt)));
 assert.equal(p.permit.expiresAt-p.permit.issuedAt,30_000);assert.equal(p.permit.mappingDigest,expectation);assert.equal(Object.hasOwn(p.permit,'local'),false);assert.equal(Object.hasOwn(p.permit,'expectedLabel'),false);
 assert.equal(await crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},signing.publicKey,Buffer.from(p.signature,'base64url'),msg(goJSON(p.permit))),true);
 f.d.remoteApplyPermit=(...a)=>issuer.issue(...a);
 const ordinary=await dl(api,'termux',1);assert.equal(Object.hasOwn(ordinary,'remotePermit'),false);
 await assert.rejects(api.download('termux',1,proof('termux','logical_download','1'),true));
 const authorized=await api.download('termux',1,proof('termux','logical_download','1:apply'),true);assert.equal(authorized.remotePermit?.permit.node,'termux');
 await assert.rejects(api.download('stranger',1,proof('stranger','logical_download','1:apply'),true));

 await assert.rejects(issuer.issue('different','termux',1));await assert.rejects(issuer.issue(workspace,'stranger',1));
 // A lost storage acknowledgement is a reservation only. It cannot make
 // the committed head disappear or permit its uncommitted successor.
 f.lose();await assert.rejects(send(api,b));assert.equal((await issuer.issue(workspace,'termux',1)).permit.revisionId,a.p.revisionId);
 // Simulate an upgrade on a persisted graph with no head index.
 f.d.store.remove('logical:heads:'+JSON.stringify([key.dataset,key.id]));api=f.restart();
 assert.equal((await issuer.issue(workspace,'termux',1)).permit.revisionId,a.p.revisionId);
 // Commit a concurrent head while the signer awaits: signed but never returned.
 move=()=>send(api,b);await assert.rejects(issuer.issue(workspace,'termux',1));move=async()=>{};
 assert.equal(await api.currentApply(workspace,'termux',1),null);assert.equal(await api.currentApply(workspace,'termux',2),null);const historical=await api.download('termux',1,proof('termux','logical_download','1:apply'),true);assert.equal(Object.hasOwn(historical,'remotePermit'),false);assert.deepEqual(historical.content,a.body);
 const resolution=publication('kilo',2,[a.p.revisionId,b.p.revisionId],bytes(20),[bytes(23),bytes(26)]);await send(api,resolution);
 assert.equal((await issuer.issue(workspace,'termux',3)).permit.revisionId,resolution.p.revisionId);await assert.rejects(issuer.issue(workspace,'termux',1));
 move=async()=>{expectation=sha('local changed');};await assert.rejects(issuer.issue(workspace,'termux',3));move=async()=>{};
 f.setActive(false);await assert.rejects(issuer.issue(workspace,'termux',3));f.setActive(true);
 const tomb=publication('termux',2,[resolution.p.revisionId],new Uint8Array(),[new Uint8Array(),new Uint8Array()],true);await send(api,tomb);await assert.rejects(issuer.issue(workspace,'termux',4));await assert.rejects(issuer.issue(workspace,'termux',3));
 api.revoke('termux');await assert.rejects(issuer.issue(workspace,'termux',3));f.db.close();
});

test('storage graph pin rejects a foreign object before calling lease or R2',async()=>{
 let calls=0;
 const body=bytes(9),blob={kind:'content' as const,object:'logical/v1/'+('f'.repeat(64))+'/'+('b'.repeat(64))+'/content',bytes:body.length,sha256:sha(body)};
 const storage=createLogicalStorage({async put(){calls++;return null;},async get(){calls++;return null;}},async()=>{calls++;return true;},graphId);
 await assert.rejects(storage.put(blob,'valid-looking',body));await assert.rejects(storage.read(blob,'valid-looking'));assert.equal(calls,0);
 assert.throws(()=>createLogicalStorage({async put(){return null;},async get(){return null;}},async()=>true,''));
});
