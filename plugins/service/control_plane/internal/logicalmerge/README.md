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
records. The bounded in-memory pilot has no history compaction or live storage.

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
