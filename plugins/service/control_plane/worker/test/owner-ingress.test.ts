import {test} from 'node:test';
import assert from 'node:assert/strict';
import {makeOwnerIngress} from '../src/owner-ingress.ts';
import {withMachineIngress} from '../src/machine-ingress.ts';
import {generateKeyPairSync,sign} from 'node:crypto';
const owner='https://gate.example.test',machine='https://device.example.test',team='https://owner-ingress-fixture.cloudflareaccess.com';
test('production owner wrapper independently authenticates exact per-device routes and Sync Now',async(t)=>{
  const key=generateKeyPairSync('rsa',{modulusLength:2048}),now=Math.floor(Date.now()/1000),enc=(v:unknown)=>Buffer.from(JSON.stringify(v)).toString('base64url');
  const token=(sub='owner')=>{const p=enc({alg:'RS256',kid:'fixture'})+'.'+enc({iss:team,sub,email:'fixture@example.test',type:'app',aud:['fixture'],iat:now,exp:now+900});return p+'.'+sign('RSA-SHA256',Buffer.from(p),key.privateKey).toString('base64url');};
  t.mock.method(globalThis,'fetch',async(input:unknown)=>{assert.equal(input,team+'/cdn-cgi/access/certs');return Response.json({keys:[{...key.publicKey.export({format:'jwk'}),kid:'fixture'}]});});
  const reads:string[]=[],writes:string[]=[];
  const env:any={DASHBOARD_ORIGIN:owner,GATE_MACHINE_ORIGIN:machine,WORKSPACE_ID:'lab',ACCESS_TEAM_URL:team,ACCESS_OWNER_SUB:'owner',ACCESS_AUDIENCE:'fixture',
    GATE_OWNER_POLICY_STEPUP_ENABLED:'true',GATE_KMS_REGISTRATION_ENABLED:'true',GATE_WORKSPACE_RECOVERY_DEPOSIT_ENABLED:'true',GATE_PHYSICAL_DELTA_OWNER_ENABLED:'true',
    OWNER_POLICY_STEPUP:{async registrationCandidate(n:string){reads.push('kms:'+n);return {registration:null,candidate:null};},async workspaceRecoveryDepositStatus(){throw Error('no configured proposal');},async physicalCandidate(n:string){reads.push('physical:'+n);return {proposal:null,status:'not-configured'};}}};
  const wrapper=makeOwnerIngress({'/':['text/html','aGk=']},'fixture',undefined,{fetch(req){writes.push(req.url);return Response.json({ok:true});}});
  const gate=withMachineIngress(wrapper);
  const req=(path:string,method='GET',jwt=token(),origin=owner)=>new Request(origin+path,{method,headers:{'cf-access-jwt-assertion':jwt}});
  for(const route of [wrapper,gate]){
    for(const suffix of ['kms-registration','workspace-recovery','physical']){
      const path='/v1/owner/policy/'+suffix+'?node=node';
      assert.equal((await route.fetch(req(path),env,{} as any)).status,200);
      assert.equal((await route.fetch(req(path,'GET',token('other')),env,{} as any)).status,403);
      assert.equal((await route.fetch(req(path+'&node=other'),env,{} as any)).status,404);
      assert.equal((await route.fetch(req(path,'GET',token(),machine),env,{} as any)).status,404);
      assert.equal((await route.fetch(req(path,'POST'),env,{} as any)).status,404);
    }
    const path='/v1/nodes/node/sync-now';
    assert.equal((await route.fetch(req(path,'POST'),env,{} as any)).status,200);
    assert.equal((await route.fetch(req(path,'POST',''),env,{} as any)).status,403);
    assert.equal((await route.fetch(req(path,'POST',token('other')),env,{} as any)).status,403);
    assert.equal((await route.fetch(req(path,'POST',token(),machine),env,{} as any)).status,404);
    assert.equal((await route.fetch(req(path+'?x=1','POST'),env,{} as any)).status,404);
    assert.equal((await route.fetch(req(path,'GET'),env,{} as any)).status,404);
    const bv2='/v1/nodes/node/backup-v2/request/status';
    assert.equal((await route.fetch(req(bv2,'POST'),env,{} as any)).status,200);
    assert.equal((await route.fetch(req(bv2,'POST',token('other')),env,{} as any)).status,403);
    assert.equal((await route.fetch(req(bv2,'POST',token(),machine),env,{} as any)).status,404);
    assert.equal((await route.fetch(req('/v1/nodes/node/backup-v2/request/other','POST'),env,{} as any)).status,404);
  }
  assert.deepEqual(reads,['kms:node','physical:node','kms:node','physical:node']);
  assert.deepEqual(writes,[owner+'/v1/nodes/node/sync-now',owner+'/v1/nodes/node/backup-v2/request/status',owner+'/v1/nodes/node/sync-now',owner+'/v1/nodes/node/backup-v2/request/status']);
  const asset=await wrapper.fetch(req('/'),env);assert.equal(asset.status,200);
  assert.equal(asset.headers.get('x-wick-dashboard-revision'),'fixture');
  assert.equal(asset.headers.get('x-frame-options'),'DENY');
  assert.match(asset.headers.get('content-security-policy')??'',/frame-ancestors 'none'/);
});
