# Snapshot streaming codec

Use the scoped package with an immutable SQLite capture, not a database file
that is being changed. It uses [Tink Streaming AEAD](https://developers.google.com/tink/streaming-aead)
with the versioned `wick/snapshot-stream/v2-aes256-gcm-hkdf-sha256-4k` suite. The root and derived AES keys are both 256 bits. It does not implement its own cipher,
compression, cloud transfer, key wrapping, or a live restore path.

1. Generate a dedicated dataset keyset with NewKeyset, and wrap it using the
   separately configured key provider. Persist or distribute it only via
   that approved wrapping flow. Keep it distinct from Wick DB key bundles.
2. Build Scope from trusted sender/receiver identity, workspace,
   snapshot ID, dataset identifier, key version, and exact captured bytes. Use a new ID per
   snapshot. The receiver must compare expected identity against the
   authenticated manifest and local authorization before decryption.
3. Seal to an unpublished object or temporary encrypted file. Close or
   abort the owning upload session as applicable. Never publish output
   after any Seal error. Scope and length are authenticated, not embedded
   in the ciphertext.
4. DecodeToStaging accepts only a private, trusted staging directory, and
   limits both plaintext and transport reads. It returns a file path
   only after authenticated stream end, exact byte count, and successful
   file sync and close. Failures delete the incomplete file. An unclean
   process exit can leave a private staging file: startup/maintenance
   should remove abandoned artifacts only from the dedicated staging dir.
5. Validate the returned SQLite DB independently and import into isolated
   state. The caller owns removal of the staging file and audit decisions.
   Never use a staged path as a live database solely because it decrypted.

The caller controls a bounded per-operation byte ceiling, transport deadline,
concurrency, and staging disk quota. Cancellation is checked between I/O
operations; timeouts on a blocked remote read remain the caller's responsibility.
Scope binds a copy to one receiver, not authorization to restore it multiple
times. Manifest replay, object publish, and monotonic restore checks belong to
the sync layer.


The format identifier prefixes the authenticated scope. Record it in the
trusted manifest before enabling transport. This implementation intentionally
rejects pre-release v1/AES-128 streams and keysets; regenerate those lab
artifacts with a new v2 keyset. The bounded non-streaming snapshot envelope is
a separate format and remains unchanged. Its existing private R2 adapter is
bounded to 33 MiB; this codec does not make it stream larger objects. Production
streaming requires a separate bounded uploader/downloader and signed manifest
binding format, scope, digest and replay generation.
