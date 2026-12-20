# Private v2 R2 multipart staging seam

This module is deliberately not wired to a Worker route or the existing
bounded v1 adapter. Call it only from a private service with an independently
authorized source and a trusted registry callback. It takes no R2 credentials
and does not authorize reads, signing, publishing, or restore.

The adapter checks the exact v2 scope and ciphertext ceiling (160 MiB for
default provider staging), streams bytes into bounded 8 MiB parts, checks the
received SHA-256 and exact size, rechecks authorization before each part and
completion, and returns an unpublished attempt reference. Plaintext is never
accepted by contract: prove the source is the authorized native codec when
integrating. Chunk reads must be bounded by the transport; the adapter rejects
chunks larger than 8 MiB rather than buffering them further.

An isolated operator trial may explicitly configure `maxCipherBytes` on both
private staging and promotion, up to a hard total of 192 MiB. The value is a
trusted dependency, never a request property. Leave the default unchanged
until provider limits, quota, and full native capture are validated. The
176 MiB streaming fixture uses mock buckets, not a real provider.

R2 multipart complete has no conditional create option. Never use a digest or
canonical/head key for multipart complete: each attempt uses a random staging
key in an exclusive namespace. If completion has an ambiguous outcome, do
not blindly repeat or delete that key. An explicit new attempt uses a new key
and cannot replace an earlier one. A separately authorized reconciler must
clean abandoned uploads and objects and account for storage quota. That
reconciler is not implemented here.

Before production publication, re-read the committed immutable attempt and
verify exact ciphertext size and digest, sign a recipient-bound grant that
binds the storage reference, and atomically publish through the trusted
monotonic index. Provider authorization/revocation must be enforced at use as
well as preparation; a provider complete call and registry check are not one
atomic operation. There is no real R2 fixture, provider lifecycle policy,
private transport, or resumable integration in this change.

Node tests exercise a 134 MiB synthetic byte stream using a fileless mock R2
binding and an incremental SHA-256 digest. Tests cover grant/scope refusals,
length/digest mismatch, interrupted upload, ambiguous completion, and retries
that never reuse an object key.
