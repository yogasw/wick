# Durable revocation fan-out

Owner revoke immediately commits a local tombstone and durable pending work
in the same SQLite transaction. It never reports remote success without
scoped receipts. Configure the snapshot Worker's private SnapshotNodeRevoker
binding as SNAPSHOT_REVOKER and KMS Worker's private ManagementNodeRevoker as
KMS_REVOKER. Only tools inside the trusted Worker boundary may hold these
capabilities. Workspace and node IDs must remain stable across all services.
Fan-out is enabled by default; explicit false, an invalid value, absent
bindings and unconfirmed or wrong-scope receipts all remain pending.

An initial attempt may return 503 with propagation=pending and a list of
unfinished targets. Local revoke still happened. GET /v1/nodes/:id/revocation
reports exact status even for archived nodes. The dashboard shows a pending
count on refresh, including after the initial browser tab is closed.
The audit records local revoke immediately and global completion once
scoped receipts from both targets are durably recorded.

A local Durable Object alarm retries due work even when no tab is open.
A retry processes bounded batches, times out each remote RPC after 3.5s,
and backs off between 1s and 5 minutes. A watchdog alarm is armed before
network calls. No promise represents completion: only durable receipts count,
and calls must be idempotent across retries, isolate restart and lost replies.
An explicitly confirmed owner retry is optional and skips confirmed targets;
it does not have to wait for the next automatic attempt. Backoff retries
continue after a binding is restored. A failed alarm write is never success;
an owner may safely retry, and the Durable Object runtime retries failed
alarm handlers according to its own platform policy.

There is no distributed transaction; no fence can recall material already
delivered or stop a remote action that crossed its own authorization check
before revocation. Re-pair with a fresh node ID. Revoked records do not count
toward the active capacity. Archive retention requires a separate policy.

Local evidence: run worker/smoke/workerd.mjs --revoke-fanout with WORKERD_BIN.
The genuine local Workerd SQLite Durable Objects verify that a failed first
KMS fence reports pending, then an alarm (not a second POST) confirms the
remaining fence and denies the prior KMS approval. No cloud deployment.

A tombstone recorded by an older release is not proof of two remote fences.
Old unscoped receipts are deliberately ignored. Re-confirm any such legacy
revocation as owner to enqueue it explicitly; the alarm does not synthesize
an owner's authority or silently turn an old local record into completion.
