# Incremental SQLite sync to R2

This is the rollout contract. It does not enable sync or change a deployment.

## Operator behavior

- Unconfigured or unpaired devices do not sync. When enabled for a paired
  device and an explicitly selected dataset/bucket, the default mode is
  incremental. Wick creates one consistent encrypted baseline, then publishes
  only committed changes since the last acknowledged position.
- Gate is the owner UI, not a database client. **Sync now** requests one
  extra run from the paired Wick service. It uses the same incremental queue;
  repeated presses coalesce. If there is nothing to send, report that result.
  A missing baseline, gap, or expired cursor blocks sync; it does not send a
  full snapshot. Historical baseline replacement is a separate privileged,
  confirmed operation, not part of this change.
- Show the paired device, selected dataset, private bucket, last durable
  publish, checkpoint, queued/applied/failed state and transferred bytes.
  Distinguish "requested" from "uploaded". Never display secret material.

The physical same-device implementation is documented in
[NATIVE_SYNC_SUPERVISOR.md](NATIVE_SYNC_SUPERVISOR.md). Physical
page capture coalesces committed changes at a consistent capture point;
it is not a record of every intermediate SQL transaction. Logical scalar
projection/multi-writer Join remains a separate contract.

## Data and recovery contract

1. Capture only explicitly supported and enabled datasets. Data outside that
   contract is neither included nor inferred from filesystem state. Record
   updates and tombstones in the same SQLite transaction as their source
   changes. A rolled-back transaction produces no entries.
2. Bind each baseline and ordered delta batch to its workspace, dataset,
   source device, base generation, cursor range and key epoch. Use existing
   authenticated encryption, device proof and immutable R2 publishing
   primitives. No public bucket, credentials in Gate, or new crypto.
3. Acknowledge only after durable publication of the matching authenticated
   range; verify identity, order and generation before applying. Identical
   retries must be harmless. Never skip a gap, rewind, or advance the cursor
   on ambiguous writes. A cutover or restore validates ordering and integrity
   before publishing the new generation.
4. Bound transactions, queue and wire sizes; stop safely and surface backpressure
   rather than discard committed changes. The existing bounded 32 MiB full
   runner is not adequate for larger production SQLite databases. Validate
   the native streaming baseline path before enabling them. Both existing
   private multipart staging and immutable promotion enforce the same 160 MiB
   ciphertext limit. Prove a larger bounded path through both adapters and a
   detached restore before enabling a ~173 MiB source; changing one limit is
   not sufficient. PostgreSQL needs its own validated capture/runtime adapter
   and is not implicitly enabled.

## Activation criteria

Use synthetic data only until separately approved. Verify a baseline large
enough to exercise the streaming path, batched inserts/updates/deletes,
rollback, idle sync, retry after an uncertain R2 write, restart, wrong-device
and revocation behavior, gap detection, and byte-for-byte/logical consistency
after restore into an isolated destination. Verify that repeated schedules and
manual requests never publish a second full baseline without explicit
authorization. Production pairing, bucket bindings and live uploads remain off
until these checks pass and deployment is separately approved.

### Physical delta machine serialization

The native physical transport requires canonical Go JSON bytes. Private Worker
and Durable Object RPC object property order is not a wire-format guarantee.
The machine ingress keeps strict canonical request/manifest bytes and reconstructs
ordered head, receipt and delivery responses only after exact field, scope and
signature-format checks. The coordinator reconstructs exact typed chain and
envelope scopes at the private RPC boundary before checking the original
proof-bound intent; storage acknowledgement fields are checked individually.
Signed receipt bodies and signatures are preserved unchanged. This does not
authorize a new chain, bypass proof verification, renew a policy or permit an
implicit full snapshot fallback.

Machine initialization in the production physical coordinator performs one
fresh combined root/current authorization after the exact device proof. The
combined verifier still validates the current signed owner policy, original
receipt, exact envelope replica and re-resolution, and live device. Separate
authority implementations must continue to satisfy both distinct callbacks;
the atomic exact-chain/revocation check remains unchanged. This is not a
cached authorization, new route, or permission to reinitialize another chain.
