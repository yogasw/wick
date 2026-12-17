export const modes = [
  { id: 'exclude', name: 'Semua kecuali…', detail: 'Lewati histori, log, run dan pekerjaan sementara.' },
  { id: 'connector', name: 'Connector saja', detail: 'Bawa konfigurasi serta credential connector.' },
  { id: 'all', name: 'Semua', detail: 'Seluruh tabel, termasuk data historis.' },
  { id: 'custom', name: 'Pilih sendiri', detail: 'Pilih tabel dan lihat dependensinya.' },
];

export const dataset = [
  { id: 'connectors', label: 'Definisi connector', group: 'Connector', rows: 21, bytes: 6600 },
  { id: 'connector_accounts', label: 'Akun connector', group: 'Connector', rows: 8, bytes: 4700, secret: true, dependency: 'connectors' },
  { id: 'custom_connectors', label: 'Connector kustom', group: 'Connector', rows: 3, bytes: 1400, secret: true },
  { id: 'workflows', label: 'Workflow', group: 'Aplikasi', rows: 12, bytes: 11200 },
  { id: 'wick_data_tables', label: 'Tabel data', group: 'Aplikasi', rows: 9, bytes: 8300 },
  { id: 'connector_runs', label: 'Histori connector', group: 'Riwayat', rows: 1692, bytes: 1326400 },
  { id: 'plugin_audits', label: 'Log audit plugin', group: 'Riwayat', rows: 43, bytes: 8200 },
  { id: 'job_runs', label: 'Pekerjaan sementara', group: 'Riwayat', rows: 54, bytes: 24200 },
  { id: 'future_table', label: 'Tabel baru', group: 'Belum ditinjau', rows: 2, bytes: 900 },
];

export function selectionPreview(mode, picked = [], excluded = []) {
  const omit = new Set(excluded);
  const explicit = new Set(picked);
  const selected = new Set();
  const required = new Set();
  const issues = [];
  for (const table of dataset) {
    if (mode === 'all' ||
        (mode === 'exclude' && table.group !== 'Riwayat' && table.group !== 'Belum ditinjau' && !omit.has(table.id)) ||
        (mode === 'connector' && table.group === 'Connector') ||
        (mode === 'custom' && explicit.has(table.id))) selected.add(table.id);
  }
  for (const table of dataset) {
    if (!selected.has(table.id) || !table.dependency || selected.has(table.dependency)) continue;
    if (mode === 'exclude' && omit.has(table.dependency)) {
      issues.push(`${table.label} membutuhkan ${table.dependency}, yang dikecualikan.`);
    } else {
      selected.add(table.dependency);
      required.add(table.dependency);
    }
  }
  const included = dataset.filter((table) => selected.has(table.id));
  const needsReview = mode === 'all' || mode === 'exclude' || included.some((table) => table.group === 'Belum ditinjau');
  return {
    required, issues, included,
    omitted: dataset.filter((table) => !selected.has(table.id)),
    rows: included.reduce((sum, table) => sum + table.rows, 0),
    bytes: included.reduce((sum, table) => sum + table.bytes, 0),
    credentials: included.some((table) => table.secret),
    needsReview,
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
