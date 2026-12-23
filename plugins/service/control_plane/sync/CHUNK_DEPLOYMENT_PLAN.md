# Device chunk transport staged deployment plan (not an active config)

The native HTTPS base is exactly the configured canonical dedicated machine
origin followed by `/v1/chunks`. Only these paths/methods are admitted:

| Suffix | Method | Authorized device |
|---|---|---|
| receipt, begin, status, promote, verify, commit | POST | enrolled source |
| stage | PUT | enrolled source, one <=1 MiB chunk |
| renew_receipt, read_chunk | POST | enrolled recipient |

No query, path variations, browser Origin, OPTIONS/CORS, owner-origin
fallback or direct grant/signer/storage routes. HTTP errors do not disclose
private provider errors or credentials. Independent proof-v1 Registry
authentication consumes a fresh device sequence on each operation; the
edge rate limiter is an abuse control, not authentication. The chunk
aggregate ceiling is 512 MiB; manifest <=40 KiB, each stage/read <=1 MiB.
Production remains default-off. Do not apply these illustrative settings
before an owner-approved isolated staging and restore test.

## Binding table (generic placeholders, not actual destinations)

Every private Worker uses `workers_dev=false`, `preview_urls=false`, and
no routes or custom domains. Do not deploy the raw module as public Worker.
Worker names below are placeholders. Preserve existing Gate registry class,
namespace/DO IDs, domain routes, access/passkey wrapper, paired devices,
keys and counters. Do not create a replacement Gate registry.

| Worker | Main module | Named RPC exports | Private bindings |
| --- | --- | --- | --- |
| Existing Gate | Existing owner wrapper composed with `withMachineIngress`; re-export existing `Registry` and proof-only `RegistryChunkIdentity` | RegistryChunkIdentity (private identity only) | existing REGISTRY, existing GATE_MACHINE_RATE_LIMITER; CHUNK_COORDINATOR -> authority/ChunkCoordinator; CHUNK_RECIPIENT_COORDINATOR -> authority/ChunkRecipientCoordinator; optional SYNC_AUTHORITY_STATUS -> authority/ChunkAuthorityStatus (approved production graph only) |
| Authority | sync/chunk-progress-entrypoint.ts | ChunkCoordinator, ChunkRecipientCoordinator, ChunkPolicyManager, ChunkLeaseVerifier, ChunkReadLeaseVerifier, ChunkAuthorityStatus | CHUNK_PROGRESS -> private SQLite DO ChunkProgressRegistry; SYNC_NODE_IDENTITY -> Gate/RegistryChunkIdentity; CHUNK_STORAGE -> storage/PrivateChunkStorage; CHUNK_READER -> reader/PrivateChunkReader; KEY_ENVELOPE_READINESS -> envelope registry/KeyEnvelopeReadiness; CHUNK_RECEIPT_SIGNER -> signer/ChunkReceiptSigner |
| Storage | sync/chunk-storage-entrypoint.ts | PrivateChunkStorage | STAGING and IMMUTABLE -> separately approved distinct private R2 buckets; CHUNK_LEASE_VERIFIER -> authority/ChunkLeaseVerifier only |
| Reader | sync/chunk-reader-entrypoint.ts | PrivateChunkReader | IMMUTABLE -> the same approved immutable R2 bucket (the implementation is read-only); CHUNK_READ_LEASE_VERIFIER -> authority/ChunkReadLeaseVerifier only |
| Envelope registry | sync/key-envelope-entrypoint.ts | KeyEnvelopePolicyManager, KeyEnvelopePublisher, KeyEnvelopeRecipient, KeyEnvelopeReadiness | KEY_ENVELOPE_REGISTRY -> separate SQLite DO; SYNC_NODE_IDENTITY -> Gate/RegistryChunkIdentity; KEY_ENVELOPE_ENABLED default off (see KEY_ENVELOPE_REGISTRY.md) |
| Signer | sync/chunk-receipt-entrypoint.ts | ChunkReceiptSigner | dedicated P-256 CHUNK_RECEIPT_PRIVATE_JWK secret, no other capabilities; native independently pins public key |
| Owner manager | sync/chunk-owner-policy-entrypoint.ts | ChunkOwnerPolicyManager | CHUNK_POLICY_MANAGER -> authority/ChunkPolicyManager; SYNC_NODE_IDENTITY -> Gate/RegistryChunkIdentity; configured fresh Access issuer/audience/owner, dashboard origin and workspace |

Owner manager service binding must only be supplied to reviewed Gate owner
adapter that already enforces Access and passkey step-up. The named service
independently rechecks fresh Access owner JWT and same-origin proof, exact
policy proposal, active enrolled source/recipient and expected epoch CAS.
No public owner mutation route or passkey override is added by this plan.
Gate owner adapter integration is a distinct reviewed step.

