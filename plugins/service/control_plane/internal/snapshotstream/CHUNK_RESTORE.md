# Detached bounded-chunk restore check

This is a native local acceptance operator, not a live sync route or
an installation command. It consumes the bounded chunk manifest and the
distinct authority-signed chunk receipt v1; it never accepts a v3
single-object receipt or fabricates one.

Inputs are the current independently authorized `BaselineIntent` (exact
workspace, source, **recipient**, dataset, snapshot ID, key, generation,
epoch, plaintext size), pinned receipt verification public key, complete
remote manifest, receipt, and private transport. The caller provides an
existing 0700 non-symlink ciphertext directory and a separate trusted
0700 tmpfs scratch path (swap protected). Only the latter can hold decrypted
bytes. The authorization callback must check the receiver's current policy,
expected manifest digest and checkpoint; it is checked before storage,
before and after each chunk, around decode and SQLite verification, and
after verification. Receipt time/signature is checked at these same points.

1. Validate exact scope, byte/manifest limits, ordered chunk hashes, complete
   ciphertext digest and receipt signature. Invalid, expired or mismatched
   receipts never read storage.
2. Derive only the immutable per-index path from the manifest and digest. A
   trusted private storage reader must independently authenticate the
   authorized recipient and resolve that exact object, honoring cancellation
   and byte/deadline limits. There is no arbitrary storage path/user route.
3. Reconstruct ciphertext in a private temporary file; require every read to
   match the exact indexed SHA-256, exact chunk length and EOF. The fixed
   working buffer is 1 MiB; no entire ciphertext heap buffer. Require exact
   aggregate bytes and independently computed complete digest.
4. Existing native Tink streaming AEAD retrieval authenticates ciphertext
   and scope again, producing separate tmpfs-only plaintext.
5. `snapshot.CheckChunkedSQLiteRestore` requires the full SQLite dataset
   and the independently trusted expected SQLite catalog digest. It checks
   a complete consistent database image (including exact physical/header
   size), opens it immutable/read-only with trusted schema disabled and
   temp_store=MEMORY, then requires exact catalog digest, full integrity
   check, and no foreign-key violations. It does not run Wick or migrations.
6. Delete both ciphertext and plaintext staging artifacts on every outcome.
   Returns success/error only. Cleanup failure fails the acceptance check.
   No destination is installed, service started, or local cursor advanced.

The signed receipt lasts at most 900 seconds, so a successful backup does
not automatically imply it can be restored after that deadline: production
needs a reviewed receipt-renewal/retrieval flow and private recipient-facing
read authorization. This package cannot bypass those missing components,
and does not supply a production R2 read transport. Actual activation also
requires a separate atomic installation/checkpoint operation using current
authorization, key custody, quota and scratch preflight. Synthetic acceptance
is not evidence of provider availability or production backup.

Tests:
```sh
cd plugins
go test ./service/control_plane/internal/snapshotstream ./service/control_plane/internal/snapshot -run '^TestCheckChunked' -count=1 -v
# Opt-in representative 400 MiB synthetic SQLite file; budget ~1.6 GiB
# of local disk+tmpfs during this test. Never reads actual Wick data.
WICK_CHUNK_LARGE_RESTORE_TEST=1 go test ./service/control_plane/internal/snapshot -run '^TestCheckChunkedSQLiteRestoreRepresentative400MiB$' -count=1 -v
```
