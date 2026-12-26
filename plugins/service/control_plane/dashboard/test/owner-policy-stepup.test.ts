import {test} from 'node:test'
import assert from 'node:assert/strict'
import {approveOwnerPolicy} from '../src/owner-policy-stepup.ts'
const hostname='gate.example.test',challenge=Buffer.alloc(32,1).toString('base64url'),id=Buffer.from('credential').toString('base64url')
const proposal={policy:{workspace:'lab'},enabled:true,expectedEpoch:0}
const options={challenge,rpId:hostname,allowCredentials:[{type:'public-key',id}],userVerification:'required',timeout:45000}
test('owner sees exact same proposal before and after native passkey assertion',async()=>{
 const calls=[]
 const mutable=structuredClone(proposal)
 const result=await approveOwnerPolicy('chunk',mutable,{hostname,request:async(path,init)=>{
   calls.push([path,JSON.parse(init.body),init.credentials])
   return Response.json(path.endsWith('challenge')?options:{epoch:1})
 },getCredential:async({publicKey})=>{
   assert.equal(publicKey.rpId,hostname);assert.equal(publicKey.userVerification,'required')
   assert.deepEqual(Buffer.from(publicKey.challenge),Buffer.alloc(32,1))
   mutable.enabled=false
   return {type:'public-key',rawId:Buffer.from('credential'),response:{clientDataJSON:Buffer.from('data'),authenticatorData:Buffer.from('auth'),signature:Buffer.from('sig'),userHandle:null}}
 }})
 assert.deepEqual(result,{epoch:1})
 assert.equal(calls.length,2);assert.deepEqual(calls[0][1].proposal,proposal);assert.deepEqual(calls[1][1].proposal,proposal)
 assert.equal(calls[1][1].assertion.userHandle,null);assert.equal(calls[1][2],'same-origin')
})
test('no policy commit after cancelled or foreign credential challenge',async()=>{
 let calls=0
 for(const response of [options,{...options,rpId:'wrong.test'}])await assert.rejects(approveOwnerPolicy('chunk',proposal,{hostname,request:async()=>{calls++;return Response.json(response)},getCredential:async()=>null}))
 assert.equal(calls,2)
})

test('Join prompts once, preserves pending invitation and cancels before issuance',async()=>{
 const {authorizeJoinPasskey}=await import('../src/owner-policy-stepup.ts');
 const ticket=Buffer.alloc(32,2).toString('base64url'),nonce=Buffer.alloc(32,3).toString('base64url'),issuedAt=Date.now()+3_600_000,expiresAt=issuedAt+300000;
 const request=async(path,init)=>{assert.equal(path,'/v1/pairings/challenge');assert.deepEqual(JSON.parse(init.body),{label:'Fresh Wick',sourceNode:'kilo'});return Response.json({ticket,nonce,issuedAt,expiresAt,options})};
 let prompts=0;
 const grant=await authorizeJoinPasskey('Fresh Wick','kilo',{hostname,request,getCredential:async({publicKey})=>{prompts++;assert.equal(publicKey.userVerification,'required');return {type:'public-key',rawId:Buffer.from('credential'),response:{clientDataJSON:Buffer.from('data'),authenticatorData:Buffer.from('auth'),signature:Buffer.from('sig'),userHandle:null}}}});
 assert.equal(prompts,1);assert.equal(grant.ticket,ticket);assert.equal(grant.nonce,nonce);assert.equal(grant.expiresAt,expiresAt);
 await assert.rejects(authorizeJoinPasskey('Fresh Wick','kilo',{hostname,request,getCredential:async()=>null}),/owner_stepup_cancelled/);
 await assert.rejects(authorizeJoinPasskey('Fresh Wick','kilo',{hostname,request:async()=>Response.json({ticket,nonce,issuedAt,expiresAt,options:{...options,rpId:'evil.test'}}),getCredential:async()=>{throw Error('must not prompt')}}),/invalid_challenge/);
});

