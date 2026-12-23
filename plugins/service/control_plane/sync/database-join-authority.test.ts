import {test} from "node:test"
import assert from "node:assert/strict"
import {createPrivateDatabaseJoinAuthority} from "./database-join-authority.ts"
import type {Store} from "../worker/src/types.ts"
import {encode,token} from "../worker/src/auth.ts"
import {parseRecoveryPublic} from "../worker/src/database-join.ts"

async function fixture(){
  const map=new Map()
  const store={atomic:fn=>fn(store),get:k=>map.get(k),put:(k,v)=>map.set(k,v),
    remove:k=>map.delete(k),list:(prefix,limit=1000)=>[...map].filter(([k])=>k.startsWith(prefix)).slice(0,limit)} as Store
  const keys=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},true,["sign","verify"])
  let now=100_000,owner=true,live=true,recipientLive=true,merge=true
  const intent={workspace:"workspace",sourceNode:"source",dataset:"database",strategy:"logical-merge" as const,
    graphId:"a".repeat(64),ticketHash:token(),expiresAt:now+300_000}
  const publicKey=await parseRecoveryPublic(encode(crypto.getRandomValues(new Uint8Array(1216))))
  assert.ok(publicKey)
  const recipient={nodeId:"receiver",fingerprint:token(),...publicKey}
  const deps={store,graphId:intent.graphId,signingKey:keys.privateKey,verificationKey:keys.publicKey,now:()=>now,
    strategyReady:async()=>merge,verifyOwner:async()=>owner,verifiedSource:async()=>live ?
      {manifestDigest:"b".repeat(64),receiptDigest:"c".repeat(64),generation:1,keyEpoch:1}:null,
    verifyRecipient:async()=>recipientLive}
  const authority=createPrivateDatabaseJoinAuthority(deps)
  return {authority,intent,recipient,proof:{jwt:"fixture",origin:"fixture"},deps,
    setOwner:v=>owner=v,setLive:v=>live=v,setRecipient:v=>recipientLive=v,setMerge:v=>merge=v,expire:()=>now+=300_001}
}
test("private join authority binds strategy and exact receipt with durable single recipient queue",async()=>{
  const f=await fixture()
  const d=await f.authority.issue(f.intent,f.proof)
  await assert.rejects(f.authority.queue({...d,strategy:"empty-bootstrap"},f.recipient),/not_authorized/)
  await assert.rejects(f.authority.queue({...d,receiptDigest:"d".repeat(64)},f.recipient),/not_authorized/)
  const recreated=createPrivateDatabaseJoinAuthority(f.deps)
  const result=await recreated.queue(d,f.recipient)
  assert.deepEqual(result,await recreated.queue(d,f.recipient))
  await assert.rejects(recreated.queue(d,{...f.recipient,nodeId:"other"}),/not_authorized/)
  f.expire()
  // Only the exact previously queued decision can reconcile an ambiguous ACK.
  assert.deepEqual(result,await recreated.queue(d,f.recipient))
  f.setLive(false)
  await assert.rejects(recreated.queue(d,f.recipient),/not_authorized/)
})
test("private join rejects unsupported strategy, unapproved owner/custody, revoked recipient and expired new claims",async()=>{
  const f=await fixture()
  f.setOwner(false)
  await assert.rejects(f.authority.issue(f.intent,f.proof),/not_authorized/)
  f.setOwner(true)
  f.setMerge(false)
  await assert.rejects(f.authority.issue(f.intent,f.proof),/not_authorized/)
  f.setMerge(true)
  f.setLive(false)
  await assert.rejects(f.authority.issue(f.intent,f.proof),/not_authorized/)
  f.setLive(true)
  const d=await f.authority.issue(f.intent,f.proof)
  f.setRecipient(false)
  await assert.rejects(f.authority.queue(d,f.recipient),/not_authorized/)
  f.setRecipient(true)
  await assert.rejects(f.authority.queue(d,{...f.recipient,recoveryFingerprint:"d".repeat(64)}),/not_authorized/)
  f.expire()
  await assert.rejects(f.authority.queue(d,f.recipient),/not_authorized/)
})
