# Full-database physical SQLite delta candidate

The page diff/replay pilot works on **immutable detached SQLite images**,
not a live database or raw WAL tail. It sends only changed pages in a
strictly ordered generation, plus target size and exact image digest. A
shrink truncates the detached target; growth requires every new page. A
page-size change, missing base, corrupt page, out-of-order/repeated
generation or mismatched whole image fails closed. There is no automatic
full-network fallback.

This would cover all database tables and opaque encrypted credential
bytes at backup boundaries, including inserts, updates, deletes and
schema changes. It coalesces changes between consistent capture points;
it does not retain a separate event for every intermediate SQL
transaction. Individual commit FIFO would need an independently reviewed
native WAL/checkpoint ownership mechanism, not external WAL tailing.

The current normal capture uses VACUUM INTO, which may reorder pages on
each capture. Do not use it to claim efficient page deltas. A production
physical chain needs a reviewed page-preserving SQLite online backup
implementation for generation one and subsequent capture. The pinned SQLite wrapper does not expose its online-backup method; the
isolated Linux adapter below calls the same pinned SQLite library and
passes file-backed WAL concurrency tests. Production integration and
resource-bound tests on the actual source lifecycle remain prerequisites. Use a dedicated bounded RAM scratch,
verify the source lifecycle lease, cache only an encrypted/authenticated
previous page-hash index and target digest after durable receipt, retain
the exact encrypted delta for retry, and atomically advance the local
checkpoint only after a verified remote receipt. A missing index pauses
sync. Restore replays into a separate protected output, checks resulting
whole digest, SQLite integrity/FK/schema, and only then installs a
detached recovery directory. Never replay into the live Wick DB.

Synthetic detached test: 1,650,688-byte SQLite image with DML, ALTER,
opaque 512-byte credential BLOB and rolled-back write required 24,576
bytes of changed pages (approx 1.5% before encryption/metadata). Result
matched every byte, SQLite quick_check and opaque fixture value. Corrupt,
missing, extra, wrong-base/target and generation replay/gap were denied.
No live data or R2 was accessed. Local full capture/read I/O still costs
resources; choose a conservative configurable interval based on Kilo
load rather than a default repeating full network upload.

## Page-preserving capture and indexed encrypted delta pilot

Linux capture now has an isolated adapter for the **pinned** SQLite library's
online backup API. It opens the approved source read-only, requires an
independently verified lifecycle/resource guard and an empty owner-private
scratch target, checks source/destination identities, and uses cancellable
32-page steps with a finite deadline. This is not a raw WAL copy or VACUUM.
The adapter is not yet called by the production backup supervisor.

The in-memory page hash index binds an exact receipt-verified base image and
generation. It determines the complete changed-byte budget before emitting
any page; an over-budget difference or missing index pauses sync and never
falls back to a full image. The next index remains provisional until a
verified receipt. The current VACUUM-based first baseline may need an
explicitly reviewed page-preserving bootstrap if its layout differs too much;
do not silently replace that baseline or upload the full database.

The isolated encrypted page-delta codec uses a dedicated delta key and
scope-derived AES-GCM subkey, with a fresh random nonce per header/page and
scope/generation/receipt-bound authentication. Exact ciphertext is retained
for retries by the caller. Replay requires a verified receipt identity and
an authorization callback, reconstructs into a detached file, and checks
exact base and target digests. Neither the production wrapped delta key,
private authority/receipt chain, durable encrypted index, scheduler nor
provider-backed end-to-end delivery is wired by these helpers. Keep Gate
sync requests disabled until those pieces pass isolated and provider tests.

The isolated owner-private journal now retains exactly one pending
physical delta ciphertext and its provisional sealed index. A fresh receipt
verification atomically advances the committed encrypted index; duplicate
acknowledgements, lost responses, and crashes after checkpoint replacement
reconcile without re-encrypting or advancing on an unsigned receipt. The
runner exercises capture, exact retry, revocation, no-change detection and
detached replay via a synthetic receipt authority. It accepts only injected
trusted capture/key/authorization/transport capabilities and is not registered
at startup. No production Worker binding or Gate request flag is changed.

### Private physical authority pilot

`sync/physical-delta-authority.ts` reserves one exact next manifest for a
single writer/receiver chain rooted in an independently approved baseline
receipt. The storage capability is private and must independently prove
conditional immutable object creation plus exact ciphertext readback. The
coordinator commits a signed receipt and next head in one durable CAS. Lost
ACK retry uses the same digest and storage object; conflicting reservations,
wrong receipt, graph, key, proof, storage evidence and local revocation fail
closed. The pilot caps ciphertext at 8 MiB per request; larger changes need
reviewed bounded transport and may not silently fall back to a full backup.
`physical_wire_linux.go` serializes the exact metadata and verifies P-256
receipts against a pinned key. Generation-one baseline uses the existing
original snapshot receipt verifier separately. The static fixture is an actual
WebCrypto authority receipt with only the ephemeral public coordinates saved.

This is not a deployed Worker or a complete production transport. The owner
approval/root receipt verifier, independent proof-v1 authentication, actual
R2 private storage adapter, authoritative delta-purpose envelope, revocation
fanout to fence the local coordinator, signer provisioning, native journal
transport and device lifecycle integration are required. The production owner
policy must limit the actual change/image budgets. Provider-backed staging,
crash/restart and detached recovery, and a solution for the pinned SQLite
library's race/checkptr instrumentation failure are required before activation.

## Integrated protected native path

See [NATIVE_SYNC_SUPERVISOR.md](../../NATIVE_SYNC_SUPERVISOR.md) for the
actual opt-in device workflow, three-Worker binding graph, same-device
recovery semantics and activation criteria. Earlier pilot notes describe
the independent helper boundaries; the integrated path now uses the same
helpers, private durable owner-approved authority and proof-v1 transport.
The default remains off, and no full replacement or cross-device merge
fallback is implicit.