test('Join validates server lifetime when local wall clock is hours ahead or behind',async()=>{
 const {authorizeJoinPasskey}=await import('../src/owner-policy-stepup.ts');
 const ticket=Buffer.alloc(32,2).toString('base64url'),nonce=Buffer.alloc(32,3).toString('base64url');
 const credential={type:'public-key',rawId:Buffer.from('credential'),response:{clientDataJSON:Buffer.from('data'),authenticatorData:Buffer.from('auth'),signature:Buffer.from('sig'),userHandle:null}};
 for(const delta of [-3_600_000,3_600_000]){
  const issuedAt=Date.now()+delta,expiresAt=issuedAt+300000;
  const r=await authorizeJoinPasskey('Fresh Wick','kilo',{hostname,request:async()=>Response.json({ticket,nonce,issuedAt,expiresAt,options}),getCredential:async()=>credential});
  assert.equal(r.expiresAt,expiresAt);
  await assert.rejects(authorizeJoinPasskey('Fresh Wick','kilo',{hostname,request:async()=>Response.json({ticket,nonce,issuedAt,expiresAt:expiresAt+1,options}),getCredential:async()=>{throw Error('must not prompt')}}),/invalid_challenge/);
 }
});

test('Resume uses one real prompt and never creates a fresh pairing ticket',async()=>{
 const {resumeOwnerJoin}=await import('../src/owner-policy-stepup.ts');
 const issuedAt=Date.now()-3_600_000,nonce=Buffer.alloc(32,4).toString('base64url'),expiresAt=issuedAt+300000;
 let calls=[],prompts=0;
 const request=async(path,init)=>{calls.push([path,JSON.parse(init.body)]);return Response.json(path.endsWith('challenge')?{issuedAt,expiresAt,nonce,options}:{status:'awaiting-recovery-proof',nodeId:'light'})};
 const result=await resumeOwnerJoin('light',{hostname,request,getCredential:async()=>{prompts++;return {type:'public-key',rawId:Buffer.from('credential'),response:{clientDataJSON:Buffer.from('data'),authenticatorData:Buffer.from('auth'),signature:Buffer.from('sig'),userHandle:null}}}});
 assert.deepEqual(result,{status:'awaiting-recovery-proof',nodeId:'light'});assert.equal(prompts,1);
 assert.deepEqual(calls[0],['/v1/pairings/challenge',{resumeNode:'light'}]);assert.equal(calls[1][1].mode,'resume');assert.equal(calls[1][1].resumeNode,'light');assert.equal(calls[1][1].ticket,undefined);
 calls=[];await assert.rejects(resumeOwnerJoin('light',{hostname,request,getCredential:async()=>null}),/owner_stepup_cancelled/);assert.equal(calls.length,1);
});

test('workspace KMS registration uses one passkey and confirms exact next generation',async()=>{
 const p={workspace:'lab',node:'node',recipient:'a'.repeat(64),keyId:'b'.repeat(64),keyEpoch:1,expectedGeneration:0,bundles:{core:'c'.repeat(64)}};
 let prompts=0;const calls=[];
 const credential={type:'public-key',rawId:Buffer.from('credential'),response:{clientDataJSON:Buffer.from('data'),authenticatorData:Buffer.from('auth'),signature:Buffer.from('sig'),userHandle:null}};
 const getCredential=async()=>{prompts++;return credential};
 const request=async(path,init)=>{calls.push(JSON.parse(init.body));return Response.json(path.endsWith('challenge')?options:{generation:1});};
 assert.deepEqual(await approveOwnerPolicy('kms-register',p,{hostname,request,getCredential}),{generation:1});
 assert.equal(prompts,1);assert.equal(calls.length,2);
 assert.deepEqual(calls[0].proposal,p);assert.deepEqual(calls[1].proposal,p);
 await assert.rejects(approveOwnerPolicy('kms-register',p,{hostname,request:async(path)=>Response.json(path.endsWith('challenge')?options:{generation:2}),getCredential}),/invalid_receipt/);
});
