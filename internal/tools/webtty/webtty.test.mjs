import {test} from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./js/webtty.js', import.meta.url), 'utf8');
const flush = () => new Promise(resolve => setImmediate(resolve));

function fixture(response) {
  const element = () => ({
    style: {}, listeners: {}, className: '', classList: {add() {}},
    addEventListener(name, handler) { this.listeners[name] = handler; },
  });
  const elements = {
    'webtty-root': {dataset: {base: '/tools/webtty'}},
    'webtty-frame': {...element(), src: '/tools/webtty/tty/'},
    'webtty-start': element(),
    'webtty-stop': element(),
    'webtty-status': element(),
    'webtty-placeholder': element(),
  };
  const requests = [], navigations = [];
  vm.runInNewContext(source, {
    document: {readyState: 'complete', getElementById: id => elements[id]},
    window: {location: {assign: url => navigations.push(url)}},
    URLSearchParams,
    fetch: async (path, options) => {
      requests.push({path, method: options.method});
      return response;
    },
  });
  return {
    elements, requests, navigations,
    click: action => elements['webtty-' + action].listeners.click(),
    status: () => elements['webtty-status'].textContent,
  };
}

for (const action of ['start', 'stop']) {
  test('WebTTY ' + action + ' opens exact same-origin step-up without replay', async () => {
    const f = fixture(new Response('verify', {
      status: 428, headers: {
        'X-Wick-Sensitive-Passkey': 'webtty',
        'X-Wick-Verify-URL': '/auth/passkey/verify?gate=webtty&next=%2Ftools%2Fwebtty%2F',
      },
    }));
    f.click(action);
    await flush();
    assert.deepEqual(f.requests, [{path: '/tools/webtty/tty/' + action, method: 'POST'}]);
    assert.equal(f.navigations.length, 1);
    const verify = new URL(f.navigations[0], 'https://wick.example');
    assert.equal(verify.origin, 'https://wick.example');
    assert.equal(verify.pathname, '/auth/passkey/verify');
    assert.equal(verify.searchParams.get('gate'), 'webtty');
    assert.equal(verify.searchParams.get('next'), '/tools/webtty/');
    assert.match(f.status(), /Verify with your passkey/);
  });
}

test('WebTTY stop does not report success on a rejected request', async () => {
  const f = fixture(new Response('forbidden', {status: 403}));
  f.click('stop');
  await flush();
  assert.match(f.status(), /stop failed \(403\)/);
  assert.equal(f.navigations.length, 0);
  assert.notEqual(f.elements['webtty-frame'].style.display, 'none');
});

test('WebTTY will not adopt a challenge for the provider terminal', async () => {
  const f = fixture(new Response('verify', {
    status: 428, headers: {
      'X-Wick-Sensitive-Passkey': 'provider-terminal',
      'X-Wick-Verify-URL': '/auth/passkey/verify?gate=provider-terminal',
    },
  }));
  f.click('start');
  await flush();
  assert.match(f.status(), /start failed \(428\)/);
  assert.equal(f.navigations.length, 0);
});

test('WebTTY reports stopped only after successful stop', async () => {
  const f = fixture(new Response(null, {status: 204}));
  f.click('stop');
  await flush();
  assert.equal(f.status(), 'Stopped');
  assert.equal(f.elements['webtty-frame'].style.display, 'none');
});
