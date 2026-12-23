# Approved native full SQLite baseline capture

`PrepareAuthorizedFullSQLiteBaseline` is the explicit full-baseline capture
seam. It is separate from the native incremental scheduler and intentionally
cannot cause an automatic baseline fallback from a failed delta.

The local owner policy supplies a complete `FullBaselineRequest`. The
source must be an explicitly authorized absolute clean regular SQLite file,
not a discovered path or symlink. Its full dataset must be `all`, which may
include local credentials and must be separately approved, with receiver,
snapshot ID, dataset key ID and key epoch, generation, expected trusted
schema digest, and private paths/budgets. PlainBytes must initially be zero;
size is measured from the consistent image. No file inspection or key
selection occurs before full policy approval. Scope only authorizes the
specific backup and recipient, never a general file-reading operation.

Required trusted dependencies:

- `Authorize`: recheck source/destination, full dataset including any
  sensitive fields, exact key identity/epoch and operator-approved paths
  and resource budgets at each stage.
- `WithSourceFence`: synchronously hold an actual source identity/ownership
  lease and check it throughout. Must exclude file replacement, migrations,
  incompatible binary cutovers and changed source policy. SQLite online
  read-only VACUUM INTO snapshots committed WAL transactions; it does not
  stop normal authorized DML. Local path/inode is rechecked repeatedly but
  does not replace a trusted lease. This backup fence is **not** an
  incremental dataset writer fence or transactional delta cutover marker.
- `ResolveCodec`: resolve the exact approved dataset Tink streaming codec
  in process (e.g. a scoped wrapped keyset and pinned recipient identity);
  no raw key strings, fallback key, screenshot, Core password or default
  credential-store unlock. The codec enforces the supported native suite.
- `RecordIntent`: durable independent local exact measured size/scope,
  generation and epoch record before sealing, so recovery never treats
  untrusted spool-header metadata as the expected intent.
- `RecordPrepared`: durable canonical chunk manifest and SHA-256 readback
  record after plaintext tmpfs cleanup, before releasing source fence or
  authorized future delivery.

The operator must provision a dedicated private 0700 ciphertext spool
directory and a private 0700 tmpfs scratch path with protected swap and a
hard mount capacity bounded by ScratchQuotaBytes. Neither directory may
contain the source, or be nested in the other. Linux filesystem capacity,
available space, same-filesystem combined reserve, logical existing-spool
occupancy and maximum aggregate chunk bounds are checked before the key
provider and source snapshot. An advisory lock serializes this capture
seam's callers to the dedicated spool directory, which must not be written
by unrelated processes; existing unknown/nonprivate files and oversized
budgets fail closed. A production hard volume/partition quota and actual
dedicated scratch reservation are still operator responsibilities. VACUUM
INTO can grow beyond a preliminary source size if a concurrent transaction
adds pages; the actual tmpfs mount cap bounds that attempt, and measured
size over MaxPlainBytes prevents sealing and is cleaned up. No unsafe
plaintext disk fallback is offered if available memory is insufficient.

The existing native read-only capture implementation (`withCapturedImage`)
uses SQLite's committed online snapshot and dedicated tmpfs output. The full
SQLite physical image must match the independently approved schema and pass
integrity and foreign-key checks; source DB contents are never returned.
Native `Codec.PrepareBaseline` seals directly into a bounded private
ciphertext-only spool with no-replace atomic installation. A single shared
exact spool inspector validates canonical header against trusted intent,
then hashes all actual chunk bytes and complete ciphertext, with the same
4096-byte header and independent 1 MiB chunk/512 MiB aggregate protocol.
The final manifest is recorded only **after** plaintext cleanup. No object
or plaintext is uploaded by this function.

If sealing or durable prepared recording fails after spool installation,
the exact ciphertext is retained. Subsequent capture refuses an existing
candidate; never automatically delete, reseal or fall back. Reconcile using
the independently approved recorded intent and InspectChunkedBaseline,
then SendChunkedBaseline with current owner and enrolled-source proof.
Only a verified signed receipt acknowledges delivery, and separately
approved receiver restore validates it. Native incremental stream enrollment
also requires verified projection baseline and comprehensive source-write
fence per dataset; a full backup receipt alone cannot grant that readiness.

Tests (all synthetic, no access to real Wick data, no production R2):
```sh
cd plugins
go test ./service/control_plane/internal/snapshot ./service/control_plane/internal/snapshotstream -run 'TestPrepareAuthorizedFullSQLiteBaseline|TestFullBaselineFailClosed|TestInspectChunkedBaseline|TestChunkBaselineDeliveryAndLostReceipt' -count=1 -v
```
The concurrent WAL fixture continuously inserts, updates and deletes inside
transactions during capture, then verifies exact committed generation
in the separately installed synthetic SQLite artifact. It also uses the
actual private sealed spool and verifies exact signed receipt fixture and
detached installation/checkpoint. Repeated runs verify the source is online;
no source DB is replaced, no delta cursor advances.
