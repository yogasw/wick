import assert from 'node:assert/strict';
import {test} from 'node:test';
import {startStatusPolling,pollDelay} from '../src/status-polling.ts';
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
