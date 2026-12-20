# SQLite delta outbox (native pilot)

This is a local Go/SQLite building block for opt-in sync of reviewed **integer
and boolean** Data Table columns. It is not installed by Wick startup; it
does not enable pairing, change an existing database, call Gate/R2, or add
a full-snapshot fallback. No credentials, unreviewed columns, raw Data Table
JSON, arbitrary tables, or SQLite files enter its delta payloads.

## Contract

- A source adapter must check the live table owner, pinned schema, row
  permissions, and exact projection independently. The source and receiver
  must agree on the same initial baseline and an atomic baseline cursor
  fence. Only then may the adapter register the scope with the verified
  baseline digest, generation, and key epoch. This pilot does not
  capture that baseline or make a larger baseline safe.
- Call `Append` once inside the same transaction as the source mutations.
  Provide one complete projected image per changed row (collapse multiple
  edits to the same row within that transaction); a deletion is an ID
  tombstone with no cell values. Reject any failed append and roll back the
  source transaction. A committed outbox item corresponds to one committed
  source transaction; rollback leaves no gaps. Older Wick writers do not
  call this adapter yet.
- One stream permits 128 row changes per source transaction, up to 32
  reviewed columns, a 1 MiB wire-independent local JSON cap per batch, and a
  pending limit of 1,024 batches/16 MiB of payload. A full queue blocks the
  source transaction rather than losing data or switching to full copies.
  Physical SQLite file space does not necessarily shrink on acknowledgment.
- Polling and a future Gate `Sync now` use the same `RunNext` operation. It
  reads only the oldest pending batch, checks live authorization before
  publishing, and accepts only the identical sequence/digest receipt for the bound
  baseline digest, generation, and key epoch.
  An empty queue sends nothing. Restart or uncertain publication replays
  the byte-identical batch, so the transport must durably deduplicate by
  stream, baseline, key epoch and sequence and reject conflicting digests. The only durable
  cursor advance occurs when an authenticated publication receipt commits.
- The publisher contract requires an authenticated, sealed transfer and
  a verified durable receipt bound to scope, sequence and digest (which binds
  the baseline identity and key epoch); this
  package does not implement that transport. The same policy must be checked
  at the receiving boundary. Do not expose the payload or digest metadata as
  authorization, and do not advertise `deltaSyncReady` before real safe wiring.

## Remaining rollout gates

Wire the Wick Data Table write adapter, scoped larger baseline streaming,
authenticated encrypted R2 publication/replay, and scheduler/heartbeat
receipts. Verify the detached receiver's restore results, including deletes
and crash restart, and confirm a storage budget against realistic data before
doing a live deployment. The pilot must remain disabled by default until
those steps are complete. Start with isolated synthetic data.

```sh
cd plugins && go test ./service/control_plane/internal/sqlitedelta
```
