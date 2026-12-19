import { OwnerReadError, requestJSON, withRequestTimeout } from './owner-client.js';

const modes = new Set(['exclude', 'connector', 'all', 'custom']);
const groups = new Set(['connector', 'configuration', 'identity', 'workflows', 'data_tables',
  'history', 'logs', 'worker_runs', 'transient_jobs', 'unclassified']);
const inclusions = new Set(['selected', 'dependency', 'full_snapshot']);
const omissions = new Set(['not_selected', 'requires_classification', 'default_exclusion', 'explicit_exclusion']);
const flags = [
  'requires_review', 'requires_table_classification', 'requires_owner_mapping', 'includes_connector_credentials',
  'includes_sensitive_configuration', 'requires_connector_config_projection', 'requires_access_policy_mapping',
];
const safeName = (name) => typeof name === 'string' && name.length <= 128 &&
  Boolean(name.trim()) && new TextEncoder().encode(name).length <= 128 && !/[\p{Cc}\p{Cf}\p{Cs}]/u.test(name);
const exact = (value, keys) => value !== null && typeof value === 'object' && !Array.isArray(value) &&
  Object.keys(value).length === keys.length && keys.every((key) => Object.hasOwn(value, key));
const sameList = (a, b) => Array.isArray(a) && a.length === b.length && a.every((value, i) => value === b[i]);

function normalizeSelection(input) {
  const { mode, include = [], exclude = [] } = input ?? {};
  if (!modes.has(mode) || !Array.isArray(include) || !Array.isArray(exclude) ||
    include.length + exclude.length > 24 || (include.length > 0) !== (mode === 'custom') ||
    (exclude.length && mode !== 'exclude' && mode !== 'custom')) throw new OwnerReadError('invalid_selection');
  const names = [...include, ...exclude];
  if (!names.every(safeName) || new Set(names).size !== names.length) throw new OwnerReadError('invalid_selection');
  return { mode, include: include.map((n) => 'table:' + n), exclude: exclude.map((n) => 'table:' + n) };
}

function normalizePlan(raw, selection) {
  const fail = () => { throw new OwnerReadError('invalid_response'); };
  if (!exact(raw, ['selection', 'plan']) || !exact(raw.selection, ['mode', 'include', 'exclude']) ||
    raw.selection.mode !== selection.mode || !sameList(raw.selection.include, selection.include) ||
    !sameList(raw.selection.exclude, selection.exclude)) fail();
  const p = raw.plan;
  if (!exact(p, ['version', 'mode', 'tables', ...flags]) || p.version !== 1 || p.mode !== selection.mode ||
    !flags.every((flag) => typeof p[flag] === 'boolean') ||
    !Array.isArray(p.tables) || p.tables.length > 512) fail();
  const seen = new Set();
  const tables = p.tables.map((t) => {
    if (!exact(t, ['name', 'group', 'selected', 'reason']) || !safeName(t.name) || seen.has(t.name) ||
      !groups.has(t.group) || typeof t.selected !== 'boolean' ||
      !(t.selected ? inclusions : omissions).has(t.reason) ||
      ((t.reason === 'full_snapshot') !== (selection.mode === 'all')) ||
      (t.reason === 'requires_classification' && t.group !== 'unclassified')) fail();
    seen.add(t.name);
    return { name: t.name, group: t.group, selected: t.selected, reason: t.reason };
  });
  const selected = tables.filter((t) => t.selected);
  const connectorSelected = selected.some((t) => t.group === 'connector');
  // Validate safety invariants in the wire report without reimplementing the
  // classification catalog or its dependency algorithm in JavaScript.
  if (connectorSelected !== p.requires_owner_mapping || connectorSelected !== p.requires_access_policy_mapping ||
    (connectorSelected && p.mode !== 'all') !== p.requires_connector_config_projection ||
    (p.includes_connector_credentials && !connectorSelected) ||
    (p.requires_table_classification || p.requires_connector_config_projection) !== p.requires_review ||
    selected.some((t) => t.name === 'configs') !== p.includes_sensitive_configuration ||
    selected.some((t) => t.group === 'unclassified') && !p.requires_table_classification) fail();
  if (selection.include.some((name) => !selected.some((t) => 'table:' + t.name === name)) ||
    selection.exclude.some((name) => selected.some((t) => 'table:' + t.name === name))) fail();
  return {
    mode: p.mode, tables, selectedCount: selected.length,
    review: p.requires_review, classification: p.requires_table_classification,
    ownerMapping: p.requires_owner_mapping, accessMapping: p.requires_access_policy_mapping,
    configProjection: p.requires_connector_config_projection, sensitiveConfig: p.includes_sensitive_configuration,
    credentialRisk: p.includes_connector_credentials ? 'possible' : p.requires_table_classification ? 'unknown' : 'none-classified',
  };
}

export async function loadOwnerPreview(input, { signal, request = fetch } = {}) {
  const selection = normalizeSelection(input);
  const query = new URLSearchParams({ mode: selection.mode });
  for (const key of ['include', 'exclude']) for (const item of selection[key]) query.append(key, item);
  if (query.toString().length > 4096) throw new OwnerReadError('invalid_selection');
  const raw = await withRequestTimeout(signal, (active) =>
    requestJSON('/v1/sync/preview?' + query, active, request));
  return normalizePlan(raw, selection);
}
