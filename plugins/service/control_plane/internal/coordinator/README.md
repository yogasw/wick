# Bounded backup and restore coordinator

This is the local wiring for the **all** SQLite snapshot mode only. There is
no server route, credential upload, automated schedule, application database
replacement, or live control-plane activation. The receiver's archive is
quarantine, not an installed restore or a running Wick instance.

## Backup

1. Resolve an independently authorized scope and a separate 32-byte
   dataset key. Supply trusted source and dedicated Linux tmpfs paths;
   disable swap or use encrypted swap. Capture produces a consistent full
   SQLite image including committed WAL pages without modifying the source,
   checks the size limit, and returns only an encrypted object.
2. Keep the returned `Prepared` ciphertext for any exact retry. Do not
   re-encrypt the same generation after an ambiguous response. The initial
   local implementation bounds input to 32 MiB and the encrypted object to
   33 MiB. The optional SQLite spool retains the exact ciphertext across a
   restart; larger objects require the separate streaming stack and a verified transport.
3. `Publish` requests a scoped private PUT grant, sends only the encrypted
   object, validates the digest/length receipt, then asks a trusted adapter
   for a compare-and-swap publication. A matching receipt is not proof of
   authorization by itself. The adapter must independently recheck the live
   grant and verified receipt, commit the generation CAS, and make an
   exact retry idempotent. An uploaded blob whose publication fails may
   remain unreferenced; never repair it by overwriting.
4. The issuer and verifier capabilities in `plugins/service/control_plane/sync` have
   separate bindings. Keep grant references inside those private processes,
   not in browser/HTTP payloads or logs. The Go interfaces here specify the
   local bridge contract; they do not wire a real Cloudflare service binding
   or implement the registry policy. There is no production publisher.

## Persistent retry (optional)

Use `OpenSpool` with a separate protected SQLite database on persistent disk
and FULL synchronous writes. `Save` admits one encrypted pending generation
per stream, rejecting replacement, gaps and key-version downgrade. `Deliver`
obtains fresh permission through the trusted backend. If the response is lost
it retains the same digest and bytes; on confirmed success it drops bytes but
keeps the generation fence. No restore of the spool from an older backup, no
automatic retry scheduler, no provisioned quota and no authorization for
publication are provided by this table. Bound provisioned streams and disk
space in the runner; the remote manifest authority remains authoritative.

## Receive and quarantine

Use a dedicated SQLite archive, not any active Wick database. Provision the
trusted pinned P-256 verification key, receiver policy, independently
authorized dataset key, and signed receiver-specific manifest. The receiver
validates the manifest before a storage read, rejects replay and key rollback
relative to its local cursor, and asks the adapter for a GET bounded before allocation.
It validates ciphertext scope/digest, decrypts temporarily, performs SQLite
structural quick-check on verified tmpfs, then rechecks authorization and the signed
expiry. The isolate removes its staging files before updating the archive.

The archive atomically compares the full original cursor and writes the
next cursor with **ciphertext only** in a single SQLite statement. Two
receivers racing the same local cursor cannot both commit. No live database,
agent configuration, or scheduler is started. The archive retains the
latest result per workspace/dataset/source/receiver; set a bound on how
many such streams may use any archive. Deployment must separately define
crash recovery, retention, key shutdown, scoped credential portability,
restore activation, and how management revocation races a local commit.

The registry authorization RPC and the local SQLite CAS cannot form one
distributed atomic transaction. A revocation immediately after the fresh
check can still race the quarantine commit. No key is returned or live
restore activated by that commit. Activation requires a new authorization, application-specific schema and
foreign-key checks, restore compatibility with the application and its key
configuration, and separate recovery review. No streaming, logical projections, live merge,
two-node deployment, or direct R2 binding is claimed by this package.

## Verify locally

    go test ./plugins/service/control_plane/internal/coordinator ./plugins/service/control_plane/internal/snapshot
    go vet ./plugins/service/control_plane/internal/coordinator ./plugins/service/control_plane/internal/snapshot

The coordinator tests use synthetic database contents, real local SQLite,
real envelope and signature code, verified memory-backed staging and a fake
private authority/R2 backend. They exercise inconsistent and lost receipts,
destination mismatch, revocation, ciphertext-only retention, corrupt staged
images, and a concurrent receiver CAS. Linux tmpfs tests skip when no such
scratch directory can be created; inspect verbose results when validating an
environment.

The receiving archive can catch up to a newer signed full image after missing
one or more generations. Publication and sender-spool continuity do not change;
this is not a rule for applying deltas or activating the Wick database.

`Prepare` requires an explicit unfiltered `all` selection. Default, custom and
connector-only previews do not authorize capture and never fall back to a
full dump.
