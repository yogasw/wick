import assert from 'node:assert/strict';
import {test} from 'node:test';
import {startStatusPolling,startActiveStatusPolling,pollDelay} from '../src/status-polling.ts';
test('visible online polling is single flight, backs off and pauses hidden/offline',async t=>{
  t.mock.timers.enable({apis:['setTimeout','Date'],now:0});
  const doc=Object.assign(new EventTarget(),{hidden:false});
  const win=new EventTarget();
  const net={onLine:true};
  const descriptors=['document','window','navigator'].map(k=>[k,Object.getOwnPropertyDescriptor(globalThis,k)] as const);
  for(const [name,value] of Object.entries({document:doc,window:win,navigator:net}))Object.defineProperty(globalThis,name,{configurable:true,value});
  let calls=0;
  let finish:(value:boolean)=>void=()=>{};
  const stop=startStatusPolling(()=>{calls++;return new Promise<boolean>(r=>finish=r)},()=>120_000);
  const flush=async()=>{await Promise.resolve();await Promise.resolve();};
  try{
    t.mock.timers.tick(0);assert.equal(calls,1);
    t.mock.timers.tick(120_000);assert.equal(calls,1);
    finish(false);await flush();
    t.mock.timers.tick(239_999);assert.equal(calls,1);
    t.mock.timers.tick(1);assert.equal(calls,2);
    finish(true);await flush();
    doc.hidden=true;doc.dispatchEvent(new Event('visibilitychange'));
    t.mock.timers.tick(240_000);assert.equal(calls,2);
    net.onLine=false;doc.hidden=false;doc.dispatchEvent(new Event('visibilitychange'));
    t.mock.timers.tick(120_000);assert.equal(calls,2);
    net.onLine=true;win.dispatchEvent(new Event('online'));
    t.mock.timers.tick(0);assert.equal(calls,3);
    finish(true);await flush();
    stop();t.mock.timers.tick(240_000);assert.equal(calls,3);
  }finally{
    stop();
    for(const [k,descriptor] of descriptors)if(descriptor)Object.defineProperty(globalThis,k,descriptor);else Reflect.deleteProperty(globalThis,k);
  }
});
test('backoff is bounded',()=>{assert.equal(pollDelay(120_000,0),120_000);assert.equal(pollDelay(120_000,100),900_000);});

test('idle reads once; active work polls every 30s only, stops at terminal or ten minutes',async t=>{
  t.mock.timers.enable({apis:['setTimeout','Date'],now:0});
  const descriptors=['document','window','navigator'].map(k=>[k,Object.getOwnPropertyDescriptor(globalThis,k)] as const);
  const doc=Object.assign(new EventTarget(),{hidden:false});
  for(const [name,value] of Object.entries({document:doc,window:new EventTarget(),navigator:{onLine:true}}))
    Object.defineProperty(globalThis,name,{configurable:true,value});
  let calls=0,active=false;
  const stop=startActiveStatusPolling(async()=>{calls++;return true;},()=>active);
  const step=async(ms:number)=>{t.mock.timers.tick(ms);await Promise.resolve();await Promise.resolve();};
  try{
    await step(0);assert.equal(calls,1);
    for(let i=0;i<10;i++)await step(30_000);
    assert.equal(calls,1);
    active=true;
    await step(30_000);assert.equal(calls,2);
    await step(30_000);assert.equal(calls,3);
    active=false;
    for(let i=0;i<4;i++)await step(30_000);
    assert.equal(calls,3);
    active=true;
    for(let i=0;i<23;i++)await step(30_000);
    assert.equal(calls,17); // prior active window's elapsed time is not reset
    doc.hidden=true;doc.dispatchEvent(new Event('visibilitychange'));
    await step(30_000);assert.equal(calls,17);
  }finally{
    stop();
    for(const [k,descriptor] of descriptors)if(descriptor)Object.defineProperty(globalThis,k,descriptor);else Reflect.deleteProperty(globalThis,k);
  }
});
