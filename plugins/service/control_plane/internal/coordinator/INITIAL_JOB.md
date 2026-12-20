# Initial SQLite snapshot runner

`InitialJob.Run` is an in-process, default-off native coordinator entry point.
It is not a new HTTP endpoint, command, service registration, or scheduler.
It does not connect a deployed Wick to R2 on its own.

The host must inject trusted enrolled workspace/source identity, explicit
unfiltered `all` selection, and a separately confirmed dataset key version.
Supply a live `Allow` callback that independently authorizes these exact
claims against the paired-device policy. Authorization is checked before
capture, before persisting the capture, and again before delivery. The
transport still must independently authorize its grant and verify live
permission plus immutable storage receipt when committing the publication.

Use a dedicated protected SQLite spool on persistent storage with full sync,
a trusted absolute source path and verified Linux tmpfs for capture
(swap disabled or encrypted), plus a dataset-key provider returning memory
ownership to the caller. Only sealed ciphertext is queued; never persist
the local staging image or the dataset key in the spool. Do not import the
spool from a backup or share it with an unrelated workspace or source.

The runner only delivers generation 1. A failed or ambiguous delivery retains
the exact sealed bytes. A restart resumes that object without loading a key
or capturing again. After verified immutable publication and CAS, the spool
clears ciphertext and keeps the acknowledgment fence. Retries use fresh
authorization; the backend must commit exact retries idempotently. There is
no automatic retry loop: the runtime owner controls scheduling/backoff.

This entry point reuses the bounded full capture (32 MiB SQLite, 33 MiB wire).
Filtered selections, oversized databases, PostgreSQL, and incremental changes
do not fall back to a full export. The streaming stack, live transport adapter,
production scheduler and restore activation remain separate rollout gates.
