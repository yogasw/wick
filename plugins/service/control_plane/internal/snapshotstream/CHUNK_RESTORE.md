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

The signed receipt lasts at most 900 seconds. The separate recipient
renewal/retrieval flow below must be deployed and tested with independently
registered identities, private bindings and current policy before long-term
recovery is available. Production still requires key custody, quota, scratch
preflight and provider-backed testing. The detached install below does not
replace a live database or advance a Wick sync cursor. Synthetic acceptance
is not evidence of provider availability or production backup.

Tests:
```sh
cd plugins
go test ./service/control_plane/internal/snapshotstream ./service/control_plane/internal/snapshot -run '^TestCheckChunked' -count=1 -v
# Opt-in representative 400 MiB synthetic SQLite file; budget ~1.6 GiB
# of local disk+tmpfs during this test. Never reads actual Wick data.
WICK_CHUNK_LARGE_RESTORE_TEST=1 go test ./service/control_plane/internal/snapshot -run '^TestCheckChunkedSQLiteRestoreRepresentative400MiB$' -count=1 -v
```

## Recipient renewal and private retrieval

`RenewHTTPChunkRestore` uses the independently configured HTTPS private
endpoint. It signs a fresh compact enrolled-device intent as **receiver**
(the local node session must match the approved receiver), reusing the same
durable sequence mechanism as upload. The private authority serves:

- POST `/renew_receipt` with exact canonical manifest bytes, action
  `renew_receipt`, no index/hash in the compact intent. Authority checks
  committed current scope/head, exact recipient enrollment and policy;
  returns a signed current receipt or newly renewed times only. No signed
  generation, scope, digest, or size may change.
- POST `/read_chunk` with no body, action `read_chunk`, exact integer index
  (including zero) and the indexed SHA-256. The server returns 200
  `application/octet-stream`, exact Content-Length, no store/fallback.
  Each request consumes a fresh recipient proof, and the client checks
  exact immutable identity, size, type, EOF and digest. No redirects,
  absence marker, arbitrary URL or object path, alternate encoding,
  or source-as-recipient proof is accepted.

The complete response (at most one MiB) is read synchronously before the
per-request enrolled proof scope closes, and its bounded reader zeroes the
buffer on close. Renewal accepts a pinned, independently verified authority
key only; local restore still rechecks receipt and local policy at every
read. Production recipient-serving authority and ingress must be explicitly
configured; local fixture success does not prove Cloudflare availability.
Current conservative authority policy requires both enrolled source and
recipient live and the requested committed generation remains current. This
does not implement historical-generation restore or offline source recovery.

## Explicitly detached installation (Linux)

`snapshot.InstallDetachedChunkedSQLite` accepts the existing restore request
plus an independently authorized new target directory in a dedicated trusted
private 0700 recovery root and expected trusted catalog digest. The local
authorizer covers the complete request, including exact target and manifest
digest. Operator policy must independently prove this is **not** live Wick
state. It accepts only a nonexistent target; an existing directory, file,
symlink, raced target or unsupported exclusive rename is refused.

A newly named private temporary directory in that explicit recovery root is
created only after signed manifest, full ciphertext hash, AEAD and isolated
SQLite validation succeeded. The plaintext SQLite file is copied exactly,
compared to the independently measured authenticated staging plaintext hash,
and readback-verified together with a canonical `checkpoint.json`. Both
files are 0600; the new root is 0700. The directory contains exactly these
two files. Checkpoint records exact manifest digest, scope/generation/epoch,
trusted catalog hash, ciphertext digest and measured plaintext digest. Both
file contents and directory are synchronized; Linux RENAME_NOREPLACE
atomically publishes the pair without replacing any existing target.
Current policy and receipt are rechecked immediately before and after that
operation; any error rolls back only this operation's own renamed directory,
never someone else's directory. It cannot atomically share authorization
with the remote authority, so no other consumer should open a recovery
target before the operator receives success.

`VerifyDetachedChunkRecovery` can revalidate the installed artifact against
the **independently retained trusted returned checkpoint**; do not use the
checkpoint read from the same directory as its own expected value. It rejects
changed checkpoint, changed DB, extra files and non-private paths. This local
checkpoint is not a global sync cursor, active database, migration, or
live authorization. No service is started and no live path is ever replaced.

Additional tests:
```sh
go test ./service/control_plane/internal/snapshotstream ./service/control_plane/internal/snapshot ./service/control_plane/internal/nodeclient -run 'TestRenewHTTPChunkRestore|TestInstallDetachedChunkedSQLite|TestRecipientChunkProof' -count=1 -v
# Actual Go HTTP ↔ private TS handler with synthetic fixture:
WICK_CHUNK_HANDLER=/absolute/path/to/sync/chunk-private-http.ts go test ./service/control_plane/internal/snapshotstream -run '^TestChunkCrossLanguageHTTPS$' -count=1 -v
```
