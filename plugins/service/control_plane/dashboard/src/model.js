import demoPlans from './demo-plan.generated.json' with { type: 'json' };

export const modes = [
  { id: 'exclude', name: 'Semua kecuali…', detail: 'Lewati histori, log, run dan pekerjaan sementara.' },
  { id: 'connector', name: 'Connector saja', detail: 'Bawa konfigurasi serta credential connector.' },
  { id: 'all', name: 'Semua', detail: 'Seluruh tabel, termasuk data historis.' },
  { id: 'custom', name: 'Pilih sendiri', detail: 'Pilih tabel dan lihat dependensinya.' },
];

export const dataset = [
  { id: 'connectors', label: 'Definisi connector', group: 'Connector', rows: 21, bytes: 6600 },
  { id: 'connector_accounts', label: 'Akun connector', group: 'Connector', rows: 8, bytes: 4700 },
  { id: 'custom_connectors', label: 'Connector kustom', group: 'Connector', rows: 3, bytes: 1400 },
  { id: 'configs', label: 'Konfigurasi aplikasi', group: 'Aplikasi', rows: 14, bytes: 3100 },
  { id: 'workflows', label: 'Workflow', group: 'Aplikasi', rows: 12, bytes: 11200 },
  { id: 'wick_data_tables', label: 'Tabel data', group: 'Aplikasi', rows: 9, bytes: 8300 },
  { id: 'connector_runs', label: 'Histori connector', group: 'Riwayat', rows: 1692, bytes: 1326400 },
  { id: 'plugin_audits', label: 'Log audit plugin', group: 'Riwayat', rows: 43, bytes: 8200 },
  { id: 'job_runs', label: 'Pekerjaan sementara', group: 'Riwayat', rows: 54, bytes: 24200 },
  { id: 'future_table', label: 'Tabel baru', group: 'Belum ditinjau', rows: 2, bytes: 900 },
];

export function selectionPreview(mode, picked = [], excluded = []) {
  const failed = (issues = []) => ({
    valid: false, included: [], omitted: dataset, required: new Set(), issues, sharingEnabled: false,
  });
  if (demoPlans.version !== 1 || mode === 'custom' && picked.length === 0) return failed();
  const ids = mode === 'custom' ? picked : mode === 'exclude' ? excluded : [];
  let mask = 0;
  for (const id of ids) {
    const index = demoPlans.tables.indexOf(id);
    if (index === -1) return failed(['Tabel tidak dikenali oleh pratinjau.']);
    mask |= 1 << index;
  }

  // Decisions are Go syncplan results for the exact demo selection. JS only
  // renders them; it does not classify tables, credentials, or dependencies.
  const index = Object.hasOwn(demoPlans.modes, mode) ? demoPlans.modes[mode][mask] : undefined;
  const result = demoPlans.results[index];
  if (!result) return failed(['Pratinjau pilihan tidak tersedia.']);
  if (typeof result === 'string') return failed([`Pilihan tidak dapat dipratinjau: ${result}`]);
  const [selected, dependencies, facts] = result;
  const contains = (bits, id) => {
    const i = demoPlans.tables.indexOf(id);
    return i >= 0 && Boolean(bits & (1 << i));
  };
  const included = dataset.filter(({ id }) => contains(selected, id));
  const potentialCredentials = Boolean(facts & 1);
  const needsTableClassification = Boolean(facts & 2);
  return {
    valid: true,
    included,
    required: new Set(dataset.filter(({ id }) => contains(dependencies, id)).map(({ id }) => id)),
    omitted: dataset.filter(({ id }) => !contains(selected, id)),
    issues: [],
    rows: included.reduce((sum, table) => sum + table.rows, 0),
    bytes: included.reduce((sum, table) => sum + table.bytes, 0),
    potentialCredentials,
    credentialPresence: potentialCredentials || needsTableClassification ? 'unverified' : 'none-classified',
    needsTableClassification,
    needsReview: Boolean(facts & 4),
    needsOwnerMapping: Boolean(facts & 8),
    needsAccessPolicyMapping: Boolean(facts & 16),
    needsConfigProjection: Boolean(facts & 32),
    sensitiveConfiguration: Boolean(facts & 64),
    // Demo receives neither account permissions nor a mapped authorization.
    sharingEnabled: false,
  };
}

export function decide(request, approved, verified, online, now) {
  if (request.state !== 'pending' || !online || now >= request.expiresAt) return request;
  if (approved && !verified) return request;
  return { ...request, state: approved ? 'approved' : 'denied' };
}

export function requestState(request, now) {
  return request.state === 'pending' && now >= request.expiresAt ? 'expired' : request.state;
}
