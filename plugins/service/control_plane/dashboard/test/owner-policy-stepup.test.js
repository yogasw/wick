import {test} from 'node:test'
import assert from 'node:assert/strict'
import {approveOwnerPolicy} from '../src/owner-policy-stepup.js'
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
