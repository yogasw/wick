# Staged revocation fan-out

Registry revoke always commits a local device tombstone before contacting any
other service. By default the response explicitly reports local_only. With
REVOCATION_FANOUT_ENABLED=true, bind the snapshot Worker's private
SnapshotNodeRevoker as SNAPSHOT_REVOKER and the KMS Worker's private
ManagementNodeRevoker as KMS_REVOKER. Do not expose either capability to a
browser or a node client. Workspace and node IDs must be stable across these
services. Never point a configured binding at another workspace.

An enabled revoke returns complete only after both durable services confirm
their fences. HTTP 503 with propagation=pending lists the unfinished targets.
The local revoke still happened; retry the same owner operation until both
targets confirm. Persistent receipts prevent resending successful fences on
normal retries. The sinks must remain idempotent because a response can be
lost or two retries race. The KMS binding uses permanent:true, including for
an unseen node, so subsequent registration of that old identity cannot undo
the fence. Re-pair with a new node ID.

There is no distributed transaction, background retry or automatic recovery
after a pending response. Do not treat local_only, pending, an unreachable
binding, or an already in-flight cross-service operation as successful remote
revocation. This does not retrieve data or keys already returned.

Revoked nodes move into an archive prefix and are not returned by the active
node list or counted in its 200-device cap. Legacy revoked rows are migrated
on the next list or enrollment. Archive/tombstone retention is not automatic.
The private isRegisteredAndNotRevoked lookup reports metadata only; it is
not bearer authentication or independent authorization.

The owner can recover an ambiguous network result without repeating a write:
GET /v1/nodes/:id/revocation looks up the exact active or archived record
and reports active, local_only, pending, or complete. Active list slots are
not used for archived records. The browser only retries a pending operation
after another explicit typed confirmation.
