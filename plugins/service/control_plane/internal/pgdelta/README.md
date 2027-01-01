# PostgreSQL Data Table delta pilot

Opt-in SQL foundation, exercised on a disposable PostgreSQL server. This is
not installed on Wick startup and does not enable PostgreSQL preview, backups,
sync to R2, Gate controls, credential transfer, or production restore.

## Scope

The migration assumes Wick Data Tables in the public schema, PostgreSQL 14+
and a trusted database operator. Select one explicitly approved table slug
and its current owner/schema in `wick_cp_pgdelta.capture`. The shared Wick
rows table is not broadly exported: the trigger records changes to selected
slugs only, including row ID, operation, and the final data/timestamps for
inserts or updates. Deletes record just the ID. SQL text is not transferred.
Captured row content is retained in the DB in plaintext, so do not select
real or credential-bearing data for this pilot.

Capture and sequence assignment commit in the same transaction. Each selected
slug has a sequence row that serializes its writers; rolled-back writes cannot
consume sequence positions. A changed owner/schema blocks reading its deltas.
Primary key changes, TRUNCATE while capture is enabled, and oversized row
images are unsupported. Privileged trigger removal/disable, administrative
replacement and multi-table consistency are outside the contract.

## Test flow

1. Use a disposable source and receiver; apply the Wick schema and the
   experimental migration. Never run this migration on production.
2. Start with an empty selected table, or create a consistent baseline in a
   transaction that takes a SHARE ROW EXCLUSIVE lock on both Wick tables
   before registering capture and reading existing rows (format timestamps in UTC). Ensure the key, row
   images, owner, and schema of the detached baseline match that exact view.
   Do not register a stream against an independently copied baseline.
3. Register the same scope on the detached receiver and seed the baseline
   with checkpoint zero. There is no general baseline capture/import helper
   or automatic recovery for owner/schema change.
4. After committed changes, `read_batch(slug, after_seq)` returns a JSONB
   envelope or NULL. It returns at most 256 events and 1 MiB of PostgreSQL's
   JSONB text encoding, with each source transaction kept together. If a
   single transaction does not fit, the stream stops; use a new reviewed
   baseline rather than skipping that transaction. Wait and poll on the
   caller's schedule, for example every 10 seconds with a bounded debounce.
5. A future transport must enforce a single ordered sender and persist the
   exact same batch before retrying: a re-read can include additional commits.
   Authenticate, encrypt, and scope-check the payload before passing it to
   `apply_verified`. The detached receiver checks sequence, owner/schema,
   and last exact replay identity. A mismatch rolls back all changes and the
   checkpoint. No application mutation happens on the receiver.

No cloud authorization, durable sender acknowledgment, spool retention,
bootstrap protocol, scheduled batching, encryption wiring, PostgreSQL-to-
SQLite mapping, or activation path is provided. A real rollout still needs
those pieces plus load/failure tests, a storage quota, and restore acceptance.

## Verify

Run against a **new disposable** PostgreSQL database. In each command,
`DISPOSABLE_PG_URL` must point only to that database:

```sh
psql "$DISPOSABLE_PG_URL" -v ON_ERROR_STOP=1 -f test_setup.sql
psql "$DISPOSABLE_PG_URL" -v ON_ERROR_STOP=1 -f migrate.sql
psql "$DISPOSABLE_PG_URL" -v ON_ERROR_STOP=1 -f test_delta.sql
```
