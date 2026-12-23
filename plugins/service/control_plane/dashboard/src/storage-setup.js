import { sourceRepository, sourceRoot } from './worker-setup.js';

export const storageSources = [
  { label: 'Private R2 ciphertext storage', path: 'sync/README.md' },
  { label: 'Storage Worker entrypoint', path: 'sync/entrypoint.ts' },
  { label: 'Read-only usage metadata contract', path: 'sync/storage-metadata.md' },
  { label: 'Snapshot grant authority', path: 'sync/authority.md' },
  { label: 'Authority Worker entrypoint', path: 'sync/authority-entrypoint.ts' },
  { label: 'Private streaming baseline transport', path: 'sync/STREAM_BASELINE_HTTP.md' },
  { label: 'Native pairing and heartbeat', path: 'NATIVE_PAIRING.md' },
];

export function storageSetupBrief(infrastructure, activeDevices) {
  return [
    'Review and prepare a private R2 destination for Wick Control Plane.',
    'Repository: ' + sourceRepository,
    'Source root: ' + sourceRoot,
    'Gate Worker: ' + (infrastructure?.workerName ?? 'not advertised'),
    'Workspace: ' + (infrastructure?.workspaceId ?? 'not advertised'),
    'Paired Wick installations reported by the registry: ' + activeDevices,
    'Sync requests: ' + (infrastructure ? (infrastructure.syncRequests ? 'enabled; actual readiness still requires verification' : 'disabled') : 'unknown'),
    '',
    infrastructure?.storageMetadata ? 'A read-only R2 metadata service is linked; verify its reported destination separately. This is not live sync readiness.' : 'Current blocker: this Gate has no live R2 destination integration. Pairing a device alone cannot connect storage.',
    'Review these repository files:',
    ...storageSources.map(item => '  ' + sourceRoot + '/' + item.path),
    '',
    '1. Inspect existing Cloudflare account and approved bucket inventory. Propose a dedicated private destination; ask the owner to select or create it. Do not reuse staging data as production or make a bucket public.',
    '2. Review the private ciphertext and authority Worker contracts. Bind SNAPSHOT_BUCKET only to the reviewed storage Worker, and SYNC_AUTHORITY to the verifier-only entrypoint. Implement and verify the missing trusted SYNC_POLICY / grant registry / coordinator. Do not add public grant or storage RPC routes.',
    '3. For streaming baseline, plan distinct private staging and immutable R2 bindings as required by the reviewed transport contract. Implement read-only bucket identity/usage metadata for Gate without broad account credentials or object contents.',
    '4. Complete native Wick incremental capture, delivery, receipt and replay for the configured database and authorized datasets. Validate provider-backed staging on synthetic data including backup/restore, revocation, updates/deletes, retries and no silent full-snapshot fallback.',
    '5. Preserve existing Gate domains, registry, paired devices, keys, counters, rollback versions and bucket contents. Do not expose credentials or tokens.',
    'Report the proposed bucket names, actual binding graph, missing production components and dry-run/test results. Ask for approval before provisioning or attaching a real bucket. Leave sync disabled and upload no real Wick data until the owner approves a tested rollout.',
  ].join('\n');
}
