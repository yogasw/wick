# SQLite write capture boundary (not enabled)

A capture implementation must execute in the core process, sharing the exact
GORM transaction connection. The plugin subprocess cannot safely append a
transactional outbox using RPC or another connection. The package-private
constructor is not used by production setup. Existing NewPg stays unchanged.

The explicitly constructed service captures Update and Delete / DeleteConditions
with stable row IDs, leaving nonselected writes on their original path. Selected
schema/create/drop/insert/upsert mutations are rejected rather than introducing
an untracked gap. Delete selects at most 129 IDs in the same SQLite transaction;
batches above 128 fail. It deletes only enumerated rows and checks the affected
count. A missing row or excluded-field-only change yields no projected delta
when the trusted local implementation compares approved images. Failure before
or after outbox append rolls back the mutation and append. No remote service
may be called in a transaction.

This package intentionally provides no production capture implementation.
Before activation, move shared projection/outbox primitives into a reviewed
core-importable package, wire an independent local durable policy and receipt
verification cache, add all selected write boundaries (including migrations,
imports, ACL and owner changes), ensure a single fenced service across every
core instance and old binaries, prove exact baseline cutover and restart
recovery, then wire the encrypted sender. A package-private test constructor
cannot guarantee a second uninstrumented writer is excluded. PostgreSQL,
unrestricted datasets, and full Wick database backups are not supported.
Do not assert readiness based on this seam. Synthetic test output is local
only; no R2 binding/real data access or transfer.
