# Linux enrolled node sync supervisor (activation blocked)

The native Linux command has explicit `node sync-supervisor` and
`node sync-status` entrypoints. Both use the existing protected enrolled
session, exclusive device state lock, non-recreated durable sequence DB,
and pinned workspace/device identity. The ordinary heartbeat and HTTP
service registration are unchanged. The default build **rejects both sync
commands** as unavailable before opening device state or source DB: reviewed
production bindings for policy, source writer fence, wrapped key provider
and private delta delivery are not installed. There is no enable flag.

A future reviewed integration supplies all `nodeSyncBindings` in process
and provisions `sync-policy.json` in the private device state directory.
It is an owner-authority-signed canonical exact policy envelope, at most
64 KiB, not an enrollment token and not an authorization by file existence.
The independently pinned P-256 policy key verifies
SHA-256("wick/control-plane-local-sync-policy/v1\\x00" + canonical JSON),
with ASN.1 signature. The payload explicitly pins workspace, node ID,
revision, issuance/expiry (maximum 24 hours), at most 16 selected scalar
streams, exact baseline scope/generation/epoch, verified source file path,
wrapped delta-key reference and purpose-bound delta key ID, distinct pinned
ML-KEM768/X25519 recovery public-key SHA-256 hex fingerprint, receiver
signing-key reference and P-256 fingerprint,
and private HTTPS transport endpoint. No plaintext data keys, bearer,
policy signing key, recovery key or KMS credentials belong in this policy.

The integration must independently verify current revision, authorization,
revocation, exact receiver baseline projection and comprehensive durable
source writer fence, and delivery health for each selected stream. A
successful heartbeat, bucket status, or verified local signature alone
does not prove those facts. The runner rechecks policy, fence and transport
before readiness, each FIFO publication and cursor acknowledgement. The
source opener must verify durable file identity and the CLI checks that its
actual SQLite main database matches the signed source path. The protected
state path cannot be a source. The receiver resolver must return the exact
signed fingerprint. Delta keys are obtained through a dedicated wrapped-key
provider that independently attests the exact scope, key reference/ID and
recovery public fingerprint and cleared after constructing the purpose-bound codec; baseline
encryption keys/recovery material are separate.

When all bindings are available, `sync-status` checks an existing persistent
journal and preflight without creating the journal or uploading; the
explicit supervisor initializes its journal, runs the same scheduled and
owner-request sender, and uses bounded 30-120 second intervals (zero means
one cycle). No missing baseline triggers a snapshot and no unsupported
writer is silently accepted. An initial snapshot and restore are separate
privileged operations. The ordinary service remains auto-offable until a
reviewed background lifecycle is integrated.

The test exercises these commands through actual Linux protected enrollment
state, loopback TLS device proof and an isolated file-backed source plus
detached replica, with a synthetic signing authority and key-provider fixture.
It is not production provisioning, a provider test or a proof of all Wick
source writer coverage. No production bindings, flags, routes, dataset
policy or credentials are shipped by this candidate.

## Physical full-database incremental pilot

The logical projection supervisor above remains blocked. A separate
physical page delta pipeline now lives in `internal/sqlitepages`: guarded
SQLite online backup, receipt-bound page index, encrypted page records and
index, exact durable journal, and a runner that reconciles ambiguous
publication outcomes before recapture. It preserves opaque encrypted
credential blobs and coalesces committed changes at a capture boundary.
Synthetic WAL concurrency, no-change, changed-byte budget, lost receipt,
revocation and detached replay tests are independent of production.

Before enabling the Gate flag, integrate a dedicated physical delta policy,
purpose-bound wrapped key, authenticated private ciphertext transport and
signed immutable delta-chain receipts. Seed generation one only by verifying
the existing baseline receipt and authenticated detached image; the existing
VACUUM-based baseline may differ in page layout. If the approved delta
budget is exceeded, stop and obtain review for a page-preserving bootstrap,
never silently upload a full replacement. Bind the runner to a coordinated
source lease, bounded scratch and the existing exclusive native device
supervisor. Test real provider-backed staging and restore before enabling
`GATE_DELTA_SYNC_REQUESTS` or advertising `deltaSyncReady`.
