import {test} from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./public/js/passkey.js', import.meta.url), 'utf8');
const flush = () => new Promise(resolve => setImmediate(resolve));

function fixture({explicit = false, hidden = false, recheckStatus = 428, gate = "admin-advanced", next = "/admin/advanced"} = {}) {
  const buttons = {};
  const element = (name, label = '') => {
    const el = {
      textContent: label, disabled: false, attrs: new Map(), classes: new Set(), listeners: {},
      addEventListener(event, fn) { this.listeners[event] = fn; },
      hasAttribute(key) { return this.attrs.has(key); },
      setAttribute(key, value) { this.attrs.set(key, value); },
      click() { if (!this.disabled) return this.listeners.click?.(); },
      classList: { toggle: (key, state) => state ? el.classes.add(key) : el.classes.delete(key) },
    };
    buttons[name] = el;
    return el;
  };
  const verify = element('passkey-verify', 'Verify with passkey');
  if (explicit) verify.attrs.set('data-explicit','');
  const cancel = element('passkey-cancel');
  cancel.disabled = true;
  const recheck = element('passkey-recheck');
  const status = element('passkey-status');
  const progress = element('passkey-progress');
  const document = {
    visibilityState: hidden ? 'hidden' : 'visible', listeners: {},
    getElementById(id) { return buttons[id] ?? null; },
    addEventListener(event, fn) { this.listeners[event] = fn; },
    removeEventListener(event) { delete this.listeners[event]; },
  };
  const redirects = [], calls = [];
  const PublicKeyCredential = {parseRequestOptionsFromJSON: x => x};
  const window = {isSecureContext:true,PublicKeyCredential,location:{search:'?'+new URLSearchParams({gate,next}), assign:x=>redirects.push(x)}};
  let get;
  let finish;
  const navigator = {credentials:{get: ({signal}) => new Promise((resolve,reject) => {
    get = resolve;
    signal.addEventListener('abort',()=>reject(new DOMException('cancelled','AbortError')),{once:true});
  })}};
  const fetch = async (url, init) => {
    calls.push(url);
    if (url.includes('recheck=1')) return recheckStatus === 428 ? new Response(null,{status:428}) : Response.json({redirect:next});
    if (url.includes('/begin')) return Response.json({publicKey:{challenge:'AQ'}});
    if (url.includes('/finish')) return new Promise(resolve => {finish=resolve;});
    throw Error('unexpected url');
  };
  vm.runInNewContext(source,{window,document,navigator,PublicKeyCredential,fetch,AbortController,DOMException,URLSearchParams,Response,atob,btoa,setTimeout});
  return {verify,cancel,recheck,status,progress,document,calls,redirects,approve:()=>get({toJSON:()=>({id:'fixture'})}),finish:()=>finish(Response.json({redirect:next}))};
}

test('Advanced auto-prompts, reports progress, cancels, retries with fresh challenge, confirms once',async()=>{
  const f=fixture();
  await flush();
  assert.equal(f.calls.filter(x=>x.includes('/begin')).length,1);
  assert.match(f.status.textContent,/Confirm the passkey/);
  assert.equal(f.verify.disabled,true);
  assert.equal(f.cancel.disabled,false);
  assert.equal(f.progress.classes.has('flex'),true);
  f.cancel.click();
  await flush();
  assert.match(f.status.textContent,/closed or timed out/);
  assert.equal(f.verify.disabled,false);
  assert.match(f.verify.textContent,/Retry/);
  assert.equal(f.calls.some(x=>x.includes('/finish')),false);
  f.verify.click();
  await flush();
  assert.equal(f.calls.filter(x=>x.includes('/begin')).length,2);
  f.approve();
  await flush();
  assert.equal(f.cancel.disabled,true);
  assert.match(f.status.textContent,/Confirming your proof/);
  f.finish();
  await flush();
  assert.deepEqual(f.redirects,['/admin/advanced']);
});
test('other explicitly gated pages do not auto-prompt',async()=>{
  const f=fixture({explicit:true});
  await flush(); assert.equal(f.calls.length,0);
  f.verify.click(); await flush(); assert.equal(f.calls.length,1);
  f.cancel.click(); await flush();
});
test('hidden tab waits until visible and rechecks a locked or already granted session',async()=>{
  const f=fixture({hidden:true});
  await flush(); assert.equal(f.calls.length,0);
  f.document.visibilityState='visible'; f.document.listeners.visibilitychange();
  await flush(); assert.equal(f.calls.length,1);
  f.cancel.click(); await flush();
  await f.recheck.click();
  assert.match(f.status.textContent,/still locked/);
  assert.equal(f.calls.filter(x=>x.includes('/begin')).length,1);
  const g=fixture({explicit:true,recheckStatus:200});
  await g.recheck.click();
  assert.deepEqual(g.redirects,['/admin/advanced']);
  assert.equal(g.calls.some(x=>x.includes('/begin')),false);
});

test('all verification contexts share waiting, cancellation, retry and recheck', async () => {
  for (const [gate, next] of [['', '/'], ['webtty', '/tools/webtty/'], ['provider-terminal', '/tools/agents/providers']]) {
    const f = fixture({gate, next, explicit: gate !== ''});
    await flush();
    if (gate) f.verify.click();
    await flush();
    assert.match(f.verify.textContent, /Waiting for passkey/);
    assert.equal(f.cancel.disabled, false);
    assert.equal(f.recheck.disabled, true);
    f.cancel.click();
    await flush();
    assert.equal(f.recheck.disabled, false);
    await f.recheck.click();
    assert.match(f.status.textContent, /Access is still locked/);
    assert.equal(f.calls.some(x => x.includes('/finish')), false);
    const g = fixture({gate, next, explicit: true, recheckStatus: 200});
    await g.recheck.click();
    assert.deepEqual(g.redirects, [next]);
    assert.equal(g.calls.some(x => x.includes('/begin')), false);
  }
});