## Illustrative private configurations

Use exact reviewed compatibility date and independently verified versions.
Do not copy placeholder values as live names. Keep private deployment manifest
reviewed separately; these examples cannot be deployed as written.

Authority (new isolated SQLite DO namespace only):

```toml
name = "<authority-worker>"
main = "sync/chunk-progress-entrypoint.ts"
compatibility_date = "<reviewed-date>"
workers_dev = false
preview_urls = false
[vars]
WORKSPACE_ID = "<configured-workspace>"
[[durable_objects.bindings]]
name = "CHUNK_PROGRESS"
class_name = "ChunkProgressRegistry"
[[migrations]]
tag = "chunk-progress-v1"
new_sqlite_classes = ["ChunkProgressRegistry"]
[[services]]
binding = "SYNC_NODE_IDENTITY"
service = "<existing-gate-worker>"
entrypoint = "RegistryChunkIdentity"
[[services]]
binding = "CHUNK_STORAGE"
service = "<private-storage-worker>"
entrypoint = "PrivateChunkStorage"
[[services]]
binding = "CHUNK_READER"
service = "<private-reader-worker>"
entrypoint = "PrivateChunkReader"
[[services]]
binding = "KEY_ENVELOPE_READINESS"
service = "<private-envelope-registry-worker>"
entrypoint = "KeyEnvelopeReadiness"
[[services]]
binding = "CHUNK_RECEIPT_SIGNER"
service = "<private-signer-worker>"
entrypoint = "ChunkReceiptSigner"
```

Storage:

```toml
name = "<private-storage-worker>"
main = "sync/chunk-storage-entrypoint.ts"
compatibility_date = "<reviewed-date>"
workers_dev = false
preview_urls = false
[[r2_buckets]]
binding = "STAGING"
bucket_name = "<approved-private-staging>"
[[r2_buckets]]
binding = "IMMUTABLE"
bucket_name = "<approved-private-immutable>"
[[services]]
binding = "CHUNK_LEASE_VERIFIER"
service = "<authority-worker>"
entrypoint = "ChunkLeaseVerifier"
```

Reader:

```toml
name = "<private-reader-worker>"
main = "sync/chunk-reader-entrypoint.ts"
compatibility_date = "<reviewed-date>"
workers_dev = false
preview_urls = false
[[r2_buckets]]
binding = "IMMUTABLE"
bucket_name = "<same-approved-private-immutable>"
[[services]]
binding = "CHUNK_READ_LEASE_VERIFIER"
service = "<authority-worker>"
entrypoint = "ChunkReadLeaseVerifier"
```

Signer:

```toml
name = "<private-signer-worker>"
main = "sync/chunk-receipt-entrypoint.ts"
compatibility_date = "<reviewed-date>"
workers_dev = false
preview_urls = false
# CHUNK_RECEIPT_PRIVATE_JWK must be a dedicated managed secret, not a var.
```

Owner manager:

```toml
name = "<private-owner-policy-worker>"
main = "sync/chunk-owner-policy-entrypoint.ts"
compatibility_date = "<reviewed-date>"
workers_dev = false
preview_urls = false
[vars]
CHUNK_OWNER_POLICY_ENABLED = "false"
WORKSPACE_ID = "<configured-workspace>"
DASHBOARD_ORIGIN = "<configured-owner-https-origin>"
ACCESS_TEAM_URL = "<configured-access-team>"
ACCESS_AUDIENCE = "<configured-access-audience>"
ACCESS_OWNER_SUB = "<configured-owner-subject>"
[[services]]
binding = "CHUNK_POLICY_MANAGER"
service = "<authority-worker>"
entrypoint = "ChunkPolicyManager"
[[services]]
binding = "SYNC_NODE_IDENTITY"
service = "<existing-gate-worker>"
entrypoint = "RegistryChunkIdentity"
```

Gate *additions* only, never replace existing manifest wholesale:

```toml
# Existing [vars] entries, not a new table in an existing manifest:
GATE_CHUNK_INGRESS_ENABLED = "false"
GATE_KEY_ENVELOPE_INGRESS_ENABLED = "false"
ENROLLED_SYNC_CHUNK_IDENTITY = "false"
# Keep existing NODE_REQUEST_AUTH=proof-v1, existing
# GATE_MACHINE_INGRESS_ENABLED and distinct HTTPS machine/owner origins.
[[services]]
binding = "CHUNK_COORDINATOR"
service = "<authority-worker>"
entrypoint = "ChunkCoordinator"
[[services]]
binding = "CHUNK_RECIPIENT_COORDINATOR"
service = "<authority-worker>"
entrypoint = "ChunkRecipientCoordinator"
[[services]]
binding = "KEY_ENVELOPE_PUBLISHER"
service = "<private-envelope-registry-worker>"
entrypoint = "KeyEnvelopePublisher"
[[services]]
binding = "KEY_ENVELOPE_RECIPIENT"
service = "<private-envelope-registry-worker>"
entrypoint = "KeyEnvelopeRecipient"
# Add owner manager service only when its existing upstream passkey/owner
# integration is reviewed. No raw policy manager or storage binding to Gate.
```

