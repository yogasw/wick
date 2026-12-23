// Offline bundle generator, never deploys. Fresh graph, encrypted synthetic
// fixture bytes (ephemeral key discarded), metadata, and exact private marker.
import {mkdirSync,writeFileSync} from 'node:fs';
import {randomBytes,createCipheriv,createHash} from 'node:crypto';
import {resolve} from 'node:path';
import {fileURLToPath} from 'node:url';
import {workerModule} from './worker-module.ts';
import type {SmokeConfig} from '../sync/provider-smoke/isolated-r2-smoke.ts';
const worker='wick-cp-logical-lab-r2-smoke',bucket='wick-controlplane-immutable-staging',boundary='wick-logical-r2-smoke-verified-bundle-v1';
const hash=(b:Buffer|string)=>createHash('sha256').update(b).digest('hex');
const synthetic=(n:number)=>{const iv=randomBytes(12),cipher=createCipheriv('aes-256-gcm',randomBytes(32),iv);const data=Buffer.concat([cipher.update(Buffer.alloc(n,0x57)),cipher.final()]);return Buffer.concat([iv,data,cipher.getAuthTag()]);};
export function createR2SmokeBundle(now=Date.now()){
 if(!Number.isSafeInteger(now)||now<=0)throw Error('invalid clock');
 const content=synthetic(16000),envelope=synthetic(256),collision=synthetic(16000),marker=synthetic(64);
 const hex=()=>randomBytes(32).toString('hex'),graph=hex(),revision=hex(),markerRevision=hex();
 const c:SmokeConfig={graph,revision,markerRevision,notBefore:now,expiresAt:now+45*60_000,content:content.toString('base64url'),envelope:envelope.toString('base64url'),collision:collision.toString('base64url'),marker:marker.toString('base64url')};
 const main='sync/provider-smoke/entry.mjs',adapter='sync/logical-storage.mjs';
 // Fixture is a module, not a large environment variable (provider variable
 // size is bounded). It contains only encrypted synthetic bytes, no key.
 const modules=[{name:main,source:"import handler from './isolated-r2-smoke.mjs'; import fixture from './fixture.mjs'; export default {scheduled(event,env){return handler.scheduled(event,{LOGICAL_IMMUTABLE:env.LOGICAL_IMMUTABLE,SMOKE_CONFIG:JSON.stringify(fixture)});}};"},
  {name:'sync/provider-smoke/isolated-r2-smoke.mjs',source:workerModule(new URL('../sync/provider-smoke/isolated-r2-smoke.ts',import.meta.url))},
  {name:'sync/provider-smoke/fixture.mjs',source:'export default '+JSON.stringify(c)+';'},
  {name:adapter,source:workerModule(new URL('../sync/logical-storage.ts',import.meta.url))}];
 const metadata={main_module:main,compatibility_date:'2026-12-17',bindings:[{name:'LOGICAL_IMMUTABLE',type:'r2_bucket',bucket_name:bucket}]};
 const parts=[`--${boundary}\r\nContent-Disposition: form-data; name="metadata"\r\nContent-Type: application/json\r\n\r\n${JSON.stringify(metadata)}\r\n`,...modules.map(m=>`--${boundary}\r\nContent-Disposition: form-data; name="${m.name}"; filename="${m.name}"\r\nContent-Type: application/javascript+module\r\n\r\n${m.source}\r\n`)];
 const multipart=parts.join('')+`--${boundary}--\r\n`;
 const prefix='logical/v1/'+graph+'/',markerKey=prefix+markerRevision+'/content';
 const config={name:worker,main,compatibility_date:metadata.compatibility_date,workers_dev:false,preview_urls:false,r2_buckets:[{binding:'LOGICAL_IMMUTABLE',bucket_name:bucket}],triggers:{crons:[]}};
 const entry=(key:string,b:Buffer)=>({key,size:b.length,sha256:hash(b),etag:createHash('md5').update(b).digest('hex')});
 const expected=[entry(prefix+revision+'/content',content),entry(prefix+revision+'/recipient/lab-recipient',envelope),entry(markerKey,marker)];
 return {worker,bucket,boundary,config,metadata,modules,multipart,review:{worker,bucket,graph,prefix,markerKey,expected,bodySHA256:hash(multipart),notBefore:c.notBefore,expiresAt:c.expiresAt,requiresPrivateSubdomainReadback:true,cron:'* * * * *',maxObjects:3,maxBytes:expected.reduce((n,x)=>n+x.size,0)}};
}
if(process.argv[1]&&resolve(process.argv[1])===fileURLToPath(import.meta.url)){
 const dir=resolve(process.argv[2]??'');if(!process.argv[2])throw Error('Usage: node tools/logical-r2-smoke-bundle.ts <empty review directory>');
 const p=createR2SmokeBundle();mkdirSync(dir,{recursive:true,mode:0o700});for(const m of p.modules){mkdirSync(resolve(dir,m.name,'..'),{recursive:true});writeFileSync(resolve(dir,m.name),m.source,{flag:'wx',mode:0o600});}
 for(const [name,data] of [['wrangler.json',JSON.stringify(p.config,null,2)],['review.json',JSON.stringify(p.review,null,2)],['metadata.json',JSON.stringify(p.metadata,null,2)],['multipart.txt',p.multipart]])writeFileSync(resolve(dir,name),data,{flag:'wx',mode:0o600});
}
