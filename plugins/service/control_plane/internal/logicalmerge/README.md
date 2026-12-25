# Logical multi-device merge pilot

This is separate from both single-device physical backups and installing a
snapshot onto a new empty device. Existing Kilo and Termux databases must not
be page-merged or overwritten. A join first enrolls the new device with the
server-issued token and exact signed strategy. A logical merge subsequently
runs only after both devices have approved dataset and identity mappings.

The pilot implements a causal revision DAG over opaque, authenticated logical
records. Each record is identified by an adapter-assigned stable workspace ID;
name similarity or coincidentally equal local database IDs must not identify
records. Each event links exact prior revision hashes and has a per-record,
per-device monotonic sequence. Distinct records union; descendants supersede
ancestors; concurrent siblings (including edit versus delete) are preserved as
conflicts. No wall-clock last-writer-wins. Explicit conflict resolution must
compare the current full sibling set. Signed resolution and actual application
must use a transaction/CAS. Duplicate deliveries are idempotent, missing
history fails atomically and future unseen edits may re-open a conflict.
Tombstones remain in the ledger, preventing old replicas resurrecting deleted
records. The bounded planner has no history compaction or live application writes.

## Required adapters and runtime gates

| Dataset | Shareable after explicit policy | Never copied indiscriminately |
| --- | --- | --- |
| Connector | Definition and portable connector settings, canonical connector identity | Executable host paths, device endpoints, process/service state |
| Connector accounts | Authorized portable provider identity/scopes, encrypted credential envelope | Raw token ciphertext, refresh tokens without one authoritative refresh fence, device-bound accounts |
| Shared settings | Individually classified, portable settings | SSO trust roots, local admin/ACL, PATs, server URL, OS paths, runtime identity, secrets without rewrap |
| All other tables | Only future reviewed adapters | Arbitrary SQL, identity tables, PQ bindings and device keys, history, queues, plugin-private storage |

Use existing `internal/portability` policy, source credential access in trusted
memory and rewrap under each destination's own PQ key. Provider-bound account
credentials may require reauthorization. A snapshot/grant is not a connector
permission. The logical merge package verifies content IDs, causal ancestry and
actor sequence structure; the mandatory verifier is the integration boundary
for signature, membership, revocation, grant epoch, exact logical scope and
permission checks. The pilot stores digest references only, not credentials,
plaintext content or SQL. For convergence, all replicas reference the same
canonical encrypted content digest; per-device recipient key envelopes bind
the revision and grant without changing the common revision ID. Runtime must
verify the content digest and recipient envelope, enforce current permissions before
application of any stored event, preserve tombstones, and use durable CAS
transactions with a receipt ledger and outbox. Unknown records, conflicts and
incompatible platform settings stay quarantined. The future adapter must avoid
echoing imported changes as local writes.

Synthetic tests model two pre-existing installations, union, bidirectional
convergence, simultaneous edits, conflict resolution, delete/edit conflicts,
replay/restart, unseen edits, tamper, actor fork/sequence gap, cross-record parent,
revocation and invalid dataset exclusion. No real device or bucket is used.

## Detached SQLite staging ledger

`OpenDetachedLedger` accepts only a dedicated SQLite database containing
the exact ledger tables (or a fresh empty database); an ordinary Wick
application database is refused. `Apply` obtains the SQLite writer lock,
re-authenticates persisted and incoming revisions, verifies the causal
history and encrypted blob digest, and atomically commits new event rows
and a detached head projection. A missing/denied blob, corrupted event,
revoked authorization or conflicting actor sequence aborts the whole batch.
`ApplyResolution` compares the complete current sibling set within that
same transaction before adding the signed resolution. Replaying a batch
does not duplicate rows. The resolver must independently authenticate and
decrypt the exact recipient envelope; the ledger recomputes the canonical
encrypted blob hash before staging its typed metadata. This ledger persists
no credential ciphertext or private keys, only revision digests and
reviewable staged metadata.

The test-only read-only adapter `ProjectMetadata` reads synthetic fixtures
matching this subset of the Wick schema:
`main.connectors(id,key,label)` using explicitly authorized stable workspace
ID → exact local ID and exact connector kind mappings, and the one
allowlisted `main.configs` row for the app-wide UI-only
`config_groups_collapsed` boolean (owner empty, type bool, secret/locked/
regenerate/required flags all false). It never reads connector descriptions,
permission fields, runtime state, host paths, credential values, arbitrary
settings or device identity. It refuses ambiguous stable/local mappings,
case aliases, protected config rows, and unknown projection fields/datasets.

The detached stage does not modify the source or destination Wick DB,
activate a connector, or apply even the UI preference. Credential integration
remains behind the existing portability package's exact field transfer and
authenticated destination envelope; no raw config ciphertext copying.
Production logical sync calls scope-specific replica Host APIs; it does not
open Wick’s application DB. The host owns local mapping verification, current
authorization, credential custody and transactional compare-and-swap writes.
The plugin stages causal revisions, handles the outbox and retries, and
acknowledges delivery only after the host has committed it.

The integration tests use two independent synthetic Wick-schema SQLite
files and two detached ledgers, with real Ed25519 signatures and AES-GCM
fixture blobs, explicit nonmatching local IDs, duplicate local IDs
representing different records, conflict preservation, exact CAS resolution
and bidirectional replay across database close/reopen. They also exercise
rollback on a tampered blob, denial after authorization revocation,
delete/edit conflicts, and poisoned forbidden config values. The fixture
cipher is not the production PQ credential transfer protocol.

### Common ciphertext / separate recipient envelopes

`envelope.go` implements the narrow metadata content codec: a fresh AES-256
GCM content key per logical revision and distinct X-Wing (ML-KEM-768/X25519)
HPKE key envelopes for the exact approved recovery public fingerprints. The
common ciphertext digest stays the same at both replicas; each envelope binds
the full revision ID, workspace, recipient and grant epoch. The caller must
sign and authorize the exact event, enforce membership/revocation and publish
atomically. This is not a credential exporter or a live transport.

The two-detached-replica test now uses these real hybrid envelopes with two
independent recovery keys, signed synthetic events and actual Wick-shaped
SQLite source projections. Wrong recipient, tamper and revoked grant fail;
both detached ledgers converge without modifying either source.

The native durable delivery loop and private Worker graph are described in
[`LOGICAL_DELIVERY.md`](../../sync/LOGICAL_DELIVERY.md). The runner imports only
into the detached ledger, not the live Wick connector/settings store.
