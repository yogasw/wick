# Opt-in SQLite Data Table source writer

`CaptureDataTableTransaction` is the native transactional writer adapter for
the scoped SQLite incremental outbox. It owns one SQL transaction covering
the source mutation, projected row capture and outbox append. The same
transaction rolls back all three if the writer, authority, schema check, row
projection or outbox fails. Existing writers, schema migrations, and service
startup are unchanged.

## Admission and use

1. Use an independently verified baseline receipt containing the exact
   dataset scope, baseline digest and generation, and encryption key epoch.
   Coordinate the baseline cursor fence with source writers, then explicitly
   register the scope. Do not register directly from user input or for an
   unsupported dataset.
2. Use the existing strict Wick Data Table shape and a separately reviewed
   owner, raw schema digest, and allowed scalar columns. Row-filtered tables
   and unreviewed, missing, duplicate, wrong-type or oversized projections
   fail closed. Each transaction declares at most 128 unique positive row
   IDs; the independently trusted authorizer checks those IDs, destination
   and projection again before commit.
3. The trusted writer is normal application code that mutates only those
   declared row IDs, through the provided transaction handle. It must not
   issue transaction-control SQL, change metadata, or write other rows. The
   adapter takes before/after scalar images from the same transaction and
   emits only an actual approved change. An excluded-field-only edit emits
   no event. A delete emits an ID tombstone, never the preimage.
4. Nothing is automatically sent. The resulting outbox entries remain
   subject to native transport, receipt, policy, and restore checks. Do not
   advertise readiness until the actual scheduler and encrypted R2 transport
   are integrated and tested.

Limitations: the adapter requires a bounded batch of stable row IDs and
cannot serve an arbitrary bulk predicate or schema mutation. The implementation lives in the shared `pkg/sqlitedelta` package, with a
Control Plane compatibility bridge. Wick core also has an **in-memory-only
test pilot** for a reviewed single-row GORM Update. It uses the GORM writer's
exact SQL transaction for policy hash checks, the postimage and the outbox
record; it deliberately refuses other writes and schema mutations for the
configured slug. A file-backed database, a default service instance or a
different process cannot activate the pilot. It never advertises readiness.

Production core Insert, Upsert, Update and Delete are unchanged. File-backed
activation needs a reviewed atomic baseline fence, complete writer and
migration coverage, and a cutover that excludes older or concurrent writers.
A companion plugin or post-commit hook cannot make existing writes
transactional. No triggers are installed on source tables.

The synthetic test uses actual SQLite tables shaped like Wick's SQLite
Data Tables. It demonstrates committed inserts, edits and deletes alongside
no-op excluded-field changes, and source/outbox rollback on malformed
projection, metadata drift, callback failure and authority revocation.
