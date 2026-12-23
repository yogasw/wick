import assert from 'node:assert/strict'
import {test} from 'node:test'
import {observeStorage, cachedStorageUsage, validStorageUsage} from './storage-metadata.ts'

test('metadata lists only fixed bucket pages and never returns object names or contents', async () => {
  const calls = []
  const bucket = {list: async options => {
    calls.push(options)
    return options.cursor
      ? {objects:[{key:'private-name-b',size:20}], truncated:false}
      : {objects:[{key:'private-name-a',size:10}], truncated:true,cursor:'next'}
  }}
  const usage = await observeStorage(bucket,'fixture-bucket',()=>1234)
  assert.deepEqual(usage,{bucketName:'fixture-bucket',bytes:30,objects:2,complete:true,checkedAt:1234})
  assert.deepEqual(calls,[{limit:1000,include:[]},{limit:1000,include:[],cursor:'next'}])
  assert.ok(!JSON.stringify(usage).includes('private-name'))
  assert.ok(validStorageUsage(usage,1234))
  assert.ok(!validStorageUsage({...usage,cursor:'secret'},1234))
  assert.ok(!validStorageUsage(usage,1234+120001))
})

test('bounded listing marks lower bound and rejects a malformed or repeated cursor',async()=>{
  let calls=0
  const bucket={list:async()=>({objects:[{size:10}],truncated:true,cursor:String(++calls)})}
  assert.deepEqual(await observeStorage(bucket,'fixture-bucket',()=>1234),{bucketName:'fixture-bucket',bytes:50,objects:5,complete:false,checkedAt:1234})
  assert.equal(calls,5)
  await assert.rejects(observeStorage({list:async()=>({objects:[],truncated:true,cursor:'repeat'})},'fixture-bucket'))
  await assert.rejects(observeStorage({list:async()=>({objects:[{size:-1}],truncated:false})},'fixture-bucket'))
  await assert.rejects(observeStorage(bucket,'not/a-bucket'))
})

test('cache deduplicates reads, refreshes on expiry, and never caches a provider failure as zero',async()=>{
  let calls=0, time=1000, fail=false
  const bucket={list:async()=>{calls++;if(fail)throw Error('provider failed');return {objects:[{size:8}],truncated:false}}}
  const [a,b]=await Promise.all([cachedStorageUsage(bucket,'fixture-bucket',()=>time),cachedStorageUsage(bucket,'fixture-bucket',()=>time)])
  assert.deepEqual(a,b);assert.equal(calls,1)
  time+=60001; fail=true
  await assert.rejects(cachedStorageUsage(bucket,'fixture-bucket',()=>time))
  fail=false
  assert.equal((await cachedStorageUsage(bucket,'fixture-bucket',()=>time)).bytes,8)
  assert.equal(calls,3)
})
