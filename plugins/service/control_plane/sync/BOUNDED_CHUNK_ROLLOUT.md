# Bounded ciphertext chunk transport (private prototype)

## Failure evidence

The isolated 185 MiB provider canary completed multipart staging and created
the 185 MiB immutable object. The invocation then stopped before a durable
success marker, conditional retry, or independent read-back verification.
Worker metrics recorded one invocation with `exceededResources`. A successful
object write alone is not a publication receipt. Both synthetic objects and
marker are retained for review; the original Worker deployment is restored and
its temporary cron removed. No live device data was uploaded.

## Proposed fix

Keep the existing encrypted stream and whole-ciphertext digest. Split the
already encrypted bytes into fixed ordered 1 MiB chunks (test starting size;
not a claim about the live CPU budget). The signed, canonical source manifest
must bind complete snapshot scope, generation, key epoch, total plaintext
and ciphertext length, full ciphertext digest, ordered per-chunk digests,
and exact chunk count. Authorization must come from the enrolled source proof
and durable trusted manifest, not the request body. Each immutable key binds
source, destination, snapshot identity, manifest digest, index and chunk hash.

The private prototype deliberately splits stage, promotion and verified
readback into separate operations. R2 checks the provided SHA-256 on put;
writes are create-only. An ambiguous promotion retry checks the exact existing
provider record instead of retransmitting an entire snapshot. A separate
read-back independently hashes that chunk's actual bytes. Both operations
recheck authorization. A successful per-chunk result is only evidence, never
a published snapshot or signed grant.

## Required before production

- Native Wick manifests/spool with exact durable per-index retry, no
  plaintext outside native encrypted capture, no fallback to whole snapshots.
- Durable authority records one verified result for each exact manifest
  index; fenced lease and monotonic generation enforcement. Atomically
  commit only when all indices complete, sign immutable manifest receipt,
  reject missing, repeated or mixed manifest entries. Verify source and
  recipient remain enrolled and authorized at every transition.
- Receiver reassembles ordered ciphertext in a detached restore, checks
  total size and whole digest, authenticates/decrypts the native envelope
  and integrity-checks the restored DB before enabling subsequent deltas.
- Existing staging/immutable storage bindings remain private and separate;
  no public RPC or account credentials in device/Gate. Native producer
  incremental sync/receipt/replay and production key custody remain open.
- Provider trial must run with approved isolated synthetic data on Free
  plan. Measure each independent invocation (CPU, memory, time, error
  outcome), retry, revoked lease, signed receipt and actual detached restore.
  No plan upgrade or production attachment as an implicit workaround.
- Old stream protocol remains unchanged and disabled. No migration of
  existing immutable objects, registry or paired devices.

This prototype is not a production route or a complete backup implementation.
