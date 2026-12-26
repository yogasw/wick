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

### Bounded private chunk delivery

`SendChunkedBaseline` reopens the same sealed private spool, checks its full
SHA-256 and length, builds an ordered manifest of 1 MiB ciphertext chunk hashes
and rechecks each exact chunk on the delivery pass. It never reseals, creates
another whole ciphertext spool, or silently falls back to a full snapshot
upload. The transport looks up the authenticated durable chunk receipt first;
only authoritative absence permits publication to proceed. Its Begin/Ensure/
Commit operations require independently authorized durable provider evidence.
The callback must not report success based on a stage acknowledgement.
The distinct P-256 chunk receipt binds the manifest and scope exactly; a
single-object StreamGrant is not valid for chunk storage.

This is an internal native orchestration interface, not production ingress,
provider integration, scheduler, restore runner or ready flag. The trusted local
policy must be rechecked between chunks; the sender must serialize and durably
checkpoint the signed receipt before spool cleanup. Tests use only synthetic
data and a fixture transport.

The private HTTP transport uses the compact `chunkwire.Intent` signed by
the enrolled node's existing sequence via `nodeclient.SessionChunkAuthorizer`.
The configured private HTTPS endpoint must implement receipt/begin/status/
stage/promote/verify/commit; only authenticated authoritative receipt absence
can start delivery. Status rank reconciles durable verified progress without
uploading staged/published chunks again. Credentials and intents are ephemeral
request headers; no redirects or implicit proxies. The current reviewed
provider hard ceiling is 512 MiB ciphertext and 40 KiB manifest (chunk-only; legacy limits unchanged); a larger
database fails closed rather than being silently split into new baselines.

The opt-in Go/Node HTTPS test takes `WICK_CHUNK_HANDLER` as an absolute path
to the companion private Worker handler (on the corresponding Worker source
branch). It exercises the actual HTTP handler with a synthetic coordinator,
test-only signing key and memory-backed storage on loopback. It is not a
provider or production proof test.

The receiver must reconstruct the exact ordered ciphertext and check its full
SHA-256 and authenticated stream before restore. The chunk receipt attests the
manifest and verified individual entries, not a separate provider-side
concatenated-object digest.

### Recovery key wrapping

The dedicated streaming keyset and the independent 32-byte delta key have
separate purpose-bound envelope APIs in `chunk_keywrap.go`. Local source
wrapping requires an explicitly unlocked existing Wick PQ protector; an
unconfigured protector cannot write or open an envelope and legacy plaintext
is rejected. Recipient wrapping uses the Go standard hybrid ML-KEM-768/X25519
HPKE suite (HKDF-SHA256, AES-256-GCM), with a separately approved recovery
public key's exact lowercase SHA-256 fingerprint pinned in the owner policy.
Workspace, dataset, sender, recipient, KeyID and epoch are all bound. The
recipient's P-256 enrollment/receipt proof key is not its recovery wrapping
key. The source never needs the recipient's private recovery key.

The helpers do not provision keys or change existing Wick PQ material. The
caller must independently authorize the scope, verify the recovery public key,
secure the private recovery key separately from the source database, and
authenticate delivery/persistence of the encrypted envelope. A source-local
wrapped key alone is not disaster recovery if the source's PQ private key is
lost. Do not enable live backup without an independently recoverable key path.
Tests use synthetic keys and prove wrong scope/epoch/key, tampered envelope,
classical-only recipient and cross-purpose unwrap are rejected.
