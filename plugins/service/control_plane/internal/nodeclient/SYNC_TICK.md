# Native owner-request consumer seam

`Session.SyncHeartbeat` implements the proof-required delta heartbeat request
and receipt exchange. It rejects bearer-only sessions, invalid request kind,
expired or implausible deadlines, inconsistent device reply, and missing
receipt acknowledgement. It does not change ordinary heartbeat wire traffic.

`SyncJournal` records owner-request IDs in a private SQLite database with
the same durable storage requirements as the node sequence store. Before
running any work, it commits the exact request ID and expiry. Completed
results can be returned unchanged on retry of the same ID; a request whose
execution was interrupted without a recorded result is fenced as failed.
No command can request a baseline. A durable result is not itself an R2
receipt: the consumer must verify publication and commit its delta cursor
before returning `published`.

`Session.SyncTick` joins the signed request polling and durable fence. It
requires independently supplied readiness and existing incremental queue
consumer callbacks, rejects a mismatched journal scope, rechecks readiness
before work, and reports the result in a second signed heartbeat. A lost
acknowledgment is safe: Gate can redeliver the same ID and the stored result is
replayed without invoking the queue consumer again. The tick conservatively
withdraws advertised readiness while reporting completion; the next poll
can advertise fresh readiness. The runtime must serialize ticks and its
scheduled queue drain and enforce the job deadline.

This seam adds no config or service activation. Before wiring it into
production startup, supply verified baseline/queue ownership and live
authorization, a real private provider transport with authenticated
immutable receipts, independent readiness, durable protected journal storage,
and a bounded supervised retry/scheduler. It is not an upload implementation;
unsupported datasets and PostgreSQL remain off.