## Staging controls and stop/rollback

1. Separate synthetic devices, keys, Registry, authority namespace and private
   provider buckets for staging. Confirm actual bucket IDs are distinct and
   public access/custom domains disabled. Never use staging data as production.
2. Keep machine path flags off until unit, local Workerd and actual isolated
   provider-backed stage/promote/readback/restore evidence. Use a proxied
   dedicated machine HTTPS hostname; block Worker-originated requests with
   edge WAF (cf.worker.upstream_zone), retain CF-Connecting-IP and block
   bypass routes. Disable workers.dev/preview URLs. Existing owner Access
   remains intact. No browser Origin/CORS preflight on chunk path.
3. Existing GATE_MACHINE_RATE_LIMITER must be present and healthy. Chunk
   traffic uses a single shared workspace:chunks:canonical-IP key across
   all chunk operations, separate from pairing and heartbeat keys.
   Configure a 60s budget appropriate for verified resource use and shared
   NAT. A 400 MiB baseline has at least 1200 upload phases plus status, receipt
   and restore reads on the legacy protocol. Compact v2 negotiates bounded
   ranges of up to four existing chunks, charges each range member against
   the same limiter, and retains the signed per-debit pacing floor. Measure
   actual provider latency, throttling, and durable retry before rollout.
   Approximate per-location rate limiting does not replace proof, durable
   scope, global quota or retention policy.
4. Stage 512 MiB limit, 1 MiB per-storage-operation resource behavior, and
   compact 4 MiB maximum machine request are local evidence
   only until actual provider trials. Validate private binding graph,
   signer key custody, owner policy and recipient restore, revocation,
   dropped response, exact retry and no incorrect marker. No real Wick data.
5. Enable isolated proof-only identity then isolated chunk ingress only after
   review. Test off-scope host/path/method/query, malformed proof, replay,
   wrong sender/recipient, disabled/missing/error rate limiter, and no owner
   fallback. Never expose raw RPC/grant/signing/storage routes.
6. Production bucket attachment and enabling real sync require reviewed
   rollout authorization. To stop, set GATE_CHUNK_INGRESS_ENABLED=false and
   ENROLLED_SYNC_CHUNK_IDENTITY=false or roll back exact Gate version;
   keep existing owner routes, paired Registry, legacy machine heartbeat and
   durable authority records/bucket contents intact. Do not delete buckets,
   namespaces, keys or old versions as a rollback action.

The envelope registry and separate owner-policy service must also be
reviewed/provisioned privately as described in KEY_ENVELOPE_REGISTRY.md,
with explicit owner-approved recovery key fingerprint and ciphertext digest.
Never enable real live sync only from chunk ingress or a non-empty bucket.

See CHUNK_PROVIDER_E2E_STAGING.md for isolated synthetic native provider rehearsal.
No provider or Cloudflare changes are performed by this plan.

## Read-only owner authority readiness

The private authority additionally exports `ChunkAuthorityStatus`. Bind it
only to Gate as `SYNC_AUTHORITY_STATUS`; its zero-argument `readiness()`
returns the workspace and graph identity, version, production mode, and
linked/verified status. Gate authenticates its existing owner overview before
calling it, validates exact matching identity and returns only the status.
It never exposes graph identity, grant, manifest, scope, object name or key.

For an independently reviewed and approved production graph only, both Gate
and authority require `SYNC_AUTHORITY_STATUS_MODE=production` and identical
`SYNC_AUTHORITY_GRAPH_ID` (fresh random 32-byte lowercase hex, unique to that
production graph). Development/provider-test graphs must leave these unset
or use a distinct identity and non-production mode. Never promote those
graphs, identities or their state into production. A changed graph identity
cannot inherit evidence, and old commits made before production identity was
configured do not count. These are operator deployment controls, not a
cryptographic attestation against a malicious operator able to deploy arbitrary
code or migrate the private database.

Authority records graph identity atomically with a new authenticated commit
only after all chunk verification steps, signed receipt and matched envelope.
It inspects a bounded set of current heads, requiring active policy, unchanged
envelope, current head, and live proof-enrolled source and recipient. No
current valid evidence returns linked, not verified; mismatched/missing
configuration or RPC failure returns not verified. Verification means committed
baseline evidence, not a fresh R2 readback, restore proof or incremental
readiness. Sync-request flag and fresh authenticated native node readiness
remain separate. No public route or storage access is added.
