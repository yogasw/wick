# Private R2 rollout review (non-deploying)

This is a proposed binding graph, not a deployment configuration and not a
readiness claim. Do not provision a bucket, attach bindings, change routes,
change the enrolled registry, or enable real sync without owner approval and
a tested rollout. Do not use existing staging data as production.

## Existing bounded snapshot implementation

For an isolated synthetic proof-v1 test deployment, the existing components
are concrete but use an operator-pinned exact-intent allowlist:

| Component / entry module | Required private bindings |
| --- | --- |
| Management, `worker/src/sync-identity.ts` | Existing `REGISTRY` SQLite DO; exports default management worker and named `RegistrySyncIdentity`. Preserve existing routes, machine ingress and migration state. |
| Policy, `sync/enrolled-entrypoint.ts` | `SYNC_NODE_IDENTITY` -> `RegistrySyncIdentity`; named `EnrolledSnapshotPolicy`; no public route. |
| Coordinator, `sync/enrolled-entrypoint.ts` | `SYNC_NODE_IDENTITY` -> same identity service; `SNAPSHOT_ISSUER` -> `SnapshotGrantIssuer`; `CIPHERTEXT` -> `CiphertextService`; named `EnrolledSnapshotCoordinator`, private caller only. |
| Authority, `sync/authority-entrypoint.ts` | `GRANT_REGISTRY` -> new isolated SQLite `SyncGrantRegistry` DO; `SYNC_POLICY` -> `EnrolledSnapshotPolicy`; expose verifier capability only to storage. |
| Ciphertext, `sync/entrypoint.ts` | `SNAPSHOT_BUCKET` -> owner-approved private bucket; `SYNC_AUTHORITY` -> `SnapshotGrantVerifier`. No issuer here. |
| Management revocation | `SNAPSHOT_REVOKER` -> `SnapshotNodeRevoker`; preserve/retry durable fan-out. |

Policy and coordinator each require `ENROLLED_SYNC_STAGING=true`,
`SYNC_STAGING_ENABLED=true`, identical trusted `SYNC_STAGING_INTENTS`, and a
separate staging-only random HMAC secret `SYNC_STAGING_POLICY_KEY`; the
management identity service requires `ENROLLED_SYNC_STAGING=true`. Keep
proof-v1 selected on all three. The allowlist is static and bounded and is
not production policy: do not grant a wildcard or derive permitted scopes
from the device request. The raw device bearer and proof remain in the
private coordinator-to-identity path. All named service bindings are
privileged; no public fetch or storage route.

The proof bridge uses the same durable enrolled sequence as management.
The grant resolver verifies exact intent, live actor and short-lived HMAC.
The registry stores only the grant-reference digest, expires grants and
fences actors/datasets. Historical encrypted backups remain accessible to
independently authorized readers; revoking the original writer does not
implicitly revoke reader permission. Permission downgrade of already
issued grants still needs explicit fencing. A revocation cannot recall data
already delivered or atomically roll back an R2 upload that crossed its last
check. No grant, bearer, raw proof, token or object contents belong in Gate.

## Streaming baseline is a different protocol

The v1 adapter accepts bounded objects <=33 MiB. `privateBaselineHandler`
uses v2 multipart staging (default 160 MiB, trusted hard limit 192 MiB) and
immutable promotion. Its two distinct private bucket bindings must point to
actual distinct provider buckets. The default limit is intentionally bounded. Measure the actual encrypted
WAL-consistent baseline size before deployment; 185 MiB is only a synthetic
test fixture, not a production capacity guarantee. A 192 MiB ceiling leaves
limited growth headroom. A database over that hard limit requires a reviewed transport design; merely
increasing a caller argument is not a valid fix. Never silently fall back to
full v1 snapshot or full upload every incremental interval.

Use owner-approved private immutable and separate short-lived multipart staging
buckets. Provider test buckets must be separate from production. No real device
uploads into a synthetic namespace. Keep public access disabled. Only the
reviewed streaming storage worker needs the two R2 bindings; the Gate and
node do not receive R2 or account-wide credentials. Do not add a legacy
`SNAPSHOT_BUCKET` binding unless intentionally enabling the v1 bounded path.
Bind the new named read-only `StorageMetadata` separately to Gate, with a
verified `METADATA_BUCKET` immutable destination, as described in
`storage-metadata.md`. This is metadata only, not readiness.

The streaming adapter has no concrete production authority: its lease
must verify the exact HTTPS method + URL + canonical metadata proof and
recheck the live source, recipient, dataset, epoch and superseding policy.
Its private receipt lookup must distinguish authoritative absence from
provider failure. A separate trusted signing/commit service must verify
immutable read-back evidence and commit monotonic generation CAS together
with durable idempotent signed receipts. The existing v1 grant registry and
manifest index cannot simply be substituted for these v2 receipt semantics.
Dynamic source/receiver and dataset grants, key-epoch policy, quota
reservation, durable receipts, signer and revocation ordering remain blockers.

Gate Home/Storage should read narrowly scoped provider metadata from a
reviewed read-only integration (bucket identity, access class, bytes, object
count and observation time); a missing binding or unavailable timestamp is
unknown, not zero bytes. Gate should never list objects or hold R2 write
credentials. Do not report bucket existence as live device storage sync.

## Isolated synthetic acceptance prior to owner rollout approval

1. Pin exact source version, synthetic device identities, source/receiver
   policy, quota, key epoch and payload digest. Enroll fresh synthetic nodes
   in isolated registry. Validate named-RPC separation and public route denial.
2. Provision/attach two separate private *synthetic* buckets only after
   explicit owner approval. Assert all bindings point to exact intended bucket
   names/identity, public URLs/custom domains absent, existing production
   Gate and paired registry untouched.
3. Exercise actual provider multipart, conditional writes and read-back
   checksum evidence at realistic permitted sizes. Simulate lost provider
   response, wrong digest/size/scope, duplicate attempts, stale epoch,
   changed policy and revoke during transfer. An ambiguous outcome must never
   become a valid receipt or trigger overwrite. Record usage metadata only.
4. Validate durable receipt lookup/renewal, generation CAS, exact retry,
   descriptor signature verification, revoked actor, and current recipient
   policy; reject gaps, conflicts and unauthorized data. Test backup/restore
   to detached synthetic DB, not an active Wick database. Validate native
   capture and replay of inserts, updates and deletes separately.
5. Review provider limits / resource usage and all evidence; only then request
   owner approval of attachment to the selected production destination, native rollout and enabling
   sync. Keep `GATE_DELTA_SYNC_REQUESTS=false` and no real data upload until
   this approval. Existing Gate deployment/version is rollback point.

Local candidate evidence: authority/ciphertext/enrolled bridge unit tests, local Workerd
named RPC + SQLite authority smoke, and bounded multipart/promotion
mock budget fixtures (176 and 185 MiB) passed. The 185 MiB fixture required
a trusted 192 MiB budget, rejected the default, rejected a budget smaller
than the payload and rejected a budget above the hard limit. No real R2 API
was used. Workerd was real local execution but the policy in that smoke was
synthetic and the budget fixture's provider was a mock. No provider-backed
test or production deployment is claimed by this review.
