import assert from 'node:assert/strict';
import { test } from 'node:test';
import { loadOwnerPreview } from '../src/owner-preview-client.js';

const requestInput = { mode: 'custom', include: ['connector_accounts'], exclude: ['logs+temporary'] };
const report = () => ({
  selection: { mode: 'custom', include: ['table:connector_accounts'], exclude: ['table:logs+temporary'] },
  plan: {
    version: 1, mode: 'custom',
    tables: [
      {name: 'connector_accounts', group: 'connector', selected: true, reason: 'selected'},
      {name: 'connectors', group: 'connector', selected: true, reason: 'dependency'},
      {name: 'logs+temporary', group: 'logs', selected: false, reason: 'explicit_exclusion'},
    ],
    requires_review: true, requires_table_classification: false, requires_owner_mapping: true,
    includes_connector_credentials: true, includes_sensitive_configuration: false,
    requires_connector_config_projection: true, requires_access_policy_mapping: true,
  },
});

test('owner preview sends only one fixed same-origin read and renders backend facts', async () => {
  let calls = 0;
  const model = await loadOwnerPreview(requestInput, {request: async (path, init) => {
    calls++;
    assert.equal(path, '/v1/sync/preview?mode=custom&include=table%3Aconnector_accounts&exclude=table%3Alogs%2Btemporary');
    assert.equal(init.method, 'GET');
    assert.equal(init.mode, 'same-origin');
    assert.equal(init.credentials, 'same-origin');
    assert.equal(init.redirect, 'manual');
    assert.equal(init.cache, 'no-store');
    assert.deepEqual(init.headers, {Accept: 'application/json'});
    assert.equal(init.body, undefined);
    return Response.json(report());
  }});
  assert.equal(calls, 1);
  assert.equal(model.selectedCount, 2);
  assert.equal(model.tables[1].reason, 'dependency');
  assert.equal(model.credentialRisk, 'possible');
  assert.equal(model.ownerMapping, true);
  assert.equal(model.accessMapping, true);
  assert.equal(model.classification, false);
  assert.equal(model.configProjection, true);
  assert.ok(!Object.hasOwn(model, 'shareAllowed'));
});

test('denied, redirected, inconclusive and HTML responses never use a fallback', async () => {
  for (const [raw, code] of [
    [new Response(null, {status: 401}), 'access_required'],
    [new Response(null, {status: 403}), 'access_required'],
    [Response.redirect('https://login.example.test'), 'access_required'],
    [new Response(null, {status: 422}), 'unavailable'],
    [new Response(null, {status: 503}), 'unavailable'],
    [new Response('<html>login</html>', {headers:{'content-type':'text/html'}}), 'invalid_response'],
  ]) await assert.rejects(loadOwnerPreview(requestInput, {request: async () => raw}), {code});
});

test('rejects unsupported contracts, mismatched request echoes and excess or inconsistent metadata', async () => {
  for (const change of [
    (p) => { p.plan.version = 2; },
    (p) => { p.plan.mode = 'all'; },
    (p) => { p.selection.include = []; },
    (p) => { p.selection.exclude = ['table:other']; },
    (p) => { p.plan.request_confirmation = true; },
    (p) => { p.plan.requires_access_policy_mapping = false; },
    (p) => { p.plan.requires_review = false; },
    (p) => { p.plan.tables.push({...p.plan.tables[0]}); },
    (p) => { p.plan.tables[0].name = 'name\n'; },
    (p) => { p.plan.tables[0].name = 'name\u202e'; },
    (p) => { p.plan.tables[0].rows = 52; },
    (p) => { p.plan.tables[0].credential = 'unsafe_fixture'; },
    (p) => { p.plan.tables[0].reason = 'not_selected'; },
    (p) => { p.plan.tables[2].selected = true; p.plan.tables[2].reason = 'selected'; },
    (p) => { p.plan.tables = p.plan.tables.slice(1); },
    (p) => { p.plan.tables = Array.from({length:513},(_, i) => ({...p.plan.tables[0],name:'large'+i})); },
  ]) {
    const payload = report();
    change(payload);
    await assert.rejects(loadOwnerPreview(requestInput, {request: async () => Response.json(payload)}), {code:'invalid_response'});
  }
});

test('invalid or excessive selection is not sent to the server', async () => {
  for (const input of [
    {mode:'unknown'}, {mode:'custom'}, {mode:'all',include:['a']},
    {mode:'custom',include:['a','a']}, {mode:'custom',include:['a'],exclude:['a']},
    {mode:'custom',include:['a\u202e']}, {mode:'connector',exclude:['a']},
    {mode:'exclude',exclude:Array.from({length:25},(_,i)=>'test'+i)},
    {mode:'custom',include:Array.from({length:15},(_,i)=>'你好'.repeat(18)+i)},
  ]) await assert.rejects(loadOwnerPreview(input, {request: async () => assert.fail('must not request')}), {code:'invalid_selection'});
});

test('partially unclassified schema never claims credentials absent', async () => {
  const payload = report();
  payload.selection = {mode:'custom',include:['table:future_table'],exclude:[]};
  payload.plan.tables = [{name:'future_table',group:'unclassified',selected:true,reason:'selected'}];
  payload.plan.requires_table_classification = true;
  payload.plan.includes_connector_credentials = false;
  payload.plan.requires_connector_config_projection = false;
  payload.plan.requires_owner_mapping = false;
  payload.plan.requires_access_policy_mapping = false;
  const preview=await loadOwnerPreview({mode:'custom',include:['future_table']},{request:async()=>Response.json(payload)});
  assert.equal(preview.credentialRisk,'unknown');
});

test('cancels a stalled preview body when form selection is invalidated', async () => {
  const controller = new AbortController();
  let cancelled = false;
  const stalled = new ReadableStream({cancel(){ cancelled = true; }});
  const pending = loadOwnerPreview(requestInput, {
    signal: controller.signal,
    request: async () => new Response(stalled, {headers:{'content-type':'application/json'}}),
  });
  setTimeout(() => controller.abort(), 10);
  await assert.rejects(pending, {code:'unavailable'});
  assert.equal(cancelled, true);
});
