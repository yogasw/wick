import type { OwnerInfrastructure } from './owner-client.ts';
import { sourceRepository, sourceRoot } from './worker-setup.ts';

export const storageSources = [
  { label: 'Private R2 ciphertext storage', path: 'sync/README.md' },
  { label: 'Storage Worker entrypoint', path: 'sync/entrypoint.ts' },
  { label: 'Read-only usage metadata contract', path: 'sync/storage-metadata.md' },
  { label: 'Snapshot grant authority', path: 'sync/authority.md' },
  { label: 'Authority Worker entrypoint', path: 'sync/authority-entrypoint.ts' },
  { label: 'Private streaming baseline transport', path: 'sync/STREAM_BASELINE_HTTP.md' },
  { label: 'Architecture (pairing, sync, keys)', path: 'ARCHITECTURE.md' },
];

export function storageSetupBrief(infrastructure: OwnerInfrastructure|null|undefined, activeDevices: number) {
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
    '1. Owner action: select or create a dedicated private backup bucket in Cloudflare R2 Object Storage. If the owner already has a bucket, use that approved name; R2 has no staging/production setting. No public access. Use separate synthetic development buckets for tests.',
    '2. Operator action (not an owner setup screen): deploy the reviewed private storage and authority services only when ready. The legacy ciphertext Worker binds SNAPSHOT_BUCKET to the approved bucket and SYNC_AUTHORITY to SnapshotGrantVerifier. The authority binds GRANT_REGISTRY to SyncGrantRegistry and SYNC_POLICY to the trusted resolver. Implement and verify the policy / coordinator first. Never attach the bucket directly to Gate, expose a public RPC, or enable the sync flag to bypass missing components.',
    '3. Operator action: for a database above the legacy 33 MiB limit, verify the streaming transport with private temporary upload storage and immutable destination as required by the contract. Temporary upload storage is not a development environment. Provide read-only metadata via METADATA_BUCKET and METADATA_BUCKET_NAME, plus TEMPORARY_METADATA_BUCKET and TEMPORARY_METADATA_BUCKET_NAME for temporary uploads, and Gate service binding STORAGE_METADATA to StorageMetadata, without broad account credentials or object contents.',
    '4. Complete native Wick incremental capture, delivery, receipt and replay for the configured database and authorized datasets. Validate provider-backed staging on synthetic data including backup/restore, revocation, updates/deletes, retries and no silent full-snapshot fallback.',
    '5. Preserve existing Gate domains, registry, paired devices, keys, counters, rollback versions and bucket contents. Do not expose credentials or tokens.',
    'Report the proposed bucket names, actual binding graph, missing production components and dry-run/test results. Ask for approval before provisioning or attaching a real bucket. Leave sync disabled and upload no real Wick data until the owner approves a tested rollout.',
  ].join('\n');
}
