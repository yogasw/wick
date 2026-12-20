# Detached scalar delta replay

This package can replay the reviewed integer/boolean scalar projection into
an **isolated SQLite database created for restore**. It refuses a database
that contains Wick tables, views, or any other non-projection tables. It
does not reconstruct a complete Wick Data Table and does not apply anything
to active Wick data, account state, or schema.

- Before receiving deltas, an outside authority must verify the initial
  snapshot receipt, exact producer/receiver scope, reviewed schema,
  generation and key epoch. A trusted importer must derive and verify the
  matching scalar baseline projection. `RegisterDetachedBaseline` only
  accepts this projection with a verifier; it will not reopen or import a
  physical snapshot and is bounded to 128 initial rows. An exact
  registration retry never replaces the now-current projection.
- `ApplyDetached` checks the bounded canonical payload, the digest scoped
  to the exact stream, recipient, pinned schema, baseline and key epoch,
  and accepts only the next contiguous sequence. Its verifier must
  independently authenticate the sender and exact receipt metadata,
  **including the supplied sequence**, after the externally managed
  decryption and before cursor commit. A hash or successful format check
  is not authentication.
- A non-deleted row is a complete approved postimage, so replay performs
  an insert or update of the projection. A tombstone deletes a matching
  existing projected row. A tombstone against a missing row indicates
  divergence and rolls back the batch. All rows and the receiver cursor
  share the same SQLite transaction. An exact retry of the newest batch
  returns the same receipt; a gap, conflicting digest or older replay
  is rejected without changing data.
- Live transport can serialize this result only after the transaction
  commits. It must return a receipt authenticated for the exact scope and
  cursor. No HTTP transport, live runtime, full-snapshot fallback, or
  production readiness flag is introduced here.

```sh
cd plugins && go test ./service/control_plane/internal/sqlitedelta -run 'TestDetachedReplay' -count=1
```
